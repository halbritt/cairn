package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

// What a session was asked. A session that reports no task text still has a
// prompt: the owner typed one, or another agent sent one. The owner allowed
// the page to show its first line (docs/swarm-view.md, decision 0025).
//
// Claude Code, Codex and Antigravity each keep a history file of the prompts
// typed into them, one JSON record per line, with the client's own session
// ID. The reader takes from the end of such a file, for each live session,
// the first line of the newest record and its time. It reads no transcript.
//
// An Antigravity conversation that another agent started has no typed prompt.
// For such a session the reader takes how the conversation began from its
// conversation store: the first line of the agent message that started it,
// and which conversation sent it (swarm_prompt_agy.go).
//
// The line goes to the page in the observation answer. The server reads the
// files only while a page is open, keeps the lines only in its own memory, and
// drops them when the last page has gone. It writes a line to no store, log
// or event. Text that looks like a credential is not given (swarmPromptMask).
const (
	// The end of a history file that one reading takes. On this host that is
	// more than a month of prompts for each client.
	swarmPromptMaxTail = 4 << 20
	// A line is cut after this many characters.
	swarmPromptRunes = 240
	// A line is cleaned, and searched for what looks like a credential, up to
	// this many characters.
	swarmPromptScan = 2048
	// A history file that changes during a reading is read again.
	swarmPromptAttempts = 3
	// Antigravity rewrites its history file in place: for a moment the file
	// is empty, then it holds a part. A reading of that file counts only when
	// the file has been at rest for this long.
	swarmPromptRest    = 2 * time.Second
	swarmPromptHistory = "history.jsonl"
	// What stands in the place of text that looks like a credential.
	swarmPromptHidden = "[hidden]"

	// The two kinds of line, and where the second one is read.
	swarmPromptTyped        = "typed"
	swarmPromptAgentMessage = "agent message"
	swarmPromptAgyStore     = "agy conversation store"
)

// swarmPromptLine is the first line of one prompt.
type swarmPromptLine struct {
	Text string `json:"text"`
	// At is absent for an agent message whose step holds no time that the
	// reader can decode.
	At time.Time `json:"at,omitzero"`
	// More is set when the prompt goes on after the text.
	More bool `json:"more,omitempty"`
}

type swarmPrompt struct {
	swarmPromptLine
	Kind string `json:"kind"`
	// From is the agent whose message started the conversation, when the
	// kind is an agent message and that agent is a live session of this host.
	From   string `json:"from,omitempty"`
	Source string `json:"source"`
}

type swarmPromptObservation struct {
	ObservedAt time.Time              `json:"observed_at"`
	Status     string                 `json:"status"`
	Error      string                 `json:"error,omitempty"`
	Sessions   int                    `json:"sessions"`
	Prompts    map[string]swarmPrompt `json:"prompts"`
	Unknown    map[string]string      `json:"unknown"`
}

type swarmPromptReader func(ctx context.Context) swarmPromptObservation

const (
	swarmPromptNone      = "No typed prompt in the client's prompt history"
	swarmPromptNoHistory = "The client has no prompt history file"
	swarmPromptNoHarness = "Harness keeps no prompt history that this reader reads"
	// Hermes (<home>/.hermes_history, prompt_toolkit's file history) and
	// OpenCode (<state>/prompt-history.jsonl) keep one typed-prompt history
	// for all their sessions, and no record names a session. A line matched
	// by time, directory or newest record could be another session's, so
	// none is shown (source check of CAIRN-907, 2026-12-18).
	swarmPromptNoHermes   = "Hermes keeps one prompt history for all its sessions with no session ID, so no typed line can be tied to this session"
	swarmPromptNoOpenCode = "OpenCode keeps one prompt history for all its sessions with no session ID, so no typed line can be tied to this session"
	swarmPromptNoHome     = "Session does not name its client's directory"
	swarmPromptUnopened   = "Prompt history could not be opened read-only"
	swarmPromptNotOwned   = "Prompt history is not a regular file of this user"
	swarmPromptUnread     = "Prompt history could not be read"
	swarmPromptUnsettled  = "Prompt history changed while it was read"
	swarmPromptCanceled   = "Prompt read canceled"
	swarmPromptReadFailed = "Prompt reader failed on this history file"
)

