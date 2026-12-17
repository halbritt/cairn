package installation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/install"
	"golang.org/x/sys/unix"
)

const (
	goOnlyCompatibilitySchema = "cairn.lifecycle-compatibility/2"
	pythonCompatibilitySchema = "cairn.lifecycle-compatibility/1"
	binaryBindingSchema       = "cairn.inbox-recall-binding/3"
	selectionSchema           = "cairn.lifecycle-install-selection/1"
	defaultShell              = "/bin/sh"
)

// UnboundGenerationOptions configures staging of a Go-only unbound generation.
type UnboundGenerationOptions struct {
	InstallRoot           string
	GenerationID          string
	SourceRevision        string
	LifecycleBinaryPath   string
	LifecycleBinarySHA256 string
	Shell                 string
	MemoryConfig          []byte
	CoordinationConfig    []byte
}

// StageUnboundGeneration stages a Go-only (cairn.lifecycle-compatibility/2)
// unbound (enabled: false) generation and its checked launchers using
// internal/lifecycle/install.
func StageUnboundGeneration(ctx context.Context, opts UnboundGenerationOptions) (Generation, error) {
	if err := ctx.Err(); err != nil {
		return Generation{}, err
	}
	if !canonicalPath(opts.InstallRoot) {
		return Generation{}, errors.New("install_root must be a canonical absolute UTF-8 path")
	}
	if !canonicalPath(opts.LifecycleBinaryPath) {
		return Generation{}, errors.New("lifecycle binary path must be canonical and absolute")
	}
	shell := opts.Shell
	if shell == "" {
		shell = defaultShell
	}
	if err := validateShellPath(shell); err != nil {
		return Generation{}, err
	}
	genID := opts.GenerationID
	if genID == "" {
		genID = uuid.NewString()
	}
	parsed, err := uuid.Parse(genID)
	if err != nil || parsed == uuid.Nil || parsed.String() != genID {
		return Generation{}, errors.New("generation_id must be a canonical nonzero UUID")
	}
	srcRev := opts.SourceRevision
	if srcRev == "" {
		srcRev = "unbound-go-memory"
	}
	if !utf8.ValidString(srcRev) {
		return Generation{}, errors.New("source_revision must be valid UTF-8")
	}
	if err := ValidateProfilePair(opts.MemoryConfig, opts.CoordinationConfig, false, ""); err != nil {
		return Generation{}, err
	}

	binSHA := opts.LifecycleBinarySHA256
	if binSHA == "" {
		binSHA, err = hashRegularFile(opts.LifecycleBinaryPath)
		if err != nil {
			return Generation{}, fmt.Errorf("hash lifecycle binary: %w", err)
		}
	} else if !validDigest(binSHA) {
		return Generation{}, errors.New("lifecycle binary sha256 must be 64 lowercase hex characters")
	}

	unlock, err := prepareAndLockInstallRoot(opts.InstallRoot)
	if err != nil {
		return Generation{}, err
	}
	defer unlock()

	stagedBin, err := install.StageBinary(ctx, filepath.Join(opts.InstallRoot, "bin"), opts.LifecycleBinaryPath, binSHA)
	if err != nil {
		return Generation{}, fmt.Errorf("stage lifecycle binary: %w", err)
	}
	binPin := Pin{Path: stagedBin.Path, SHA256: stagedBin.SHA256}

	genDir := filepath.Join(opts.InstallRoot, "generations", "selection-"+genID)
	coordPin := Pin{Path: filepath.Join(genDir, "coordination-0.json"), SHA256: sha256Hex(opts.CoordinationConfig)}
	var memPin *Pin
	var memDescriptor any = map[string]bool{"absent": true}
	if len(opts.MemoryConfig) > 0 {
		p := Pin{Path: filepath.Join(genDir, "memory.json"), SHA256: sha256Hex(opts.MemoryConfig)}
		memPin = &p
		memDescriptor = p
	}

	bindingObj := map[string]any{
		"schema":               binaryBindingSchema,
		"enabled":              false,
		"binary":               binPin,
		"memory_config":        memDescriptor,
		"coordination_configs": []Pin{coordPin},
	}
	bindingRaw, err := canonicalASCIIJSON(bindingObj)
	if err != nil {
		return Generation{}, err
	}
	bindingPin := Pin{Path: filepath.Join(genDir, "binding.json"), SHA256: sha256Hex(bindingRaw)}

	receiptObj := map[string]any{
		"schema":          goOnlyCompatibilitySchema,
		"source_revision": srcRev,
		"binary":          binPin,
		"binding": map[string]string{
			"path":   bindingPin.Path,
			"sha256": bindingPin.SHA256,
			"schema": binaryBindingSchema,
		},
		"memory_config":        memDescriptor,
		"coordination_configs": []Pin{coordPin},
	}
	receiptRaw, err := canonicalASCIIJSON(receiptObj)
	if err != nil {
		return Generation{}, err
	}
	if len(receiptRaw) > maxProfileBytes {
		return Generation{}, errors.New("compatibility receipt exceeds 1 MiB")
	}
	receiptPin := Pin{Path: filepath.Join(genDir, "receipt.json"), SHA256: sha256Hex(receiptRaw)}

	launchRoot := filepath.Join(opts.InstallRoot, "launch")
	anchors := map[string]any{}
	type launcherSpec struct {
		label     string
		operation string
		vector    []string
	}
	var specs []launcherSpec
	addAnchor := func(label, operation, role, configPath string, timeout int) error {
		vec := []string{
			binPin.Path, role,
			"--receipt", receiptPin.Path,
			"--receipt-sha256", receiptPin.SHA256,
			"--role", role,
			"--entrypoint", role + ".py",
			"--config", configPath,
			"--hook-timeout", strconv.Itoa(timeout),
			"--launch-root", launchRoot,
			"--shell", shell,
		}
		vecRaw, err := canonicalASCIIJSON(vec)
		if err != nil {
			return err
		}
		anchors[label] = map[string]any{
			"vector":        vec,
			"vector_sha256": sha256Hex(vecRaw),
			"shell":         shell,
		}
		opVec := append([]string{binPin.Path, operation}, vec[2:]...)
		specs = append(specs, launcherSpec{label: label, operation: operation, vector: opVec})
		return nil
	}
	if memPin != nil {
		if err := addAnchor("memory:0:13", "memory", "memory", memPin.Path, 13); err != nil {
			return Generation{}, err
		}
		if err := addAnchor("memory:0:150", "memory-capture", "memory", memPin.Path, 150); err != nil {
			return Generation{}, err
		}
	}
	if err := addAnchor("coordination:1:2", "coordination", "coordination", coordPin.Path, 2); err != nil {
		return Generation{}, err
	}
	if err := addAnchor("coordination:1:15", "coordination", "coordination", coordPin.Path, 15); err != nil {
		return Generation{}, err
	}

	selectionObj := map[string]any{
		"schema":        selectionSchema,
		"generation_id": genID,
		"receipt":       receiptPin,
		"components": []any{
			map[string]any{
				"directory": map[string]string{
					"path":     filepath.Dir(binPin.Path),
					"identity": binPin.SHA256,
				},
				"files": []any{
					map[string]any{
						"name":       "cairn",
						"path":       binPin.Path,
						"sha256":     binPin.SHA256,
						"executable": true,
					},
				},
			},
		},
		"launchers": map[string]any{},
		"anchors":   anchors,
		"launch_environment": map[string]string{
			"shell":     shell,
			"retention": "Go-only: no interpreter or Python closure",
		},
		"activation": "not-performed",
	}
	selectionRaw, err := canonicalASCIIJSON(selectionObj)
	if err != nil {
		return Generation{}, err
	}

	payloads := map[string][]byte{
		"binding.json":        bindingRaw,
		"coordination-0.json": opts.CoordinationConfig,
		"receipt.json":        receiptRaw,
		"selection.json":      selectionRaw,
	}
	if memPin != nil {
		payloads["memory.json"] = opts.MemoryConfig
	}
	manifest, err := stagePayloadFiles(ctx, filepath.Join(opts.InstallRoot, "generations"), opts.InstallRoot, genID, payloads)
	if err != nil {
		return Generation{}, err
	}

	var launchers Launchers
	for _, spec := range specs {
		pin, err := stageLauncherWrapper(ctx, launchRoot, opts.InstallRoot, spec.vector, shell)
		if err != nil {
			return Generation{}, fmt.Errorf("stage launcher %s: %w", spec.label, err)
		}
		p := pin
		switch spec.label {
		case "memory:0:13":
			launchers.Memory = &p
		case "memory:0:150":
			launchers.MemoryCapture = &p
		case "coordination:1:2":
			launchers.Coordination2 = &p
		case "coordination:1:15":
			launchers.Coordination15 = &p
		}
	}

	gen := Generation{
		Manifest:           Pin{Path: manifest.Path, SHA256: manifest.SHA256},
		Receipt:            receiptPin,
		Binary:             binPin,
		Binding:            bindingPin,
		Bound:              false,
		MemoryConfig:       memPin,
		CoordinationConfig: coordPin,
		Launchers:          launchers,
	}
	if err := VerifyGeneration(ctx, gen); err != nil {
		return Generation{}, fmt.Errorf("staged generation failed verification: %w", err)
	}
	return gen, nil
}

