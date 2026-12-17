package installation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/halbritt/cairn/internal/lifecycle/install"
)

type parsedReceipt struct {
	Schema              string          `json:"schema"`
	SourceRevision      string          `json:"source_revision"`
	SnapshotRoot        string          `json:"snapshot_root,omitempty"`
	Members             map[string]any  `json:"members,omitempty"`
	Bootstrap           string          `json:"bootstrap,omitempty"`
	Loader              string          `json:"loader,omitempty"`
	Roles               any             `json:"roles,omitempty"`
	Aliases             any             `json:"aliases,omitempty"`
	Binary              Pin             `json:"binary"`
	Binding             bindingPinJSON  `json:"binding"`
	MemoryConfig        json.RawMessage `json:"memory_config"`
	CoordinationConfigs []Pin           `json:"coordination_configs"`
}

type bindingPinJSON struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Schema string `json:"schema"`
}

type parsedBinding struct {
	Schema              string          `json:"schema"`
	Enabled             *bool           `json:"enabled"`
	Binary              Pin             `json:"binary"`
	MemoryConfig        json.RawMessage `json:"memory_config"`
	CoordinationConfigs []Pin           `json:"coordination_configs"`
}

type parsedSelection struct {
	Schema       string                    `json:"schema"`
	GenerationID string                    `json:"generation_id"`
	Receipt      Pin                       `json:"receipt"`
	Launchers    map[string][]string       `json:"launchers"`
	Anchors      map[string]selectionEntry `json:"anchors"`
}

type selectionEntry struct {
	Vector       []string `json:"vector"`
	VectorSHA256 string   `json:"vector_sha256"`
	Shell        string   `json:"shell"`
}

// UpgradeUnboundOptions configures upgrading an unbound installation to a new
// lifecycle binary without changing any harness plugin package files.
type UpgradeUnboundOptions struct {
	InstallRoot           string
	SourceRevision        string
	LifecycleBinaryPath   string
	LifecycleBinarySHA256 string
	CairnBinary           string
	ClaudeCLI             string
	Shell                 string
}

// VerifyGeneration checks every member of a staged Generation on disk:
// the generation manifest, receipt, binding, profiles, binary, and launchers.
func VerifyGeneration(ctx context.Context, gen Generation) error {
	if err := gen.Validate(); err != nil {
		return err
	}
	files, err := install.ReadGeneration(ctx, install.Generation{Path: gen.Manifest.Path, SHA256: gen.Manifest.SHA256})
	if err != nil {
		return fmt.Errorf("generation manifest: %w", err)
	}
	byName := make(map[string]install.File, len(files))
	for _, f := range files {
		byName[f.Name] = f
	}
	if err := verifyFilePin(byName, "receipt.json", gen.Receipt); err != nil {
		return err
	}
	if err := verifyFilePin(byName, "binding.json", gen.Binding); err != nil {
		return err
	}
	if err := verifyFilePin(byName, filepath.Base(gen.CoordinationConfig.Path), gen.CoordinationConfig); err != nil {
		return err
	}
	if gen.MemoryConfig != nil {
		if err := verifyFilePin(byName, "memory.json", *gen.MemoryConfig); err != nil {
			return err
		}
	}

	receiptRaw, err := readVerifiedMember(gen.Receipt)
	if err != nil {
		return fmt.Errorf("receipt: %w", err)
	}
	receipt, err := decodeStrictReceipt(receiptRaw)
	if err != nil {
		return err
	}
	if receipt.Binary != gen.Binary || receipt.Binding.Path != gen.Binding.Path || receipt.Binding.SHA256 != gen.Binding.SHA256 {
		return errors.New("receipt binary or binding differs from generation record")
	}
	if !receiptHasCoordPin(receipt.CoordinationConfigs, gen.CoordinationConfig) {
		return errors.New("receipt coordination_configs does not match generation record")
	}
	if err := verifyReceiptMemoryPin(receipt.MemoryConfig, gen.MemoryConfig); err != nil {
		return err
	}

	bindingRaw, err := readVerifiedMember(gen.Binding)
	if err != nil {
		return fmt.Errorf("binding: %w", err)
	}
	bindingObj, err := decodeStrictBinding(bindingRaw)
	if err != nil {
		return err
	}
	if !gen.Bound && *bindingObj.Enabled {
		return errors.New("unbound generation must have disabled binding")
	}
	if bindingObj.Binary != gen.Binary || len(bindingObj.CoordinationConfigs) != len(receipt.CoordinationConfigs) {
		return errors.New("binding descriptors disagree with receipt")
	}
	for i, c := range bindingObj.CoordinationConfigs {
		if c != receipt.CoordinationConfigs[i] {
			return errors.New("binding coordination descriptor disagrees with receipt")
		}
	}
	if err := verifyReceiptMemoryPin(bindingObj.MemoryConfig, gen.MemoryConfig); err != nil {
		return fmt.Errorf("binding memory_config: %w", err)
	}

	coordRaw, err := readVerifiedMember(gen.CoordinationConfig)
	if err != nil {
		return fmt.Errorf("coordination profile: %w", err)
	}
	var memRaw []byte
	if gen.MemoryConfig != nil {
		memRaw, err = readVerifiedMember(*gen.MemoryConfig)
		if err != nil {
			return fmt.Errorf("memory profile: %w", err)
		}
	}
	if err := ValidateProfilePair(memRaw, coordRaw, gen.Bound, gen.Binding.Path); err != nil {
		return err
	}

	if err := verifyStagedBinary(ctx, gen.Binary); err != nil {
		return fmt.Errorf("staged binary: %w", err)
	}
	for label, p := range map[string]*Pin{
		"memory":          gen.Launchers.Memory,
		"memory_capture":  gen.Launchers.MemoryCapture,
		"coordination_2":  gen.Launchers.Coordination2,
		"coordination_15": gen.Launchers.Coordination15,
	} {
		if p == nil {
			continue
		}
		if err := verifyStagedLauncher(ctx, *p); err != nil {
			return fmt.Errorf("launcher %s: %w", label, err)
		}
	}
	return nil
}