// swarmPromptHistoryFile is one client's history file and the live sessions
// that it should hold.
type swarmPromptHistoryFile struct {
	home, harness string
}

type cachedSwarmPrompts struct {
	stamp    swarmTranscriptStamp
	searched map[string]bool
	found    map[string]swarmPrompt
}

// covers says whether a reading is of this state of the file and looked for
// every wanted session.
func (cached *cachedSwarmPrompts) covers(stamp swarmTranscriptStamp, wanted map[string]bool) bool {
	if cached == nil || cached.stamp != stamp {
		return false
	}
	for id := range wanted {
		if !cached.searched[id] {
			return false
		}
	}
	return true
}

// only gives the reading without the sessions that are not wanted any more,
// so that the line of a session that has ended is not kept.
func (cached *cachedSwarmPrompts) only(wanted map[string]bool) *cachedSwarmPrompts {
	kept := &cachedSwarmPrompts{stamp: cached.stamp, searched: make(map[string]bool), found: make(map[string]swarmPrompt)}
	for id := range wanted {
		if cached.searched[id] {
			kept.searched[id] = true
		}
		if prompt, ok := cached.found[id]; ok {
			kept.found[id] = prompt
		}
	}
	return kept
}

// swarmPromptHistories reads the prompt lines of the live sessions. It keeps
// what the last reading gave, so that a file that did not change is not
// decoded again, and it forgets that when the last page has gone.
type swarmPromptHistories struct {
	bindingsDir, procRoot string
	access                swarmTranscriptAccess
	// gate lets one observation run at a time and guards what is kept.
	gate   chan struct{}
	cache  map[swarmPromptHistoryFile]*cachedSwarmPrompts
	starts map[swarmTranscriptStamp]cachedSwarmAgyStart
}

func newSwarmPromptHistories(bindingsDir, procRoot string, access swarmTranscriptAccess) *swarmPromptHistories {
	if procRoot == "" {
		procRoot = "/proc"
	}
	return &swarmPromptHistories{
		bindingsDir: bindingsDir, procRoot: procRoot, access: access, gate: make(chan struct{}, 1),
		cache: make(map[swarmPromptHistoryFile]*cachedSwarmPrompts), starts: make(map[swarmTranscriptStamp]cachedSwarmAgyStart),
	}
}

func newPromptHistoryReader(bindingsDir, procRoot string) swarmPromptReader {
	return promptHistoryReader(bindingsDir, procRoot, swarmTranscriptAccess{
		open: openSwarmTranscript,
		stat: (*os.File).Stat,
	})
}

func promptHistoryReader(bindingsDir, procRoot string, access swarmTranscriptAccess) swarmPromptReader {
	return newSwarmPromptHistories(bindingsDir, procRoot, access).observe
}

// forget drops every line that the reader keeps. The loop calls it when the
// last page has gone. It waits for an observation that is still on its way.
func (histories *swarmPromptHistories) forget() {
	histories.gate <- struct{}{}
	histories.cache = make(map[swarmPromptHistoryFile]*cachedSwarmPrompts)
	histories.starts = make(map[swarmTranscriptStamp]cachedSwarmAgyStart)
	<-histories.gate
}

// swarmNoPromptReader stands in when prompt lines are not configured.
func swarmNoPromptReader(ctx context.Context) swarmPromptObservation {
	return swarmPromptObservation{ObservedAt: time.Now(), Status: "unavailable", Error: "no prompt reader is configured", Prompts: map[string]swarmPrompt{}, Unknown: map[string]string{}}
}

