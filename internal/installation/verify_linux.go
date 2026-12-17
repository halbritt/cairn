package installation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"

	"github.com/halbritt/cairn/internal/lifecycle/binding"
	"github.com/halbritt/cairn/internal/lifecycle/coordination"
	"github.com/halbritt/cairn/internal/lifecycle/install"
	"github.com/halbritt/cairn/internal/lifecycle/memoryhost"
	"github.com/halbritt/cairn/internal/lifecycle/transcript"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// AdoptBoundOptions configures adopting an existing bound Go-only generation
// unchanged into an installation record.
type AdoptBoundOptions struct {
	Manifest          Pin
	CoordinationIndex int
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

// AdoptBoundGeneration verifies an existing bound Go-only generation on disk
// without modifying its manifest, receipt, binding, binary, launchers, or
// profile files, and returns a Generation pin plus extracted profile metadata.
func AdoptBoundGeneration(ctx context.Context, opts AdoptBoundOptions) (Generation, AdoptedProfileInfo, error) {
	if err := opts.Manifest.Validate(); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("manifest: %w", err)
	}
	if opts.CoordinationIndex < 0 {
		return Generation{}, AdoptedProfileInfo{}, errors.New("coordination_index must be non-negative")
	}
	return inspectGeneration(ctx, opts.Manifest, opts.CoordinationIndex, true, nil)
}

// VerifyGeneration verifies a Generation against disk using the existing
// lifecycle receipt, binding, profile, and launcher verifiers, and requires
// every launcher pin to match the one rebuilt from this generation's own
// receipt and selection anchors.
func VerifyGeneration(ctx context.Context, gen Generation) error {
	if err := gen.Validate(); err != nil {
		return err
	}
	_, _, err := inspectGeneration(ctx, gen.Manifest, -1, gen.Bound, &gen)
	return err
}

