// Package installation manages per-harness Cairn plugin installation records
// and their checked lifecycle generations.
package installation

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/collection"
	"github.com/halbritt/cairn/internal/jsontext"
)

const (
	// RecordSchema is the versioned schema identifier for installation records.
	RecordSchema = "cairn.installation/1"

	// CodexReplyLimit is the maximum UTF-8 byte length of a Codex hook reply.
	CodexReplyLimit = 12000

	maxRecordBytes = 512 * 1024
)

// Harness identifies the host coding agent for an installation.
type Harness string

const (
	HarnessClaude   Harness = "claude"
	HarnessCodex    Harness = "codex"
	HarnessMuse     Harness = "muse"
	HarnessAgy      Harness = "agy"
	HarnessOpenCode Harness = "opencode"
	HarnessHermes   Harness = "hermes"
)

// State controls whether installed hooks and MCP tools are active.
type State string

const (
	StatePending State = "pending"
	StateActive  State = "active"
	StateOff     State = "off"
)

// Access controls the privilege level exposed by the installation.
type Access string

const (
	AccessReadOnly  Access = "read-only"
	AccessMemory    Access = "memory"
	AccessMessaging Access = "messaging"
)

// Connection holds the API endpoint and collection selectors without secrets.
type Connection struct {
	Socket      string `json:"socket"`
	TokenFile   string `json:"token_file"`
	Collection  string `json:"collection"`
	Destination string `json:"destination"`
}

// Roles tracks which lifecycle roles are enabled for this installation.
type Roles struct {
	Recall  bool `json:"recall"`
	Inbox   bool `json:"inbox"`
	Capture bool `json:"capture"`
}

// Pin names an immutable file path and its lowercase SHA-256 hex digest.
type Pin struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Launchers pins the checked executable launcher scripts for a generation.
type Launchers struct {
	Memory         *Pin `json:"memory,omitempty"`
	MemoryCapture  *Pin `json:"memory_capture,omitempty"`
	Coordination2  *Pin `json:"coordination_2,omitempty"`
	Coordination15 *Pin `json:"coordination_15,omitempty"`
}

// Generation pins a staged compatibility generation and its checked launchers.
type Generation struct {
	Manifest           Pin       `json:"manifest"`
	Receipt            Pin       `json:"receipt"`
	Binary             Pin       `json:"binary"`
	Binding            Pin       `json:"binding"`
	Bound              bool      `json:"bound"`
	MemoryConfig       *Pin      `json:"memory_config,omitempty"`
	CoordinationConfig Pin       `json:"coordination_config"`
	Launchers          Launchers `json:"launchers"`
}

// Package records the version and content digest of an installed plugin package.
type Package struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// Record is the durable owner-only installation record for one harness home.
type Record struct {
	Schema     string             `json:"schema"`
	ID         string             `json:"id"`
	Harness    Harness            `json:"harness"`
	Home       string             `json:"home"`
	State      State              `json:"state"`
	Connection Connection         `json:"connection"`
	Access     Access             `json:"access"`
	Roles      Roles              `json:"roles"`
	Generation *Generation        `json:"generation,omitempty"`
	Previous   *Generation        `json:"previous,omitempty"`
	Binding    string             `json:"binding,omitempty"`
	StateDir   string             `json:"state_dir,omitempty"`
	Packages   map[string]Package `json:"packages,omitempty"`
}

var (
	validIDPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	validBindingPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
)

// ValidID reports whether id is safe for use in filenames and package flags.
func ValidID(id string) bool {
	return validIDPattern.MatchString(id)
}

// NewID generates a random installation identifier prefixed by harness.
func NewID(harness Harness) (string, error) {
	if !ValidHarness(harness) {
		return "", fmt.Errorf("unsupported harness %q", harness)
	}
	var suffix [3]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	return string(harness) + "-" + hex.EncodeToString(suffix[:]), nil
}

// ValidHarness reports whether h is one of the six supported harnesses.
func ValidHarness(h Harness) bool {
	switch h {
	case HarnessClaude, HarnessCodex, HarnessMuse, HarnessAgy, HarnessOpenCode, HarnessHermes:
		return true
	default:
		return false
	}
}

// ValidState reports whether s is pending, active, or off.
func ValidState(s State) bool {
	switch s {
	case StatePending, StateActive, StateOff:
		return true
	default:
		return false
	}
}

// ValidAccess reports whether a is read-only, memory, or messaging.
func ValidAccess(a Access) bool {
	switch a {
	case AccessReadOnly, AccessMemory, AccessMessaging:
		return true
	default:
		return false
	}
}

// ValidBindingName reports whether name matches Cairn's coordination binding rule.
func ValidBindingName(name string) bool {
	return name != "." && name != ".." && validBindingPattern.MatchString(name)
}

// IsActive reports whether hooks and tools are permitted to operate.
func (r Record) IsActive() bool {
	return r.State == StateActive
}