func (histories *swarmPromptHistories) observe(ctx context.Context) swarmPromptObservation {
	observation := swarmPromptObservation{
		ObservedAt: time.Now().UTC(), Status: "unavailable",
		Prompts: make(map[string]swarmPrompt), Unknown: make(map[string]string),
	}
	select {
	case histories.gate <- struct{}{}:
		defer func() { <-histories.gate }()
	case <-ctx.Done():
		observation.Error = ctx.Err().Error()
		return observation
	}
	scan, err := swarmHerdrSessions(ctx, histories.bindingsDir, histories.procRoot)
	observation.Sessions = len(scan.sessions)
	if err != nil {
		observation.Error = err.Error()
		return observation
	}
	// The agents of each history file, by the client's session ID.
	files := make(map[swarmPromptHistoryFile]map[string][]string)
	var order []swarmPromptHistoryFile
	for _, session := range scan.sessions {
		file, reason := findSwarmPromptHistory(session)
		if reason != "" {
			observation.Unknown[session.AgentID] = reason
			continue
		}
		if files[file] == nil {
			files[file] = make(map[string][]string)
			order = append(order, file)
		}
		files[file][session.NativeSessionID] = append(files[file][session.NativeSessionID], session.AgentID)
	}
	// The cache saves decoding a history file that did not change. Every
	// observation opens the file and compares what it opened.
	next := make(map[swarmPromptHistoryFile]*cachedSwarmPrompts)
	for _, file := range order {
		agents := files[file]
		wanted := make(map[string]bool, len(agents))
		for id := range agents {
			wanted[id] = true
		}
		// A reading can come with a reason: the lines of the last reading at
		// rest, and why the sessions without one have none.
		read, reason := file.readContained(ctx, histories.access, wanted, histories.cache[file])
		if read != nil {
			next[file] = read
		}
		if reason == "" {
			reason = swarmPromptNone
		}
		for id, list := range agents {
			for _, agent := range list {
				if read != nil && read.found[id].Text != "" {
					observation.Prompts[agent] = read.found[id]
				} else {
					observation.Unknown[agent] = reason
				}
			}
		}
	}
	histories.cache = next
	histories.starts = observeSwarmAgyStarts(ctx, histories.access, scan.sessions, histories.starts, &observation)
	observation.Status = "ok"
	return observation
}

// observeSwarmAgyStarts gives each Antigravity session that has no typed
// prompt the agent message that started its conversation, when one did. It
// returns what the next observation may reuse.
func observeSwarmAgyStarts(ctx context.Context, access swarmTranscriptAccess, sessions []swarmLocalSession,
	kept map[swarmTranscriptStamp]cachedSwarmAgyStart, observation *swarmPromptObservation) map[swarmTranscriptStamp]cachedSwarmAgyStart {
	// The sender of an agent message is a conversation. It is named on the
	// page when that conversation is a live session too.
	agents := make(map[string]string)
	for _, session := range sessions {
		if session.Harness == swarmHarnessAgy {
			agents[session.NativeSessionID] = session.AgentID
		}
	}
	next := make(map[swarmTranscriptStamp]cachedSwarmAgyStart)
	for _, session := range sessions {
		if session.Harness != swarmHarnessAgy {
			continue
		}
		if _, typed := observation.Prompts[session.AgentID]; typed {
			continue
		}
		home, _, err := swarmAgyStorePath(session)
		if err != nil {
			continue
		}
		store := swarmWindowFile{home: home, directory: "conversations", relative: session.NativeSessionID + ".db", harness: swarmHarnessAgy}
		start, found, reason := store.startAgy(ctx, access, kept, next)
		switch {
		case found:
			// The same cleaning and the same limit as for a typed prompt.
			line, more := swarmPromptFirstLine(start.Line)
			observation.Prompts[session.AgentID] = swarmPrompt{
				swarmPromptLine: swarmPromptLine{Text: line, At: start.At, More: more || start.More},
				Kind:            swarmPromptAgentMessage, From: agents[start.Sender], Source: swarmPromptAgyStore,
			}
			delete(observation.Unknown, session.AgentID)
		case reason != "" && observation.Unknown[session.AgentID] == swarmPromptNone:
			// The history holds no prompt of this session, and the store
			// could not say how the conversation began.
			observation.Unknown[session.AgentID] = reason
		}
	}
	return next
}

// findSwarmPromptHistory names the history file of a session's client.
func findSwarmPromptHistory(session swarmLocalSession) (swarmPromptHistoryFile, string) {
	switch session.Harness {
	case wake.HarnessClaude, wake.HarnessCodex:
		if !strings.HasPrefix(session.ConfigHome, "/") {
			return swarmPromptHistoryFile{}, swarmPromptNoHome
		}
		return swarmPromptHistoryFile{home: session.ConfigHome, harness: session.Harness}, ""
	case swarmHarnessAgy:
		home, _, err := swarmAgyStorePath(session)
		if err != nil {
			return swarmPromptHistoryFile{}, swarmPromptNoHome
		}
		return swarmPromptHistoryFile{home: home, harness: session.Harness}, ""
	case wake.HarnessHermes:
		return swarmPromptHistoryFile{}, swarmPromptNoHermes
	case wake.HarnessOpenCode:
		return swarmPromptHistoryFile{}, swarmPromptNoOpenCode
	default:
		return swarmPromptHistoryFile{}, swarmPromptNoHarness
	}
}

