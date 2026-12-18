package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/halbritt/cairn/internal/statefile"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/halbritt/cairn/core"
)

// Connect state is owner-only, immutable once written, and addressed by UUID
// inside one explicit state directory. Nothing here reads a token.

const (
	connectMaxClientFile = 4 << 20
	connectMaxStateFile  = 8 << 20
)

var connectUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func connectConflict(message string) error {
	return &core.Error{Code: "CONFLICT", Message: message}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// connectCleanAbsolute accepts only an already absolute, clean path without
// control characters or expansion syntax, so the path that is checked is the
// path that is used.
func connectCleanAbsolute(label, path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return invalid(label + " must be an absolute, clean path")
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return invalid(label + " must not contain control characters")
		}
	}
	if strings.Contains(path, "${") || strings.ContainsRune(path, ',') {
		return invalid(label + " must not contain ${ or a comma")
	}
	return nil
}

func connectAbsolute(label, path string) (string, error) {
	if path == "" {
		return "", invalid(label + " is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", invalid(label + ": " + err.Error())
	}
	if err := connectCleanAbsolute(label, absolute); err != nil {
		return "", err
	}
	return absolute, nil
}

func ownedStat(info fs.FileInfo) (*syscall.Stat_t, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok && stat.Uid == uint32(os.Geteuid())
}

// connectNoSymlinkPath requires that resolving path changes nothing, so no
// component is a symbolic link.
func connectNoSymlinkPath(label, path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return invalid(label + ": " + err.Error())
	}
	if resolved != path {
		return invalid(label + " must not pass through a symbolic link (resolves to " + resolved + ")")
	}
	return nil
}

// connectWritableError is a refusal that `chmod go-w` repairs: the path is
// the caller's own directory or file and only its group or world write bits
// are set. Symbolic links, other owners and hard links are refused as before.
type connectWritableError struct {
	path string
	err  error
}

func (e *connectWritableError) Error() string { return e.err.Error() }
func (e *connectWritableError) Unwrap() error { return e.err }

func connectWritableRefusal(label, path string) error {
	// chmod follows symbolic links, so a path with a linked component gets
	// the symbolic-link refusal and no command.
	if err := connectNoSymlinkPath(label+" "+path, path); err != nil {
		return err
	}
	return &connectWritableError{path: path, err: invalid(label + " " + path +
		" must not be group- or world-writable; run " + connectChmodCommand(path) + " and try again")}
}

func connectChmodCommand(path string) string { return "chmod go-w -- " + connectShellWord(path) }

// connectShellWord quotes s for a POSIX shell.
func connectShellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// connectWritableRepairs returns one chmod go-w command for each existing
// path that is the caller's own real directory or single-link regular file
// and is group- or world-writable. Other paths get no command: their
// refusal is about ownership, links or type, which chmod does not repair.
func connectWritableRepairs(paths []string) []string {
	repairs := []string{}
	seen := map[string]bool{}
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if connectNoSymlinkPath(path, path) != nil {
			continue // a linked component: chmod would change another path
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm()&0o022 == 0 {
			continue
		}
		stat, owned := ownedStat(info)
		if !owned || !(info.IsDir() || (info.Mode().IsRegular() && stat.Nlink == 1)) {
			continue
		}
		repairs = append(repairs, connectChmodCommand(path))
	}
	return repairs
}

// checkConnectBaseDir is used for client homes and project directories: a
// real directory owned by the current user that others cannot write.
func checkConnectBaseDir(label, path string) error {
	if err := connectCleanAbsolute(label, path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return invalid(label + " " + path + " must exist: " + err.Error())
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return invalid(label + " " + path + " must be a real directory, not a symbolic link")
	}
	if _, owned := ownedStat(info); !owned {
		return invalid(label + " " + path + " must be owned by the current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return connectWritableRefusal(label, path)
	}
	return connectNoSymlinkPath(label, path)
}

func checkConnectPrivateDir(label, path string) error {
	if err := connectCleanAbsolute(label, path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return invalid(label + " " + path + ": " + err.Error())
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return invalid(label + " " + path + " must be a real directory, not a symbolic link")
	}
	if _, owned := ownedStat(info); !owned || info.Mode().Perm()&0o077 != 0 {
		return invalid(label + " " + path + " must be owned by the current user and owner-only (chmod 700)")
	}
	return connectNoSymlinkPath(label, path)
}

// ensureConnectPrivateDir creates one missing level under an existing private
// or base parent; it never creates intermediate directories.
func ensureConnectPrivateDir(label, path string) error {
	if err := connectCleanAbsolute(label, path); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return invalid(label + " " + path + ": " + err.Error())
	}
	return checkConnectPrivateDir(label, path)
}

