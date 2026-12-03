# Memory writes in a campaign with a documentarian

When a campaign has a documentarian, a worker's durable guidance goes to that
editor as a proposal. This page gives the rule that the store applies to
ordinary memory writes, how a client names its writer, and how workstream
checkpoints stay recoverable.

A campaign without a documentarian changes nothing. A caller that names no
session writes as before.

## The rule

The store applies the rule inside the write transaction. It applies to a
write when all of these are true:

- The write names a writer: a registered session of the authenticated profile.
- That session is an active `worker` or `lead` of an active campaign.
- The campaign has an active documentarian binding.
- The record would enter repository recall: its scope has task `*` and run `*`.
- The record is not a registered workstream checkpoint.

Then the store does not create or change the repository record. It saves the
text as a proposal for the documentarian: an `observation` record in scope
`campaign/<campaign>`, written in the name of the worker, with one pending
entry for the editor. The reply carries a `documentarian` object:

```json
{
  "record_id": "PROPOSAL_OR_UNCHANGED_TARGET_UUID",
  "version": 1,
  "documentarian": {
    "campaign": "CAMPAIGN",
    "disposition": "pending",
    "proposal": {"record_id": "PROPOSAL_UUID", "version": 1},
    "target": {"record_id": "TARGET_UUID", "version": 3},
    "holder": "agent/EDITOR_UUID",
    "binding_revision": 2,
    "editor_online": true
  }
}
```

| Operation | Routed result |
| --- | --- |
| `create` | The reply names the proposal record. No `target`. |
| `revise`, `append`, `replace`, `set-sections`, `cite`, `edit` | The reply names the unchanged target and its current version. `target` is the version that the worker read. |
| `supersede`, `delete` | Refused with `AUTHORITY_DENIED`. Submit a proposal that names the record. |

A routed reply carries references and no record text. Read the proposal with
the usual read operations.

The text of a record decides nothing. A note that starts with `Handoff:` is
guidance like any other note.

An edit is checked before it is routed. A wrong `expected_version` is
`VERSION_CONFLICT`. An invalid `replace` or `set-sections` request is refused
as before.

These writers keep the ordinary path:

- A caller that names no session, and a conversation that never registered one.
- A session that is in no campaign, or in a campaign without a documentarian.
- The current campaign root and the current documentarian.
- Any writer, for a record with a task or run scope.

## Receipts and retries

The proposal and the receipt of the request commit together. A retry with the
same request UUID returns the same reference. A worker gets this receipt
while the documentarian is offline.

The store checks a routed reply against current state each time, also on a
retry:

| Condition on a retry | Reply |
| --- | --- |
| The caller is not the writer of the proposal | `IDEMPOTENCY_CONFLICT` |
| The proposal or its target was withdrawn, or the destination can no longer read it | `PAYLOAD_UNAVAILABLE` |
| The writer is no longer a member of a campaign that the destination can read | `AUTHORITY_DENIED` |
| None of these | The reference, with the current `disposition`, `holder`, `binding_revision` and `editor_online` |

`disposition` is `pending` until the documentarian reviews the proposal. Then
it is `accepted`, `declined` or `reviewed`. After the documentarian is
unenrolled, the reply names no `holder`.

The request stays committed in each case.

## Managed documents

The campaign brief and the documentarian's topic notes are managed documents.
Every ordinary edit path and `supersede` refuse a managed document with
`AUTHORITY_DENIED`, for every caller. Ordinary `delete` refuses it with
`FORGET_REQUIRED`. The documentarian changes it through its editorial update. A worker submits a proposal that names the
version it read as the target.

## Sensitivity

A proposal takes the sensitivity of its campaign, and the documentarian reads
material of that sensitivity. A worker's `local` note is therefore not routed
into a `shareable` campaign: it would be disclosed, or it would wait for an
editor that cannot read it. The write is refused with
`DESTINATION_PROHIBITED`. Save the note as shareable to propose it, or keep it
at task scope. The same refusal applies to an edit of a `local` record.

