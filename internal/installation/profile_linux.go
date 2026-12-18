package installation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/halbritt/cairn/internal/collection"
	"github.com/halbritt/cairn/internal/lifecycle/coordination"
	"github.com/halbritt/cairn/internal/lifecycle/injectionmeter"
	"github.com/halbritt/cairn/internal/lifecycle/install"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"golang.org/x/sys/unix"
)

const maxProfileBytes = 1024 * 1024

// UnboundProfileInput supplies connection, role, and existing-profile fields
// used to render memory.json and coordination-0.json for an unbound generation.
type UnboundProfileInput struct {
	Record               Record
	CairnBinary          string
	MemoryStateDir       string
	CoordStateDir        string
	ClaudeCLI            string
	RecallMode           string
	SemanticFallback     *bool
	CaptureObservations  *bool
	NativeDelivery       *bool
	ExistingMemory       []byte
	ExistingCoordination []byte
	MemoryAbsent         bool
}

// AdoptedProfileInfo summarizes connection and coordination metadata extracted
// from an existing verified generation without reading token contents.
type AdoptedProfileInfo struct {
	// Derived from verified profile bytes only. The outer writer must honor
	// an opt-out by either contributor to a combined reply.
	OutputObservationsDisabled bool `json:"-"`

	Harness        Harness
	ConfigHome     string
	CairnBinary    string
	Socket         string
	TokenFile      string
	Collection     string
	Binding        string
	StateDir       string
	MemoryStateDir string
	NativeDelivery bool
	RecallMode     string
	CaptureEnabled bool
	ClaudeCLI      string
	Bound          bool
	// Memory is the memory profile's own connection, empty when the
	// generation has none. Callers compare it with the coordination
	// connection above so that recall cannot use another socket, token or
	// collection.
	Memory ProfileConnection
}

// ProfileConnection is the connection one lifecycle profile names.
type ProfileConnection struct {
	Harness    Harness
	ConfigHome string
	Socket     string
	TokenFile  string
	Collection string
}

// BuildUnboundProfiles renders memory.json (or nil when MemoryAbsent) and
// coordination-0.json bytes, preserving existing model choices, exclusions,
// numbers, state paths, and inbox/wakeup options while removing any inbox_recall_binding.
func BuildUnboundProfiles(in UnboundProfileInput) (memoryRaw []byte, coordRaw []byte, err error) {
	if !ValidHarness(in.Record.Harness) {
		return nil, nil, fmt.Errorf("unsupported harness %q", in.Record.Harness)
	}
	if err := in.Record.Connection.Validate(); err != nil {
		return nil, nil, err
	}
	if !canonicalPath(in.CairnBinary) {
		return nil, nil, errors.New("cairn binary must be a canonical absolute UTF-8 path")
	}

	coordMap := map[string]any{}
	if len(in.ExistingCoordination) > 0 {
		if err := decodeOpaqueObject(in.ExistingCoordination, &coordMap); err != nil {
			return nil, nil, fmt.Errorf("existing coordination profile: %w", err)
		}
		delete(coordMap, "inbox_recall_binding")
	}
	bindingName := in.Record.Binding
	if bindingName == "" {
		if existing, ok := coordMap["binding"].(string); ok && ValidBindingName(existing) {
			bindingName = existing
		} else {
			bindingName = string(in.Record.Harness) + "-unbound"
		}
	}
	coordStateDir := in.CoordStateDir
	if coordStateDir == "" {
		coordStateDir = in.Record.StateDir
	}
	if coordStateDir == "" {
		if existing, ok := coordMap["state_dir"].(string); ok && canonicalPath(existing) {
			coordStateDir = existing
		}
	}
	if !canonicalPath(coordStateDir) {
		return nil, nil, errors.New("coordination state_dir must be a canonical absolute UTF-8 path")
	}
	if !ValidBindingName(bindingName) {
		return nil, nil, fmt.Errorf("invalid coordination binding name %q", bindingName)
	}

	coordMap["cairn"] = in.CairnBinary
	coordMap["socket"] = in.Record.Connection.Socket
	coordMap["token_file"] = in.Record.Connection.TokenFile
	coordMap["repo"] = in.Record.Connection.Collection
	coordMap["harness"] = string(in.Record.Harness)
	// A fresh profile names the harness process, as the older installer did,
	// so the hook can find its session's native process. An existing profile
	// keeps what it has, including no list. Muse is found by its versioned
	// binary name, which a listed name would turn off.
	if len(in.ExistingCoordination) == 0 && in.Record.Harness != HarnessMuse {
		coordMap["process_names"] = []string{string(in.Record.Harness)}
	}
	coordMap["binding"] = bindingName
	coordMap["state_dir"] = coordStateDir
	if in.Record.Home != "" {
		coordMap["config_home"] = in.Record.Home
	}
	if in.NativeDelivery != nil {
		coordMap["native_delivery"] = *in.NativeDelivery
	} else if _, present := coordMap["native_delivery"]; !present {
		coordMap["native_delivery"] = in.Record.Roles.Inbox
	}
	coordRaw, err = marshalJSONLine(coordMap)
	if err != nil {
		return nil, nil, err
	}

	if !in.MemoryAbsent {
		memMap := map[string]any{}
		if len(in.ExistingMemory) > 0 {
			if err := decodeOpaqueObject(in.ExistingMemory, &memMap); err != nil {
				return nil, nil, fmt.Errorf("existing memory profile: %w", err)
			}
			delete(memMap, "inbox_recall_binding")
		}
		memStateDir := in.MemoryStateDir
		if memStateDir == "" {
			if existing, ok := memMap["state_dir"].(string); ok && canonicalPath(existing) {
				memStateDir = existing
			}
		}
		if !canonicalPath(memStateDir) {
			return nil, nil, errors.New("memory state_dir must be a canonical absolute UTF-8 path")
		}
		if memStateDir == coordStateDir {
			return nil, nil, errors.New("memory state_dir and coordination state_dir must be distinct")
		}
		memMap["cairn"] = in.CairnBinary
		memMap["socket"] = in.Record.Connection.Socket
		memMap["token_file"] = in.Record.Connection.TokenFile
		memMap["repo"] = in.Record.Connection.Collection
		memMap["harness"] = string(in.Record.Harness)
		memMap["state_dir"] = memStateDir
		if in.Record.Home != "" {
			memMap["config_home"] = in.Record.Home
		}
		if in.ClaudeCLI != "" {
			if !canonicalPath(in.ClaudeCLI) {
				return nil, nil, errors.New("claude CLI path must be canonical and absolute")
			}
			memMap["claude"] = in.ClaudeCLI
		}
		if in.RecallMode != "" {
			if in.RecallMode != "ambient" && in.RecallMode != "agent_tools" {
				return nil, nil, fmt.Errorf("invalid recall_mode %q", in.RecallMode)
			}
			memMap["recall_mode"] = in.RecallMode
		}
		if in.SemanticFallback != nil {
			memMap["semantic_fallback"] = *in.SemanticFallback
		} else if _, present := memMap["semantic_fallback"]; !present {
			memMap["semantic_fallback"] = true
		}
		if in.CaptureObservations != nil {
			memMap["capture_observations"] = *in.CaptureObservations
		} else if _, present := memMap["capture_observations"]; !present {
			memMap["capture_observations"] = in.Record.Roles.Capture
		}
		memoryRaw, err = marshalJSONLine(memMap)
		if err != nil {
			return nil, nil, err
		}
	}

	if err := ValidateProfilePair(memoryRaw, coordRaw, false, ""); err != nil {
		return nil, nil, err
	}
	return memoryRaw, coordRaw, nil
}

