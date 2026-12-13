package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The retained practice root is created and owned by the C16 package. Connect
// reads its manifest but treats none of its paths as authority: every path is
// confined to the root, checked for ownership and mode, and the binary and
// marker are verified by digest. Readiness comes from the practice package's
// own status command.

const practiceSchema = "cairn.practice/1"

var (
	practiceIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	practiceProfilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	sha256Pattern          = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type practiceProfile struct {
	Name      string `json:"name"`
	TokenFile string `json:"token_file"`
}

type practiceManifest struct {
	Schema     string `json:"schema"`
	PracticeID string `json:"practice_id"`
	CairnHome  string `json:"cairn_home"`
	Socket     string `json:"socket"`
	Collection string `json:"collection"`
	Profiles   struct {
		Seed   practiceProfile `json:"seed"`
		Recall practiceProfile `json:"recall"`
		Decoy  practiceProfile `json:"decoy"`
	} `json:"profiles"`
	Binary       string `json:"binary"`
	BinarySHA256 string `json:"binary_sha256"`
	APIBuild     string `json:"api_build"`
	Marker       string `json:"marker"`
	MarkerSHA256 string `json:"marker_sha256"`
}

func (m practiceManifest) DecoyCollection() string { return m.Collection + "-decoy" }

func (m practiceManifest) profile(role string) (practiceProfile, error) {
	switch role {
	case "seed":
		return m.Profiles.Seed, nil
	case "recall":
		return m.Profiles.Recall, nil
	case "decoy":
		return m.Profiles.Decoy, nil
	}
	return practiceProfile{}, invalid("--role must be seed or recall")
}

// connectOperationalEnv lists inherited targets that must not leak into a
// practice run.
var connectOperationalEnv = []string{"CAIRN_DATABASE_URL", "CAIRN_SOCKET", "CAIRN_TOKEN_FILE", "CAIRN_API_URL", "CAIRN_PROFILE"}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// loadPractice validates the manifest under root. It does not contact the API.
func loadPractice(root string) (practiceManifest, error) { return loadPracticeChecked(root, true) }

// loadPracticeChecked validates the manifest; tokens also checks each token
// file's ownership and mode (never its content).
func loadPracticeChecked(root string, tokens bool) (practiceManifest, error) {
	var m practiceManifest
	if err := checkConnectPrivateDir("practice root", root); err != nil {
		return m, err
	}
	for _, name := range connectOperationalEnv {
		if os.Getenv(name) != "" {
			return m, invalid(name + " is set; unset inherited operational targets before using a practice root")
		}
	}
	data, err := readConnectPrivateFile("practice manifest", filepath.Join(root, "practice.json"), 1<<20)
	if err != nil {
		return m, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return m, invalid("practice manifest is not a valid " + practiceSchema + " record: " + err.Error())
	}
	if decoder.More() {
		return m, invalid("practice manifest has trailing data")
	}
	if m.Schema != practiceSchema {
		return m, invalid("practice manifest schema must be " + practiceSchema)
	}
	if !practiceIDPattern.MatchString(m.PracticeID) {
		return m, invalid("practice_id must be 1-64 letters, digits, '-' or '_'")
	}
	if m.Collection != "practice/"+m.PracticeID {
		return m, invalid("practice collection must be practice/" + m.PracticeID)
	}
	if strings.TrimSpace(m.APIBuild) == "" || len(m.APIBuild) > 128 {
		return m, invalid("practice api_build must be a nonempty revision string")
	}
	if !sha256Pattern.MatchString(m.BinarySHA256) || !sha256Pattern.MatchString(m.MarkerSHA256) {
		return m, invalid("practice binary_sha256 and marker_sha256 must be lowercase SHA-256 hex")
	}
	paths := map[string]string{"cairn_home": m.CairnHome, "socket": m.Socket, "binary": m.Binary, "marker": m.Marker,
		"profiles.seed.token_file": m.Profiles.Seed.TokenFile, "profiles.recall.token_file": m.Profiles.Recall.TokenFile, "profiles.decoy.token_file": m.Profiles.Decoy.TokenFile}
	for label, path := range paths {
		if err := connectCleanAbsolute("practice "+label, path); err != nil {
			return m, err
		}
	}
	if m.CairnHome != root && !within(root, m.CairnHome) {
		return m, invalid("practice cairn_home must be the practice root or inside it")
	}
	if err := checkConnectPrivateDir("practice cairn_home", m.CairnHome); err != nil {
		return m, err
	}
	if !within(m.CairnHome, m.Socket) {
		return m, invalid("practice socket must be inside cairn_home")
	}
	names := map[string]bool{}
	for _, role := range []string{"seed", "recall", "decoy"} {
		profile, _ := m.profile(role)
		if !practiceProfilePattern.MatchString(profile.Name) || names[profile.Name] {
			return m, invalid("practice profiles need distinct valid names (" + role + ")")
		}
		names[profile.Name] = true
		if !within(m.CairnHome, profile.TokenFile) {
			return m, invalid("practice " + role + " token_file must be inside cairn_home")
		}
		if !tokens {
			continue
		}
		if err := checkTokenFileShape("practice "+role+" token_file", profile.TokenFile); err != nil {
			return m, err
		}
	}
	if !within(root, m.Marker) {
		return m, invalid("practice marker must be inside the practice root")
	}
	marker, err := readConnectPrivateFile("practice marker", m.Marker, 1<<20)
	if err != nil {
		return m, err
	}
	if sha256Hex(marker) != m.MarkerSHA256 {
		return m, connectConflict("practice marker digest does not match the manifest; the practice root was altered, inspect it with cairn-practice status")
	}
	binary, err := os.ReadFile(m.Binary)
	if err != nil {
		return m, invalid("practice binary: " + err.Error())
	}
	if sha256Hex(binary) != m.BinarySHA256 {
		return m, connectConflict("practice binary digest does not match the manifest")
	}
	if home := os.Getenv("CAIRN_HOME"); home != "" && filepath.Clean(home) != m.CairnHome {
		return m, invalid("CAIRN_HOME is set to another state directory; unset it or set it to the practice cairn_home")
	}
	return m, nil
}

// checkTokenFileShape checks an owner-only regular token file by metadata. The
// content is never read.
func checkTokenFileShape(label, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return invalid(label + " " + path + ": " + err.Error())
	}
	if _, owned := ownedStat(info); info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() || !owned || info.Mode().Perm()&0o077 != 0 {
		return invalid(label + " " + path + " must be an owner-only regular file owned by the current user (chmod 600)")
	}
	return nil
}

