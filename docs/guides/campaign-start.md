# Start a campaign from one request

New to Cairn? [Try a scripted campaign](../day-one.md#run-the-local-example)
or [install the coordinator skill](../day-one.md#give-your-agent-the-skills)
for a connected client. This guide covers configuration and operation.

A campaign start turns one work request into a staffed, running campaign. A
chief of staff submits the request. The chief can be any registered session:
a chat gateway such as Hermes, a Claude Code or Codex session, or a script
that uses the CLI. Cairn applies your staffing preferences and shows which
session or launcher slot it would pick for each role. The selected lead
accepts and becomes the campaign root. Cairn enrolls the rest of the team,
launches headless roles, and reports progress and the reviewed result back
to the chief.

The default team is a lead, a builder, an independent reviewer and a
documentarian. Dispatch is opt-in; once you request it, the start is not
ready until dispatch enrolls too. Repeating a start with the same request
UUID after a restart returns the same start instead of creating another.

## Who owns what

| Concern | Owner |
| --- | --- |
| Chat threads and replies to the person who asked | The chief's own frontend, for example a Hermes gateway. Cairn stores no chat mapping. |
| The request, staffing choices, campaign, roles, ledger and result | Cairn, through the CLI, the local API and the `cairn_campaign` MCP tool |
| Starting a harness process for a headless role | `cairn-campaign-launch` on the worker host |
| Whether the work is acceptable | The lead and the independent reviewer, recorded in the ledger and the result |

The CLI and MCP both support the campaign start lifecycle. Use the CLI
to write staffing preferences and close the team. Any registered chief
can submit a request.

## Before you start

You need:

- A Cairn build at schema 117 or newer, with `cairn` and
  `cairn-campaign-launch` on `PATH`. `make build` builds both into `bin/`.
  Check the build with `cairn version`. Upgrade an existing store with a backup and
  `cairn migrate`; see [maintenance](../operator/maintenance.md).
- A running API. The [quickstart](../quickstart.md) creates a disposable
  store, a profile and the API in one state directory.
- A registered chief session. Native coordination hooks register Claude
  Code, Codex, OpenCode, Agy and Hermes sessions; see
  [session coordination](session-coordination.md). The chief never staffs
  its own start.
- Capacity for each role: an idle live session registered for the
  workspace, or a slot on a headless launcher. One launcher with four slots
  staffs the default team (five with dispatch).

## 1. Prepare a fresh collection

Follow the [quickstart](../quickstart.md) up to, but not including,
`cairn serve`. Before you start the API, also create three profiles: one for
the chief, one for the role sessions that the launcher starts, and one for
the launcher itself. The API reads the profiles when it starts, so a profile
created later is refused with `AUTHORITY_DENIED` until you restart
`cairn serve`.

```sh
cairn profile create --name chief --repo "$PWD" --destination hosted
cairn profile create --name roles --repo "$PWD" --destination hosted
cairn profile create --name launcher --repo "$PWD" --destination hosted --campaign-launcher
cairn serve
```

`chief` and `roles` are ordinary agent profiles. Only `launcher` has
`--campaign-launcher`, which lets it register a launcher, report its health,
and bind the roles it starts. Do not give that flag to any other profile, and
do not give the launcher's token to a chief or a role session.

Leave the API running. In a second terminal, set the variables this guide
uses:

```sh
export CAIRN_HOME="/absolute/path/to/cairn-quickstart.XXXXXXXX"
export COLLECTION="/absolute/path/to/your/checkout"
export WORKSPACE="$COLLECTION"
export CHIEF_TOKEN_FILE="$CAIRN_HOME/event-profiles/chief.token"
```

`COLLECTION` is the value you passed as `--repo`. `WORKSPACE` is the directory
the team works in. Chief commands that create or change a start also take
the chief session's `--agent-id` and `--execution-id`. A native coordination
hook supplies them when the chief is a Claude Code, Codex, OpenCode, Agy or
Hermes session; see [session coordination](session-coordination.md).

## 2. Configure a headless launcher

A launcher keeps continuing harness sessions running for campaign roles. It
starts the harness in the role's workspace, waits for that session to register
with Cairn under its own identity, wakes it when its inbox has work, and
resumes or reports it after a restart. It needs no terminal multiplexer and no
chat gateway. `make build` builds it as `bin/cairn-campaign-launch`.

The launcher uses two credentials from two different profiles:

| Setting | Profile | What uses it |
| --- | --- | --- |
| `token_file` | The dedicated `launcher` profile, created with `--campaign-launcher` | Only the launcher service. It registers the launcher, sends heartbeats, claims role launches, binds each role, and reports failed launches. |
| `session_token_file` | An ordinary profile: the one the harness's native coordination hooks use (`roles` in this guide) | The launcher's calls on the role session it started: inbox-readiness polls, session heartbeats, and leaving the session when the role stops |

A launched role registers the same way as any other session. Before you
install the launcher, install
[session presence hooks](../agent-sessions.md#native-presence-adapters) for the
role's harness. Use the ordinary `roles` profile, and the same API socket and
collection as the launcher:

```sh
python3 scripts/install-agent-coordination.py --harness claude --binding roles \
  --socket "$CAIRN_HOME/api.sock" \
  --token-file "$CAIRN_HOME/event-profiles/roles.token" --repo "$COLLECTION"
```

When the launcher starts a role, the harness receives only a launch context.
This is an owner-only file that names the start, the role and the attempt.
It holds no credential and no token path. The harness's own hook registers
the session with the `roles` profile, and then writes the session's agent and
execution UUIDs back to that file. The launcher binds the role as soon as
that report appears, even while the first turn is still running. First it
uses `session_token_file` to confirm that the session belongs to that
profile; if the role's hooks use another profile, the role is not bound.
Then it makes the single bind call with its own `token_file`. Cairn binds the
role only after the reported UUIDs match an online session. If a role does
not register and bind within `bind_timeout_seconds` (default 120, at most
3600), its launch fails with `bind_timeout`. A first turn that fails before
the bind also fails the launch, with a code such as `authentication_failed`,
`quota_exhausted` or `role_run_failed`.

`session_token_file` is required. `check` and the launcher service refuse a
configuration in which either token file is missing, empty, larger than 512
bytes or readable by anyone but you. They also refuse one in which both
settings name the same file.

This example runs Claude Code headless with four slots, one per default role.
Save it as `starter.json`. Set `repo` to the exact collection name you passed
to `cairn profile create --repo`. For example, if you used `--repo my-team`,
set `"repo": "my-team"`. The example uses the checkout path as the collection
name. The socket, token files, state directory and workspaces always need
absolute paths. JSON does not expand shell variables.

```json
{
  "schema": "cairn.campaign-launcher/1",
  "name": "starter",
  "repo": "/absolute/path/to/your/checkout",
  "socket": "/absolute/path/to/cairn-quickstart.XXXXXXXX/api.sock",
  "token_file": "/absolute/path/to/cairn-quickstart.XXXXXXXX/event-profiles/launcher.token",
  "session_token_file": "/absolute/path/to/cairn-quickstart.XXXXXXXX/event-profiles/roles.token",
  "state_directory": "/absolute/path/to/cairn-quickstart.XXXXXXXX/campaign-launch/starter",
  "harness": "claude",
  "driver": "command-session",
  "command": ["claude", "-p", "--output-format", "json", "{prompt}"],
  "resume_command": ["claude", "-p", "--output-format", "json", "--resume", "{native_session_id}", "{prompt}"],
  "route": "subscription:claude",
  "capacity_key": "starter",
  "max_concurrent": 4,
  "launch_spacing_seconds": 5,
  "turn_timeout_seconds": 3600,
  "workspaces": ["/absolute/path/to/your/checkout"],
  "subscription_only": true,
  "no_paid_fallback": true,
  "slots": [
    {"id": "lead", "capacity_key": "starter-lead"},
    {"id": "builder", "capacity_key": "starter-builder"},
    {"id": "reviewer", "capacity_key": "starter-reviewer"},
    {"id": "documentarian", "capacity_key": "starter-documentarian"}
  ]
}
```

Each slot is one independent capacity. A slot can override the launcher's
`harness`, `model`, `route`, `capabilities` and `max_concurrent`, for example
to give the reviewer a different model from the builder. Add a fifth slot if
you want dispatch.

Choose a driver that matches the client. Each managed launcher uses one
native harness. You can vary its model by slot.

| Client | Driver | Continuation |
| --- | --- | --- |
| Codex | `codex-app-server` | Resume the recorded thread through the app server. |
| Claude Code or OpenCode | `command-session` | Run the configured command for each turn. |
| [Agy](agy-campaign-launcher.md) | `command-session` | Set `command` to the absolute Agy executable alone. The launcher constructs the print and resume arguments and checks the conversation ID. |
| [Muse](campaign-muse.md) | `muse-msp` | Start the native server and resume the recorded session through its protocol. |

Agy and Muse require both subscription controls, a session profile and a
coordination binding. Omit `resume_command` for both. An existing Agy
configuration with hand-written print or resume arguments must be updated
before switching binaries. Check each new config before installing it.
These services never type into a user's terminal.

For the other command clients, each invocation must finish one turn without
interactive prompts. It must print JSON with the session ID in
`native_session_id`, `conversation_id`, `session_id` or `thread_id`.
The JSON can be the whole output, even across several lines, or one line
among other output. If the harness's hook has already recorded the session
ID, output that names a different session fails the role.

Choose the harness's permission settings for
unattended work yourself; the launcher does not change them. The command
templates accept `{prompt}`, `{native_session_id}`, `{workspace}`, `{role}`,
`{slot}`, `{harness}`, `{model}`, `{route}`, `{start_id}` and `{attempt_id}`.
`workspaces` lists exact directories the launcher may work in;
`allow_worktree_roots` admits any directory under a root.

`turn_timeout_seconds` limits each turn of a role, from its first prompt to
each later wake. The launcher stops a turn that runs longer. The default is
300 seconds and the maximum is 7200. Five minutes is short for a lead or
builder doing real work, so the example sets one hour.

After initialization, the Codex campaign driver accepts up to 8 MiB per
WebSocket message, including all its fragments. This budget starts over
for each message. A short pause partway through a message preserves the
bytes already read. The turn deadline still applies. The driver requires
a matching thread ID, turn ID and terminal outcome before finishing
the turn. For an oversized message the driver stops the role. Check the
attempt, current ledger and checkout before assigning more work. Ordinary
Codex inbox wakes retain their existing 1 MiB default.

With `subscription_only` or `no_paid_fallback`, the launcher removes paid API
keys such as `OPENROUTER_API_KEY`, `OPENAI_API_KEY` and `ANTHROPIC_API_KEY`
from the role's environment. `check` refuses a configuration that could reach
another provider. This includes one whose `command_env` sets a provider key
or endpoint variable such as `ANTHROPIC_BASE_URL`. It also includes one whose
`command` or `resume_command` passes an argument that selects another
provider, endpoint or settings file (`subscription_provider_args_prohibited`).
A home or configuration directory in `command_env` that does not match
`subscription_auth_files` is refused too (`subscription_auth_home_mismatch`).

For a route that starts with `subscription:`, the launcher also reads the
harness's own sign-in and settings files (`subscription_auth_files`, or the
harness defaults) before it reports the route ready. `route_reason` names
what it found:

- `subscription_auth_missing`, `subscription_auth_invalid` or
  `subscription_oauth_required`: the sign-in file is absent, unreadable, or
  holds only an API key.
- `subscription_auth_store_unsupported`: OpenCode keeps its sign-in in its
  newer account database.
- `subscription_settings_invalid`: a settings file cannot be read or parsed.
- `subscription_provider_config_prohibited`: the settings choose another
  provider. Examples are a Claude Code `apiKeyHelper`, cloud credential
  refresh, a `forceLoginMethod` other than `claudeai`, or a provider key in
  its `env`; a Codex `model_provider` other than `openai` or a
  `forced_login_method` other than `chatgpt`; or an OpenCode provider,
  plugin or model outside OpenAI.

A quota or authentication failure during a turn marks the launcher
unavailable and fails the role; the launcher never falls back to another
provider.

Check the configuration, then install it as a user service:

```sh
cairn-campaign-launch check --config "$PWD/starter.json"
python3 scripts/install-campaign-launcher.py --config "$PWD/starter.json" \
  --home "$CAIRN_HOME" --binary "$PWD/bin/cairn-campaign-launch"
cairn campaign launchers --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION"
```

`check` prints `route_ready` and, when it is false, a `route_reason` such as
`driver_unavailable` (the command is not on `PATH`),
`subscription_auth_missing`, `subscription_auth_invalid` or
`subscription_oauth_required` (a Codex sign-in that holds only an API key).
The configuration file must be a regular file that you own, not a symbolic
link, that only you can write. It must hold exactly one JSON document.
Ubuntu's default umask (`0002`) makes new files group-writable, so run
`chmod 600 "$PWD/starter.json"` before `check` if `check` refuses it.
The installer copies the configuration to
`$CAIRN_HOME/campaign-launchers/starter.json` and enables
`cairn-campaign-launch-starter.service`. The service notifies systemd only
after the launcher has registered with the API, so the installer returns
once the launcher is registered. Add `--no-activate` to write the files
without starting the service.

Pass `--binary` as shown, or copy `bin/cairn-campaign-launch` to
`~/.local/bin/` first. The default `--binary` is
`~/.local/bin/cairn-campaign-launch`, and the installer does not put the
executable there for you.

To change an installed configuration, run the installer again with
`--force`; without it, the installer refuses the change. It also refuses
`--no-activate` while the launcher's service is active, because that would
replace the configuration under a running launcher. Keep a copy of the
previous configuration. If registration fails after installation, fix
the reported cause or reinstall the previous file with `--force`. Check
that each slot's concurrency limit fits the launcher's total.

Each role then runs in its own user unit,
`cairn-campaign-role-PREFIX-ATTEMPT_ID.service`. `PREFIX` is the first 16 hex
digits of the SHA-256 of the collection path, a NUL byte and the launcher's
`name`. Launchers for different collections, or with different names, never
manage each other's roles. `cairn-campaign-launch status --config FILE`
prints the launcher's `unit_prefix` and its active attempts. Set
`"unit_mode": "process"` to run roles as child processes of the launcher
service instead of as units. Keep the default systemd units for unattended
roles. Each has its own control group, so systemd can clean up helper
processes even if the harness exits early. In process mode those helpers
can outlive the role.

## 3. Review your staffing preferences

Cairn ships a starter topology with no vendor defaults: `lead`, `builder`,
`reviewer` and `documentarian`, with `dispatch` off. Without preferences, any
eligible candidate can fill a role. Each role gets a different capacity, so
the reviewer never shares the builder's session or launcher slot.

A candidate is a launcher slot allowed to work in the request's workspace, or
an existing session that is online, idle, registered for the request's
project or workspace, has no unsettled inbox deliveries, and is not the
chief. A session that already belongs to an active campaign, or whose
capacity another start holds, appears in the preview's `excluded` list with
its reason.

Separate capacity keeps each role in its own session. Two sessions can use
the same model. To require a different model for review, set this preference
on the collection, project or request.

```json
{"require_cross_model_review": true}
```

An enabled requirement survives narrower overrides and retries of that start.
A retry of just one role checks the other role's retained model. The selector
tries lower-ranked options to preserve a complete team. It reports
`cross_model_unavailable` when it cannot find a known, distinct model.
Resolve the blocker before assigning review. Check the actual models again
on the exact candidate, especially when a client can change models mid-session.

Cairn compares model identifiers, allowing for spelling, context-window and
effort variants. A launcher supplies its configured model. An existing session
needs an observed model, which remains self-reported. Use consistent model IDs
across providers. Cairn cannot resolve arbitrary vendor aliases or attest to
the model a provider executed.

Give the reviewer the task, acceptance criteria, base and candidate revisions,
reproduction steps and accessible evidence references. Keep private reasoning
and unrelated history out of the handoff. Have the reviewer reproduce the
result independently and record the verdict against the exact revision.

Staffing uses launcher slots and sessions registered for hosted delivery.
A campaign's old label no longer changes the candidate list.

Preferences are stored in the collection and versioned. Each layer overrides
the one before it:

| Layer | Set with | Applies to |
| --- | --- | --- |
| Built-in | Nothing to set | Every collection |
| Collection | `cairn campaign config set` | Every project in the collection |
| Project | `cairn campaign config set --project NAME` | Starts for that project |
| Request | `--override-file` or `--role-override` on preview, start or retry | One start |

The cross-model requirement combines layers with logical OR. Removing it
from the operator profile affects future starts once no other layer requires it.
Other omitted fields inherit their earlier values. An
explicit empty list or empty string clears it. Preferences choose among the
capacity your host already allows; they cannot unlock a route that a launcher
or session does not offer.

Hard constraints remove candidates; when nothing is left, the role is
blocked and the preview says why. Soft preferences only rank the candidates
that remain: first by position in `preferred_harnesses`, then
`preferred_models`, then `preferred_routes`, then by candidate ID. The same
inputs always give the same preview.

| Field | Kind |
| --- | --- |
| `required_capabilities`, `required_harness`, `required_model`, `allowed_routes` | Hard constraint |
| `preferred_harnesses`, `preferred_models`, `preferred_routes` | Soft ranking |

This example requires the reviewer to run on Codex and prefers Claude Code
for the builder. Save it as `staffing.json`:

```json
{
  "roles": {
    "builder": {"preferred_harnesses": ["claude"]},
    "reviewer": {"required_harness": "codex"}
  }
}
```

Stored preferences change only through the operator CLI on the store's host.
The local API and the MCP tool have no write operation for them, so no agent
or chief can change them:

```sh
cairn campaign config set --operator --repo "$COLLECTION" --file staffing.json \
  --expected-revision 0 --request-id CONFIG_UUID
cairn campaign config get --operator --repo "$COLLECTION" --effective
```

Add `--project NAME` for one project's layer, and `--stdin` in place of
`--file` to pipe the JSON. Each write returns the new `revision`; pass it as
`--expected-revision` next time. A stale revision is refused with
`VERSION_CONFLICT`, so two operators cannot overwrite each other.

A chief reads the stored layers with `cairn campaign config get` (or
`cairn_campaign` with `action: "config_get"`). To change the team for one
request, it passes overrides on preview, start or retry, as shown in
[Preview the team](#4-preview-the-team). Overrides apply to that start only and
are recorded in its staffing snapshot. A session profile that tries
`config set` is refused with `AUTHORITY_DENIED`.

## 4. Preview the team

A preview changes nothing and reserves nothing. Run it as the chief, so the
chief's own session is left out of the candidates:

```sh
cairn campaign preview --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --project demo --workspace "$WORKSPACE"
```

Read these fields in `data`:

| Field | Meaning |
| --- | --- |
| `ready` | Every role has a candidate |
| `assignments` | One entry per staffed role: `role`, `candidate_id`, `harness`, `model`, `route_id` and `rank`, plus `model_provenance` and `route_provenance` for an existing session |
| `blockers` | One entry per unstaffed role, with a `code` and `detail` |
| `excluded` | Candidates left out before ranking, with a `reason` such as `capacity_held` (another start holds it), `session_in_campaign`, `session_reserved` or `declined` |
| `effective_preferences` | The merged preferences the preview used |
| `snapshot_id` | A digest of the inputs and outcome; it changes when preferences or capacity change |

A candidate ID names its source: `session:AGENT_UUID` for an existing session,
or `launcher:NAME:SLOT` for a launcher slot.

A launcher slot's harness, model and route come from the launcher's checked
configuration. An existing session's assignment says how far you can trust
it. `model_provenance: "session_reported"` means the model is what the
session reported about itself. `session_configured` identifies a configured
fallback when there was no observation. `route_id: "existing-session"` with
`route_provenance: "unverified"` means Cairn has not checked which provider
or subscription the session uses. Use a launcher slot when a role must run on
a known route.

To try a different team for one request, add `--override-file PATH` or
`--role-override ROLE=JSON`, for example
`--role-override 'reviewer={"required_harness":"codex"}'`. Add `--dispatch`
to include the dispatch role. Dispatch is opt-in, but a requested dispatch is
required like every other role: the start becomes `ready` only after
dispatch enrolls.

## 5. Start the campaign

Start with the snapshot you reviewed. If preferences or capacity changed since
the preview, Cairn refuses instead of silently picking a different team.
Choose a request UUID and keep it: it is how you recover this start.

```sh
cairn campaign start --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --campaign export-dry-run --project demo --workspace "$WORKSPACE" \
  --description 'Add a --dry-run flag to the export command' \
  --expected-snapshot SNAPSHOT_ID --request-id START_UUID
```

The response has `start_id`, `state: "awaiting_lead"` and one entry in
`roles` per role, each `planned` with its selected `principal` or launcher.
Cairn holds that capacity for this start, so a concurrent start by another
chief gets different sessions. It sends the selected lead a notice asking it
to accept. A headless lead launches now; the other headless roles launch only
after the lead accepts.

If the lead role cannot be staffed, the start is refused with `INVALID_STATE`.
Any other role that cannot be staffed is recorded as `blocked` with its
blocker code, and the start still opens; retry that role when capacity is
available. Without `--expected-snapshot`, the start uses whatever team the
current inputs select.

Use `--description-file PATH` for a longer brief. Progress notices and the
result always go to the chief's own session inbox. Only an operator who
starts a campaign can send them to another session, with
`--reply-to agent/UUID`. A chief that names any session other than itself is
refused with `AUTHORITY_DENIED`.

Older clients can still send `--local` or `--shareable` for compatibility.
Neither flag makes a campaign private or changes staffing. Choose descriptions,
assignments and results suitable for hosted agents.

## 6. Accept as the selected lead

The selected lead runs this from its own session, with its own profile and
session IDs:

```sh
cairn campaign accept --token-file "$LEAD_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id LEAD_AGENT_UUID --execution-id LEAD_EXECUTION_UUID \
  --start-id START_ID --request-id ACCEPT_UUID
```

Cairn checks that the caller is the selected lead and refuses anyone else
with `AUTHORITY_DENIED`. It creates the campaign with the lead as root,
enrolls the builder and reviewer as workers and the documentarian in its
special role (and dispatch when chosen), and sends the chief the notice
"Campaign start NAME: ready (lead accepted)". Check the team with
`cairn team get --campaign export-dry-run`.

With dispatch, the builder and reviewer report to the dispatch session, and
dispatch and the documentarian report to the lead. A worker that enrolls
before dispatch reports to the lead until dispatch enrolls, then moves under
dispatch.

A lead that cannot take the work declines with a reason:

```sh
cairn campaign decline --token-file "$LEAD_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id LEAD_AGENT_UUID --execution-id LEAD_EXECUTION_UUID \
  --start-id START_ID --reason 'Already busy with a release' --request-id DECLINE_UUID
```

The start becomes `lead_unavailable`, the session is listed in `declined`,
and the other roles stay planned. Retry the lead role (step 8) to pick
another lead.

## 7. Follow progress

```sh
cairn campaign status --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --start-id START_ID
cairn campaign list --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" --state open
```

`status` also accepts `--campaign NAME` for the newest start of that
campaign, and `--snapshots` adds the full staffing decision. A start moves
through these states:

| State | Meaning |
| --- | --- |
| `awaiting_lead` | Waiting for the selected lead to accept |
| `lead_unavailable` | The lead declined or could not be reached; retry the lead role |
| `enrolling` | The lead accepted; headless roles are launching and binding |
| `ready` | Every required role is enrolled |
| `partial` | Some roles are enrolled and at least one failed or is blocked |
| `completed` | The lead recorded the result |
| `cancelled` | The chief, the campaign root or an operator cancelled the start |

Each entry in `roles` has a `state` (`planned`, `launching`, `bound`,
`enrolled`, `blocked`, `failed`, `declined` or `released`), its `mode`
(`existing` or `headless`), the `principal` and `execution_id` once bound, an
`attempt` count, and `required`, which is true for every role the start must
enroll, including a requested dispatch. `list --state open` returns starts that still need
attention.

The chief's inbox shows only the latest unread notice for each topic of a
start. A newer notice replaces an older one that is still pending,
whoever sent it. For example, the progress notice from a retry replaces the
launcher's earlier notice that the start was `partial`.

## 8. Recover after a restart or failure

- **The chief restarted.** Repeat `cairn campaign start` with the same request
  UUID and arguments. You get the existing start, not a second campaign.
- **The launcher host restarted.** The launcher service reconciles its role
  units when it starts. It resumes a saved native session that can resume and
  marks a lost launch failed. Run `cairn campaign reconcile --start-id
  START_ID` to bring the start's role states up to date.
- **A role failed or the lead declined.** Retry only that role. The other
  roles keep their sessions and capacity, and sessions that declined are not
  picked again.
- **A requested dispatch could not be staffed.** The start stays `partial`
  with a reason such as `not enrolled: dispatch failed (launch_failed)`. The
  builder and reviewer work under the lead in the meantime. Retry the
  dispatch role (`--role dispatch`); when the new dispatch session enrolls,
  the start becomes `ready` and the builder and reviewer move under it.

```sh
cairn campaign retry --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --start-id START_ID --role lead --request-id RETRY_UUID
```

The retried role gets a new candidate and its `attempt` count goes up.
Repeating the call with the same request UUID returns the same result. Omit
`--role` to retry every retryable role, and add `--override-file` or
`--role-override` to change the preferences for the retry. Only the chief,
the current campaign root or an operator can retry, reconcile or cancel a
start. The root is the accepted lead until it hands the campaign to another
session.

The preferences belong to the chief until the lead accepts. From then on, new
sessions join the lead's team. The chief can still retry, but only with the
accepted preferences: leave out the overrides, or repeat them unchanged. To
change staffing after acceptance, the current campaign root or an operator
runs the retry. Anyone else is refused with `AUTHORITY_DENIED`. The same
rule applies to a retry preview. The root can preview a retry with
`cairn campaign preview --start-id START_ID --role ROLE`, even for a start
that it did not create.

### A staffed role's session failed

For `session_mismatch`, read the failure detail first. Confirm the session
is still active, belongs to no other campaign, and has no conflicting
reservation or role. Then compare the harness, workspace and observed
model with the selected slot. Use the model ID the harness reports, including any provider
prefix or date. If a model is first observed after binding, Cairn checks it
at the next bind. If the launcher reports `INVALID_STATE` after a manual
configuration change, restore the previous settings. A registered slot
cannot change its specification while roles are reserved.

An interrupted bind uses the same request ID on retry. If the driver
exits unexpectedly, the launcher tries to resume its native session. It
waits at least 15 seconds between attempts. After three rapid restarts,
another exit fails the role with `driver_restart_limit`. Check the service
logs and the installed config and profiles before retrying. A changed
config or unreadable profile stops the launcher from taking new work.
The restart count resets after a quiet interval of over two minutes past
the next allowed resume. Check the journal for less frequent crashes.
If the API is down, the launcher keeps retrying failure reports at least
five seconds apart. Restore connectivity before replacing the role.

If the launcher host is permanently lost, only an operator can report the
bound failure without the launcher. A failure report needs both the attempt
and current execution IDs. If the root has promoted or reassigned someone,
check the team before retrying. A failure report does not undo a promotion.

The launcher fails a role whose session hits a quota or authentication
failure, or whose first turn fails, even after the role was bound or
enrolled. The role becomes `failed` and a `ready` start becomes `partial`.
The root gets a roster notice. The chief gets a `decide` notice that names
the role and the failure code. What to do next depends on the role:

- **Builder, reviewer, documentarian or dispatch.** Retry that role, as
  shown above. It gets a fresh session under the current root.
- **A lead that had not accepted.** The start becomes `lead_unavailable`.
  Retry the lead role to ask a new session to accept.
- **A lead that had accepted.** That session is the campaign root, so a retry
  cannot replace it. Retry is refused with `INVALID_STATE` and the message
  "move the campaign root with a coordinator handoff (current root or
  operator), then reconcile". The failed root cannot hand off, so an operator
  moves the root to a live session that is registered in the collection.
  Then the chief, the new root or the operator reconciles the start:

```sh
cairn ledger handoff --operator --repo "$COLLECTION" --campaign export-dry-run \
  --to-session NEW_ROOT_AGENT_UUID:NEW_ROOT_EXECUTION_UUID \
  --reason 'Lead session failed' --request-id HANDOFF_UUID
cairn team get --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --campaign export-dry-run
cairn campaign reconcile --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --start-id START_ID --request-id RECONCILE_UUID
```

`--operator` works directly on the store, so run it on the API host with
the same `CAIRN_HOME`. `team get` shows the new `root_agent`. After the
reconcile, the failed lead is `released` with reason `root_handed_off`, and
the new root carries on with the team.

### Transfer a healthy managed lead

Use a coordinator handoff when the current root is ready to leave. Finish
its leased deliveries first. Keep a record of the active assignments and
holds, and check the successor's current session before transferring.

For a headless lead that accepted the campaign, the transfer releases its
enrolled launch role in the same transaction, including on a ready start.
The launcher can then retire that attempt. The original acceptance stays
visible in the start history. A lead that was an existing session has no
managed process to retire.

Check the new root with `team get` and compare the continuing workers
and holds with the previous ledger. Check the predecessor's role for
`released` and `root_handed_off` and verify actual exit at its launcher
before reusing capacity. A released role by itself cannot prove exit.
The new root can use [the successor briefing](../campaign-successor-briefing.md)
to follow outstanding work.

### Cancel an open start

To stop a start that is still open (`awaiting_lead`, `lead_unavailable`,
`enrolling` or `partial`), cancel it. Roles that have not enrolled become
`released` and their capacity is free again; enrolled roles stay in the
campaign. A `ready` or finished start cannot be cancelled: close its campaign
with `cairn team set-campaign --inactive` as shown in step 9.

```sh
cairn campaign cancel --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --start-id START_ID --reason 'No longer needed' --request-id CANCEL_UUID
```

## 9. Record and read the reviewed result

When the reviewer has passed the work, the lead saves the reviewed result as
a note and records it on the start:

```sh
cairn agent --token-file "$LEAD_TOKEN_FILE" remember --repo "$COLLECTION" \
  --stdin < result.md
cairn campaign result --token-file "$LEAD_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id LEAD_AGENT_UUID --execution-id LEAD_EXECUTION_UUID \
  --start-id START_ID --outcome completed \
  --record-id RESULT_RECORD_UUID --version 1 \
  --summary 'Dry-run flag added; reviewer passed' --request-id RESULT_UUID
```

Only the campaign root or an operator can record the result. The outcome is
`completed`, `failed` or `abandoned`, and the start becomes `completed`. The
chief receives a notice whose source is the result note and whose summary is
your `--summary`. Like every notice from the start, its correlation ID is the
start ID. The chief reads the result at any time with:

```sh
cairn campaign result --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --start-id START_ID
```

`data.result` holds the `outcome`, the exact `result` record and version, the
`summary`, and who reported it and when.

When a start is `completed` or `cancelled`, the launcher stops that start's
headless roles on its next pass, every few seconds. It also stops a
role that was released, failed, declined, relaunched as a new attempt, or
taken by another session. Until a stopped role's process has exited, that
role still uses its slot. Existing sessions are not stopped.

Recording the result does not close the team. The campaign and its
membership stay active, so its sessions are not offered to another start.
When the work is finished, the lead closes the campaign:

```sh
cairn team set-campaign --token-file "$LEAD_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id LEAD_AGENT_UUID --execution-id LEAD_EXECUTION_UUID \
  --campaign export-dry-run --inactive --request-id CLOSE_UUID
```

## Start from chat with Hermes

Hermes is an optional chat gateway. It receives a message in a channel such
as Telegram or Signal, runs an agent turn in that chat's session, and replies
in the same chat. It can act as the chief with the same `cairn_campaign` tool
any other agent uses. Cairn does not depend on Hermes or on a terminal
multiplexer, and Hermes keeps the mapping between a start and the chat that
asked for it.

### Install

This works with a stock Hermes release; no patched Hermes is needed.
Configure your external channels once in Hermes, with `hermes gateway setup`,
including the users each connector allows. The steps below change one Hermes
profile; the default profile is `~/.hermes`. For a named profile, use its
directory and run each `hermes` command as `hermes -p PROFILE ...`.

1. Install the Cairn MCP server with the messaging tools. Run the installer
   with the Python environment that belongs to Hermes. Its defaults match
   one particular deployment, so read its `--help` and pass the paths for
   your installation; see [Hermes installation](../hermes-lifecycle.md#installation).

   ```sh
   ~/.hermes/hermes-agent/venv/bin/python scripts/install-hermes-integration.py \
     --hermes-home "$HOME/.hermes" --messaging
   ```

   `--messaging` adds the messaging tools, including `cairn_campaign`.
   Without it, a fresh installation exposes memory tools only. A later
   reinstall keeps an enabled `--messaging` even when you leave the flag out.

2. Allow the Cairn plugin to start turns in gateway chats. Hermes refuses
   plugin messages into a gateway session unless the profile grants this
   consent explicitly:

   ```sh
   hermes config set plugins.entries.cairn-coordination.allow_gateway_injection true
   ```

   The profile's `config.yaml` then contains:

   ```yaml
   plugins:
     entries:
       cairn-coordination:
         allow_gateway_injection: true
   ```

   Without this grant, the chief can still start campaigns from a chat, but
   progress and results wait until someone next writes in that chat.
   Removing the grant later refuses further wakes.

   The plugin must run inside the gateway process. Keep `plugins.isolation`
   at its default, `in_process`, and check it:

   ```sh
   hermes config get plugins.isolation
   ```

3. Install the session presence and coordination plugin for the same
   profile. It registers each Hermes conversation as its own Cairn session,
   so the chief can receive progress and results. Its defaults also name one
   deployment, so pass your API socket, profile and collection:

   ```sh
   python3 scripts/install-agent-coordination.py --harness hermes \
     --binding hermes --settings "$HOME/.hermes" \
     --socket "$CAIRN_HOME/api.sock" --token-file "$CHIEF_TOKEN_FILE" \
     --repo "$COLLECTION" --native-delivery --idle-wakeup --no-herdr
   ```

   `--idle-wakeup --no-herdr` wakes an idle chat through Hermes's own gateway
   instead of a terminal multiplexer. The installer copies the plugin to
   `plugins/cairn-coordination/` in the profile, enables it in `config.yaml`
   without changing your other settings, and installs the normal
   `cairn-presence.service` user watcher. Add `--no-service` when a watcher
   already manages the same coordination root. See
   [native presence adapters](../agent-sessions.md#native-presence-adapters).

4. Make sure the Hermes gateway's environment has the directory that holds
   `cairn` and `cairn-lifecycle`, for example `~/.local/bin`, on `PATH`. Then
   restart the gateway and any Hermes CLI so they load the new plugin and
   configuration, and check the tool:

   ```sh
   hermes gateway restart
   hermes mcp test cairn
   ```

   The output must list `cairn_campaign`. Inside Hermes the tool appears as
   `mcp__cairn__cairn_campaign`.

### Ask from chat

In a Telegram or Signal chat with your Hermes bot, ask for the work in plain
language:

> Start a campaign in project demo to add a --dry-run flag to the export
> command. Show me the team first.

The Hermes agent calls `cairn_campaign` with `action: "preview"` and shows
the proposed lead, builder, reviewer and documentarian. After you confirm, it
calls `action: "start"` with the preview's `snapshot_id` and a new
`request_id`, and reports the `start_id`. To check at any time, ask "what is
the status of the export campaign?", and Hermes calls `action: "status"`.

Progress notices and the final result go to the Cairn session of the chat
that started the campaign. When that chat is idle, Cairn wakes the same
gateway session through Hermes's durable automation queue, and each chat
has its own queue. Hermes runs a turn in that session and replies in the
original chat and thread, so the person who asked sees the lead's acceptance
and the reviewed result there.

Cairn wakes only a chat where a person has already written to the bot; it
never opens a new chat. Each wake still needs the connector's current grant
for that user, so a user the connector no longer allows is refused. Each
wake carries a stable client ID, so a retry after a restart replays the
queued message instead of posting it twice. If a new conversation replaces
the chat's session, wakes addressed to the old session are refused, the new
session takes over the route, and the old session ends. Other chiefs, including Hermes CLI conversations, receive the same
notices through their native inbox delivery.

One Hermes gateway can serve several conversations through one MCP server.
When more than one of its conversations is online, the tool cannot tell which
session is calling and refuses with `IDENTITY_AMBIGUOUS`. The conversation's
own Cairn session line, which the coordination plugin adds to its first turn,
names its agent UUID and execution UUID: "Cairn session agent-N has inbox
... Use agent UUID ... and execution UUID ...". Ask Hermes to pass those two
values as `agent_id` and `execution_id` in the `cairn_campaign` call. Never
use another conversation's IDs or a display name such as `agent-12`.

### The same request from the CLI

These commands do exactly what the Hermes agent did, and work without Hermes:

```sh
cairn campaign preview --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --project demo --workspace "$WORKSPACE"
cairn campaign start --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --agent-id CHIEF_AGENT_UUID --execution-id CHIEF_EXECUTION_UUID \
  --campaign export-dry-run --project demo --workspace "$WORKSPACE" \
  --description 'Add a --dry-run flag to the export command' \
  --expected-snapshot SNAPSHOT_ID --request-id START_UUID
cairn campaign status --token-file "$CHIEF_TOKEN_FILE" --repo "$COLLECTION" \
  --start-id START_ID
```

## MCP

Agents use one MCP tool, `cairn_campaign`, which the Cairn MCP server offers
when it runs with messaging tools (`cairn mcp --messaging`). Each call passes
an `action` and a `params` object. Mutations also take a `request_id`: reuse
it to retry safely. When the server cannot tell which session is calling,
add `agent_id` and `execution_id`.

| `action` | CLI equivalent | Main `params` |
| --- | --- | --- |
| `help` | `cairn campaign --help` | None |
| `config_get` | `cairn campaign config get` | `project`, `revision`, `effective` |
| `preview` | `cairn campaign preview` | `project`, `workspace`, `overrides`; for a retry preview, `start_id` and `roles` |
| `start` | `cairn campaign start` | `campaign`, `project`, `workspace`, `description`, `overrides`, `expected_snapshot_id`, `reply_to` (another session's inbox: operators only) |
| `accept`, `decline` | `cairn campaign accept`, `decline` | `start_id`, `reason` |
| `status` | `cairn campaign status` | `start_id` or `campaign`, `snapshots` |
| `list` | `cairn campaign list` | `chief`, `state`, `after`, `limit` |
| `retry` | `cairn campaign retry` | `start_id`, `roles`, `overrides`, `expected_snapshot_id` |
| `result` | `cairn campaign result` | `start_id`; to record: `outcome`, `result: {record_id, version}`, `summary` |
| `cancel`, `reconcile` | `cairn campaign cancel`, `reconcile` | `start_id`, `reason` |
| `launchers` | `cairn campaign launchers` | `name`, `include_offline`, `limit` |

There is no MCP action for writing stored preferences; that stays with the
operator CLI. Call `action: "help"` first. It returns every action with its
parameters, the preferences schema, the start and role states, and the
blocker codes, without contacting the store.

## Refusals and blocked roles

A preview or start lists each role it cannot staff in `blockers`:

| Code | Meaning | What to do |
| --- | --- | --- |
| `capacity_unavailable` | No session or launcher slot is available for this workspace | Start a session in the workspace, allow the workspace in a launcher, or check `excluded` |
| `required_capability_unavailable` | No candidate has every `required_capabilities` entry | Add the capability to a launcher slot, or relax the preference |
| `cross_model_unavailable` | The builder and reviewer need different known models | Offer another model on separate capacity and preview again |
| `required_selector_unavailable` | No candidate matches `required_harness` or `required_model` | Configure a matching slot, or relax the preference |
| `permission_route_unavailable` | No matching candidate offers a route in `allowed_routes` | Check the route names in the launcher and the preference |
| `launch_unavailable` | Matching routes exist but none is ready now | Read `route_reasons`, for example `quota_exhausted` or `session_occupied` |
| `distinct_capacity_unavailable` | Candidates exist, but other roles already need them | Add capacity: each role needs a different session or slot |

Commands refuse with these codes:

| Code | When | What to do |
| --- | --- | --- |
| `AUTHORITY_DENIED` | A session other than the selected lead accepts or declines; a chief names another session in `--reply-to`; someone other than the root records the result; someone other than the chief, the root or an operator retries, reconciles or cancels; someone other than the root or an operator changes staffing after the lead accepted; a session profile writes preferences | Run the command from the right session, or as the operator |
| `VERSION_CONFLICT` | The preview changed since `--expected-snapshot`; the campaign name already has an open start; the preferences revision is stale | Preview again, choose another campaign name, or reread the revision |
| `INVALID_STATE` | The lead role cannot be staffed; you cancel or retry a start that is no longer open; you retry an accepted lead | Add capacity or change preferences and preview again; close an accepted campaign with `cairn team set-campaign --inactive`; for a failed accepted lead, hand off the campaign root and reconcile (step 8) |
| `INVALID_REQUEST` | Missing session identity on start, a decline without `--reason`, or an unknown MCP action | Fix the arguments |
| `AUTHORITY_DENIED` from a launcher | The launcher's `token_file` belongs to a profile without `--campaign-launcher`, such as the chief or `roles` profile | Point `token_file` at the dedicated launcher profile. Keep `session_token_file` on the ordinary profile. |

An idle session that still has unsettled inbox deliveries is not offered as a
candidate. Settle its inbox, then preview again.

## Turn it off

- Stop new headless launches and keep the launcher from starting at login:
  `systemctl --user disable --now cairn-campaign-launch-starter.service`.
  Each running role is its own user unit,
  `cairn-campaign-role-PREFIX-ATTEMPT_ID.service`, and keeps running. Stop
  one with `systemctl --user stop`, using the `unit_prefix` and attempt that
  `cairn-campaign-launch status --config FILE` prints. When the launcher
  starts again, it stops the roles of finished or cancelled starts and
  resumes the rest. With `"unit_mode": "process"`, a role process that an
  earlier launcher started is asked to stop itself. The launcher never
  signals a process ID read from disk.
- Remove a launcher with
  `python3 scripts/install-campaign-launcher.py --uninstall --name starter --home "$CAIRN_HOME"`.
  Uninstall refuses while the launcher still runs roles, so finish or cancel
  their campaigns first. It stops the service, withdraws the launcher's
  registration so that previews no longer offer its slots, and removes the
  unit and configuration. With `--no-activate`, it removes only the files.
- Return a stored layer to the built-in topology by writing an empty
  preferences object at the next revision:
  `printf '{}' | cairn campaign config set --operator --repo "$COLLECTION" --stdin --expected-revision N`.
- Cancel an open start with `cairn campaign cancel --start-id START_ID`, and
  close an accepted campaign with `cairn team set-campaign --inactive`. Its
  ledger and result remain readable.