// readConnectPrivateFile reads an owner-only regular file without following a
// final symbolic link and checks that the opened file is the inspected one.
func readConnectPrivateFile(label, path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, invalid(label + " " + path + ": " + err.Error())
	}
	stat, owned := ownedStat(info)
	if !info.Mode().IsRegular() || !owned || info.Mode().Perm()&0o077 != 0 || stat.Nlink != 1 {
		return nil, invalid(label + " " + path + " must be a single-link regular file owned by the current user and owner-only (chmod 600)")
	}
	return readInspectedFile(label, path, stat, limit)
}

func readInspectedFile(label, path string, stat *syscall.Stat_t, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, invalid(label + " " + path + ": " + err.Error())
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, invalid(label + " " + path + ": " + err.Error())
	}
	now, ok := opened.Sys().(*syscall.Stat_t)
	if !ok || now.Dev != stat.Dev || now.Ino != stat.Ino {
		return nil, connectConflict(label + " " + path + " changed while it was being read")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, invalid(label + " " + path + ": " + err.Error())
	}
	if int64(len(data)) > limit {
		return nil, invalid(fmt.Sprintf("%s %s exceeds %d bytes", label, path, limit))
	}
	return data, nil
}

// writeConnectStateFile creates one immutable owner-only state file. An
// existing file is never replaced.
func writeConnectStateFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return invalid("connect state " + path + ": " + err.Error())
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return invalid("connect state " + path + ": " + err.Error())
	}
	return statefile.SyncDir(filepath.Dir(path))
}

// readConnectStateFile strictly decodes one state file. The identifier inside
// must match the file name, so a renamed or copied file is refused.
func readConnectStateFile(path string, value any) error {
	data, err := readConnectPrivateFile("connect state", path, connectMaxStateFile)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return invalid("connect state " + path + " is not a valid record: " + err.Error())
	}
	if decoder.More() {
		return invalid("connect state " + path + " has trailing data")
	}
	return nil
}

// connectStatePath names a state file by kind and UUID inside the state dir.
func connectStatePath(stateDir, kind, id, suffix string) (string, error) {
	if !connectUUIDPattern.MatchString(id) {
		return "", invalid(kind + " identifier must be a lowercase UUID")
	}
	return filepath.Join(stateDir, kind, id+suffix), nil
}

func newConnectID() string { return uuid.NewString() }

// clientTarget is what one client configuration file held at inspection.
type clientTarget struct {
	Path   string
	Absent bool
	Data   []byte
	SHA256 string
	Mode   fs.FileMode
	Dev    uint64
	Ino    uint64
}

