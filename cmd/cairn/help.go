package main

import "context"

const help = `Cairn: local memory and coordination for agents

Start here
  store init                           Start a private local PostgreSQL store
  profile create --name NAME --collection NAME
                                       Create a local API credential
  serve                                Serve the authenticated Unix API
  agent --profile NAME OPERATION       Use the API as an agent

Explore commands
  help memory                          Capture, search, and read memory
  help coordination                    Sessions, inboxes, and campaigns
  help setup                           Store, profiles, and client setup
  help swarm-view                      Serve and open the Swarm View
  help backup-restore                  Backup & Restore
  help operator                        Direct administration and JSON commands
  work show --project SLUG --item ITEM Inspect a work item

Run cairn COMMAND --help or cairn help COMMAND for command options.
`

const memoryHelp = `Cairn memory commands

Authenticated agent operations (use cairn agent --help for details)
  agent --profile NAME remember [--repo REPO] [--kind KIND] TEXT
  agent --profile NAME search --task TASK --run RUN [--repo REPO] QUERY
  agent --profile NAME pull RECEIPT_UUID HANDLE_UUID
  agent --profile NAME pull-evidence RECEIPT_UUID HANDLE_UUID EVIDENCE_UUID EXPECTED_SHA256
  agent --profile NAME evidence --file PATH --source LABEL [--repo REPO]
  agent --profile NAME OPERATION < request.json
  agent --help | agent OPERATION --help (JSON requests, stdin, and examples)

Trusted local store access
  remember [--repo REPO] [--kind KIND] [--pins JSON] [--task TASK] [--run RUN] [--request-id UUID] TEXT
  remember [FLAGS] --stdin < note.txt
  search [--repo REPO] [--purpose context] [--destination local] [--kind KIND ...] QUERY
  capture-evidence --file PATH --source LABEL [--repo REPO] [--request-id UUID]
  list [--limit N] [--offset N] REPO | get UUID | report REPO | docket REPO
  conflicts [--record UUID] [--include-resolved] [--limit N] [--offset N] REPO | conflict UUID
  proposal-group [--limit N] [--offset N] REPO GROUP_DIGEST | proposal PROPOSAL_UUID
  evidence EVIDENCE_UUID | refusal REFUSAL_UUID
  impact [--offset N] UUID | evidence-impact [--record-offset N] [--use-offset N] EVIDENCE_UUID
  replay RECEIPT_UUID | explain RECEIPT_UUID | preview-retract RECORD_UUID
  assessments-page [--after-version VERSION] [--limit N] RECEIPT_UUID | assessments RECEIPT_UUID
  evidence-checks-page [--after GENERATION] [--limit N] EVIDENCE_UUID | evidence-checks EVIDENCE_UUID

Replay inspects prior context. Authorization for current delivery is separate.
`

const coordinationHelp = `Cairn coordination commands

Sessions and inboxes
  agents --help (live session identity, presence, and directory)
  publish --help | inbox --help | watch --help
  ack | complete | retry | renew (leased delivery handling; use --help)
  subscribe | unsubscribe | subscriptions | events | event-status | event-stats
  notice-flush --help (publisher rollback of a deferred routine notice)
  response-group | response-groups (owned reply collections; use --help)
  wait --help (durable waits)
  event-pressure | event-fanout | event-admission-preview (observe event load; use --help)
  closures | close-replies (reply and wait-notice reservations; use --help)

Campaigns and work
  campaign --help (staffing profiles, preview, durable start, status, and recovery)
  status --help (bounded workstream status)
  team --help (campaign descriptions, role labels, and reporting hierarchy)
  ledger --help (hosted campaign ledger and durable operation idempotency)
  ticket --help (campaign ticket lifecycle)
  cd1 --help (validate or render compact symbolic messages)
  work --help (work features and coordination)
  wake --help (automatic request workers)
`

const setupHelp = `Cairn setup commands

  store --help (initialize, check, or stop the private managed PostgreSQL cluster)
  profile --help (create an agent API credential without printing the token)
  serve [--identities FILE] [--socket PATH] [--machine-id ID] [--listen ADDR
    (--tls-cert FILE --tls-key FILE | --tls-terminated-proxy)]
    [--semantic-command PATH | --semantic-stream-command PATH | --embedding-command PATH |
    --semantic-rust-config FILE | --no-semantic-rust] [--semantic-idle-timeout DURATION]
  serve --check-semantic-rust-config [--semantic-rust-config FILE] (validate the worker config and exit)
  version | agent --profile NAME version
  mcp --help | codex-config --help | claude-config --help | opencode-config --help
  opencode-install --help (install OpenCode V2 plugins and connection configuration offline)
  plugin --help (install, inspect, switch or undo Cairn harness plugins)
  connect --help (preview, apply, verify or undo one Codex or Claude Code entry)
  claude-channel --help (local MCP stdio channel bridge)
  clients --help (observed client declarations for your own principal)
  machine --help (provision, enroll, rotate, or revoke another host)
  relay --help (joining host's Unix API socket)
  embeddings --help (search by meaning with your own embedding server and reranker)

Enrolled agents can read notes and evidence within their authorized scope, including hosted agents.
Default store: ~/.local/share/cairn/socket, database cairn.
Set CAIRN_HOME for separate local state, or CAIRN_DATABASE_URL for an existing database.
`

