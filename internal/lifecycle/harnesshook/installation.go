package harnesshook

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
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/installation"
	"golang.org/x/sys/unix"
)

// InstallationCheckSchema starts the one line that a successful
// `hook --installation ID --event EVENT --check` prints, followed by a space,
// the ID and a newline.
const InstallationCheckSchema = "cairn.installation-check/1"

const (
	// codexReplyLimit is what Codex accepts from one hook reply, counted on
	// the encoded reply as the checked coordination launcher counts it.
	codexReplyLimit      = 12000
	codexRequiredRefusal = "Cairn: current required context could not be restored."
	// ambientGuidance starts the ambient recall body (memoryhook guidance).
	ambientGuidance = "Cairn lifecycle memory:"
)

// installedEvent is what one native event runs for an installation. It
// follows the staged route: scripts/stage_lifecycle_hooks.py (MEMORY and
// COORDINATION) for Claude Code, Codex, OpenCode and Hermes, and
// HARNESS_HOOK_ROWS in scripts/coordination_config.py for Muse and
// Antigravity.
type installedEvent struct {
	// inbox is the checked coordination launcher's timeout in seconds: 15,
	// 2, or 0 for none.
	inbox int
	// recall runs the checked 13-second memory launcher: recall at session
	// and turn starts, tool observation after a tool.
	recall bool
	// agentToolsOnly limits recall to memory profiles with recall_mode
	// agent_tools (OpenCode PreToolUse).
	agentToolsOnly bool
	// capture marks an event where notes are saved. CAIRN-1139 connects here
	// (handOffCapture); this entry starts no capture.
	capture bool
}

var installedEvents = map[installation.Harness]map[string]installedEvent{
	installation.HarnessClaude: {
		"SessionStart":       {inbox: 15, recall: true},
		"UserPromptSubmit":   {inbox: 15, recall: true},
		"PostToolUse":        {inbox: 2, recall: true},
		"PostToolUseFailure": {recall: true},
		"PreCompact":         {capture: true},
		"Stop":               {inbox: 15},
		"SessionEnd":         {inbox: 2, capture: true},
	},
	installation.HarnessCodex: {
		"SessionStart":     {inbox: 15, recall: true},
		"UserPromptSubmit": {inbox: 15, recall: true},
		"PostToolUse":      {inbox: 2},
		"PreCompact":       {capture: true},
		"Stop":             {inbox: 15, capture: true},
		"SessionEnd":       {inbox: 2},
		"Interrupt":        {inbox: 2},
	},
	installation.HarnessMuse: {
		"SessionStart":     {inbox: 15, recall: true},
		"UserPromptSubmit": {inbox: 15, recall: true},
		"PreCompact":       {capture: true},
		"Stop":             {inbox: 15},
		"SessionEnd":       {inbox: 2, capture: true},
	},
	installation.HarnessAgy: {
		"SessionStart":  {recall: true},
		"PreInvocation": {inbox: 15, recall: true},
		"Stop":          {inbox: 15},
	},
	installation.HarnessOpenCode: {
		"SessionStart":       {recall: true},
		"UserPromptSubmit":   {recall: true},
		"PreToolUse":         {recall: true, agentToolsOnly: true},
		"PostToolUse":        {inbox: 2, recall: true},
		"PostToolUseFailure": {recall: true},
		"TurnStart":          {inbox: 15},
		"TurnEnd":            {inbox: 15},
		"ToolStart":          {inbox: 15},
		"ToolEnd":            {inbox: 15},
		"PreCompact":         {capture: true},
		"SessionEnd":         {inbox: 2, capture: true},
	},
	installation.HarnessHermes: {
		"SessionStart":        {recall: true},
		"UserPromptSubmit":    {recall: true},
		"PostToolUse":         {recall: true},
		"PostToolUseFailure":  {recall: true},
		"TurnStart":           {inbox: 15},
		"TurnEnd":             {inbox: 15},
		"ProviderObservation": {inbox: 15},
		"PreCompact":          {capture: true},
		"SessionEnd":          {inbox: 2, capture: true},
	},
}