func inspectGeneration(ctx context.Context, manifest Pin, coordIndex int, bound bool, want *Generation) (Generation, AdoptedProfileInfo, error) {
	files, err := install.ReadGeneration(ctx, install.Generation{Path: manifest.Path, SHA256: manifest.SHA256})
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("read generation: %w", err)
	}
	byName := make(map[string]install.File, len(files))
	for _, f := range files {
		byName[f.Name] = f
	}
	receiptFile, ok := byName["receipt.json"]
	if !ok {
		return Generation{}, AdoptedProfileInfo{}, errors.New("generation missing receipt.json")
	}
	selectionFile, ok := byName["selection.json"]
	if !ok {
		return Generation{}, AdoptedProfileInfo{}, errors.New("generation missing selection.json")
	}
	receiptPin := Pin{Path: receiptFile.Path, SHA256: receiptFile.SHA256}
	if want != nil && want.Receipt != receiptPin {
		return Generation{}, AdoptedProfileInfo{}, errors.New("generation receipt pin differs from manifest")
	}

	selRaw, err := readVerifiedMember(Pin{Path: selectionFile.Path, SHA256: selectionFile.SHA256})
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("selection.json: %w", err)
	}
	selVal, err := value.DecodeBytesWithObjectPolicy(selRaw, 0, value.DuplicateReject)
	if err != nil || selVal == nil || selVal.Kind != value.Object {
		return Generation{}, AdoptedProfileInfo{}, errors.Join(err, errors.New("invalid selection.json"))
	}
	if !value.SameText(selVal.Get("schema"), selectionSchema) ||
		!pinMatchesValue(selVal.Get("receipt"), receiptPin) ||
		selVal.Get("launchers") == nil || selVal.Get("launchers").Kind != value.Object || len(selVal.Get("launchers").Members) != 0 {
		return Generation{}, AdoptedProfileInfo{}, errors.New("selection.json schema, receipt, or launchers invalid for Go-only generation")
	}

	receiptRaw, err := readVerifiedMember(receiptPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("receipt.json: %w", err)
	}
	receiptVal, err := value.DecodeBytesWithObjectPolicy(receiptRaw, 0, value.DuplicateReject)
	if err != nil || receiptVal == nil || receiptVal.Kind != value.Object {
		return Generation{}, AdoptedProfileInfo{}, errors.Join(err, errors.New("invalid receipt.json"))
	}
	coordList := receiptVal.Get("coordination_configs")
	if coordList == nil || coordList.Kind != value.Array || len(coordList.Items) == 0 {
		return Generation{}, AdoptedProfileInfo{}, errors.New("receipt missing coordination_configs")
	}
	if coordIndex < 0 {
		for i, item := range coordList.Items {
			if pinMatchesValue(item, want.CoordinationConfig) {
				coordIndex = i
				break
			}
		}
		if coordIndex < 0 {
			return Generation{}, AdoptedProfileInfo{}, errors.New("coordination_config not found in receipt")
		}
	} else if coordIndex >= len(coordList.Items) {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("coordination_index %d out of range (%d)", coordIndex, len(coordList.Items))
	}
	coordPin, err := pinFromValue(coordList.Items[coordIndex])
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("receipt coordination_config: %w", err)
	}
	if _, ok := byName[filepath.Base(coordPin.Path)]; !ok || byName[filepath.Base(coordPin.Path)].Path != coordPin.Path {
		return Generation{}, AdoptedProfileInfo{}, errors.New("coordination_config is not a member of generation")
	}

	anchors := selVal.Get("anchors")
	if anchors == nil || anchors.Kind != value.Object {
		return Generation{}, AdoptedProfileInfo{}, errors.New("selection.json missing anchors")
	}
	anchor15 := anchors.Get(fmt.Sprintf("coordination:%d:15", coordIndex+1))
	launchRoot, shell, err := anchorEnv(anchor15)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("coordination:15 anchor: %w", err)
	}

	workDir, err := os.Getwd()
	if err != nil || workDir == "" {
		workDir = filepath.Dir(manifest.Path)
	}
	prof := transcript.NewCoordinationProfile(workDir, os.Getenv, os.LookupEnv)

	compat, err := coordination.NewCompatibilityContext(coordination.CompatibilitySelection{
		ReceiptPath:   receiptPin.Path,
		ReceiptSHA256: receiptPin.SHA256,
		Role:          "coordination",
		Entrypoint:    "coordination.py",
		ConfigPath:    coordPin.Path,
		HookTimeout:   "15",
		LaunchRoot:    launchRoot,
		Shell:         shell,
		Profile:       prof,
	})
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("compatibility preflight: %w", err)
	}
	if _, err := compat.Config(prof, coordPin.Path); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("coordination config: %w", err)
	}
	if bound {
		if err := compat.CheckedBinding(prof); err != nil {
			return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("bound generation check: %w", err)
		}
	} else {
		if err := compat.UnboundProfiles(prof); err != nil {
			return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("unbound generation check: %w", err)
		}
	}

	binPin, err := pinFromValue(compat.Receipt.Get("binary"))
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	bindingPin, err := pinFromValue(compat.Receipt.Get("binding"))
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	var memPin *Pin
	memDesc := compat.Receipt.Get("memory_config")
	if memDesc != nil && memDesc.Get("absent") == nil {
		p, err := pinFromValue(memDesc)
		if err != nil {
			return Generation{}, AdoptedProfileInfo{}, err
		}
		memPin = &p
	}

	coordRaw, err := readVerifiedMember(coordPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	var memRaw []byte
	if memPin != nil {
		memRaw, err = readVerifiedMember(*memPin)
		if err != nil {
			return Generation{}, AdoptedProfileInfo{}, err
		}
	}
	if err := ValidateProfilePair(memRaw, coordRaw, bound, bindingPin.Path); err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}

	launchers, err := verifyGenerationLaunchers(anchors, receiptPin, binPin, memPin, coordPin, coordIndex, bound)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}

	gen := Generation{
		Manifest:           manifest,
		Receipt:            receiptPin,
		Binary:             binPin,
		Binding:            bindingPin,
		Bound:              bound,
		MemoryConfig:       memPin,
		CoordinationConfig: coordPin,
		Launchers:          launchers,
	}
	if want != nil {
		if want.Binary != gen.Binary || want.Binding != gen.Binding || want.CoordinationConfig != gen.CoordinationConfig || !equalPinPtr(want.MemoryConfig, gen.MemoryConfig) {
			return Generation{}, AdoptedProfileInfo{}, errors.New("generation pins differ from receipt")
		}
		if !equalPinPtr(want.Launchers.Memory, gen.Launchers.Memory) ||
			!equalPinPtr(want.Launchers.MemoryCapture, gen.Launchers.MemoryCapture) ||
			!equalPinPtr(want.Launchers.Coordination2, gen.Launchers.Coordination2) ||
			!equalPinPtr(want.Launchers.Coordination15, gen.Launchers.Coordination15) {
			return Generation{}, AdoptedProfileInfo{}, errors.New("generation launcher pins do not match this generation")
		}
	}
	info, err := profileInfoFromBytes(coordRaw, memRaw, bound)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	return gen, info, nil
}