func (file swarmPromptHistoryFile) source() string {
	switch file.harness {
	case wake.HarnessClaude:
		return "claude prompt history"
	case wake.HarnessCodex:
		return "codex prompt history"
	default:
		return "agy prompt history"
	}
}

// readContained keeps a defect in the reader from stopping the server, as
// measureContained does for the window readers. Only a fault that the Go
// runtime raised is named: its text holds indexes and lengths, never file
// content.
func (file swarmPromptHistoryFile) readContained(ctx context.Context, access swarmTranscriptAccess, wanted map[string]bool, cached *cachedSwarmPrompts) (read *cachedSwarmPrompts, reason string) {
	defer func() {
		failure := recover()
		if failure == nil {
			return
		}
		read, reason = nil, swarmPromptReadFailed
		if fault, ok := failure.(runtime.Error); ok {
			reason += " (" + fault.Error() + ")"
		}
	}()
	return file.read(ctx, access, wanted, cached)
}

func (file swarmPromptHistoryFile) read(ctx context.Context, access swarmTranscriptAccess, wanted map[string]bool, cached *cachedSwarmPrompts) (*cachedSwarmPrompts, string) {
	// The same opening as a transcript: inside the client's directory,
	// read-only, no link followed, a regular file of this user.
	location := swarmWindowFile{home: file.home, directory: ".", relative: swarmPromptHistory, harness: file.harness}
	root, reason := location.openRoot()
	if reason != "" {
		return nil, swarmPromptUnopened
	}
	defer root.Close()
	if ctx.Err() != nil {
		return nil, swarmPromptCanceled
	}
	f, err := access.open(root, location.relative)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, swarmPromptNoHistory
		}
		return nil, swarmPromptUnopened
	}
	defer f.Close()
	var input io.ReaderAt = f
	if access.reader != nil {
		input = access.reader(f)
	}
	// A client appends to its history, and Antigravity rewrites its own in
	// place. A reading counts when the file is the same after it as before
	// it, and, for a file that is rewritten, when it has been at rest.
	now := time.Now
	if access.now != nil {
		now = access.now
	}
	why := swarmPromptUnsettled
	for attempt := 0; attempt < swarmPromptAttempts; attempt++ {
		opened, err := access.stat(f)
		if err != nil {
			return nil, swarmPromptNotOwned
		}
		stamp, owned := location.stamped(opened)
		if !owned {
			return nil, swarmPromptNotOwned
		}
		if cached.covers(stamp, wanted) {
			return cached.only(wanted), ""
		}
		if file.harness == swarmHarnessAgy && now().Sub(stamp.modified) < swarmPromptRest {
			// Reading it again at once would find it no more at rest.
			why = swarmPromptUnsettled
			break
		}
		found, err := readSwarmPromptTail(input, stamp.size, file, wanted)
		if ctx.Err() != nil {
			return nil, swarmPromptCanceled
		}
		if err != nil {
			// A file that became shorter ends the read early. Look again.
			why = swarmPromptUnread
			continue
		}
		after, err := access.stat(f)
		if err != nil {
			return nil, swarmPromptNotOwned
		}
		if same, _ := location.stamped(after); same == stamp {
			return &cachedSwarmPrompts{stamp: stamp, searched: wanted, found: found}, ""
		}
		why = swarmPromptUnsettled
	}
	// No reading of the file at rest. A reading taken while a client wrote
	// can hold a part of the file, so it is not used. What the last reading
	// at rest gave still stands, and the next observation reads again.
	if cached != nil {
		return cached.only(wanted), why
	}
	return nil, why
}

// swarmPromptID is the first decoding of a record: only whose it is.
type swarmPromptID struct {
	SessionID      string `json:"sessionId"`      // Claude Code
	ConversationID string `json:"conversationId"` // Antigravity
	CodexSession   string `json:"session_id"`     // Codex
}