// ValidateProfilePair verifies memory (when non-empty) and coordination profile
// bytes against Cairn's bound or unbound generation invariants.
func ValidateProfilePair(memoryRaw, coordRaw []byte, bound bool, expectedBindingPath string) error {
	coordVal, err := decodeProfileValue(coordRaw)
	if err != nil {
		return fmt.Errorf("coordination profile: %w", err)
	}
	if _, err := coordination.ValidateConfig(coordVal); err != nil {
		return fmt.Errorf("coordination profile: %w", err)
	}
	if bound {
		if !value.SameText(coordVal.Get("inbox_recall_binding"), expectedBindingPath) {
			return errors.New("bound coordination profile must match binding path")
		}
	} else if value.Truth(coordVal.Get("inbox_recall_binding")) {
		return errors.New("unbound coordination profile must not carry inbox_recall_binding")
	}

	if len(memoryRaw) == 0 {
		if bound {
			return errors.New("bound generation requires memory profile")
		}
		return nil
	}
	memVal, err := decodeProfileValue(memoryRaw)
	if err != nil {
		return fmt.Errorf("memory profile: %w", err)
	}
	for _, key := range []string{"cairn", "socket", "token_file", "state_dir"} {
		v := memVal.Get(key)
		if v == nil || v.Kind != value.String || !canonicalPath(string(v.String)) {
			return fmt.Errorf("memory profile requires canonical absolute %s", key)
		}
	}
	if !collection.ValidName(textVal(memVal.Get("repo"))) {
		return errors.New("memory profile has invalid repo")
	}
	if bound {
		if !value.SameText(memVal.Get("inbox_recall_binding"), expectedBindingPath) {
			return errors.New("bound memory profile must match binding path")
		}
		if textVal(memVal.Get("state_dir")) == textVal(coordVal.Get("state_dir")) {
			return errors.New("bound memory and coordination state_dir must differ")
		}
	} else if value.Truth(memVal.Get("inbox_recall_binding")) {
		return errors.New("unbound memory profile must not carry inbox_recall_binding")
	}
	for _, key := range []string{"harness", "socket", "token_file", "repo"} {
		if textVal(memVal.Get(key)) != textVal(coordVal.Get(key)) {
			return fmt.Errorf("memory and coordination profiles disagree on %s", key)
		}
	}
	if claude := memVal.Get("claude"); claude != nil {
		if claude.Kind != value.String || !canonicalPath(string(claude.String)) {
			return errors.New("memory profile claude path must be canonical and absolute")
		}
	}
	if mode := memVal.Get("recall_mode"); mode != nil && !value.SameText(mode, "ambient") && !value.SameText(mode, "agent_tools") {
		return errors.New("memory profile recall_mode must be ambient or agent_tools")
	}
	return nil
}