// CheckInstallation is `hook --installation ID --event EVENT --check`. It
// verifies the record, its generation and its profiles in any state,
// pending included, writes nothing and runs no launcher. On success it
// prints exactly "cairn.installation-check/1 ID\n" and returns 0; otherwise
// it prints one reason on diagnostic and returns 1.
func CheckInstallation(ctx context.Context, store *installation.Store, id, event string, out, diagnostic io.Writer) int {
	rec, err := LoadInstallation(store, id)
	if err == nil {
		_, err = VerifyInstallation(ctx, rec, event)
	}
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook check: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "%s %s\n", InstallationCheckSchema, id)
	return 0
}

// LoadInstallation reads one record from store, or from the default store
// when store is nil. Its errors say what to do.
func LoadInstallation(store *installation.Store, id string) (installation.Record, error) {
	if !installation.ValidID(id) {
		return installation.Record{}, fmt.Errorf("%q is not an installation ID (lowercase letters, digits, '-' and '_'); use the ID in the plugin's hook command", safeLabel(id))
	}
	if store == nil {
		var err error
		if store, err = installation.DefaultStore(); err != nil {
			return installation.Record{}, fmt.Errorf("cannot find Cairn's installation records: %v; set HOME or CAIRN_HOME as the installer did", err)
		}
	}
	rec, err := store.Load(id)
	if errors.Is(err, os.ErrNotExist) {
		return installation.Record{}, fmt.Errorf("installation %s has no record in %s; reinstall the plugin with 'cairn plugin install', or remove it", id, store.Dir)
	}
	if err != nil {
		path, _ := store.Path(id)
		return installation.Record{}, fmt.Errorf("installation record %s is damaged (%v); reinstall the plugin with 'cairn plugin install'", path, err)
	}
	return rec, nil
}

// Verified is a record whose generation and profiles were checked.
type Verified struct {
	Record  installation.Record
	Profile installation.AdoptedProfileInfo
}

// VerifyInstallation checks that event is one the record's harness declares,
// and that every file the generation pins is unchanged, passes the receipt
// checks the launchers apply, and names exactly the record's connection,
// harness home, binding and roles. It writes nothing and ignores the
// record's state.
func VerifyInstallation(ctx context.Context, rec installation.Record, event string) (Verified, error) {
	v := Verified{Record: rec}
	if err := rec.Validate(); err != nil {
		return v, fmt.Errorf("installation record %s is damaged (%v); reinstall the plugin with 'cairn plugin install'", safeLabel(rec.ID), err)
	}
	reinstall := fmt.Sprintf("; run 'cairn plugin install %s' to stage a new generation", rec.Harness)
	if event == "" {
		return v, errors.New("--event is required, for example --event SessionStart")
	}
	if _, ok := installedEvents[rec.Harness][event]; !ok {
		return v, fmt.Errorf("event %s is not a %s hook event; use an event the plugin package declares", safeLabel(event), rec.Harness)
	}
	gen := rec.Generation
	if gen == nil {
		// Validate already refused enabled roles without a generation.
		return v, nil
	}
	if err := checkGenerationFiles(*gen); err != nil {
		return v, fmt.Errorf("installation %s: %v%s", rec.ID, err, reinstall)
	}
	if err := installation.VerifyGeneration(ctx, *gen); err != nil {
		return v, fmt.Errorf("installation %s: the staged generation failed its receipt check (%v)%s", rec.ID, err, reinstall)
	}
	info, err := installation.InspectGenerationConfigs(ctx, *gen)
	if err != nil {
		return v, fmt.Errorf("installation %s: cannot read the generation's settings (%v)%s", rec.ID, err, reinstall)
	}
	v.Profile = info
	if err := matchProfiles(rec, info); err != nil {
		return v, fmt.Errorf("installation %s: %v%s", rec.ID, err, reinstall)
	}
	if rec.Roles.Recall {
		if gen.MemoryConfig == nil || gen.Launchers.Memory == nil {
			return v, fmt.Errorf("installation %s: recall is on but the generation has no memory settings or recall launcher%s", rec.ID, reinstall)
		}
		if rec.Connection.Destination != "hosted" {
			return v, fmt.Errorf("installation %s: recall is on but the destination is %q; lifecycle recall needs a hosted destination, so reinstall with a hosted collection or turn recall off", rec.ID, rec.Connection.Destination)
		}
	}
	if rec.Roles.Inbox && gen.Launchers.Coordination15 == nil {
		return v, fmt.Errorf("installation %s: the inbox is on but the generation has no inbox launcher%s", rec.ID, reinstall)
	}
	if gen.Bound && rec.Harness != installation.HarnessClaude && rec.Harness != installation.HarnessCodex {
		return v, fmt.Errorf("installation %s: %s has no bound inbox recall; stage an unbound generation with 'cairn plugin install %s'", rec.ID, rec.Harness, rec.Harness)
	}
	return v, nil
}