// UpgradeUnboundGeneration stages a new unbound generation for an existing
// installation record, moves the current generation to Previous, and saves the
// record atomically without altering any installed plugin package files.
func UpgradeUnboundGeneration(ctx context.Context, store *Store, id string, opts UpgradeUnboundOptions) (Record, error) {
	if store == nil {
		return Record{}, errors.New("installation store is required")
	}
	rec, err := store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if rec.Generation == nil {
		return Record{}, errors.New("installation has no existing generation to upgrade")
	}
	if rec.Generation.Bound {
		return Record{}, errors.New("cannot upgrade a bound generation as unbound; bound recall settings stay unchanged")
	}
	if err := VerifyGeneration(ctx, *rec.Generation); err != nil {
		return Record{}, fmt.Errorf("existing generation verification failed: %w", err)
	}
	info, err := InspectGenerationConfigs(ctx, *rec.Generation)
	if err != nil {
		return Record{}, err
	}
	existingCoord, err := readVerifiedMember(rec.Generation.CoordinationConfig)
	if err != nil {
		return Record{}, err
	}
	var existingMem []byte
	if rec.Generation.MemoryConfig != nil {
		existingMem, err = readVerifiedMember(*rec.Generation.MemoryConfig)
		if err != nil {
			return Record{}, err
		}
	}
	cairnBin := opts.CairnBinary
	if cairnBin == "" {
		cairnBin = info.CairnBinary
	}
	claudeCLI := opts.ClaudeCLI
	if claudeCLI == "" {
		claudeCLI = info.ClaudeCLI
	}
	memRaw, coordRaw, err := BuildUnboundProfiles(UnboundProfileInput{
		Record:               rec,
		CairnBinary:          cairnBin,
		MemoryStateDir:       info.MemoryStateDir,
		CoordStateDir:        info.StateDir,
		ClaudeCLI:            claudeCLI,
		ExistingMemory:       existingMem,
		ExistingCoordination: existingCoord,
		MemoryAbsent:         rec.Generation.MemoryConfig == nil,
	})
	if err != nil {
		return Record{}, err
	}
	newGen, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:           opts.InstallRoot,
		SourceRevision:        opts.SourceRevision,
		LifecycleBinaryPath:   opts.LifecycleBinaryPath,
		LifecycleBinarySHA256: opts.LifecycleBinarySHA256,
		Shell:                 opts.Shell,
		MemoryConfig:          memRaw,
		CoordinationConfig:    coordRaw,
	})
	if err != nil {
		return Record{}, err
	}
	return store.Update(id, func(cur *Record) error {
		if cur.Generation != nil {
			prev := *cur.Generation
			cur.Previous = &prev
		}
		g := newGen
		cur.Generation = &g
		return nil
	})
}