func stagePayloadFiles(ctx context.Context, generationsRoot, scratchParent, genID string, payloads map[string][]byte) (install.Generation, error) {
	prepDir, err := os.MkdirTemp(scratchParent, ".prepare-*")
	if err != nil {
		return install.Generation{}, err
	}
	defer os.RemoveAll(prepDir)
	if err := os.Chmod(prepDir, 0o700); err != nil {
		return install.Generation{}, err
	}
	var files []install.File
	for name, raw := range payloads {
		src := filepath.Join(prepDir, name)
		if err := os.WriteFile(src, raw, 0o600); err != nil {
			return install.Generation{}, err
		}
		files = append(files, install.File{Name: name, Path: src, SHA256: sha256Hex(raw)})
	}
	return install.StageGeneration(ctx, generationsRoot, genID, files)
}

func stageLauncherWrapper(ctx context.Context, launchRoot, scratchParent string, vector []string, shell string) (Pin, error) {
	raw, err := LauncherBytes(vector, shell)
	if err != nil {
		return Pin{}, err
	}
	if len(raw) > 65536 {
		return Pin{}, errors.New("launcher exceeds 64 KiB readback bound")
	}
	identity := sha256Hex(raw)
	prepDir, err := os.MkdirTemp(scratchParent, ".launch-*")
	if err != nil {
		return Pin{}, err
	}
	defer os.RemoveAll(prepDir)
	if err := os.Chmod(prepDir, 0o700); err != nil {
		return Pin{}, err
	}
	src := filepath.Join(prepDir, "inbox")
	if err := os.WriteFile(src, raw, 0o600); err != nil {
		return Pin{}, err
	}
	dir, err := install.StageDirectory(ctx, launchRoot, identity, []install.File{{
		Name: "inbox", Path: src, SHA256: identity, Executable: true,
	}})
	if err != nil {
		return Pin{}, err
	}
	return Pin{Path: filepath.Join(dir.Path, "inbox"), SHA256: identity}, nil
}