// practiceStatusCommand is the C16 status executable; tests replace it.
var practiceStatusCommand = func() (string, error) { return exec.LookPath("cairn-practice") }

// practiceReady checks the socket, then runs `cairn-practice status --root
// ROOT --json` and requires a top-level ready: true.
func practiceReady(ctx context.Context, root string, m practiceManifest) error {
	if info, err := os.Lstat(m.Socket); err != nil || info.Mode()&fs.ModeSocket == 0 {
		return invalid("practice socket " + m.Socket + " is not a Unix socket; start the practice run (cairn-practice start --root " + root + ")")
	} else if _, owned := ownedStat(info); !owned {
		return invalid("practice socket must be owned by the current user")
	}
	command, err := practiceStatusCommand()
	if err != nil {
		return invalid("cairn-practice is not available; install the practice package or start the practice run first")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, "status", "--root", root, "--json")
	cmd.Env = withoutEnv(os.Environ(), connectOperationalEnv...)
	var stdout bytes.Buffer
	cmd.Stdout = &limitedBuffer{buffer: &stdout, limit: 1 << 20}
	cmd.Stderr = io.Discard
	runErr := cmd.Run()
	var status struct {
		Ready *bool `json:"ready"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &status); err != nil || status.Ready == nil {
		if runErr != nil {
			return invalid("cairn-practice status failed: " + runErr.Error())
		}
		return invalid("cairn-practice status did not report a top-level ready boolean")
	}
	if !*status.Ready {
		return invalid("the practice run is not ready; run cairn-practice status --root " + root + " for the repair")
	}
	return nil
}

func withoutEnv(environ []string, names ...string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		drop := false
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				drop = true
				break
			}
		}
		if !drop {
			kept = append(kept, entry)
		}
	}
	return kept
}

type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > b.limit {
		return 0, errors.New("output limit exceeded")
	}
	return b.buffer.Write(p)
}
