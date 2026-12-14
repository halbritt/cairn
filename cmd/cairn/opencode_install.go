package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/integrations/opencode"
	"github.com/halbritt/cairn/internal/outputbound"
)

type openCodeSettings struct {
	Executable     string            `json:"executable"`
	Socket         string            `json:"socket"`
	TokenFile      string            `json:"token_file"`
	Repo           string            `json:"repo"`
	Tokens         int               `json:"tokens"`
	MaxTokens      int               `json:"max_tokens"`
	OutputMaxBytes int               `json:"output_max_bytes"`
	TaskID         string            `json:"task_id,omitempty"`
	RunID          string            `json:"run_id,omitempty"`
	Messaging      bool              `json:"messaging,omitempty"`
	Context        map[string]string `json:"context,omitempty"`
}

type installedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	State  string `json:"state"`
}

type openCodeInstallation struct {
	Project string          `json:"project"`
	Files   []installedFile `json:"files"`
}

func installationError(path string, err error) error {
	return &core.Error{Code: "INSTALL_FAILED", Message: fmt.Sprintf("install %s: %v", path, err), Cause: err}
}

// installOpenCode writes Cairn's V2 plugin, adapter, connection file and optional hints. It does not
// read credentials, contact the API, or change OpenCode's tool permissions.
func installOpenCode(args []string, executable string) (openCodeInstallation, error) {
	result := openCodeInstallation{Files: []installedFile{}}
	f := flags("opencode-install")
	project := f.String("project", ".", "existing project directory (V2 needs local Zod 4 under .opencode/node_modules/zod)")
	configDir := f.String("config-dir", "", "existing OpenCode V2 configuration directory instead of --project (uses its node_modules/zod)")
	replace := f.Bool("replace", false, "replace differing files selected by this Cairn installation")
	recentFiles := f.Bool("recent-files", false, "install optional session-local recent-file search hints")
	settings := openCodeSettings{Executable: executable}
	f.StringVar(&settings.Socket, "socket", "", "Cairn Unix socket (required)")
	f.StringVar(&settings.TokenFile, "token-file", "", "provisioned ordinary agent token path (required)")
	f.StringVar(&settings.Repo, "repo", "", "canonical repository identity (required)")
	f.IntVar(&settings.Tokens, "tokens", 16000, "memory input room per tool result")
	f.IntVar(&settings.MaxTokens, "max-tokens", 160000, "maximum explicit search input room and tool output; --tokens remains the default")
	f.IntVar(&settings.OutputMaxBytes, "output-max-bytes", outputbound.DefaultOutputMaxBytes, "maximum bounded output bytes for non-strict tools (0 = unbounded)")
	f.StringVar(&settings.TaskID, "task", "", "optional declared task scope shared across native sessions")
	f.StringVar(&settings.RunID, "run", "", "optional declared run scope; requires --task, otherwise use each native session ID")
	f.BoolVar(&settings.Messaging, "messaging", false, "also install session inbox tools (agents, send, inbox, ack, complete, renew, event_status)")
	pins := map[string]*string{}
	for _, name := range []string{"revision", "workspace-sha256", "task-class", "task-phase", "binding", "capability"} {
		pins[name] = f.String(name, "", "declared context pin; validated by the API on retrieval")
	}
	if err := f.Parse(args); err != nil {
		return result, invalid(err.Error())
	}
	projectProvided, configDirProvided := false, false
	f.Visit(func(option *flag.Flag) {
		projectProvided = projectProvided || option.Name == "project"
		configDirProvided = configDirProvided || option.Name == "config-dir"
	})
	if projectProvided && configDirProvided {
		return result, invalid("supply --project or --config-dir, not both")
	}
	target := project
	if configDirProvided {
		target = configDir
	}
	if f.NArg() != 0 || *target == "" || settings.Socket == "" || settings.TokenFile == "" || strings.TrimSpace(settings.Repo) == "" || settings.Repo == "*" || len(settings.Repo) > 256 {
		return result, invalid("opencode-install requires --socket, --token-file and --repo, a target directory, and no positional arguments")
	}
	if settings.Tokens < 256 || settings.Tokens > 1000000 {
		return result, invalid("memory input room must be between 256 and 1000000")
	}
	if settings.MaxTokens < settings.Tokens || settings.MaxTokens > 1000000 {
		return result, invalid("maximum input room must be between the default room and 1000000")
	}
	if settings.OutputMaxBytes < 0 || settings.OutputMaxBytes > 1000000 {
		return result, invalid("output max bytes must be between 0 and 1000000")
	}
	for name, value := range map[string]string{"task": settings.TaskID, "run": settings.RunID} {
		provided := false
		f.Visit(func(option *flag.Flag) { provided = provided || option.Name == name })
		if provided && (strings.TrimSpace(value) == "" || value == "*" || len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0)) {
			return result, invalid("declared task/run scope requires 1-256 UTF-8 bytes, no NUL, and no wildcard")
		}
	}
	if settings.RunID != "" && settings.TaskID == "" {
		return result, invalid("--run requires an explicit --task")
	}
	for name, value := range pins {
		if *value != "" {
			if settings.Context == nil {
				settings.Context = map[string]string{}
			}
			settings.Context[strings.ReplaceAll(name, "-", "_")] = *value
		}
	}
	text := []string{settings.Executable, settings.Socket, settings.TokenFile, settings.Repo, *target}
	for _, value := range settings.Context {
		text = append(text, value)
	}
	if err := validateHarnessText(text...); err != nil {
		return result, err
	}
	for _, path := range []*string{&settings.Executable, &settings.Socket, &settings.TokenFile, target} {
		absolute, err := filepath.Abs(*path)
		if err != nil {
			return result, installationError(*path, err)
		}
		*path = absolute
	}
	resolved, err := filepath.EvalSymlinks(*target)
	if err != nil {
		return result, installationError(*target, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return result, installationError(resolved, err)
	}
	if !info.IsDir() {
		return result, invalid("target must be an existing directory")
	}
	if err := validateHarnessText(settings.Executable, settings.Socket, settings.TokenFile, resolved); err != nil {
		return result, err
	}
	result.Project = resolved
	directory := filepath.Join(resolved, ".opencode")
	if configDirProvided {
		directory = resolved
	}
	tools := filepath.Join(directory, "tools")
	plugins := filepath.Join(directory, "plugins")
	directories := []string{directory, tools, plugins}
	for _, path := range directories {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, installationError(path, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return result, invalid(path + " must be a directory, not a symlink")
		}
	}
	config, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return result, installationError(directory, err)
	}
	adapterBody := opencode.Adapter()
	if settings.Messaging {
		adapterBody = opencode.MessagingAdapter()
	}
	type installTarget struct {
		path string
		body []byte
		same bool
	}
	files := []installTarget{
		{path: filepath.Join(directory, "cairn.json"), body: append(config, '\n')},
		{path: filepath.Join(tools, "cairn.ts"), body: []byte(adapterBody)},
		{path: filepath.Join(plugins, "cairn-native-v2.ts"), body: []byte(opencode.NativePlugin())},
	}
	if *recentFiles {
		files = append(files,
			installTarget{path: filepath.Join(tools, "cairn-recent-files.ts"), body: []byte(opencode.RecentFiles())},
			installTarget{path: filepath.Join(plugins, "cairn-recent-files.ts"), body: []byte(opencode.RecentFilesPlugin())},
		)
	}
	// Check every destination before changing any file. Existing customizations
	// require an explicit replacement; identical reruns are safe.
	for i := range files {
		file := &files[i]
		info, err := os.Lstat(file.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, installationError(file.path, err)
		}
		if !info.Mode().IsRegular() {
			return result, invalid(file.path + " must be a regular file, not a symlink")
		}
		old, err := os.ReadFile(file.path)
		if err != nil {
			return result, installationError(file.path, err)
		}
		if !bytes.Equal(old, file.body) && !*replace {
			return result, invalid(file.path + " differs; inspect it and use --replace to replace selected Cairn files")
		}
		file.same = bytes.Equal(old, file.body) && info.Mode() == 0600
	}
	for _, path := range directories {
		if err = os.MkdirAll(path, 0700); err != nil {
			return result, installationError(path, err)
		}
	}
	for _, file := range files {
		state := "unchanged"
		if !file.same {
			if err = installFile(file.path, file.body); err != nil {
				return result, installationError(file.path, err)
			}
			state = "written"
		}
		digest := sha256.Sum256(file.body)
		result.Files = append(result.Files, installedFile{Path: file.path, SHA256: hex.EncodeToString(digest[:]), State: state})
	}
	return result, nil
}

// Each file is replaced atomically; the group is not a filesystem transaction.
// After a partial I/O failure, rerun the same installation to finish it.
func installFile(path string, body []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".cairn-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) // best-effort pending-file cleanup; rename removes it on success
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(body)
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