In the MCP tools, `cairn_remember` saves a local note unless `shareable` is
true. A worker in a shareable campaign sets `shareable` for repository-wide
guidance.

Lifecycle capture continues after this refusal: it saves the workstream
checkpoint and then reports the refused note.

## Name the writer

A managed client names the session that it writes for. The name selects a
session that the authenticated profile registered in the collection of the
write. It is not a credential.

| Client | How it names the writer |
| --- | --- |
| MCP `cairn_remember` and `cairn_edit` | The host conversation: `--native-session`, the `CLAUDE_CODE_SESSION_ID` of the process, or the Codex thread of the tool call. A facade that finds its session by host process is described below. |
| `cairn agent` | `--agent-id` with `--execution-id` (a bound session), or `--writer-session NATIVE_ID`. |
| OpenCode native memory tools | The adapter passes the tool call’s session ID to the Cairn CLI with `--writer-session`. |
| Hermes explicit memory tools | Hermes invokes the ordinary MCP facade. A process-bound messaging facade resolves the registered host conversation as described below. |
| Lifecycle capture | The session ID of the hook event, marked as finalization. |
| API | The `Cairn-Writer` header, or the session headers. |

`Cairn-Writer` is the unpadded base64url form of one JSON object. Send an
agent UUID with its execution UUID, or a native session ID alone:

```json
{"agent_id": "AGENT_UUID", "execution_id": "EXECUTION_UUID"}
```

```json
{"native_session_id": "HOST_CONVERSATION_ID"}
```

The header is not part of the request body. It does not change the
idempotency identity of a request. Do not send it with the session headers.

The store resolves and fences the writer in the write transaction:

| Writer | Result |
| --- | --- |
| An agent with its current execution | The writer. |
| An agent UUID that the profile did not register in this collection | `NOT_FOUND` |
| An execution that was replaced, that predates a restore, or that has left | `STALE_SESSION` |
| A native session ID with one live registration | The writer. |
| A native session ID with several live registrations | `INVALID_REQUEST` |
| A native session ID with no registration | The ordinary write. |
| A native session ID whose registrations have all ended | `STALE_SESSION` when one of them is a member of a campaign with a documentarian. If not, the ordinary write. |
| A malformed or repeated header | `INVALID_REQUEST` |

Thus a session cannot leave to avoid the editor, and a previous execution
never acts for its successor.

### A facade bound to its host process

An MCP facade with the inbox tools and no declared conversation finds its
session through the coordination state of its host process. For a memory
write it names its writer as follows:

| What the facade finds | Result |
| --- | --- |
| One online session for the host process | That session is the writer. |
| Several online sessions for the host process | The write is refused with `IDENTITY_AMBIGUOUS`. |
| The session lookup fails | The write is refused with the error of the lookup. |
| No online session, and the state names one conversation at the nearest process | That conversation is the writer. The store then fences an ended campaign identity. |
| No online session, and the state names several conversations at the nearest process | `IDENTITY_AMBIGUOUS` |
| The state root, a binding, a session state or the process ancestry cannot be read, or the read takes more than 3 seconds | `IDENTITY_UNKNOWN` |
| The state was read in full and names no conversation for the host process, or the state root was never provisioned | An ad-hoc caller: the ordinary write. |

The read is bounded by time, not by the number of session states. A facade
without the inbox tools, a declared conversation, the Codex thread of a tool
call and `cairn agent` without session flags are not affected.

### Finalization

Lifecycle capture can run after its session has left. It is the one client
that sets `"finalization": true` in its writer. The store then admits the one
execution that has just left, for these writes only:

- the workstream checkpoint;
- durable notes, which are saved as proposals when the campaign has a
  documentarian. A retired root or documentarian holds no role, so its notes
  are proposals too.

A replaced execution is refused also with `finalization`.

Enforcement covers writes that name a writer. A shared profile credential
alone does not tell a worker from a solo caller.