func verifyFilePin(byName map[string]install.File, name string, want Pin) error {
	f, ok := byName[name]
	if !ok || f.Path != want.Path || f.SHA256 != want.SHA256 {
		return fmt.Errorf("generation member %s differs from pin", name)
	}
	return nil
}

func verifyStagedBinary(ctx context.Context, bin Pin) error {
	if filepath.Base(bin.Path) != "cairn" {
		return errors.New("staged binary filename must be cairn")
	}
	dir := filepath.Dir(bin.Path)
	_, err := install.ReadDirectory(ctx, install.Directory{Path: dir, Identity: bin.SHA256}, []install.File{{
		Name: "cairn", Path: bin.Path, SHA256: bin.SHA256, Executable: true,
	}})
	return err
}

func verifyStagedLauncher(ctx context.Context, launcher Pin) error {
	dir := filepath.Dir(launcher.Path)
	name := filepath.Base(launcher.Path)
	_, err := install.ReadDirectory(ctx, install.Directory{Path: dir, Identity: launcher.SHA256}, []install.File{{
		Name: name, Path: launcher.Path, SHA256: launcher.SHA256, Executable: true,
	}})
	return err
}

func decodeStrictReceipt(raw []byte) (parsedReceipt, error) {
	if err := checkStrictJSONObject(raw); err != nil {
		return parsedReceipt{}, fmt.Errorf("receipt: %w", err)
	}
	var r parsedReceipt
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return parsedReceipt{}, fmt.Errorf("receipt: %w", err)
	}
	if r.Schema != goOnlyCompatibilitySchema && r.Schema != pythonCompatibilitySchema {
		return parsedReceipt{}, fmt.Errorf("unsupported receipt schema %q", r.Schema)
	}
	if r.Binding.Schema != binaryBindingSchema {
		return parsedReceipt{}, fmt.Errorf("unsupported binding schema %q", r.Binding.Schema)
	}
	if err := r.Binary.Validate(); err != nil {
		return parsedReceipt{}, fmt.Errorf("receipt binary: %w", err)
	}
	if err := (Pin{Path: r.Binding.Path, SHA256: r.Binding.SHA256}).Validate(); err != nil {
		return parsedReceipt{}, fmt.Errorf("receipt binding: %w", err)
	}
	if len(r.CoordinationConfigs) < 1 || len(r.CoordinationConfigs) > 8 {
		return parsedReceipt{}, errors.New("receipt requires 1..8 coordination configs")
	}
	for _, c := range r.CoordinationConfigs {
		if err := c.Validate(); err != nil {
			return parsedReceipt{}, fmt.Errorf("receipt coordination_config: %w", err)
		}
	}
	return r, nil
}

func decodeStrictBinding(raw []byte) (parsedBinding, error) {
	if err := checkStrictJSONObject(raw); err != nil {
		return parsedBinding{}, fmt.Errorf("binding: %w", err)
	}
	var b parsedBinding
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return parsedBinding{}, fmt.Errorf("binding: %w", err)
	}
	if b.Schema != binaryBindingSchema || b.Enabled == nil {
		return parsedBinding{}, errors.New("invalid binding schema or missing enabled flag")
	}
	return b, nil
}

func verifyReceiptMemoryPin(raw json.RawMessage, want *Pin) error {
	if want == nil {
		var absent struct {
			Absent bool `json:"absent"`
		}
		if err := json.Unmarshal(raw, &absent); err != nil || !absent.Absent {
			return errors.New("expected absent memory_config descriptor")
		}
		return nil
	}
	var got Pin
	if err := json.Unmarshal(raw, &got); err != nil {
		return err
	}
	if got != *want {
		return errors.New("memory_config descriptor differs from generation record")
	}
	return nil
}

func receiptHasCoordPin(list []Pin, want Pin) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