func prepareAndLockInstallRoot(root string) (func(), error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	rootFile := os.NewFile(uintptr(rootFD), root)
	var st unix.Stat_t
	if err := unix.Fstat(rootFD, &st); err != nil {
		rootFile.Close()
		return nil, err
	}
	if st.Uid != uint32(os.Getuid()) || st.Mode&0o7777 != 0o700 {
		rootFile.Close()
		return nil, errors.New("install root must be owned by current UID with mode 0700")
	}
	if err := unix.Flock(rootFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		rootFile.Close()
		return nil, fmt.Errorf("install root lock: %w", err)
	}
	for _, sub := range []string{"bin", "generations", "launch"} {
		if err := unix.Mkdirat(rootFD, sub, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			_ = unix.Flock(rootFD, unix.LOCK_UN)
			rootFile.Close()
			return nil, err
		}
		subPath := filepath.Join(root, sub)
		subFD, err := unix.Openat(rootFD, sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			_ = unix.Flock(rootFD, unix.LOCK_UN)
			rootFile.Close()
			return nil, err
		}
		var subSt unix.Stat_t
		err = unix.Fstat(subFD, &subSt)
		_ = unix.Close(subFD)
		if err != nil || subSt.Uid != uint32(os.Getuid()) || subSt.Mode&0o7777 != 0o700 {
			_ = unix.Flock(rootFD, unix.LOCK_UN)
			rootFile.Close()
			return nil, fmt.Errorf("install root subdirectory %s must be owned mode 0700", subPath)
		}
	}
	return func() {
		_ = unix.Flock(rootFD, unix.LOCK_UN)
		_ = rootFile.Close()
	}, nil
}

// LauncherBytes formats an immutable shell wrapper script matching
// memoryhost.checkedLauncherBytes and coordination.shlexJoinStrings.
func LauncherBytes(vector []string, shell string) ([]byte, error) {
	if err := validateShellPath(shell); err != nil {
		return nil, err
	}
	if len(vector) == 0 {
		return nil, errors.New("launcher vector must not be empty")
	}
	words := make([]string, len(vector))
	for i, s := range vector {
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return nil, errors.New("invalid launcher vector word")
		}
		if shellSafeWord.MatchString(s) {
			words[i] = s
		} else {
			words[i] = "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
		}
	}
	return []byte("#!" + shell + "\nexec " + strings.Join(words, " ") + " -- \"$@\"\n"), nil
}

var shellSafeWord = regexp.MustCompile(`^[a-zA-Z0-9_@%+=:,./-]+$`)

func validateShellPath(shell string) error {
	if !canonicalPath(shell) {
		return errors.New("shell must be a canonical absolute UTF-8 path")
	}
	for _, r := range shell {
		if unicode.IsSpace(r) || r < 32 {
			return errors.New("shell must not contain whitespace or control characters")
		}
	}
	return nil
}

func hashRegularFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func canonicalASCIIJSON(v any) ([]byte, error) {
	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	var ascii bytes.Buffer
	for _, c := range strings.TrimSuffix(encoded.String(), "\n") {
		if c < 0x7f {
			ascii.WriteByte(byte(c))
		} else if c <= 0xffff {
			fmt.Fprintf(&ascii, "\\u%04x", c)
		} else {
			high, low := utf16.EncodeRune(c)
			fmt.Fprintf(&ascii, "\\u%04x\\u%04x", high, low)
		}
	}
	return ascii.Bytes(), nil
}