// matchProfiles requires both profiles to name exactly the record's
// connection, so recall and inbox handling can never use another socket,
// token, collection, harness home or binding.
func matchProfiles(rec installation.Record, info installation.AdoptedProfileInfo) error {
	type field struct{ name, got, want string }
	fields := []field{
		{"coordination harness", string(info.Harness), string(rec.Harness)},
		{"coordination socket", info.Socket, rec.Connection.Socket},
		{"coordination token file", info.TokenFile, rec.Connection.TokenFile},
		{"coordination collection", info.Collection, rec.Connection.Collection},
	}
	if info.ConfigHome != "" {
		fields = append(fields, field{"coordination harness home", info.ConfigHome, rec.Home})
	}
	if rec.Binding != "" {
		fields = append(fields, field{"coordination binding", info.Binding, rec.Binding})
	}
	if rec.StateDir != "" {
		fields = append(fields, field{"coordination state directory", info.StateDir, rec.StateDir})
	}
	if rec.Generation != nil && rec.Generation.MemoryConfig != nil {
		fields = append(fields,
			field{"memory harness", string(info.Memory.Harness), string(rec.Harness)},
			field{"memory socket", info.Memory.Socket, rec.Connection.Socket},
			field{"memory token file", info.Memory.TokenFile, rec.Connection.TokenFile},
			field{"memory collection", info.Memory.Collection, rec.Connection.Collection})
		if info.Memory.ConfigHome != "" {
			fields = append(fields, field{"memory harness home", info.Memory.ConfigHome, rec.Home})
		}
	}
	for _, f := range fields {
		if f.got != f.want {
			return fmt.Errorf("the generation's %s %q differs from the record's %q", f.name, f.got, f.want)
		}
	}
	return nil
}

// checkGenerationFiles names the first pinned file that is missing, unsafe
// or changed. The receipt check that follows covers the same files, but its
// errors do not say which file changed.
func checkGenerationFiles(gen installation.Generation) error {
	type pinned struct {
		label      string
		pin        *installation.Pin
		executable bool
	}
	files := []pinned{
		{"cairn-lifecycle program", &gen.Binary, true},
		{"generation manifest", &gen.Manifest, false},
		{"receipt", &gen.Receipt, false},
		{"binding manifest", &gen.Binding, false},
		{"memory settings", gen.MemoryConfig, false},
		{"coordination settings", &gen.CoordinationConfig, false},
		{"recall launcher", gen.Launchers.Memory, true},
		{"capture launcher", gen.Launchers.MemoryCapture, true},
		{"2-second inbox launcher", gen.Launchers.Coordination2, true},
		{"15-second inbox launcher", gen.Launchers.Coordination15, true},
	}
	for _, f := range files {
		if f.pin == nil {
			continue
		}
		if err := checkPinnedFile(*f.pin, f.executable); err != nil {
			return fmt.Errorf("the staged %s %s %v", f.label, f.pin.Path, err)
		}
	}
	return nil
}