func (id swarmPromptID) of(harness string) string {
	switch harness {
	case wake.HarnessClaude:
		return id.SessionID
	case wake.HarnessCodex:
		return id.CodexSession
	default:
		return id.ConversationID
	}
}

// swarmPromptRecord is the text and the time of a record. Claude Code and
// Antigravity write "display" and "timestamp" in milliseconds; Codex writes
// "text" and "ts" in seconds.
type swarmPromptRecord struct {
	Display   *string  `json:"display"`
	Timestamp *float64 `json:"timestamp"`
	Text      *string  `json:"text"`
	TS        *float64 `json:"ts"`
}

func (record swarmPromptRecord) typed(harness string) (text string, at time.Time, ok bool) {
	// Up to the year 3000; a larger number is not a time of this record.
	const lastSecond = 32503680000
	if harness == wake.HarnessCodex {
		if record.Text == nil || record.TS == nil || *record.TS < 0 || *record.TS > lastSecond {
			return "", time.Time{}, false
		}
		return *record.Text, time.Unix(int64(*record.TS), 0).UTC(), true
	}
	if record.Display == nil || record.Timestamp == nil || *record.Timestamp < 0 || *record.Timestamp > lastSecond*1000 {
		return "", time.Time{}, false
	}
	return *record.Display, time.UnixMilli(int64(*record.Timestamp)).UTC(), true
}

// swarmPromptEntry is the first line of one record, cleaned. What looks like
// a credential is hidden only in the lines that are given, because searching
// every record of a long history costs seconds.
type swarmPromptEntry struct {
	cleaned string
	at      time.Time
	more    bool
}

func (entry swarmPromptEntry) line() swarmPromptLine {
	text, cut := swarmPromptFinish(entry.cleaned)
	return swarmPromptLine{Text: text, At: entry.at, More: entry.more || cut}
}

// readSwarmPromptTail decodes the end of a history file. It gives, for each
// wanted session, the newest prompt line. The text of a record of any other
// session is not decoded.
func readSwarmPromptTail(input io.ReaderAt, size int64, file swarmPromptHistoryFile, wanted map[string]bool) (map[string]swarmPrompt, error) {
	tail := make([]byte, min(size, swarmPromptMaxTail))
	base := size - int64(len(tail))
	if len(tail) > 0 {
		if _, err := input.ReadAt(tail, base); err != nil {
			return nil, err
		}
	}
	// A tail that begins inside a record needs no care: the rest of that
	// record is not a JSON object, so it is passed over like any damaged line.
	newest := make(map[string]swarmPromptEntry)
	for len(tail) > 0 {
		line := tail
		if end := bytes.IndexByte(tail, '\n'); end >= 0 {
			line, tail = tail[:end], tail[end+1:]
		} else {
			tail = nil
		}
		var whose swarmPromptID
		if len(line) == 0 || json.Unmarshal(line, &whose) != nil {
			continue
		}
		id := whose.of(file.harness)
		if !wanted[id] {
			continue
		}
		var record swarmPromptRecord
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		text, at, ok := record.typed(file.harness)
		if !ok {
			continue
		}
		first, more := swarmPromptFirstClean(text)
		if first == "" || swarmPromptBareCommand.MatchString(first) {
			continue
		}
		// A later record of the same time is the newer one.
		if current, seen := newest[id]; !seen || !at.Before(current.at) {
			newest[id] = swarmPromptEntry{cleaned: first, at: at, more: more}
		}
	}
	found := make(map[string]swarmPrompt, len(newest))
	for id, entry := range newest {
		found[id] = swarmPrompt{swarmPromptLine: entry.line(), Kind: swarmPromptTyped, Source: file.source()}
	}
	return found, nil
}