func verifyGenerationLaunchers(anchors *value.Value, receiptPin, binPin Pin, memPin *Pin, coordPin Pin, coordIndex int, bound bool) (Launchers, error) {
	coordLabel := func(timeout int) string {
		return fmt.Sprintf("coordination:%d:%d", coordIndex+1, timeout)
	}
	type spec struct {
		label     string
		operation string
		role      string
		config    string
		timeout   int
		optional  bool
	}
	var specs []spec
	if memPin != nil {
		captureOp := "memory-capture"
		if bound {
			// Bound installs run `memory` for both 13s and 150s (stage_lifecycle_hooks.py:190).
			captureOp = "memory"
		}
		specs = append(specs,
			spec{label: "memory:0:13", operation: "memory", role: "memory", config: memPin.Path, timeout: 13},
			spec{label: "memory:0:150", operation: captureOp, role: "memory", config: memPin.Path, timeout: 150},
		)
	}
	specs = append(specs,
		spec{label: coordLabel(2), operation: "coordination", role: "coordination", config: coordPin.Path, timeout: 2, optional: bound},
		spec{label: coordLabel(15), operation: "coordination", role: "coordination", config: coordPin.Path, timeout: 15},
	)

	var launchers Launchers
	for _, s := range specs {
		entry := anchors.Get(s.label)
		launchRoot, shell, err := anchorEnv(entry)
		if err != nil {
			return Launchers{}, fmt.Errorf("anchor %s: %w", s.label, err)
		}
		wantVec := []string{
			binPin.Path, s.role,
			"--receipt", receiptPin.Path,
			"--receipt-sha256", receiptPin.SHA256,
			"--role", s.role,
			"--entrypoint", s.role + ".py",
			"--config", s.config,
			"--hook-timeout", strconv.Itoa(s.timeout),
			"--launch-root", launchRoot,
			"--shell", shell,
		}
		gotVec, err := stringArray(entry.Get("vector"))
		if err != nil || !reflect.DeepEqual(gotVec, wantVec) {
			return Launchers{}, fmt.Errorf("anchor %s vector differs from receipt", s.label)
		}
		vecRaw, err := canonicalASCIIJSON(wantVec)
		if err != nil || !value.SameText(entry.Get("vector_sha256"), sha256Hex(vecRaw)) {
			return Launchers{}, fmt.Errorf("anchor %s vector_sha256 mismatch", s.label)
		}
		opVec := append([]string{binPin.Path, s.operation}, wantVec[2:]...)
		raw, err := memoryhost.CheckedLauncherBytes(opVec, shell)
		if err != nil {
			return Launchers{}, err
		}
		digest := sha256Hex(raw)
		pin := Pin{Path: filepath.Join(launchRoot, digest, "inbox"), SHA256: digest}
		if err := binding.VerifyOrdinaryLauncher(pin.Path, raw); err != nil {
			if s.optional && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Launchers{}, fmt.Errorf("launcher %s: %w", s.label, err)
		}
		p := pin
		switch s.label {
		case "memory:0:13":
			launchers.Memory = &p
		case "memory:0:150":
			launchers.MemoryCapture = &p
		case coordLabel(2):
			launchers.Coordination2 = &p
		case coordLabel(15):
			launchers.Coordination15 = &p
		}
	}
	return launchers, nil
}