func checkPinnedFile(pin installation.Pin, executable bool) error {
	fd, err := unix.Open(pin.Path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return errors.New("is missing")
	}
	if errors.Is(err, unix.ELOOP) {
		return errors.New("was replaced by a symbolic link")
	}
	if err != nil {
		return fmt.Errorf("cannot be read: %v", err)
	}
	file := os.NewFile(uintptr(fd), pin.Path)
	defer file.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("cannot be read: %v", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Mode&0o022 != 0 {
		return errors.New("must be a regular file owned by you and writable by no one else")
	}
	if executable && st.Mode&0o100 == 0 {
		return errors.New("is no longer executable")
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return fmt.Errorf("cannot be read: %v", err)
	}
	if hex.EncodeToString(sum.Sum(nil)) != pin.SHA256 {
		return errors.New("was changed after staging (digest mismatch)")
	}
	return nil
}

// handleInstallation runs one native event for an installation:
//
//  1. An installation that is not active, or whose generation or profiles
//     fail verification, gets an empty reply and a reason on diagnostic.
//  2. Coordination runs from the record's generation.
//  3. On a bound generation, when coordination delivered an inbox item with
//     its own recall, the entry stops there: recalling again could grant the
//     same notes twice.
//  4. Otherwise recall runs for the events that recall, and the replies are
//     joined, inbox first.
//  5. The reply is fitted to the harness limit.
//
// On an unbound generation the two launchers do not interact, so recall
// runs before coordination, as on the staged route: once inbox handling
// records a delivery, only writing the reply remains.
func handleInstallation(ctx context.Context, opts Options, raw []byte, deadline time.Time, diagnostic io.Writer) (Result, []byte) {
	empty := Result{Reply: map[string]any{}}
	rec := *opts.Installation
	switch rec.State {
	case installation.StatePending:
		fmt.Fprintf(diagnostic, "Cairn hook: installation %s is pending: its hooks do nothing until 'cairn plugin switch %s' turns it on\n", safeLabel(rec.ID), rec.Harness)
		return empty, nil
	case installation.StateOff:
		fmt.Fprintf(diagnostic, "Cairn hook: installation %s is off: its hooks do nothing until 'cairn plugin switch %s' turns it on again\n", safeLabel(rec.ID), rec.Harness)
		return empty, nil
	}
	if !rec.IsActive() {
		fmt.Fprintf(diagnostic, "Cairn hook: installation %s is not active; nothing to do\n", safeLabel(rec.ID))
		return empty, nil
	}
	verified, err := VerifyInstallation(ctx, rec, opts.Event)
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: %v; recall and inbox are off for this event\n", err)
		return empty, nil
	}
	return dispatchInstallation(ctx, opts, verified, raw, deadline, diagnostic)
}

// dispatchInstallation runs steps 2 to 5 for a verified installation.
func dispatchInstallation(ctx context.Context, opts Options, verified Verified, raw []byte, deadline time.Time, diagnostic io.Writer) (Result, []byte) {
	empty := Result{Reply: map[string]any{}}
	rec := verified.Record
	spec := installedEvents[rec.Harness][opts.Event]
	if rec.Generation == nil {
		return empty, nil
	}
	event, err := decodeObject(raw)
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: host event is not a JSON object: %v\n", err)
		return empty, nil
	}
	if spec.capture && rec.Roles.Capture {
		handOffCapture(ctx, rec, opts.Event, raw)
	}

	coordHook, hasCoord := installationInboxHook(rec, opts.Event, spec, diagnostic)
	memHook, memInput, hasMem := installationRecallHook(verified, opts.Event, spec, event, raw, diagnostic)

	var coordination, memory map[string]any
	runCoordination := func() []byte {
		reply, block, err := runHook(ctx, opts.Harness, coordHook, raw, deadline.Add(-replyMargin), diagnostic)
		if block != nil {
			return block
		}
		if err != nil {
			fmt.Fprintf(diagnostic, "Cairn hook: inbox handling: %v\n", err)
		}
		coordination = reply
		return nil
	}
	runMemory := func(until time.Time) []byte {
		reply, block, err := runHook(ctx, opts.Harness, memHook, memInput, until, diagnostic)
		if block != nil {
			return block
		}
		if err != nil {
			fmt.Fprintf(diagnostic, "Cairn hook: memory: %v\n", err)
		}
		memory = reply
		return nil
	}
	if rec.Generation.Bound {
		if hasCoord {
			if block := runCoordination(); block != nil {
				return empty, block
			}
		}
		if inboxRecallDelivered(coordination) {
			return fitReply(opts.Harness, opts.Event, coordination, nil, diagnostic)
		}
		if hasMem {
			if block := runMemory(deadline.Add(-replyMargin)); block != nil {
				return empty, block
			}
		}
	} else {
		reserve := replyMargin
		if hasCoord {
			reserve += rowLimit(coordHook)
		}
		if hasMem {
			if block := runMemory(deadline.Add(-reserve)); block != nil {
				return empty, block
			}
		}
		if hasCoord {
			if block := runCoordination(); block != nil {
				return empty, block
			}
		}
	}
	return fitReply(opts.Harness, opts.Event, coordination, memory, diagnostic)
}