## Workstream checkpoints

A workstream checkpoint holds the recoverable state of one workstream. Its
first line is `Handoff: <project> / <workstream>`. It is not curated: a worker
keeps it while the documentarian is offline.

A record is a checkpoint because the checkpoint operation saved or adopted
it. The store keeps a registry of these records with the identity that last
saved each one. Migration 105 adopts the handoff notes that exist.

The `workstream-checkpoint` operation saves a checkpoint:

```json
{
  "request_id": "NEW_REQUEST_UUID",
  "repo": "/path/to/repo",
  "body": "Handoff: cairn / quota reporting\n\nNext: run the browser check.",
  "previous": {"record_id": "CHECKPOINT_UUID", "version": 4},
  "sensitivity": "shareable"
}
```

- With `previous`, the store rewrites that version. The record must be a
  registered checkpoint, or a handoff note that the operation can adopt. A
  changed version is `VERSION_CONFLICT`. A rename onto a title that another
  checkpoint has is `VERSION_CONFLICT`, and so is the adoption of a note
  whose title another checkpoint has.
- Without `previous`, the store looks for a registered checkpoint with the
  same title. If there is none, it creates and registers the record. If one
  exists with the same body, the reply names it with `unchanged`. If one
  exists with another body, the reply is `VERSION_CONFLICT` and names the
  record to read.

Thus a successor session never makes a second record for one workstream. A
successor writes with its own current identity and names the version that it
read.

The clients use the operation as follows:

| Client | Checkpoint path |
| --- | --- |
| Lifecycle capture | `workstream-checkpoint` for the workstream of a named conversation. |
| MCP `cairn_remember` | `workstream-checkpoint` when a named conversation saves a repository-wide note that starts with `Handoff: `. |
| MCP `cairn_edit` and the ordinary edit operations | An edit of the body of a registered checkpoint is applied when the record is a checkpoint before and after and its title is unchanged. An edit that changes the title is refused with `AUTHORITY_DENIED`, for every caller: only the checkpoint operation renames a workstream. An edit that turns the checkpoint into other text, or changes its kind, is a change to guidance and is routed. A local checkpoint is `NOT_FOUND` to every ordinary edit from a destination that cannot read local material. |

A client uses the operation only when the server declares it. The `version`
operation returns `write_capabilities`, schema `cairn.write-capabilities/1`,
with `writer` and `workstream_checkpoint`. The declaration describes the
server binary and reads no database.

| The client reads | It uses |
| --- | --- |
| No `write_capabilities` (an older server) | The ordinary `create` or `revise`. |
| `workstream_checkpoint` true | `workstream-checkpoint`. |
| A schema that it does not know, or no answer | No write. It reports the error. |

A refusal of the operation is final and is not retried as an ordinary write.
On a database without the registry the operation answers `SCHEMA_MISMATCH`;
apply the migrations.

A member of a local campaign with a documentarian keeps a local checkpoint. A
new checkpoint is saved as local. A shareable checkpoint is not rewritten with
material from that campaign, and a hosted destination cannot keep the
checkpoint: both are `DESTINATION_PROHIBITED`. A destination that cannot read
local material does not learn that a local checkpoint exists.

## Limits

- The checkpoint operation accepts any text below the title. Text that a
  worker saves as a checkpoint is not reviewed.
- An enrolled worker’s completion retains explicit scope labels in exact history.
  The editor receives the result as evidence and ordinary repository recall
  omits its body. See the [campaign documentarian guide](guides/campaign-documentarian.md).
- The audited transitions and the forgetting workflow keep their own
  authority.
- A routed edit of a record with applicability pins is refused whole with
  `PAYLOAD_UNAVAILABLE`: the proposal store does not take evidence that needs
  narrower applicability. The coordinator or the documentarian corrects such
  a record.
- A write that names no writer is not routed.
- A member of a local campaign cannot continue a shareable checkpoint that
  existed before. It starts a local record for the workstream.