const operatorHelp = `Cairn local operator commands

  migrate (apply schema migrations)
  preview-delete RECORD_UUID | deletion-status DELETION_UUID | purge-deletion DELETION_UUID

JSON commands (read one request from stdin unless noted)
  create edit revise append replace set-sections cite delete history compile index expand expand-evidence
  bootstrap grant revoke-grant capture-evidence check-evidence
  promote demote issue correct supersede retract forget dispute resolve usage assess-run recompile
  generate-proposals review-proposal proposal-history worker-pool-configure candidate-retention candidate-reclaim
  authorize-scope | policy-revise | invalidate-handles | semantic-requeue
  event-admission-policy event-admission-configure event-pressure-collection event-fanout-collection
  event-admission-preview-collection event-admission-refusals
  event-closures-collection event-closure-close event-closure-reconcile
  work-cancel request-control-sweep
  coordination-review event-reissue native-hold-release stopped-inbox-expire delivery-alerts
  session-successor-authorize session-successor-revoke
  event-schedule schedule-list schedule-cancel schedule-tick checkpoint-overdue-sweep
  schedule-serve (local scheduler)
  grants (no input)
  supersession RECORD_UUID | scope-authorization RECORD_UUID | instruction-policy RECORD_UUID
  policy REPO | policy-revision REVISION_UUID

Runs and inspection
  run [--repo REPO] [--kind KIND ...] [--prompt TEXT] [--carrier stdin|argv] [--destination local|hosted] -- COMMAND ARGS...
  agent run --help | agent start --help
  run-status RECEIPT_UUID | recover-run RECEIPT_UUID | adopt-context RECEIPT_UUID RUN_DIRECTORY
  use-report --help | telemetry-report --help | run-report --help | runs --help
  resource-export --help (payload-free retained evidence for run-resource reports)
  exec-bounded [--output-max-bytes N] [--full-output] -- COMMAND [ARGS...]

Local store commands use the trusted operator channel. Agent API commands use
the identity and destination configured for their credential. The run command
forwards process output and writes its final receipt envelope to stderr.
`

const swarmViewHelp = `Swarm View

  swarm serve --help     Serve the view and configure its addresses
  swarm url --help       Print the address and sign-in token fragment

See docs/swarm-view.md for setup and access controls.
`

const backupRestoreHelp = `Backup & Restore

Back up a managed local store with bash scripts/local-store.sh backup.
Keep the dump, checksum, and audit checkpoint catalog together.
  checkpoint --help         Create a checkpoint for an external backup
  verify-checkpoint --help  Verify a retained checkpoint expectation

Restore into an isolated database before admitting consumers.
  migrate --help            Apply the current schema
  begin-restore --help       Establish the restore admission fence
  fence-restore --help       Explicitly fence the restored store
  restore-status --help      Inspect current restore state
  recovery-export --help    Export recovery records to external storage
  recovery-inspect --help   Inspect recovery records
  recovery-reapply --help   Reapply known restrictions from recovery records
  rebuild-restore --help    Rebuild restore projections
  verify-restore --help     Verify external expectations and required state
  resume-restore --help     Admit consumers after verification

See docs/operator/maintenance.md and docs/restore-admission.md for the procedure.
`

func groupedHelp(ctx context.Context, args []string) (any, error) {
	if len(args) == 0 {
		return commandHelp(help), nil
	}
	if len(args) == 1 {
		switch args[0] {
		case "memory":
			return commandHelp(memoryHelp), nil
		case "coordination":
			return commandHelp(coordinationHelp), nil
		case "setup":
			return commandHelp(setupHelp), nil
		case "operator":
			return commandHelp(operatorHelp), nil
		case "swarm-view":
			return commandHelp(swarmViewHelp), nil
		case "backup-restore":
			return commandHelp(backupRestoreHelp), nil
		}
	}
	return commandPathHelp(ctx, args)
}