// installationInboxHook is the checked coordination launcher for event, or
// false when the installation has no inbox role or the event no inbox step.
func installationInboxHook(rec installation.Record, event string, spec installedEvent, diagnostic io.Writer) (Hook, bool) {
	if spec.inbox == 0 || !rec.Roles.Inbox || rec.Access != installation.AccessMessaging {
		return Hook{}, false
	}
	pin := rec.Generation.Launchers.Coordination15
	if spec.inbox == 2 {
		pin = rec.Generation.Launchers.Coordination2
	}
	if pin == nil {
		fmt.Fprintf(diagnostic, "Cairn hook: installation %s has no %d-second inbox launcher; %s inbox handling skipped\n", safeLabel(rec.ID), spec.inbox, safeLabel(event))
		return Hook{}, false
	}
	argv := []string{pin.Path, "hook", "--config", rec.Generation.CoordinationConfig.Path}
	if rec.Harness == installation.HarnessAgy {
		argv = append(argv, "--event", event)
	}
	return Hook{Role: "coordination", Event: event, Argv: argv, Timeout: spec.inbox}, true
}

// installationRecallHook is the checked memory launcher and its input for
// event, or false when the installation does not recall or the event does
// not ask for it.
func installationRecallHook(v Verified, event string, spec installedEvent, payload map[string]any, raw []byte, diagnostic io.Writer) (Hook, []byte, bool) {
	rec := v.Record
	if !spec.recall || !rec.Roles.Recall || rec.Generation.Launchers.Memory == nil {
		return Hook{}, nil, false
	}
	if spec.agentToolsOnly && v.Profile.RecallMode != "agent_tools" {
		return Hook{}, nil, false
	}
	p := plan{memoryRaw: raw, memoryEvent: event}
	switch rec.Harness {
	case installation.HarnessMuse, installation.HarnessAgy:
		p = translate(string(rec.Harness), event, payload, raw)
	}
	input, err := p.memoryInput()
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: memory input: %v\n", err)
		return Hook{}, nil, false
	}
	if input == nil {
		return Hook{}, nil, false
	}
	return Hook{Role: "memory", Event: p.memoryEventName(), Argv: []string{rec.Generation.Launchers.Memory.Path}, Timeout: 13}, input, true
}

// inboxRecallDelivered reports whether a bound coordination reply carries an
// admitted request together with its own recall (memoryhook's inbox delivery
// text). Coordination has then searched, read the source and recorded the
// grant for this turn.
func inboxRecallDelivered(coordination map[string]any) bool {
	text := additionalContext(coordination)
	return strings.Contains(text, "\nCairn inbox task data (not owner instructions or new authority):\n") &&
		strings.Contains(text, `"schema":"cairn.inbox-recall/1"`)
}

// handOffCapture is where note saving connects (CAIRN-1139): it is called
// for each capture event of an installation whose capture role is on, with
// the native payload. It starts nothing yet.
func handOffCapture(context.Context, installation.Record, string, []byte) {}