type connectFileState struct {
	Absent bool   `json:"absent"`
	SHA256 string `json:"sha256,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

func (t clientTarget) state() connectFileState {
	if t.Absent {
		return connectFileState{Absent: true}
	}
	return connectFileState{SHA256: t.SHA256, Mode: fmt.Sprintf("%04o", t.Mode.Perm())}
}

// inspectClientTarget reads a client configuration file that is a direct child
// of a checked base directory. An absent file is a valid state.
func inspectClientTarget(label, base, path string) (clientTarget, error) {
	if err := checkConnectBaseDir(label+" directory", base); err != nil {
		return clientTarget{}, err
	}
	if filepath.Dir(path) != base {
		return clientTarget{}, invalid(label + " " + path + " must be directly inside " + base)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return clientTarget{Path: path, Absent: true}, nil
	}
	if err != nil {
		return clientTarget{}, invalid(label + " " + path + ": " + err.Error())
	}
	stat, owned := ownedStat(info)
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return clientTarget{}, invalid(label + " " + path + " must be a regular file, not a symbolic link")
	}
	if !owned || stat.Nlink != 1 {
		return clientTarget{}, invalid(label + " " + path + " must be a single-link file owned by the current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return clientTarget{}, connectWritableRefusal(label, path)
	}
	data, err := readInspectedFile(label, path, stat, connectMaxClientFile)
	if err != nil {
		return clientTarget{}, err
	}
	return clientTarget{Path: path, Data: data, SHA256: sha256Hex(data), Mode: info.Mode().Perm(), Dev: uint64(stat.Dev), Ino: stat.Ino}, nil
}

func sameClientTarget(a, b clientTarget) bool {
	if a.Absent || b.Absent {
		return a.Absent && b.Absent
	}
	return a.SHA256 == b.SHA256 && a.Mode == b.Mode
}

// connectFault lets tests interrupt an install at a named step. Production
// leaves it nil.
var connectFault func(step string) error

func connectFaultAt(step string) error {
	if connectFault != nil {
		return connectFault(step)
	}
	return nil
}

// connectTempJournal records the temporary file of one install attempt before
// it exists and again with its identity after creation. A leftover is removed
// only when both records name it and its device, inode and owner still match.
type connectTempJournal struct {
	Schema    string `json:"schema"`
	AttemptID string `json:"attempt_id"`
	Target    string `json:"target"`
	Temp      string `json:"temp"`
	Dev       uint64 `json:"dev,omitempty"`
	Ino       uint64 `json:"ino,omitempty"`
}

const connectJournalSchema = "cairn.connect-temp/1"

func connectTempName(target, attemptID string) string {
	return filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".cairn-connect-"+attemptID+".tmp")
}

// installClientTarget replaces (or creates) one client file with after,
// preserving the inspected mode. It refuses when the file no longer matches
// before. A missing original is created with link(2), which never replaces a
// file that appeared meanwhile.
func installClientTarget(stateDir, label, base string, before clientTarget, after []byte, attemptID string) error {
	pending, err := connectStatePath(stateDir, "pending", attemptID, ".json")
	if err != nil {
		return err
	}
	created, _ := connectStatePath(stateDir, "pending", attemptID, ".created.json")
	temp := connectTempName(before.Path, attemptID)
	journal := connectTempJournal{Schema: connectJournalSchema, AttemptID: attemptID, Target: before.Path, Temp: temp}
	if err := writeConnectStateFile(pending, journal); err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if !before.Absent {
		mode = before.Mode
	}
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return invalid(label + " temporary file " + temp + ": " + err.Error())
	}
	info, err := file.Stat()
	stat, ok := info.Sys().(*syscall.Stat_t)
	if err != nil || !ok {
		file.Close()
		return invalid(label + " temporary file " + temp + " could not be inspected")
	}
	journal.Dev, journal.Ino = uint64(stat.Dev), stat.Ino
	if err := writeConnectStateFile(created, journal); err != nil {
		file.Close()
		return err
	}
	removeTemp := func() { _ = removeJournaledTemp(journal) }
	if err := connectFaultAt("after-temp-create"); err != nil {
		file.Close()
		return err
	}
	if _, err = file.Write(after); err == nil {
		if err = file.Chmod(mode); err == nil {
			err = file.Sync()
		}
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		removeTemp()
		return invalid(label + " temporary file " + temp + ": " + err.Error())
	}
	if err := connectFaultAt("before-compare"); err != nil {
		return err
	}
	current, err := inspectClientTarget(label, base, before.Path)
	if err != nil {
		removeTemp()
		return err
	}
	if !sameClientTarget(current, before) {
		removeTemp()
		return connectConflict(label + " " + before.Path + " changed since it was previewed; preview again")
	}
	if err := connectFaultAt("before-replace"); err != nil {
		return err
	}
	if before.Absent {
		if err := os.Link(temp, before.Path); err != nil {
			removeTemp()
			if errors.Is(err, fs.ErrExist) {
				return connectConflict(label + " " + before.Path + " appeared since it was previewed; preview again")
			}
			return invalid(label + " " + before.Path + ": " + err.Error())
		}
		removeTemp()
	} else if err := os.Rename(temp, before.Path); err != nil {
		removeTemp()
		return invalid(label + " " + before.Path + ": " + err.Error())
	}
	return statefile.SyncDir(base)
}

// removeJournaledTemp deletes a temporary file only when it is still the file
// the journal recorded at creation.
func removeJournaledTemp(journal connectTempJournal) error {
	if journal.Ino == 0 || journal.Temp != connectTempName(journal.Target, journal.AttemptID) {
		return invalid("temporary file " + journal.Temp + " has no creation record; inspect and remove it manually if it is yours")
	}
	info, err := os.Lstat(journal.Temp)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, owned := ownedStat(info)
	if !owned || !info.Mode().IsRegular() || uint64(stat.Dev) != journal.Dev || stat.Ino != journal.Ino {
		return invalid("temporary file " + journal.Temp + " is not the recorded file; inspect and remove it manually")
	}
	return os.Remove(journal.Temp)
}

// verifyBinaryFile resolves an executable path and hashes the file it names.
// The resolved file must be a regular file owned by the current user or root
// that others cannot write; it is read without following a final link and
// checked to be the inspected file. Nothing is executed.
func verifyBinaryFile(label, path string) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", invalid(label + " must be an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", invalid(label + ": " + err.Error())
	}
	if err := connectCleanAbsolute(label, resolved); err != nil {
		return "", "", err
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", "", invalid(label + ": " + err.Error())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if ok && info.Mode().IsRegular() && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o022 != 0 {
		return "", "", connectWritableRefusal(label, resolved)
	}
	if !ok || !info.Mode().IsRegular() || (stat.Uid != uint32(os.Geteuid()) && stat.Uid != 0) || info.Mode().Perm()&0o022 != 0 {
		return "", "", invalid(label + " " + resolved + " must be a regular file owned by the current user or root that others cannot write")
	}
	data, err := readInspectedFile(label, resolved, stat, 1<<30)
	if err != nil {
		return "", "", err
	}
	return resolved, sha256Hex(data), nil
}

// withoutCairnEnv drops every inherited CAIRN_* variable, so a launched
// facade or status command uses only its explicit arguments.
func withoutCairnEnv(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "CAIRN_") {
			kept = append(kept, entry)
		}
	}
	return kept
}