// UpgradeUnboundGeneration stages a new unbound generation for an existing
// installation record, moves the current generation to Previous, and saves the
// record atomically without altering any installed plugin package files.
func UpgradeUnboundGeneration(ctx context.Context, store *Store, id string, opts UpgradeUnboundOptions) (Record, error) {
	return upgradeUnboundGeneration(ctx, store, id, opts, nil)
}

func upgradeUnboundGeneration(ctx context.Context, store *Store, id string, opts UpgradeUnboundOptions, observe func(string) error) (Record, error) {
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
	verifiedGen := *rec.Generation
	if err := VerifyGeneration(ctx, verifiedGen); err != nil {
		return Record{}, fmt.Errorf("existing generation verification failed: %w", err)
	}
	info, err := InspectGenerationConfigs(ctx, verifiedGen)
	if err != nil {
		return Record{}, err
	}
	existingCoord, err := readVerifiedMember(verifiedGen.CoordinationConfig)
	if err != nil {
		return Record{}, err
	}
	var existingMem []byte
	if verifiedGen.MemoryConfig != nil {
		existingMem, err = readVerifiedMember(*verifiedGen.MemoryConfig)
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
		MemoryAbsent:         verifiedGen.MemoryConfig == nil,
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
	if observe != nil {
		if err := observe("before:save"); err != nil {
			return Record{}, err
		}
	}
	return store.Update(id, func(cur *Record) error {
		if cur.Generation == nil || cur.Generation.Bound || !reflect.DeepEqual(*cur.Generation, verifiedGen) {
			return errors.New("installation generation changed during upgrade")
		}
		prev := *cur.Generation
		cur.Previous = &prev
		g := newGen
		cur.Generation = &g
		return nil
	})
}

func anchorEnv(entry *value.Value) (launchRoot, shell string, err error) {
	if entry == nil || entry.Kind != value.Object {
		return "", "", errors.New("missing anchor")
	}
	vec, err := stringArray(entry.Get("vector"))
	if err != nil || len(vec) < 4 {
		return "", "", errors.New("invalid anchor vector")
	}
	launchRoot = vec[len(vec)-3]
	shell = textVal(entry.Get("shell"))
	if shell == "" {
		shell = vec[len(vec)-1]
	}
	if !canonicalPath(launchRoot) || !canonicalPath(shell) {
		return "", "", errors.New("anchor launch_root and shell must be canonical absolute paths")
	}
	return launchRoot, shell, nil
}

func stringArray(v *value.Value) ([]string, error) {
	if v == nil || v.Kind != value.Array {
		return nil, errors.New("expected array")
	}
	out := make([]string, len(v.Items))
	for i, item := range v.Items {
		if item == nil || item.Kind != value.String {
			return nil, errors.New("expected string element")
		}
		out[i] = string(item.String)
	}
	return out, nil
}

func pinFromValue(v *value.Value) (Pin, error) {
	if v == nil || v.Kind != value.Object {
		return Pin{}, errors.New("pin must be an object")
	}
	p := Pin{Path: textVal(v.Get("path")), SHA256: textVal(v.Get("sha256"))}
	return p, p.Validate()
}

func pinMatchesValue(v *value.Value, want Pin) bool {
	p, err := pinFromValue(v)
	return err == nil && p == want
}

func equalPinPtr(a, b *Pin) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
