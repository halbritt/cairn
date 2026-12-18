package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/jackc/pgx/v5"
)

const managedStoreHelp = `Cairn managed PostgreSQL store (local operator)

  store init     Initialize if needed, start, and apply migrations
  store status   Check whether the managed cluster is running
  store stop     Stop the managed cluster without removing its data

Uses the private CAIRN_HOME directory (default ~/.local/share/cairn).
Select the PostgreSQL tools with CAIRN_PG_BIN if needed. The managed
cluster only accepts Unix socket connections. CAIRN_DATABASE_URL is used
by the separate migrate and serve commands for an external database.
`

type managedStore struct {
	home string
	bin  string
}

type managedStoreStatus struct {
	Directory string `json:"directory"`
	Socket    string `json:"socket"`
	State     string `json:"state"`
}

func managedStoreCommand(ctx context.Context, args []string) (any, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		return commandHelp(managedStoreHelp), nil
	}
	op := args[0]
	switch op {
	case "init", "status", "stop":
	default:
		return nil, invalid("unknown store command; use store --help")
	}
	f := flags("store " + op)
	if err := f.Parse(args[1:]); err != nil {
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return nil, invalid("store " + op + " takes no arguments")
	}
	home, err := dataDirectory()
	if err != nil {
		return nil, err
	}
	status := managedStoreStatus{Directory: home, Socket: filepath.Join(home, "socket"), State: "uninitialized"}
	if op != "init" {
		if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
			return status, nil
		}
	}
	if strings.ContainsAny(status.Socket, ",\r\n") || len(filepath.Join(status.Socket, ".s.PGSQL.5432")) > 107 {
		return nil, invalid("CAIRN_HOME must fit a Unix socket path and cannot contain a comma or line break")
	}
	if err := makePrivateDirectory(home); err != nil {
		return nil, err
	}
	unlock, err := lockOwnedPath(filepath.Join(home, "lifecycle.lock"), "store", 15*time.Second)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return updateManagedStore(ctx, op, status)
}

func updateManagedStore(ctx context.Context, op string, status managedStoreStatus) (managedStoreStatus, error) {
	version, err := managedClusterVersion(filepath.Join(status.Directory, "data"))
	if err != nil || (version == 0 && op != "init") {
		return status, err
	}
	bin, err := managedPostgresBin(ctx, version)
	if err != nil {
		return status, err
	}
	store := managedStore{home: status.Directory, bin: bin}
	if version == 0 {
		if err := store.initialize(ctx); err != nil {
			return status, err
		}
	}
	if err := store.checkDataDirectory(ctx); err != nil {
		return status, err
	}
	status.State = "stopped"
	running, err := store.running(ctx)
	if err != nil {
		return status, err
	}
	if op == "init" && !running {
		if err := store.start(ctx); err != nil {
			return status, err
		}
		running = true
	}
	if !running {
		return status, nil
	}
	if op == "init" {
		status.State = "running"
		return status, store.migrate(ctx)
	}
	conn, err := store.connect(ctx)
	if err != nil {
		return status, err
	}
	_ = conn.Close(ctx)
	status.State = "running"
	if op == "stop" {
		if err := store.run(ctx, "pg_ctl", "-D", "data", "-m", "fast", "-w", "-t", "30", "stop"); err != nil {
			return status, err
		}
		status.State = "stopped"
	}
	return status, nil
}

func managedClusterVersion(data string) (int, error) {
	if _, err := os.Lstat(data); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	if err := makePrivateDirectory(data); err != nil {
		return 0, err
	}
	version, err := readOwnedFile(filepath.Join(data, "PG_VERSION"), "managed cluster PG_VERSION", true, 128)
	if errors.Is(err, os.ErrNotExist) {
		return 0, invalid("existing data directory has no PG_VERSION; choose a different CAIRN_HOME")
	}
	if err != nil {
		return 0, err
	}
	major, err := strconv.Atoi(strings.TrimSpace(string(version)))
	if err != nil || major < 16 {
		return 0, invalid("managed store requires PostgreSQL 16 or newer")
	}
	return major, nil
}

func managedPostgresBin(ctx context.Context, version int) (string, error) {
	if preferred := os.Getenv("CAIRN_PG_BIN"); preferred != "" {
		bin, err := filepath.Abs(preferred)
		if err != nil {
			return "", err
		}
		if !usablePostgresBin(ctx, bin, postgresBinMajor(ctx, bin), version) {
			return "", invalid("CAIRN_PG_BIN must contain compatible PostgreSQL tools and, for a new store, pgvector")
		}
		return bin, nil
	}
	paths, err := filepath.Glob("/usr/lib/postgresql/*/bin")
	if err != nil {
		return "", err
	}
	if bin, err := exec.CommandContext(ctx, "pg_config", "--bindir").Output(); err == nil {
		paths = append(paths, strings.TrimSpace(string(bin)))
	}
	var selected string
	var newest int
	for _, bin := range paths {
		major := postgresBinMajor(ctx, bin)
		if major > newest && usablePostgresBin(ctx, bin, major, version) {
			newest, selected = major, bin
		}
	}
	if selected == "" {
		return "", invalid("no compatible PostgreSQL tools found; install PostgreSQL 16+ with pgvector or set CAIRN_PG_BIN")
	}
	return selected, nil
}

func postgresBinMajor(ctx context.Context, bin string) int {
	output, err := exec.CommandContext(ctx, filepath.Join(bin, "pg_ctl"), "--version").Output()
	fields := strings.Fields(string(output))
	if err != nil || len(fields) < 3 || fields[1] != "(PostgreSQL)" {
		return 0
	}
	major, _ := strconv.Atoi(strings.SplitN(fields[2], ".", 2)[0])
	return major
}

