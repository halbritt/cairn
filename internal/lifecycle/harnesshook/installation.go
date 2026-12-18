package harnesshook

import (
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
	// codexInboxRoom is the part of a Codex reply that required recall
	// leaves for inbox text before inbox handling may claim an item: the
	// room a bound generation's 9,500-byte recall leaves.
	codexInboxRoom = 2500
	// codexRecallWithheld replaces required recall that a claimed inbox item
	// left no room for.
	codexRecallWithheld = "Cairn: this turn's required recall did not fit beside an inbox item in one reply and was withheld. Search Cairn memory for the current required notes before acting on this turn."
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
	// The OpenCode package (integrations/opencode/plugin.js) sends one call
	// per event; openCodeInputs gives each launcher what the staged plugin
	// sent it.
	installation.HarnessOpenCode: {
		"SessionStart":       {recall: true},
		"UserPromptSubmit":   {recall: true},
		"PostToolUse":        {inbox: 2, recall: true},
		"PostToolUseFailure": {inbox: 2, recall: true},
		"TurnStart":          {inbox: 15, recall: true},
		"TurnEnd":            {inbox: 15},
		"PreCompact":         {capture: true},
		"Stop":               {capture: true},
		"SessionEnd":         {inbox: 2},
	},
	// The Hermes memory provider sends the recall, tool and capture events
	// (its session-end capture as PreCompact); the coordination plugin sends
	// TurnStart, TurnEnd, ProviderObservation and SessionEnd. The plugin has
	// always stopped a turn end after 2 seconds, so it gets the 2-second
	// launcher.
	installation.HarnessHermes: {
		"SessionStart":        {recall: true},
		"UserPromptSubmit":    {recall: true},
		"PostToolUse":         {recall: true},
		"PostToolUseFailure":  {recall: true},
		"TurnStart":           {inbox: 15},
		"TurnEnd":             {inbox: 2},
		"ProviderObservation": {inbox: 15},
		"PreCompact":          {capture: true},
		"SessionEnd":          {inbox: 2},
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
	if gen.Bound && rec.Roles.Inbox && !rec.Roles.Recall {
		return v, fmt.Errorf("installation %s: recall is off, but its bound generation recalls notes whenever it delivers an inbox item, so its hooks stay off; run 'cairn plugin undo %s' and then 'cairn plugin install %s' to install it again with recall on", rec.ID, rec.Harness, rec.Harness)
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
//  2. Capture events reach handOffCapture.
//  3. Recall runs first, as on the staged route, and inbox handling keeps
//     its whole time after it. Whatever ends the event without inbox text
//     is decided before inbox handling can claim an item: a recall that
//     blocks the event, and a Codex recall too large for the reply. On a
//     bound generation the memory launcher answers {} to a wake that
//     coordination recalls for, so one delivery is granted once.
//  4. Inbox handling runs from the record's generation.
//  5. The replies are joined, inbox first, and a Codex reply is fitted to
//     its limit without dropping or cutting the inbox text.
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

	memEvent, memInput, coordInput := hookInputs(rec.Harness, opts.Event, spec, event, raw, diagnostic)
	memHook, hasMem := installationRecallHook(rec, memEvent, spec, memInput)
	var coordHook Hook
	hasCoord := false
	if coordInput != nil {
		coordHook, hasCoord = installationInboxHook(rec, opts.Event, spec, diagnostic)
	}

	var coordination, memory map[string]any
	if hasMem {
		reserve := replyMargin
		if hasCoord {
			reserve += rowLimit(coordHook)
		}
		reply, block, err := runHook(ctx, opts.Harness, memHook, memInput, deadline.Add(-reserve), true, diagnostic)
		switch {
		case block != nil && rec.Harness == installation.HarnessOpenCode:
			// The staged OpenCode plugin ran each launcher on its own and
			// ignored a refusal; the turn start still runs.
			fmt.Fprintln(diagnostic, "Cairn hook: recall refused this event; it continues without recall")
		case block != nil:
			return empty, block
		case err != nil:
			fmt.Fprintf(diagnostic, "Cairn hook: memory: %v\n", err)
		default:
			memory = reply
		}
	}
	if rec.Harness == installation.HarnessCodex {
		var refuse bool
		if memory, hasCoord, refuse = fitCodexRecall(memory, hasCoord, diagnostic); refuse {
			return refuseRequiredContext(opts.Event, diagnostic)
		}
	}
	if hasCoord {
		reply, block, err := runHook(ctx, opts.Harness, coordHook, coordInput, deadline.Add(-replyMargin), true, diagnostic)
		if block != nil {
			return empty, block
		}
		if err != nil {
			fmt.Fprintf(diagnostic, "Cairn hook: inbox handling: %v\n", err)
		}
		coordination = reply
	}
	return fitReply(opts.Harness, opts.Event, coordination, memory, diagnostic)
}

// hookInputs returns the memory launcher's event name and input and the
// coordination launcher's input for event; a nil input skips that launcher.
// Muse and Antigravity recall reads the translated event, as on the staged
// route, and OpenCode's inputs come from openCodeInputs.
func hookInputs(harness installation.Harness, event string, spec installedEvent, payload map[string]any, raw []byte, diagnostic io.Writer) (memEvent string, memInput, coordInput []byte) {
	if harness == installation.HarnessOpenCode {
		return openCodeInputs(event, spec, payload, raw)
	}
	if spec.inbox != 0 {
		coordInput = raw
	}
	if !spec.recall {
		return "", nil, coordInput
	}
	p := plan{memoryRaw: raw, memoryEvent: event}
	if harness == installation.HarnessMuse || harness == installation.HarnessAgy {
		p = translate(string(harness), event, payload, raw)
	}
	input, err := p.memoryInput()
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: memory input: %v\n", err)
		return "", nil, coordInput
	}
	return p.memoryEventName(), input, coordInput
}

// openCodeInputs splits the OpenCode package's one call per event into the
// inputs that the staged plugin gave each launcher (plugin.js, cairn()):
//
//   - TurnStart: coordination gets the event without its "recall" field,
//     and memory gets that field's SessionStart or UserPromptSubmit recall.
//   - SessionStart and UserPromptSubmit: memory only.
//   - PostToolUse and PostToolUseFailure: memory gets a file observation or
//     a failure; with a turn_id, coordination gets the waiting-work cue
//     request that the staged plugin sent as PostToolUse.
//   - TurnEnd and SessionEnd: coordination only.
//
// Memory inputs never carry host_pid or turn_id, which the staged plugin
// sent to coordination only.
func openCodeInputs(event string, spec installedEvent, payload map[string]any, raw []byte) (memEvent string, memInput, coordInput []byte) {
	pick := func(from map[string]any, keys ...string) map[string]any {
		out := map[string]any{}
		for _, key := range keys {
			if v, ok := from[key]; ok {
				out[key] = v
			}
		}
		return out
	}
	without := func(keys ...string) map[string]any {
		out := map[string]any{}
		for k, v := range payload {
			out[k] = v
		}
		for _, key := range keys {
			delete(out, key)
		}
		return out
	}
	switch event {
	case "TurnStart":
		coordInput = encodeInput(without("recall"))
		recall, _ := payload["recall"].(map[string]any)
		if name, _ := recall["hook_event_name"].(string); name == "SessionStart" || name == "UserPromptSubmit" {
			input := pick(payload, "session_id", "cwd")
			for k, v := range recall {
				input[k] = v
			}
			memEvent, memInput = name, encodeInput(input)
		}
	case "SessionStart", "UserPromptSubmit":
		memEvent, memInput = event, encodeInput(without("host_pid", "turn_id"))
	case "PostToolUse", "PostToolUseFailure":
		if _, observed := payload["tool_name"]; observed || event == "PostToolUseFailure" {
			memEvent, memInput = event, encodeInput(without("host_pid", "turn_id"))
		}
		if turn, _ := payload["turn_id"].(string); turn != "" {
			cue := pick(payload, "session_id", "cwd", "host_pid", "turn_id")
			cue["hook_event_name"] = "PostToolUse"
			coordInput = encodeInput(cue)
		}
	default:
		if spec.inbox != 0 {
			coordInput = raw
		}
	}
	return memEvent, memInput, coordInput
}

// encodeInput encodes a launcher input; a payload decoded with UseNumber
// keeps its numbers exactly.
func encodeInput(input map[string]any) []byte {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	return raw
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

// installationRecallHook is the checked memory launcher for memEvent, or
// false when the installation does not recall, the event does not ask for
// it, or there is no input.
func installationRecallHook(rec installation.Record, memEvent string, spec installedEvent, input []byte) (Hook, bool) {
	if !spec.recall || !rec.Roles.Recall || rec.Generation.Launchers.Memory == nil || input == nil {
		return Hook{}, false
	}
	return Hook{Role: "memory", Event: memEvent, Argv: []string{rec.Generation.Launchers.Memory.Path}, Timeout: 13}, true
}

// handOffCapture is where note saving connects (CAIRN-1139): it is called
// for each capture event of an installation whose capture role is on, with
// the native payload. It starts nothing yet.
func handOffCapture(context.Context, installation.Record, string, []byte) {}

// fitCodexRecall decides, before inbox handling can claim an item, what a
// Codex reply carries. The recall alone must fit the reply: optional recall
// is reduced or dropped, and required recall that cannot fit refuses the
// event. When inbox handling follows, required recall must also leave
// codexInboxRoom; otherwise inbox handling waits for a later event and any
// item stays in the inbox. It returns the recall, whether inbox handling
// runs, and whether to refuse.
func fitCodexRecall(memory map[string]any, inbox bool, diagnostic io.Writer) (map[string]any, bool, bool) {
	if additionalContext(memory) == "" {
		return memory, inbox, false
	}
	room := codexReplyLimit
	if inbox {
		room -= codexInboxRoom
	}
	size := replyLen(merge("codex", nil, memory))
	if size <= room {
		return memory, inbox, false
	}
	reduced, required, ok := reduceRecall(memory)
	if !ok {
		reduced, required = memory, true
	}
	reducedSize := replyLen(merge("codex", nil, reduced))
	if reducedSize > codexReplyLimit {
		if required {
			fmt.Fprintln(diagnostic, "Cairn hook: the required recall alone is over 12,000 bytes")
			return nil, false, true
		}
		fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
		return nil, inbox, false
	}
	if size > codexReplyLimit {
		fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
		memory = reduced
	}
	if inbox && required && reducedSize > room {
		fmt.Fprintf(diagnostic, "Cairn hook: required recall leaves less than %d of the reply's 12,000 bytes; inbox handling waits for a later event and any item stays in the inbox\n", codexInboxRoom)
		inbox = false
	}
	return memory, inbox, false
}

// fitReply joins the replies, inbox first, and keeps a Codex reply within
// 12,000 bytes as written. Optional recall goes first: the recall is
// reduced to what the memory launcher renders when it has no room for
// candidates, then dropped. Inbox text is never cut: inbox handling may have
// claimed an item. Required recall that a claimed item leaves no room for is
// replaced by a short notice; without inbox text, the event is refused as
// the memory launcher refuses missing required context.
func fitReply(harness, event string, coordination, memory map[string]any, diagnostic io.Writer) (Result, []byte) {
	reply := merge(harness, coordination, memory)
	if harness != string(installation.HarnessCodex) || replyLen(reply) <= codexReplyLimit {
		return Result{Reply: reply}, nil
	}
	if additionalContext(memory) != "" {
		reduced, required, ok := reduceRecall(memory)
		if ok {
			if reply = merge(harness, coordination, reduced); replyLen(reply) <= codexReplyLimit {
				fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
				return Result{Reply: reply}, nil
			}
		} else {
			required = true
		}
		if required && len(coordination) == 0 {
			return refuseRequiredContext(event, diagnostic)
		}
		if required {
			fmt.Fprintln(diagnostic, "Cairn hook: the inbox text and the required recall do not fit one 12,000-byte reply; the inbox text is kept and the recall withheld")
			reply = merge(harness, coordination, withheldRecall(memory))
		} else {
			fmt.Fprintln(diagnostic, "Cairn hook: optional recall dropped to keep the reply within 12,000 bytes")
			reply = merge(harness, coordination, nil)
		}
		if replyLen(reply) <= codexReplyLimit {
			return Result{Reply: reply}, nil
		}
		reply = merge(harness, coordination, nil)
	}
	// The checked coordination launcher refuses Codex output over the limit
	// itself, so this is not expected; inbox text is still never cut.
	fmt.Fprintln(diagnostic, "Cairn hook: the inbox reply is over 12,000 bytes; it is returned whole")
	return Result{Reply: reply}, nil
}

// withheldRecall is a recall reply that says the required recall was
// withheld.
func withheldRecall(memory map[string]any) map[string]any {
	specific := map[string]any{"additionalContext": codexRecallWithheld}
	if prior, ok := memory["hookSpecificOutput"].(map[string]any); ok {
		if name, ok := prior["hookEventName"]; ok {
			specific["hookEventName"] = name
		}
	}
	return map[string]any{"hookSpecificOutput": specific}
}

// replyLen is the number of bytes the installation route writes for reply.
func replyLen(reply map[string]any) int {
	return len(encodeReply(reply, true))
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
		view.Write(appendJSONString(nil, key))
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
