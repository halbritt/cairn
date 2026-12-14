package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/jsontext"
	"github.com/halbritt/cairn/localapi"
)

const eventHelp = `Cairn agent events (authenticated API; no operator database access)
Usage: cairn agent OPERATION [flags]
Help does not read stdin or connect to the API.

Common flags: --profile NAME | --token-file FILE, --socket PATH, --repo COLLECTION
--profile selects ~/.local/share/cairn/event-profiles/NAME.token (or CAIRN_HOME).
Inbox identity is the authenticated principal. --agent only asserts that identity.
For session inboxes add --agent-id UUID --execution-id UUID using the same profile.
Provide a stable --request-id UUID for publish, notice-flush, subscribe, unsubscribe, ack and complete.
Retry an uncertain mutation with identical arguments and the same request UUID.

  publish --request-id UUID (--to PRINCIPAL | --topic TOPIC | --resolution FILE | --pool POOL) --kind KIND --version N RECORD_UUID
    [--workspace /PATH --capability NAME --harness NAME --model NAME] (pool selectors)
    [--causation-id UUID] [--correlation-id UUID] [--summary TEXT] [--blocker]
    [--admission-expires-at RFC3339] [--task-deadline RFC3339] [--expect-by RFC3339]
    [--response-deadline RFC3339 --response-policy all|partial]
    [--notice-urgency routine|urgent --notice-defer-seconds 0..60] (notice only)
    [--action none|review|decide] [--supersedes TOPIC_KEY] [--expect-next-by RFC3339] (notice only)
    [--notice-delivery next_organic_turn --notice-expires-at RFC3339] (quiet notice only)
  notice-flush --request-id UUID EVENT_UUID (original publisher; releases pending routine deferral)
  notice-pending [--agent AGENT] [--state queued|admitted|expired|flushed|restore_fenced] [--limit N]
  inbox next [--agent PRINCIPAL] [--lease-seconds N]
  ack --request-id UUID --lease UUID [--disposition handled|ignored|failed] [--code CODE] DELIVERY_UUID
  complete --request-id UUID --lease UUID --stdin [--shareable] [--kind note] [--task TASK] [--run RUN] DELIVERY_UUID
  retry --lease UUID DELIVERY_UUID
  renew --lease UUID [--lease-seconds N] DELIVERY_UUID
  subscribe --request-id UUID --topic TOPIC ([--kinds K1,K2] [--actions A1,A2] [--urgencies U1,U2] [--blockers] [--direct-reports-only | --subtree-only] | --all-events)
      (sets the full subscription filter state; filtered --kinds/--actions/--urgencies preserve blockers by default unless --blockers=false; --all-events clears filters for diagnostic observers)
  unsubscribe --request-id UUID --topic TOPIC
  subscriptions [--topic AFTER_TOPIC]
  events [--after POSITION] [--topic TOPIC] [--limit N]
  event-status [--after-delivery UUID] [--limit N] EVENT_UUID
  event-stats
  event-fanout [--after POSITION] [--limit N] (own publications only)
  event-pressure [--after-recipient PRINCIPAL] [--limit N] (own inbox only)
  event-admission-preview (--to PRINCIPAL | --topic TOPIC) (observe-only forecast)
  response-group [--after POSITION] [--limit N] EVENT_UUID
  response-group-recovery [--after POSITION] [--limit N] EVENT_UUID
  response-groups [--state open|collected|partial|incomplete] [--after POSITION] [--limit N]
  closures [--state reserved|delivered|released] [--obligation KIND] [--after-reservation UUID] [--limit N]
      reply and wait-notice reservations whose recipient is your inbox; counts are absent until reconciled
  close-replies --request-id UUID --reason TEXT RESERVATION_UUID:REVISION...
      release reply obligations you no longer expect (no open group or waiting wait); all or nothing

Put flags before positional arguments. Source references accept UUID or cairn:UUID.
Read the exact source with agent history using the returned ref.record_id and ref.version.
complete defaults to task coordination-result/DELIVERY_UUID and run "*"; explicit flags select result search labels.
complete creates one ordinary result and records handling atomically. Other external
effects need their own idempotency. ack reports handling, not verified task success.
An empty inbox returns delivery:null. Expired leases refuse with STALE_LEASE.
Ignored/failed dispositions require unsupported_kind, source_unavailable or processing_failed.
`