// MessagingEnabled reports whether the installation is active with messaging access and inbox role.
func (r Record) MessagingEnabled() bool {
	return r.IsActive() && r.Access == AccessMessaging && r.Roles.Inbox
}

// CoordinationLauncher returns the pinned coordination launcher and timeout for event.
func (g *Generation) CoordinationLauncher(event string) (*Pin, int, bool) {
	if g == nil {
		return nil, 0, false
	}
	switch event {
	case "SessionEnd", "Interrupt", "PostToolUse":
		if g.Launchers.Coordination2 != nil {
			p := *g.Launchers.Coordination2
			return &p, 2, true
		}
		if g.Launchers.Coordination15 != nil {
			p := *g.Launchers.Coordination15
			return &p, 15, true
		}
	default:
		if g.Launchers.Coordination15 != nil {
			p := *g.Launchers.Coordination15
			return &p, 15, true
		}
	}
	return nil, 0, false
}

// MemoryLauncher returns the pinned memory launcher, operation ("memory" or "memory-capture"),
// and timeout for event.
func (g *Generation) MemoryLauncher(event string) (*Pin, string, int, bool) {
	if g == nil {
		return nil, "", 0, false
	}
	switch event {
	case "PreCompact", "Stop", "SessionEnd":
		if g.Launchers.MemoryCapture != nil {
			p := *g.Launchers.MemoryCapture
			return &p, "memory-capture", 150, true
		}
	default:
		if g.Launchers.Memory != nil {
			p := *g.Launchers.Memory
			return &p, "memory", 13, true
		}
	}
	return nil, "", 0, false
}

// Validate checks every field and invariant of an installation record.
func (r Record) Validate() error {
	if r.Schema != RecordSchema {
		return fmt.Errorf("unsupported installation record schema %q", r.Schema)
	}
	if !ValidID(r.ID) {
		return fmt.Errorf("invalid installation id %q", r.ID)
	}
	if !ValidHarness(r.Harness) {
		return fmt.Errorf("unsupported harness %q", r.Harness)
	}
	if !canonicalPath(r.Home) {
		return errors.New("installation home must be a canonical absolute UTF-8 path")
	}
	if !ValidState(r.State) {
		return fmt.Errorf("invalid installation state %q", r.State)
	}
	if err := r.Connection.Validate(); err != nil {
		return err
	}
	if !ValidAccess(r.Access) {
		return fmt.Errorf("invalid installation access %q", r.Access)
	}
	if r.Roles.Inbox && r.Access != AccessMessaging {
		return errors.New("inbox role requires messaging access")
	}
	if r.Access == AccessReadOnly && (r.Roles.Recall || r.Roles.Inbox || r.Roles.Capture) {
		return errors.New("read-only access cannot enable hook roles")
	}
	if r.Binding != "" && !ValidBindingName(r.Binding) {
		return fmt.Errorf("invalid coordination binding name %q", r.Binding)
	}
	if r.StateDir != "" && !canonicalPath(r.StateDir) {
		return errors.New("state_dir must be a canonical absolute UTF-8 path")
	}
	if r.Roles.Inbox && (r.Binding == "" || r.StateDir == "") {
		return errors.New("inbox role requires binding and state_dir")
	}
	if (r.Roles.Recall || r.Roles.Inbox || r.Roles.Capture) && r.Generation == nil {
		return errors.New("enabled hook roles require a staged generation")
	}
	if r.Generation != nil {
		if err := r.Generation.Validate(); err != nil {
			return fmt.Errorf("generation: %w", err)
		}
	}
	if r.Previous != nil {
		if err := r.Previous.Validate(); err != nil {
			return fmt.Errorf("previous generation: %w", err)
		}
	}
	for name, pkg := range r.Packages {
		if name != "cairn" && name != "cairn-skill" {
			return fmt.Errorf("unknown package %q", name)
		}
		if err := pkg.Validate(); err != nil {
			return fmt.Errorf("package %s: %w", name, err)
		}
	}
	return jsontext.CheckValue(r)
}

// Validate checks Connection fields without ever reading the token file.
func (c Connection) Validate() error {
	if !canonicalPath(c.Socket) {
		return errors.New("connection socket must be a canonical absolute UTF-8 path")
	}
	if !canonicalPath(c.TokenFile) {
		return errors.New("connection token_file must be a canonical absolute UTF-8 path")
	}
	if !collection.ValidName(c.Collection) {
		return errors.New("connection collection is invalid")
	}
	if c.Destination != "hosted" && c.Destination != "local" {
		return fmt.Errorf("connection destination must be hosted or local, got %q", c.Destination)
	}
	return nil
}