// A slash command with no argument ("/compact") says nothing about the work.
var swarmPromptBareCommand = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9:_.-]*$`)

// A line ends at each character that ends a line in Unicode text: line feed,
// carriage return, vertical tab, form feed, next line, line separator and
// paragraph separator.
const swarmPromptLineEnds = "\n\r\v\f\u0085\u2028\u2029"

// swarmPromptFirstLine gives the first line of a prompt that puts something
// on the page, as plain text: no control and no format character (an escape
// sequence, a direction override), one space for a run of white space,
// nothing that looks like a credential, and at most swarmPromptRunes
// characters. more is set when the prompt goes on after what is given.
func swarmPromptFirstLine(text string) (line string, more bool) {
	cleaned, more := swarmPromptFirstClean(text)
	if cleaned == "" {
		return "", false
	}
	line, cut := swarmPromptFinish(cleaned)
	return line, more || cut
}

// swarmPromptFirstClean gives that line cleaned, before credentials are
// hidden and before the cut. more is set when the prompt goes on after it.
func swarmPromptFirstClean(text string) (cleaned string, more bool) {
	rest := text
	for cleaned == "" && rest != "" {
		raw := rest
		if end := strings.IndexAny(rest, swarmPromptLineEnds); end >= 0 {
			_, size := utf8.DecodeRuneInString(rest[end:])
			raw, rest = rest[:end], rest[end+size:]
		} else {
			rest = ""
		}
		cleaned, more = swarmPromptPlain(raw)
	}
	if cleaned == "" {
		return "", false
	}
	return cleaned, more || strings.IndexFunc(rest, swarmPromptInk) >= 0
}

// swarmPromptInk says whether a character puts something on the page. White
// space, a mark that only combines with another character, and the letters
// and symbols that are drawn as a blank do not.
func swarmPromptInk(r rune) bool {
	switch r {
	case utf8.RuneError, '\u115f', '\u1160', '\u2800', '\u3164', '\uffa0', '\ufffc':
		return false
	}
	return unicode.IsPrint(r) && !unicode.IsSpace(r) && !unicode.IsMark(r)
}

// swarmPromptPlain cleans one line, up to swarmPromptScan characters. It
// gives nothing for a line that puts nothing on the page. cut is set when
// the line was longer than what is given.
func swarmPromptPlain(raw string) (cleaned string, cut bool) {
	var text strings.Builder
	runes, space, inked := 0, false, false
	for _, r := range raw {
		if unicode.IsSpace(r) {
			space = runes > 0
			continue
		}
		// IsPrint is false for control, format, private-use and unassigned
		// characters. The replacement character stands for bytes that were
		// not text.
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			continue
		}
		if runes >= swarmPromptScan {
			cut = true
			break
		}
		if space {
			text.WriteByte(' ')
			runes++
			space = false
		}
		text.WriteRune(r)
		runes++
		inked = inked || swarmPromptInk(r)
	}
	if !inked {
		return "", false
	}
	cleaned = text.String()
	if cut {
		// The limit can fall inside a credential. A piece of one is too short
		// to be known as one, so every character at the end that a credential
		// can hold goes.
		cleaned = strings.TrimRight(strings.TrimRightFunc(cleaned, swarmPromptTokenPart), " ")
	}
	return cleaned, cut
}

// swarmPromptTokenPart says whether a character can stand inside a credential:
// an ASCII letter or digit, or one of the marks that keys, tokens and
// addresses use.
func swarmPromptTokenPart(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("+/=_-.~:@%", r))
}

// swarmPromptFinish hides what looks like a credential in a cleaned line and
// then cuts the line. Cut first, the start of a credential could stay on the
// page.
func swarmPromptFinish(cleaned string) (line string, cut bool) {
	line = swarmPromptMask(cleaned)
	end, count := 0, 0
	for end < len(line) && count < swarmPromptRunes {
		_, size := utf8.DecodeRuneInString(line[end:])
		end, count = end+size, count+1
	}
	if end < len(line) {
		line, cut = strings.TrimRight(line[:end], " "), true
	}
	return line, cut
}

// A prompt can hold a credential: a token that the owner pasted, or a command
// line with a password. What looks like one is not given to the page. This is
// a guard and not a proof; a secret in another shape passes.
var (
	// The fixed beginnings of service tokens, and a private key.
	swarmPromptKnownSecret = regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}|\bgh[pousr]_[A-Za-z0-9]{16,}|\bgithub_pat_[A-Za-z0-9_]{16,}|\bglpat-[A-Za-z0-9_-]{16,}|\bxox[abposr]-[A-Za-z0-9-]{10,}|\bAKIA[0-9A-Z]{16}\b|\bAIza[0-9A-Za-z_-]{20,}|\bya29\.[A-Za-z0-9._-]{16,}|\b[0-9]{8,10}:[A-Za-z0-9_-]{30,}|\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*|-----BEGIN [A-Z ]*PRIVATE KEY-----.*`)
	// A value after a name: DB_PASSWORD=..., "token": ..., api_key = ...
	// A long name can be a part of a longer one (PGPASSWORD, access_token).
	// The short names "pw" and "key" must begin a name or follow an
	// underscore or a hyphen in it, so that "monkey=1" stays.
	swarmPromptNamedSecret = regexp.MustCompile(`(?i)((?:[A-Za-z0-9_]*(?:password|passwd|passphrase|pwd|secret|token|credentials?|apikey)|(?:\b|_)(?:pw|(?:[A-Za-z0-9]+[_-])*key))(?:_[A-Za-z0-9_]*)?["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;]+)`)
	// The value of a flag: --password x, --token=x, -key x. The dash begins
	// a word, so "two-pass" and "public-key" stay.
	swarmPromptFlagSecret = regexp.MustCompile(`(?i)((?:^|\s)--?(?:pass(?:word|phrase)?|pw|token|secret|auth|key|api[_-]?key)(?:=|\s+))\S+`)
	// Authorization: Basic x (with one of the known schemes), and Bearer x
	// anywhere.
	swarmPromptAuthSecret = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*(?:basic|bearer|token|digest)\s+)\S+|(\bbearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	// The password of -u user:password and --user user:password. A value of
	// digits alone is a group number.
	swarmPromptUserSecret = regexp.MustCompile(`(\s(?:-u|--user)\s+[^\s:]+:)\S*[A-Za-z]\S*`)
	// The password of an address, scheme://user:password@host, and a long
	// name in the place of the user, which is a token.
	swarmPromptAddressSecret = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]+:)[^/\s]+@|([A-Za-z][A-Za-z0-9+.-]*://)[^/\s:@]{16,}@`)
	// An unbroken run of 20 or more letters and digits with at least two of
	// each: a key or a hash. Any other character ends a run, so an
	// identifier in parts (a UUID, a branch name, name=value) stays.
	swarmPromptLongToken = regexp.MustCompile(`[A-Za-z0-9]{20,}`)
	// A run of 32 or more base64 characters with a "+" in it, two digits,
	// two capitals and two small letters: a key in that alphabet. A path has
	// slashes and no plus sign.
	swarmPromptLongBase64 = regexp.MustCompile(`[A-Za-z0-9+/]{32,}`)
)