func isEventCommand(command string) bool {
	switch command {
	case "closures", "close-replies", "event-fanout", "event-pressure", "event-admission-preview", "publish", "notice-flush", "notice-pending", "inbox", "ack", "complete", "retry", "renew", "subscribe", "unsubscribe", "subscriptions", "events", "event-status", "event-stats", "response-group", "response-group-recovery", "response-groups":
		return true
	}
	return false
}

// eventCommand also serves top-level aliases, always through a scoped token.
func eventCommand(ctx context.Context, command string, args []string, input io.Reader, client *localapi.Client) (any, error) {
	if command == "inbox" {
		if len(args) == 0 {
			return nil, invalid("inbox requires next")
		}
		if args[0] == "--help" || args[0] == "-h" {
			return commandHelp(eventHelp), nil
		}
		if args[0] != "next" {
			return nil, invalid("inbox requires next")
		}
		args = args[1:]
	}
	f := flags(command)
	token := f.String("token-file", "", "API token file")
	profile := f.String("profile", "", "provisioned event profile name")
	socket := f.String("socket", "", "API socket")
	repo := f.String("repo", "", "collection repository, defaults to profile")
	task := f.String("task", "*", "result task search scope (complete only)")
	runID := f.String("run", "*", "result run search scope (complete only)")
	agent := f.String("agent", "", "assert authenticated inbox owner")
	agentID := f.String("agent-id", "", "registered session UUID")
	executionID := f.String("execution-id", "", "current session execution UUID")
	request := f.String("request-id", "", "stable retry UUID")
	resolutionFile := f.String("resolution", "", "JSON resolution from a unique agents resolve result")
	to := f.String("to", "", "recipient principal")
	pool := f.String("pool", "", "configured fresh-work pool")
	workspace := f.String("workspace", "", "exact configured pool workspace")
	harness := f.String("harness", "", "required pool harness")
	model := f.String("model", "", "required configured pool model")
	var capabilities []string
	f.Func("capability", "required pool capability; repeat", func(v string) error { capabilities = append(capabilities, v); return nil })
	topic := f.String("topic", "", "topic (exclusive cursor for subscriptions)")
	kind := f.String("kind", "", "event or result kind")
	version := f.Int("version", 0, "source version")
	causation := f.String("causation-id", "", "source event UUID")
	correlation := f.String("correlation-id", "", "interaction UUID")
	lease := f.String("lease", "", "current lease UUID")
	seconds := f.Int("lease-seconds", 0, "lease duration, default 300")
	disposition := f.String("disposition", "handled", "reported terminal state")
	code := f.String("code", "", "terminal failure code")
	after := f.Int64("after", 0, "exclusive event position")
	afterRecipient := f.String("after-recipient", "", "exclusive recipient principal cursor")
	afterDelivery := f.String("after-delivery", "", "exclusive delivery UUID")
	limit := f.Int("limit", 0, "maximum page size")
	stdin := f.Bool("stdin", false, "read selected result from stdin")
	shareable := f.Bool("shareable", false, "allow hosted result reads")
	admissionExpiresAt := f.String("admission-expires-at", "", "expiration instant for unclaimed request admission (RFC3339)")
	taskDeadline := f.String("task-deadline", "", "execution deadline instant for running request (RFC3339)")
	requestExpectBy := f.String("expect-by", "", "advisory completion or response deadline for request (RFC3339)")
	responseDeadline := f.String("response-deadline", "", "response group deadline instant (RFC3339)")
	responsePolicy := f.String("response-policy", "", "response group partial collection policy (all|partial)")
	noticeUrgency := f.String("notice-urgency", "", "opt-in notice wake policy (routine|urgent)")
	noticeDeferSeconds := f.Int("notice-defer-seconds", 0, "routine notice wake delay, 0-60 seconds")
	eventSummary := f.String("summary", "", "concise single-line header summarizing what changed or is requested (1-280 UTF-8 bytes)")
	eventBlocker := f.Bool("blocker", false, "mark event as a blocker")
	noticeAction := f.String("action", "", "notice intent action (none|review|decide)")
	noticeSupersedes := f.String("supersedes", "", "sender-scoped notice topic key superseded by this notice")
	noticeExpectNextBy := f.String("expect-next-by", "", "expected next update instant for notice (RFC3339)")
	noticeDelivery := f.String("notice-delivery", "", "quiet notice delivery strategy (e.g. next_organic_turn)")
	noticeExpiresAt := f.String("notice-expires-at", "", "expiration instant for quiet notice (RFC3339)")
	subKinds := f.String("kinds", "", "comma-separated event kinds for subscription filter")
	subActions := f.String("actions", "", "comma-separated effective actions (none|review|decide|complete) for subscription filter")
	subUrgencies := f.String("urgencies", "", "comma-separated urgencies (routine|urgent) for subscription filter")
	subBlockers := f.Bool("blockers", false, "include or match blocker events in subscription filter")
	subDirectReports := f.Bool("direct-reports-only", false, "only deliver topic events from direct campaign reports")
	subSubtree := f.Bool("subtree-only", false, "only deliver topic events from campaign subtree subordinates")
	subAllEvents := f.Bool("all-events", false, "explicitly subscribe without filters (for diagnostic observers)")
	state := f.String("state", "", "response group state filter (open|collected|partial|incomplete); closure state filter (reserved|delivered|released)")
	obligation := f.String("obligation", "", "closure obligation filter (request_reply|group_reply|pool_reply|wait_notice)")
	afterReservation := f.String("after-reservation", "", "exclusive closure reservation UUID cursor")
	reason := f.String("reason", "", "reason recorded with an explicit close")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return commandHelp(eventHelp), nil
		}
		return nil, invalid(err.Error())
	}
	allowed := " token-file socket profile agent-id execution-id "
	switch command {
	case "event-fanout":
		allowed += "repo after limit "
	case "event-pressure":
		allowed += "repo after-recipient limit "
	case "event-admission-preview":
		allowed += "repo to topic kind action notice-urgency blocker "
	case "publish":
		allowed += "repo request-id to topic resolution pool workspace capability harness model kind version causation-id correlation-id summary blocker admission-expires-at task-deadline expect-by response-deadline response-policy notice-urgency notice-defer-seconds action supersedes expect-next-by notice-delivery notice-expires-at "
	case "notice-flush":
		allowed += "request-id "
	case "notice-pending":
		allowed += "repo agent agent-id state limit "
	case "inbox":
		allowed += "repo agent lease-seconds "
	case "ack":
		allowed += "request-id lease disposition code "
	case "complete":
		allowed += "repo request-id lease stdin shareable kind task run "
	case "retry":
		allowed += "lease "
	case "renew":
		allowed += "lease lease-seconds "
	case "subscribe":
		allowed += "repo agent request-id topic kinds actions urgencies blockers direct-reports-only subtree-only all-events "
	case "unsubscribe":
		allowed += "repo agent request-id topic "
	case "subscriptions":
		allowed += "repo agent topic limit "
	case "events":
		allowed += "repo agent after topic limit "
	case "event-status":
		allowed += "after-delivery limit "
	case "event-stats":
		allowed += "repo agent "
	case "response-group", "response-group-recovery":
		allowed += "after limit "
	case "response-groups":
		allowed += "repo state after limit "
	case "closures":
		allowed += "repo state obligation after-reservation limit "
	case "close-replies":
		allowed += "repo request-id reason "
	}
	var unsupported string
	provided := map[string]bool{}
	f.Visit(func(option *flag.Flag) {
		provided[option.Name] = true
		if !strings.Contains(allowed, " "+option.Name+" ") {
			unsupported = option.Name
		}
	})
	if unsupported != "" {
		return nil, invalid("--" + unsupported + " is not supported by " + command)
	}
	if *profile != "" {
		if client != nil {
			return nil, invalid("--profile requires a top-level command and cannot combine with --token-file")
		}
		var err error
		*token, err = agentProfileToken(*profile, *token)
		if err != nil {
			return nil, err
		}
	}
	var sessionSelected bool
	f.Visit(func(option *flag.Flag) {
		if option.Name == "agent-id" || option.Name == "execution-id" {
			sessionSelected = true
		}
	})
	if sessionSelected {
		if err := (core.AgentSessionRef{AgentID: *agentID, ExecutionID: *executionID}).Validate(); err != nil {
			return nil, err
		}
	}
	if client != nil && (*token != "" || *socket != "" || sessionSelected) {
		return nil, invalid("agent connection flags must precede the operation")
	}
	var req any
	operation := ""
	expect := 0
	switch command {
	case "publish", "notice-flush", "ack", "complete", "retry", "renew", "event-status", "response-group", "response-group-recovery":
		expect = 1
	}
	if command == "close-replies" {
		if f.NArg() < 1 || f.NArg() > 100 {
			return nil, invalid("close-replies takes 1 to 100 RESERVATION_UUID:REVISION arguments")
		}
	} else if f.NArg() != expect {
		return nil, invalid("unexpected positional arguments; use --help")
	}
	if command == "publish" || command == "notice-flush" || command == "subscribe" || command == "unsubscribe" || command == "ack" || command == "complete" {
		if *request == "" {
			return nil, invalid("--request-id UUID is required for retryable mutations")
		}
	}
	switch command {
	case "event-fanout":
		operation = "event-fanout"
		req = core.EventFanoutQuery{Repo: *repo, After: *after, Limit: *limit}
	case "event-pressure":
		operation = "event-pressure"
		req = core.EventPressureQuery{Repo: *repo, After: *afterRecipient, Limit: *limit}
	case "event-admission-preview":
		if (*to == "") == (*topic == "") {
			return nil, invalid("select exactly one of --to or --topic")
		}
		destination := core.EventDestination{Type: "agent", Name: *to}
		if *topic != "" {
			destination = core.EventDestination{Type: "topic", Name: *topic}
		}
		operation = "event-admission-preview"
		req = core.EventAdmissionPreviewRequest{Repo: *repo, Destination: destination, Kind: *kind, Action: *noticeAction, Urgency: *noticeUrgency, Blocker: *eventBlocker}
	case "notice-flush":
		operation = "event-notice-flush"
		req = core.NoticeFlushRequest{RequestID: *request, EventID: strings.TrimPrefix(f.Arg(0), "cairn:")}
	case "publish":
		choices := 0
		for _, value := range []string{*to, *topic, *resolutionFile, *pool} {
			if value != "" {
				choices++
			}
		}
		if choices != 1 {
			return nil, invalid("choose exactly one of --to, --topic, --resolution and --pool")
		}
		var resolution *core.AgentResolution
		if *resolutionFile != "" {
			file, err := os.Open(*resolutionFile)
			if err != nil {
				return nil, err
			}
			err = decodeBounded(file, &resolution, 4096)
			closeErr := file.Close()
			if err != nil {
				return nil, invalid("invalid resolution JSON: " + err.Error())
			}
			if closeErr != nil {
				return nil, closeErr
			}
			if resolution == nil {
				return nil, invalid("resolution must be a JSON object from a unique match")
			}
			*to = "agent/" + resolution.AgentID
		}
		dest := core.EventDestination{Type: "agent", Name: *to}
		if *topic != "" {
			dest = core.EventDestination{Type: "topic", Name: *topic}
		}
		var needs *core.PoolRequirements
		if *pool != "" {
			dest = core.EventDestination{Type: "pool", Name: *pool}
			needs = &core.PoolRequirements{Workspace: *workspace, Harness: *harness, Model: *model, Capabilities: capabilities}
		} else if *workspace != "" || *harness != "" || *model != "" || len(capabilities) > 0 {
			return nil, invalid("pool selectors require --pool")
		}
		var parsedAdmission, parsedDeadline, parsedExpectBy *time.Time
		if provided["admission-expires-at"] {
			if strings.TrimSpace(*admissionExpiresAt) == "" {
				return nil, invalid("--admission-expires-at cannot be explicitly empty")
			}
			t, err := parseEventTimestamp(*admissionExpiresAt)
			if err != nil {
				return nil, invalid("invalid --admission-expires-at: must be an RFC3339 timestamp")
			}
			parsedAdmission = &t
		}
		if provided["task-deadline"] {
			if strings.TrimSpace(*taskDeadline) == "" {
				return nil, invalid("--task-deadline cannot be explicitly empty")
			}
			t, err := parseEventTimestamp(*taskDeadline)
			if err != nil {
				return nil, invalid("invalid --task-deadline: must be an RFC3339 timestamp")
			}
			parsedDeadline = &t
		}
		if provided["expect-by"] {
			if *kind != "request" {
				return nil, invalid("--expect-by requires --kind request")
			}
			if strings.TrimSpace(*requestExpectBy) == "" {
				return nil, invalid("--expect-by cannot be explicitly empty")
			}
			t, err := parseEventTimestamp(*requestExpectBy)
			if err != nil || t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
				return nil, invalid("invalid --expect-by: must be an RFC3339 timestamp")
			}
			parsedExpectBy = &t
		}
		var parsedResponseGroup *core.ResponseGroupSpec
		if provided["response-deadline"] || provided["response-policy"] {
			if !provided["response-deadline"] || !provided["response-policy"] {
				return nil, invalid("--response-deadline and --response-policy must both be provided")
			}
			if strings.TrimSpace(*responseDeadline) == "" {
				return nil, invalid("--response-deadline cannot be explicitly empty")
			}
			t, err := parseEventTimestamp(*responseDeadline)
			if err != nil || t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
				return nil, invalid("invalid --response-deadline: must be an RFC3339 timestamp")
			}
			if strings.TrimSpace(*responsePolicy) == "" {
				return nil, invalid("--response-policy cannot be explicitly empty")
			}
			policy := strings.TrimSpace(*responsePolicy)
			if policy != "all" && policy != "partial" {
				return nil, invalid("invalid --response-policy: must be all or partial")
			}
			parsedResponseGroup = &core.ResponseGroupSpec{Deadline: t, PartialPolicy: policy}
		}
		var parsedNoticePolicy *core.NoticeWakePolicyRequest
		if provided["notice-urgency"] || provided["notice-defer-seconds"] {
			if !provided["notice-urgency"] {
				return nil, invalid("--notice-defer-seconds requires --notice-urgency")
			}
			if *kind != "notice" || (*noticeUrgency != "routine" && *noticeUrgency != "urgent") ||
				*noticeDeferSeconds < 0 || *noticeDeferSeconds > 60 ||
				(*noticeUrgency == "urgent" && *noticeDeferSeconds != 0) {
				return nil, invalid("notice policy requires --kind notice, routine or urgent urgency, and at most 60 seconds routine deferral")
			}
			parsedNoticePolicy = &core.NoticeWakePolicyRequest{Version: 1, Urgency: *noticeUrgency,
				DeferSeconds: *noticeDeferSeconds}
		}
		var parsedNoticeExpires *time.Time
		if provided["notice-expires-at"] {
			if strings.TrimSpace(*noticeExpiresAt) == "" {
				return nil, invalid("--notice-expires-at cannot be explicitly empty")
			}
			t, err := parseEventTimestamp(*noticeExpiresAt)
			if err != nil {
				return nil, invalid("invalid --notice-expires-at: must be an RFC3339 timestamp")
			}
			parsedNoticeExpires = &t
		}
		if provided["notice-delivery"] || provided["notice-expires-at"] {
			if !provided["notice-delivery"] || !provided["notice-expires-at"] {
				return nil, invalid("--notice-delivery and --notice-expires-at must both be provided")
			}
			if *kind != "notice" {
				return nil, invalid("--notice-delivery requires --kind notice")
			}
			if *noticeDelivery != "next_organic_turn" {
				return nil, invalid("unsupported --notice-delivery: only next_organic_turn is supported")
			}
			if provided["notice-urgency"] || provided["notice-defer-seconds"] {
				return nil, invalid("--notice-delivery cannot combine with notice wake policy")
			}
		}
		var parsedExpectNextBy *time.Time
		if provided["action"] || provided["supersedes"] || provided["expect-next-by"] {
			if *kind != "notice" {
				return nil, invalid("notice intent flags (--action, --supersedes, --expect-next-by) require --kind notice")
			}
			if provided["action"] && *noticeAction != "none" && *noticeAction != "review" && *noticeAction != "decide" {
				return nil, invalid("invalid --action: must be none, review or decide")
			}
			if *noticeAction == "none" && *noticeUrgency == "urgent" {
				return nil, invalid("--action none cannot combine with --notice-urgency urgent")
			}
			if provided["supersedes"] && !sendTopicKey.MatchString(*noticeSupersedes) {
				return nil, invalid("invalid --supersedes: must be 1..128 ASCII letters, digits or _.:/-")
			}
			if provided["expect-next-by"] {
				if strings.TrimSpace(*noticeExpectNextBy) == "" {
					return nil, invalid("--expect-next-by cannot be explicitly empty")
				}
				t, err := parseEventTimestamp(*noticeExpectNextBy)
				if err != nil {
					return nil, invalid("invalid --expect-next-by: must be an RFC3339 timestamp")
				}
				parsedExpectNextBy = &t
			}
		}
		if provided["summary"] {
			if strings.TrimSpace(*eventSummary) == "" {
				return nil, invalid("--summary cannot be explicitly empty")
			}
			if err := core.ValidateEventSummary(*eventSummary); err != nil {
				return nil, err
			}
		}
		if *eventBlocker && *noticeAction == "none" {
			return nil, invalid("--blocker cannot combine with --action none")
		}
		if *kind == "notice" && *noticeAction == "" && os.Getenv("CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION") != "1" {
			return nil, invalid("notice events require --action (none, review, or decide); also set --supersedes TOPIC for repeatable updates and --summary when source body exceeds 280 bytes")
		}
		operation = "event-publish"
		req = core.PublishEventRequest{
			Summary:            *eventSummary,
			Action:             *noticeAction,
			Supersedes:         *noticeSupersedes,
			Blocker:            *eventBlocker,
			ExpectNextBy:       parsedExpectNextBy,
			ExpectBy:           parsedExpectBy,
			RequestID:          *request,
			Repo:               *repo,
			Kind:               *kind,
			Ref:                core.RecordVersionRef{RecordID: strings.TrimPrefix(f.Arg(0), "cairn:"), Version: *version},
			Destination:        dest,
			CausationID:        *causation,
			CorrelationID:      *correlation,
			Resolution:         resolution,
			Pool:               needs,
			AdmissionExpiresAt: parsedAdmission,
			TaskDeadline:       parsedDeadline,
			ResponseGroup:      parsedResponseGroup,
			NoticePolicy:       parsedNoticePolicy,
			NoticeDelivery:     *noticeDelivery,
			NoticeExpiresAt:    parsedNoticeExpires,
		}
	case "notice-pending":
		operation = "event-notice-pending"
		req = core.NoticePendingRequest{Repo: *repo, Agent: *agent, State: *state, Limit: *limit}
	case "inbox":
		operation = "event-next"
		req = core.NextEventRequest{Repo: *repo, Agent: *agent, LeaseSeconds: *seconds}
	case "subscribe", "unsubscribe":
		var filter *core.SubscriptionFilter
		if command == "subscribe" {
			splitCSV := func(raw string) ([]string, error) {
				if raw == "" {
					return nil, nil
				}
				parts := strings.Split(raw, ",")
				out := make([]string, 0, len(parts))
				for _, p := range parts {
					trimmed := strings.TrimSpace(p)
					if trimmed == "" {
						return nil, invalid("empty item in comma-separated subscription filter")
					}
					out = append(out, trimmed)
				}
				return out, nil
			}
			var subFilterFlags bool
			var hasAttrFilter bool
			var blockersSet bool
			f.Visit(func(fl *flag.Flag) {
				switch fl.Name {
				case "kinds", "actions", "urgencies":
					subFilterFlags = true
					hasAttrFilter = true
				case "blockers":
					subFilterFlags = true
					blockersSet = true
				case "direct-reports-only", "subtree-only":
					subFilterFlags = true
				}
			})
			if *subAllEvents {
				if subFilterFlags {
					return nil, invalid("--all-events cannot combine with subscription filter flags")
				}
			} else if subFilterFlags {
				ks, err := splitCSV(*subKinds)
				if err != nil {
					return nil, err
				}
				as, err := splitCSV(*subActions)
				if err != nil {
					return nil, err
				}
				us, err := splitCSV(*subUrgencies)
				if err != nil {
					return nil, err
				}
				includeBlockers := *subBlockers
				if hasAttrFilter && !blockersSet {
					includeBlockers = true
				}
				cand := &core.SubscriptionFilter{
					Kinds:             ks,
					Actions:           as,
					Urgencies:         us,
					IncludeBlockers:   includeBlockers,
					DirectReportsOnly: *subDirectReports,
					SubtreeOnly:       *subSubtree,
				}
				filter, err = core.NormalizeSubscriptionFilter(cand)
				if err != nil {
					return nil, err
				}
			}
		}
		operation = "event-subscribe"
		req = core.SubscriptionRequest{RequestID: *request, Repo: *repo, Agent: *agent, Topic: *topic, Active: command == "subscribe", Filter: filter}
	case "subscriptions", "events", "event-stats":
		operation = "event-list"
		if command == "event-stats" {
			operation = "event-metrics"
		}
		if command == "subscriptions" {
			operation = "event-subscriptions"
		}
		req = core.EventQuery{Repo: *repo, Agent: *agent, Topic: *topic, After: *after, Limit: *limit}
	case "event-status":
		operation = "event-inspect"
		req = core.EventStatusRequest{EventID: f.Arg(0), After: *afterDelivery, Limit: *limit}
	case "response-group", "response-group-recovery":
		operation = eventCommandOperations[command]
		eventID := strings.TrimPrefix(strings.TrimSpace(f.Arg(0)), "cairn:")
		if eventID == "" {
			return nil, invalid("EVENT_UUID is required")
		}
		req = core.ResponseGroupQuery{EventID: eventID, After: *after, Limit: *limit}
	case "closures":
		operation = "event-closures"
		req = core.ClosureReservationQuery{Repo: *repo, State: *state, Obligation: *obligation, After: *afterReservation, Limit: *limit}
	case "close-replies":
		operation = "event-close-replies"
		items := make([]core.CloseReplyObligationItem, 0, f.NArg())
		for _, arg := range f.Args() {
			id, rev, ok := strings.Cut(arg, ":")
			revision, err := strconv.Atoi(rev)
			if !ok || err != nil || revision < 1 {
				return nil, invalid("each argument must be RESERVATION_UUID:REVISION with a positive revision")
			}
			items = append(items, core.CloseReplyObligationItem{ReservationID: id, ExpectedRevision: revision})
		}
		req = core.CloseReplyObligationsRequest{RequestID: *request, Repo: *repo, Reason: *reason, Items: items}
	case "response-groups":
		operation = "event-groups"
		st := strings.TrimSpace(*state)
		switch st {
		case "", "open", "collected", "partial", "incomplete":
		default:
			return nil, invalid("unknown response group state; must be open, collected, partial, or incomplete")
		}
		req = core.ResponseGroupListRequest{Repo: *repo, State: st, After: *after, Limit: *limit}
	case "retry", "renew":
		operation = "event-" + command
		req = core.EventLeaseRequest{DeliveryID: f.Arg(0), LeaseID: *lease, LeaseSeconds: *seconds}
	case "ack", "complete":
		operation = "event-complete"
		complete := core.CompleteEventRequest{RequestID: *request, DeliveryID: f.Arg(0), LeaseID: *lease, Disposition: *disposition, Code: *code}
		if command == "complete" {
			for _, label := range []string{*task, *runID} {
				if strings.TrimSpace(label) == "" || len(label) > 256 || strings.ContainsRune(label, 0) {
					return nil, invalid("result task and run scope require 1-256 nonblank bytes without NUL")
				}
			}
			if !*stdin {
				return nil, invalid("complete requires --stdin with selected result text")
			}
			body, err := io.ReadAll(io.LimitReader(input, 65537))
			if err != nil {
				return nil, err
			}
			if len(body) > 65536 {
				return nil, invalid("result exceeds 64 KiB")
			}
			sensitivity := "local"
			if *shareable {
				sensitivity = "shareable"
			}
			resultKind := *kind
			if resultKind == "" {
				resultKind = "note"
			}
			if !provided["task"] && !provided["run"] {
				complete.DefaultResultScope = true
				*task = core.CoordinationResultTask(complete.DeliveryID)
			}
			complete.Draft = &core.Draft{Body: string(body), Kind: resultKind, ClaimType: "self", Sensitivity: sensitivity, Scope: core.Scope{Repo: *repo, TaskID: *task, RunID: *runID}}
		}
		req = complete
	}
	if err := jsontext.CheckValue(req); err != nil {
		return nil, invalid(err.Error())
	}
	if client == nil {
		connectionArgs := []string{}
		if *token != "" {
			connectionArgs = append(connectionArgs, "--token-file", *token)
		}
		if *socket != "" {
			connectionArgs = append(connectionArgs, "--socket", *socket)
		}
		if sessionSelected {
			connectionArgs = append(connectionArgs, "--agent-id", *agentID, "--execution-id", *executionID)
		}
		// Raw operation dispatch uses the same default paths and client diagnostics.
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		return agentRequest(ctx, append(connectionArgs, operation), strings.NewReader(string(encoded)))
	}
	var result json.RawMessage
	if err := client.Call(ctx, operation, req, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func parseEventTimestamp(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value)
}