// Validate checks that Pin has a canonical absolute path and lowercase SHA-256 digest.
func (p Pin) Validate() error {
	if !canonicalPath(p.Path) {
		return errors.New("pin path must be a canonical absolute UTF-8 path")
	}
	if !validDigest(p.SHA256) {
		return errors.New("pin sha256 must be 64 lowercase hexadecimal characters")
	}
	return nil
}

// Validate checks that at least one launcher pin is present and all pins are valid.
func (l Launchers) Validate() error {
	count := 0
	for _, p := range []*Pin{l.Memory, l.MemoryCapture, l.Coordination2, l.Coordination15} {
		if p == nil {
			continue
		}
		if err := p.Validate(); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return errors.New("generation requires at least one launcher pin")
	}
	return nil
}

// Validate checks structural invariants of a Generation reference.
func (g Generation) Validate() error {
	if err := g.Manifest.Validate(); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if err := g.Receipt.Validate(); err != nil {
		return fmt.Errorf("receipt: %w", err)
	}
	if err := g.Binary.Validate(); err != nil {
		return fmt.Errorf("binary: %w", err)
	}
	if err := g.Binding.Validate(); err != nil {
		return fmt.Errorf("binding: %w", err)
	}
	if g.MemoryConfig != nil {
		if err := g.MemoryConfig.Validate(); err != nil {
			return fmt.Errorf("memory_config: %w", err)
		}
	} else if g.Bound {
		return errors.New("bound generation requires memory_config")
	}
	if err := g.CoordinationConfig.Validate(); err != nil {
		return fmt.Errorf("coordination_config: %w", err)
	}
	if err := g.Launchers.Validate(); err != nil {
		return fmt.Errorf("launchers: %w", err)
	}
	return nil
}

// Validate checks Package version and digest fields.
func (p Package) Validate() error {
	if strings.TrimSpace(p.Version) == "" || len(p.Version) > 128 || !utf8.ValidString(p.Version) || strings.ContainsFunc(p.Version, unicode.IsControl) {
		return errors.New("package version must be a bounded non-empty string")
	}
	if !validDigest(p.SHA256) {
		return errors.New("package sha256 must be 64 lowercase hexadecimal characters")
	}
	return nil
}

func accessRank(a Access) int {
	switch a {
	case AccessReadOnly:
		return 1
	case AccessMemory:
		return 2
	case AccessMessaging:
		return 3
	default:
		return 0
	}
}

// CheckAccessNotWidened enforces that an adopted or updated installation never
// widens collection, destination, or access level relative to an existing setup.
func CheckAccessNotWidened(existingAccess Access, nextAccess Access, existingCollection, nextCollection, existingDest, nextDest string) error {
	if !ValidAccess(existingAccess) || !ValidAccess(nextAccess) {
		return errors.New("invalid access level")
	}
	if existingCollection != nextCollection {
		return fmt.Errorf("collection conflict: existing setup uses %q, requested %q (access cannot widen)", existingCollection, nextCollection)
	}
	if existingDest != nextDest {
		return fmt.Errorf("destination conflict: existing setup uses %q, requested %q (access cannot widen)", existingDest, nextDest)
	}
	if accessRank(nextAccess) > accessRank(existingAccess) {
		return fmt.Errorf("access conflict: existing setup is %q, requested %q (access cannot widen)", existingAccess, nextAccess)
	}
	return nil
}

// DecodeRecord strictly decodes an installation record, refusing unknown fields,
// duplicate keys, trailing input, null required objects, and invalid Unicode.
func DecodeRecord(raw []byte) (Record, error) {
	var rec Record
	if len(raw) > maxRecordBytes {
		return rec, errors.New("installation record exceeds size limit")
	}
	if err := checkStrictJSONObject(raw); err != nil {
		return rec, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return rec, err
	}
	for _, req := range []string{"schema", "id", "harness", "home", "state", "connection", "access", "roles"} {
		v, ok := fields[req]
		if !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return rec, fmt.Errorf("installation record missing required field %q", req)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return Record{}, fmt.Errorf("invalid installation record: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// EncodeRecord validates and encodes an installation record as indented UTF-8 JSON.
func EncodeRecord(rec Record) ([]byte, error) {
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func checkStrictJSONObject(raw []byte) error {
	if err := jsontext.CheckUnicode(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if tok != json.Delim('{') {
		return errors.New("JSON value must be an object")
	}
	if err := walkStrictObject(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("JSON contains trailing data")
	}
	return nil
}

func walkStrictValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		return walkStrictObject(dec)
	case json.Delim('['):
		for dec.More() {
			if err := walkStrictValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON array")
		}
	}
	return nil
}

func walkStrictObject(dec *json.Decoder) error {
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return errors.New("duplicate or invalid JSON object key")
		}
		seen[name] = true
		if err := walkStrictValue(dec); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("invalid JSON object")
	}
	return nil
}

func canonicalPath(s string) bool {
	return s != "" && filepath.IsAbs(s) && filepath.Clean(s) == s &&
		utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func validDigest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}