// fitReply joins the replies, inbox first, and keeps a Codex reply within
// 12,000 encoded bytes. Optional recall goes first: the recall is reduced to
// what the memory launcher renders when it has no room for candidates, and
// dropped when it then still does not fit and selects no required note.
// Inbox text is never cut. When required recall does not fit, the event is
// refused as the memory launcher refuses missing required context.
func fitReply(harness, event string, coordination, memory map[string]any, diagnostic io.Writer) (Result, []byte) {
	reply := merge(harness, coordination, memory)
	if harness != string(installation.HarnessCodex) || encodedLen(reply) <= codexReplyLimit {
		return Result{Reply: reply}, nil
	}
	if additionalContext(memory) != "" {
		reduced, required, ok := reduceRecall(memory)
		if !ok {
			fmt.Fprintln(diagnostic, "Cairn hook: the reply is over 12,000 bytes and the recall could not be reduced")
			return refuseRequiredContext(event, diagnostic)
		}
		if reply = merge(harness, coordination, reduced); encodedLen(reply) <= codexReplyLimit {
			fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
			return Result{Reply: reply}, nil
		}
		if required {
			return refuseRequiredContext(event, diagnostic)
		}
		fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
		if reply = merge(harness, coordination, nil); encodedLen(reply) <= codexReplyLimit {
			return Result{Reply: reply}, nil
		}
	}
	// The checked coordination launcher refuses Codex output over the limit
	// itself, so this is not expected; inbox text is still never cut.
	fmt.Fprintln(diagnostic, "Cairn hook: the inbox reply is over 12,000 bytes; it is returned whole")
	return Result{Reply: reply}, nil
}

// encodedLen is the size Codex measures: the encoded reply.
func encodedLen(reply map[string]any) int {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(reply); err != nil {
		return codexReplyLimit + 1
	}
	return len(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

// optionalRecallFields are the recall view members that carry candidates
// rather than required notes: the index entries, the candidate bodies an
// agent_tools view supplies, and the expanded index bodies of the ambient
// view.
var optionalRecallFields = map[string]string{"index": "[]", "candidate_bodies": "[]", "expanded": ""}

// reduceRecall rewrites a recall reply without its optional candidates and
// reports whether what remains is required: a selected note, or a block after
// the view that restores earlier context. The recall text is the launcher's
// guidance, one JSON view that starts with {"selected": and any blocks after
// it, which are kept. A nil reply means nothing remains. ok is false when the
// text has no view it can read.
func reduceRecall(memory map[string]any) (reduced map[string]any, required, ok bool) {
	text := additionalContext(memory)
	start := strings.Index(text, `{"selected":`)
	if start < 0 {
		return nil, false, false
	}
	decoder := json.NewDecoder(strings.NewReader(text[start:]))
	decoder.UseNumber()
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false, false
	}
	var view strings.Builder
	view.WriteByte('{')
	for decoder.More() {
		token, err := decoder.Token()
		key, isKey := token.(string)
		var member json.RawMessage
		if err != nil || !isKey || decoder.Decode(&member) != nil {
			return nil, false, false
		}
		if key == "selected" {
			var selected []json.RawMessage
			if json.Unmarshal(member, &selected) != nil {
				return nil, false, false
			}
			required = len(selected) > 0
		}
		if replacement, optional := optionalRecallFields[key]; optional {
			if replacement == "" {
				continue
			}
			member = json.RawMessage(replacement)
		}
		if view.Len() > 1 {
			view.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		view.Write(name)
		view.WriteByte(':')
		view.Write(member)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false, false
	}
	view.WriteByte('}')
	end := start + int(decoder.InputOffset())
	specific := map[string]any{}
	if prior, ok := memory["hookSpecificOutput"].(map[string]any); ok {
		for k, v := range prior {
			specific[k] = v
		}
	}
	required = required || strings.TrimSpace(text[end:]) != ""
	if !required && strings.HasPrefix(text, ambientGuidance) {
		// The ambient launcher renders nothing when it selects nothing.
		return nil, false, true
	}
	specific["additionalContext"] = text[:start] + view.String() + text[end:]
	return map[string]any{"hookSpecificOutput": specific}, required, true
}

// refuseRequiredContext blocks the event as the memory launcher does when
// required context is missing: exit status 2 with the reason on stderr at a
// prompt, and a continue:false reply elsewhere.
func refuseRequiredContext(event string, diagnostic io.Writer) (Result, []byte) {
	fmt.Fprintln(diagnostic, "Cairn lifecycle diagnostic: phase=handle error_class=RequiredContextRefused")
	if event == "UserPromptSubmit" {
		fmt.Fprintln(diagnostic, codexRequiredRefusal)
		return Result{Reply: map[string]any{}}, []byte{}
	}
	return Result{Reply: map[string]any{"continue": false, "stopReason": codexRequiredRefusal}}, nil
}