func usablePostgresBin(ctx context.Context, bin string, major, version int) bool {
	if major < 16 || (version != 0 && version != major) {
		return false
	}
	if version != 0 {
		return true
	}
	share, err := exec.CommandContext(ctx, filepath.Join(bin, "pg_config"), "--sharedir").Output()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(strings.TrimSpace(string(share)), "extension", "vector.control"))
	return err == nil
}

func (s managedStore) command(ctx context.Context, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(s.bin, program), args...)
	cmd.Dir = s.home
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "PG") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	return cmd
}

func (s managedStore) run(ctx context.Context, program string, args ...string) error {
	output, err := s.command(ctx, program, args...).CombinedOutput()
	if err != nil {
		return installationError(program, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output))))
	}
	return nil
}

func (s managedStore) initialize(ctx context.Context) error {
	staging, err := os.MkdirTemp(s.home, ".cairn-init-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := s.run(ctx, "initdb", "-D", filepath.Base(staging), "--auth-local=trust", "--auth-host=reject", "--no-locale", "-E", "UTF8"); err != nil {
		return err
	}
	config := "\nlisten_addresses = ''\nunix_socket_directories = '../socket'\nunix_socket_permissions = 0700\nport = 5432\n"
	file, err := os.OpenFile(filepath.Join(staging, "postgresql.conf"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteString(config)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(staging, filepath.Join(s.home, "data")); err != nil {
		return err
	}
	return syncDirectory(s.home)
}

func (s managedStore) checkDataDirectory(ctx context.Context) error {
	// Refuse a configuration that would redirect pg_ctl to another cluster
	// before starting or stopping any PostgreSQL process.
	output, err := s.command(ctx, "postgres", "-D", "data", "-C", "data_directory").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return installationError("verify PostgreSQL data_directory", err)
	}
	if !s.ownsDataDirectory(strings.TrimSuffix(string(output), "\n")) {
		return invalid("PostgreSQL data_directory must match the managed data directory")
	}
	return nil
}

func (s managedStore) ownsDataDirectory(dataDir string) bool {
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(s.home, dataDir)
	}
	actual, actualErr := os.Stat(dataDir)
	expected, expectedErr := os.Stat(filepath.Join(s.home, "data"))
	return actualErr == nil && expectedErr == nil && os.SameFile(actual, expected)
}

func (s managedStore) running(ctx context.Context) (bool, error) {
	output, err := s.command(ctx, "pg_ctl", "-D", "data", "status").CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return false, nil
	}
	if err != nil {
		return false, installationError("pg_ctl status", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output))))
	}
	return true, nil
}

func (s managedStore) start(ctx context.Context) error {
	for _, subdir := range []string{"socket", "backups"} {
		if err := makePrivateDirectory(filepath.Join(s.home, subdir)); err != nil {
			return err
		}
	}
	logPath := filepath.Join(s.home, "postgres.log")
	if err := writeNewPrivateFile(logPath, nil); err != nil && !errors.Is(err, os.ErrExist) {
		return installationError("PostgreSQL log", err)
	}
	info, err := os.Lstat(logPath)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
		return invalid("postgres.log must be an owner-only regular file")
	}
	// pg_ctl parses -o via the shell. Keep it constant and resolve the socket
	// relative to PGDATA, so the configured home never becomes shell input.
	const options = "-c listen_addresses='' -c unix_socket_directories=../socket -c unix_socket_permissions=0700 -p 5432"
	return s.run(ctx, "pg_ctl", "-D", "data", "-l", "postgres.log", "-o", options, "-w", "-t", "30", "start")
}

func (s managedStore) databaseURL(database string) (string, error) {
	owner, err := user.Current()
	if err != nil {
		return "", err
	}
	uri := url.URL{Scheme: "postgresql", User: url.User(owner.Username), Path: "/" + database, RawQuery: url.Values{
		"host": {filepath.Join(s.home, "socket")}, "port": {"5432"}, "sslmode": {"disable"}, "connect_timeout": {"5"},
	}.Encode()}
	return uri.String(), nil
}

func (s managedStore) connect(ctx context.Context) (*pgx.Conn, error) {
	dsn, err := s.databaseURL("postgres")
	if err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, &core.Error{Code: "STORE_UNREACHABLE", Message: "cannot connect to the managed PostgreSQL socket", Cause: err}
	}
	var dataDir, listen string
	err = conn.QueryRow(ctx, "SELECT current_setting('data_directory'), current_setting('listen_addresses')").Scan(&dataDir, &listen)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, installationError("verify PostgreSQL socket", err)
	}
	if !s.ownsDataDirectory(dataDir) || listen != "" {
		_ = conn.Close(ctx)
		return nil, invalid("PostgreSQL socket does not belong to this private managed cluster")
	}
	return conn, nil
}

func (s managedStore) migrate(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	conn, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'cairn')").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := conn.Exec(ctx, "CREATE DATABASE cairn"); err != nil {
			return err
		}
	}
	dsn, err := s.databaseURL("cairn")
	if err != nil {
		return err
	}
	channel := core.Channel{Principal: "local-uid:" + strconv.Itoa(os.Geteuid()), Operator: true}
	store, err := core.Open(ctx, dsn, channel)
	if err != nil {
		return err
	}
	defer store.Close()
	migration, finish := context.WithTimeout(parent, storeCommandTimeout("migrate"))
	defer finish()
	return store.Migrate(migration)
}
