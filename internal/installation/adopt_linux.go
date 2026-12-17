package installation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/halbritt/cairn/internal/lifecycle/install"
)

// AdoptBoundOptions configures adopting an existing bound lifecycle generation
// unchanged into an installation record.
type AdoptBoundOptions struct {
	Manifest              Pin
	CoordinationIndex     int
	LaunchRoot            string
	Shell                 string
	StageMissingLaunchers bool
}

// AdoptBoundGeneration verifies an existing bound generation on disk without
// modifying its manifest, receipt, binding, binary, or profile files, and
// returns a Generation pin plus extracted profile metadata.
func AdoptBoundGeneration(ctx context.Context, opts AdoptBoundOptions) (Generation, AdoptedProfileInfo, error) {
	if err := opts.Manifest.Validate(); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("manifest: %w", err)
	}
	if opts.CoordinationIndex < 0 {
		return Generation{}, AdoptedProfileInfo{}, errors.New("coordination_index must be non-negative")
	}
	if opts.LaunchRoot != "" && !canonicalPath(opts.LaunchRoot) {
		return Generation{}, AdoptedProfileInfo{}, errors.New("launch_root must be a canonical absolute UTF-8 path")
	}
	if opts.Shell != "" {
		if err := validateShellPath(opts.Shell); err != nil {
			return Generation{}, AdoptedProfileInfo{}, err
		}
	}

	files, err := install.ReadGeneration(ctx, install.Generation{Path: opts.Manifest.Path, SHA256: opts.Manifest.SHA256})
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("read bound generation: %w", err)
	}
	byName := make(map[string]install.File, len(files))
	for _, f := range files {
		byName[f.Name] = f
	}
	receiptFile, ok := byName["receipt.json"]
	if !ok {
		return Generation{}, AdoptedProfileInfo{}, errors.New("bound generation missing receipt.json")
	}
	bindingFile, ok := byName["binding.json"]
	if !ok {
		return Generation{}, AdoptedProfileInfo{}, errors.New("bound generation missing binding.json")
	}
	selectionFile, ok := byName["selection.json"]
	if !ok {
		return Generation{}, AdoptedProfileInfo{}, errors.New("bound generation missing selection.json")
	}

	receiptPin := Pin{Path: receiptFile.Path, SHA256: receiptFile.SHA256}
	receiptRaw, err := readVerifiedMember(receiptPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("receipt: %w", err)
	}
	receipt, err := decodeStrictReceipt(receiptRaw)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	if opts.CoordinationIndex >= len(receipt.CoordinationConfigs) {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("coordination_index %d out of range (%d)", opts.CoordinationIndex, len(receipt.CoordinationConfigs))
	}

	bindingPin := Pin{Path: bindingFile.Path, SHA256: bindingFile.SHA256}
	if receipt.Binding.Path != bindingPin.Path || receipt.Binding.SHA256 != bindingPin.SHA256 {
		return Generation{}, AdoptedProfileInfo{}, errors.New("receipt binding pin disagrees with generation member")
	}
	bindingRaw, err := readVerifiedMember(bindingPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("binding: %w", err)
	}
	bindingObj, err := decodeStrictBinding(bindingRaw)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	if bindingObj.Binary != receipt.Binary || len(bindingObj.CoordinationConfigs) != len(receipt.CoordinationConfigs) {
		return Generation{}, AdoptedProfileInfo{}, errors.New("binding descriptors disagree with receipt")
	}
	for i, c := range bindingObj.CoordinationConfigs {
		if c != receipt.CoordinationConfigs[i] {
			return Generation{}, AdoptedProfileInfo{}, errors.New("binding coordination descriptor disagrees with receipt")
		}
	}

	var memPin Pin
	if err := json.Unmarshal(receipt.MemoryConfig, &memPin); err != nil || memPin.Validate() != nil {
		return Generation{}, AdoptedProfileInfo{}, errors.New("bound generation requires a valid memory_config descriptor")
	}
	if err := verifyReceiptMemoryPin(bindingObj.MemoryConfig, &memPin); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("binding memory_config: %w", err)
	}
	if err := verifyFilePin(byName, filepath.Base(memPin.Path), memPin); err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	coordPin := receipt.CoordinationConfigs[opts.CoordinationIndex]
	if err := verifyFilePin(byName, filepath.Base(coordPin.Path), coordPin); err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}

	memRaw, err := readVerifiedMember(memPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("memory profile: %w", err)
	}
	coordRaw, err := readVerifiedMember(coordPin)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("coordination profile: %w", err)
	}
	if err := ValidateProfilePair(memRaw, coordRaw, true, bindingPin.Path); err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	if err := verifyStagedBinary(ctx, receipt.Binary); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("staged binary: %w", err)
	}

	selectionRaw, err := readVerifiedMember(Pin{Path: selectionFile.Path, SHA256: selectionFile.SHA256})
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("selection.json: %w", err)
	}
	var sel parsedSelection
	if err := json.Unmarshal(selectionRaw, &sel); err != nil {
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("selection.json: %w", err)
	}
	if sel.Schema != selectionSchema || sel.Receipt != receiptPin {
		return Generation{}, AdoptedProfileInfo{}, errors.New("selection.json schema or receipt differs from generation")
	}

	var launchers Launchers
	switch receipt.Schema {
	case goOnlyCompatibilitySchema:
		if len(sel.Launchers) != 0 {
			return Generation{}, AdoptedProfileInfo{}, errors.New("Go-only selection must not carry retained launchers")
		}
		launchers, err = resolveGoOnlyBoundLaunchers(ctx, opts, receipt, receiptPin, memPin, coordPin, sel)
	case pythonCompatibilitySchema:
		launchers, err = resolveRetainedBoundLaunchers(ctx, opts.CoordinationIndex, sel)
	default:
		return Generation{}, AdoptedProfileInfo{}, fmt.Errorf("unsupported receipt schema %q", receipt.Schema)
	}
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}

	gen := Generation{
		Manifest:           opts.Manifest,
		Receipt:            receiptPin,
		Binary:             receipt.Binary,
		Binding:            bindingPin,
		Bound:              true,
		MemoryConfig:       &memPin,
		CoordinationConfig: coordPin,
		Launchers:          launchers,
	}
	if err := VerifyGeneration(ctx, gen); err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	info, err := InspectGenerationConfigs(ctx, gen)
	if err != nil {
		return Generation{}, AdoptedProfileInfo{}, err
	}
	return gen, info, nil
}