func swarmPromptMask(line string) string {
	return swarmPromptLongToken.ReplaceAllStringFunc(swarmPromptMaskCredentials(line), func(run string) string {
		if swarmPromptTokenLike(run) {
			return swarmPromptHidden
		}
		return run
	})
}

func swarmPromptTokenLike(run string) bool {
	digits, upper, lower := swarmPromptCount(run)
	return digits >= 2 && upper+lower >= 2
}

// Keep the credential and base64 checks independent of the generic long-token rule.
func swarmPromptMaskCredentials(line string) string {
	line = swarmPromptKnownSecret.ReplaceAllString(line, swarmPromptHidden)
	line = swarmPromptNamedSecret.ReplaceAllString(line, "${1}"+swarmPromptHidden)
	line = swarmPromptFlagSecret.ReplaceAllString(line, "${1}"+swarmPromptHidden)
	line = swarmPromptAuthSecret.ReplaceAllString(line, "${1}${2}"+swarmPromptHidden)
	line = swarmPromptUserSecret.ReplaceAllString(line, "${1}"+swarmPromptHidden)
	line = swarmPromptAddressSecret.ReplaceAllString(line, "${1}${2}"+swarmPromptHidden+"@")
	return swarmPromptLongBase64.ReplaceAllStringFunc(line, func(run string) string {
		digits, upper, lower := swarmPromptCount(run)
		if strings.Contains(run, "+") && digits >= 2 && upper >= 2 && lower >= 2 {
			return swarmPromptHidden
		}
		return run
	})
}

// swarmPromptCount counts the digits and the letters of each case in a run
// of ASCII characters.
func swarmPromptCount(run string) (digits, upper, lower int) {
	for _, r := range run {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'A' && r <= 'Z':
			upper++
		case r >= 'a' && r <= 'z':
			lower++
		}
	}
	return digits, upper, lower
}