// InspectGenerationConfigs reads and verifies a staged Generation's profiles and
// returns extracted connection and coordination metadata.
func InspectGenerationConfigs(ctx context.Context, gen Generation) (AdoptedProfileInfo, error) {
	if _, err := install.ReadGeneration(ctx, install.Generation{Path: gen.Manifest.Path, SHA256: gen.Manifest.SHA256}); err != nil {
		return AdoptedProfileInfo{}, err
	}
	coordRaw, err := readVerifiedMember(gen.CoordinationConfig)
	if err != nil {
		return AdoptedProfileInfo{}, err
	}
	var memRaw []byte
	if gen.MemoryConfig != nil {
		memRaw, err = readVerifiedMember(*gen.MemoryConfig)
		if err != nil {
			return AdoptedProfileInfo{}, err
		}
	}
	return profileInfoFromBytes(coordRaw, memRaw, gen.Bound)
}

func profileInfoFromBytes(coordRaw, memRaw []byte, bound bool) (AdoptedProfileInfo, error) {
	coordVal, err := decodeProfileValue(coordRaw)
	if err != nil {
		return AdoptedProfileInfo{}, err
	}
	var memVal *value.Value
	if len(memRaw) > 0 {
		memVal, err = decodeProfileValue(memRaw)
		if err != nil {
			return AdoptedProfileInfo{}, err
		}
	}
	info := AdoptedProfileInfo{
		OutputObservationsDisabled: injectionmeter.Disabled(coordVal) || injectionmeter.Disabled(memVal),

		Harness:        Harness(textVal(coordVal.Get("harness"))),
		ConfigHome:     textVal(coordVal.Get("config_home")),
		CairnBinary:    textVal(coordVal.Get("cairn")),
		Socket:         textVal(coordVal.Get("socket")),
		TokenFile:      textVal(coordVal.Get("token_file")),
		Collection:     textVal(coordVal.Get("repo")),
		Binding:        textVal(coordVal.Get("binding")),
		StateDir:       textVal(coordVal.Get("state_dir")),
		NativeDelivery: value.Truth(coordVal.Get("native_delivery")),
		Bound:          bound,
	}
	if memVal != nil {
		info.Memory = ProfileConnection{
			Harness:    Harness(textVal(memVal.Get("harness"))),
			ConfigHome: textVal(memVal.Get("config_home")),
			Socket:     textVal(memVal.Get("socket")),
			TokenFile:  textVal(memVal.Get("token_file")),
			Collection: textVal(memVal.Get("repo")),
		}
		info.MemoryStateDir = textVal(memVal.Get("state_dir"))
		info.RecallMode = textVal(memVal.Get("recall_mode"))
		info.ClaudeCLI = textVal(memVal.Get("claude"))
		info.CaptureEnabled = value.Truth(memVal.Get("capture_observations")) && info.ClaudeCLI != ""
	}
	return info, nil
}

func decodeProfileValue(raw []byte) (*value.Value, error) {
	if len(raw) == 0 || len(raw) > maxProfileBytes {
		return nil, errors.New("profile must be non-empty and at most 1 MiB")
	}
	v, err := value.DecodeBytes(raw, 0)
	if err != nil {
		return nil, err
	}
	if v == nil || v.Kind != value.Object {
		return nil, errors.New("profile must be a JSON object")
	}
	return v, nil
}

func decodeOpaqueObject(raw []byte, dst *map[string]any) error {
	if len(raw) == 0 || len(raw) > maxProfileBytes {
		return errors.New("profile must be non-empty and at most 1 MiB")
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return errors.New("profile must be a JSON object")
	}
	*dst = obj
	return nil
}

func marshalJSONLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func textVal(v *value.Value) string {
	if v == nil || v.Kind != value.String {
		return ""
	}
	return string(v.String)
}

func readVerifiedMember(pin Pin) ([]byte, error) {
	if err := pin.Validate(); err != nil {
		return nil, err
	}
	fd, err := unix.Open(pin.Path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), pin.Path)
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxProfileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxProfileBytes {
		return nil, errors.New("generation member exceeds 1 MiB")
	}
	if sha256Hex(raw) != pin.SHA256 {
		return nil, fmt.Errorf("generation member %s digest mismatch", filepath.Base(pin.Path))
	}
	return raw, nil
}