func resolveGoOnlyBoundLaunchers(ctx context.Context, opts AdoptBoundOptions, receipt parsedReceipt, receiptPin, memPin, coordPin Pin, sel parsedSelection) (Launchers, error) {
	coordLabel := func(timeout int) string {
		return fmt.Sprintf("coordination:%d:%d", opts.CoordinationIndex+1, timeout)
	}
	type anchorSpec struct {
		label     string
		operation string
		role      string
		config    string
		timeout   int
		optional  bool
	}
	specs := []anchorSpec{
		{label: "memory:0:13", operation: "memory", role: "memory", config: memPin.Path, timeout: 13},
		{label: "memory:0:150", operation: "memory-capture", role: "memory", config: memPin.Path, timeout: 150},
		{label: coordLabel(2), operation: "coordination", role: "coordination", config: coordPin.Path, timeout: 2, optional: true},
		{label: coordLabel(15), operation: "coordination", role: "coordination", config: coordPin.Path, timeout: 15},
	}

	var launchers Launchers
	for _, spec := range specs {
		entry, ok := sel.Anchors[spec.label]
		if !ok {
			return Launchers{}, fmt.Errorf("selection.json missing anchor %s", spec.label)
		}
		shell := opts.Shell
		if shell == "" {
			shell = entry.Shell
		}
		if shell == "" {
			shell = defaultShell
		}
		launchRoot := opts.LaunchRoot
		if launchRoot == "" && len(entry.Vector) >= 3 {
			launchRoot = entry.Vector[len(entry.Vector)-3]
		}
		if !canonicalPath(launchRoot) || validateShellPath(shell) != nil {
			return Launchers{}, fmt.Errorf("invalid anchor launch_root or shell for %s", spec.label)
		}
		wantVec := []string{
			receipt.Binary.Path, spec.role,
			"--receipt", receiptPin.Path,
			"--receipt-sha256", receiptPin.SHA256,
			"--role", spec.role,
			"--entrypoint", spec.role + ".py",
			"--config", spec.config,
			"--hook-timeout", strconv.Itoa(spec.timeout),
			"--launch-root", launchRoot,
			"--shell", shell,
		}
		if !equalStrings(entry.Vector, wantVec) {
			return Launchers{}, fmt.Errorf("selection.json anchor %s disagrees with receipt", spec.label)
		}
		vecRaw, err := canonicalASCIIJSON(entry.Vector)
		if err != nil || sha256Hex(vecRaw) != entry.VectorSHA256 {
			return Launchers{}, fmt.Errorf("selection.json anchor %s vector digest mismatch", spec.label)
		}
		opVec := append([]string{receipt.Binary.Path, spec.operation}, wantVec[2:]...)
		raw, err := LauncherBytes(opVec, shell)
		if err != nil {
			return Launchers{}, err
		}
		digest := sha256Hex(raw)
		pin := Pin{Path: filepath.Join(launchRoot, digest, "inbox"), SHA256: digest}
		err = verifyStagedLauncher(ctx, pin)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && opts.StageMissingLaunchers {
				pin, err = stageLauncherWrapper(ctx, launchRoot, filepath.Dir(launchRoot), opVec, shell)
				if err != nil {
					return Launchers{}, fmt.Errorf("stage launcher %s: %w", spec.label, err)
				}
			} else if errors.Is(err, os.ErrNotExist) && spec.optional {
				continue
			} else {
				return Launchers{}, fmt.Errorf("bound launcher %s: %w", spec.label, err)
			}
		}
		p := pin
		switch spec.label {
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

func resolveRetainedBoundLaunchers(ctx context.Context, coordIndex int, sel parsedSelection) (Launchers, error) {
	coordLabel := func(timeout int) string {
		return fmt.Sprintf("coordination:%d:%d", coordIndex+1, timeout)
	}
	verifyFromSel := func(label string, required bool) (*Pin, error) {
		argv, ok := sel.Launchers[label]
		if !ok || len(argv) != 1 || !canonicalPath(argv[0]) {
			if !required {
				return nil, nil
			}
			return nil, fmt.Errorf("selection.json missing launcher %s", label)
		}
		path := argv[0]
		digest := filepath.Base(filepath.Dir(path))
		if !validDigest(digest) {
			return nil, fmt.Errorf("retained launcher %s has non-content-addressed path", label)
		}
		pin := Pin{Path: path, SHA256: digest}
		if err := verifyStagedLauncher(ctx, pin); err != nil {
			return nil, fmt.Errorf("retained launcher %s: %w", label, err)
		}
		return &pin, nil
	}
	mem13, err := verifyFromSel("memory:0:13", true)
	if err != nil {
		return Launchers{}, err
	}
	mem150, err := verifyFromSel("memory:0:150", true)
	if err != nil {
		return Launchers{}, err
	}
	coord2, err := verifyFromSel(coordLabel(2), false)
	if err != nil {
		return Launchers{}, err
	}
	coord15, err := verifyFromSel(coordLabel(15), true)
	if err != nil {
		return Launchers{}, err
	}
	return Launchers{
		Memory:         mem13,
		MemoryCapture:  mem150,
		Coordination2:  coord2,
		Coordination15: coord15,
	}, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
