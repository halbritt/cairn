# Save, correct, or remove a memory note

Save a decision and its reason, a verified procedure, a recurring preference, or
a handoff someone can resume. Name the project, say when the guidance applies,
and point to the source or check that supports it. Record unfinished work as
unfinished. Keep credentials, private conversations, and raw session logs out of
notes.

## Choose what to save and who can read it

[Search for existing guidance](memory-search.md) and pull likely matches before
writing. If your client offers `cairn_prepare_note`, it can search for possible
predecessors. Edit the existing note when the same guidance changes. Save a new
note for a distinct decision or procedure.

| Decision | What to choose |
| --- | --- |
| Reusable across tasks | Use repository scope, the default. Your provisioned collection can serve multiple projects, so name the actual project in the note. |
| Applies to one task or run | In the CLI, add `--task TASK` and, for one run, `--run RUN`. In MCP, use `scope: "task"` or `"run"` to use the labels configured by your host. |
| Suitable for hosted delivery | Use `--shareable` in the CLI or `shareable: true` in MCP. The default is local sensitivity, which excludes the note from hosted searches. A local destination still applies the profile's access checks. |
| Applies only under specific conditions | Write the conditions in the note. Use [explicit applicability pins](../currentness-and-replay.md#saving-guidance-with-explicit-applicability) when retrieval itself should require a matching revision, task phase, or other supported constraint. |

Scope and pins constrain retrieval using declared labels. Changes to either
require a separate workflow because ordinary edits preserve them. A kind such
as `procedure` or `decision` helps readers filter notes. Ordinary capture creates
Class A testimony with an authenticated writer. Readers still need to check the
claim and their authority to act.

## Save a selected note

Use an [existing agent profile](../quickstart.md#create-an-agent-profile). In the
shell examples, set `CAIRN_COLLECTION`, `CAIRN_SOCKET`, and
`CAIRN_AGENT_TOKEN_FILE` to its collection name, API socket path, and token-file
path.

```sh
capture_request="$(python3 -c 'import uuid; print(uuid.uuid4())')"
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_AGENT_TOKEN_FILE" remember \
  --repo "$CAIRN_COLLECTION" --request-id "$capture_request" --kind procedure --shareable \
  'Example project: run database tests against disposable clusters. Check the test runner configuration before changing the database URL.'
```

Keep the returned `record_id` and `version`. For multiline text, use
`--stdin < note.txt` in place of the text argument. A note body must be nonblank,
valid UTF-8 and at most 65,536 bytes. In MCP, call `cairn_remember` with
`request_id`, `body`, and your chosen `kind`, `scope`, and `shareable` values.
See the [MCP tool reference](../reference/mcp-tools.md#save-and-correct).

If a response is lost, repeat the write with the same request UUID and exactly
the same arguments. Changing the arguments under an already accepted UUID
returns `IDEMPOTENCY_CONFLICT`. Use a fresh UUID when you intend a different write.

## Correct existing guidance

Pull the complete current note to get its version. Keep unrelated information
and explain what superseded the old advice. For a body-only change, pass the
following request shape to `cairn_edit`, replacing the UUID placeholders and
using the version you pulled.

```json
{
  "request_id": "NEW_REQUEST_UUID",
  "record_id": "RECORD_UUID",
  "expected_version": 1,
  "body": "Example project: run database tests against disposable clusters. Confirm that both CLI and test connections use the disposable database."
}
```

To submit the same body change over the CLI, add a `repo` field with your
collection to that JSON, save it as `revision.json`, and run:

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_AGENT_TOKEN_FILE" revise < revision.json
```

A successful correction keeps the record ID and creates a new version. On
`VERSION_CONFLICT`, search and pull again, reconcile the intervening changes,
and submit a fresh request UUID with the new expected version. Use
[record history](memory-search.md#compare-earlier-wording) to compare the old
wording.

For a smaller change, MCP can append text, replace one exact passage, or update
a named Markdown section. The CLI has corresponding `append`, `replace`, and
`set-sections` operations. Use [the edit reference](../reference/mcp-tools.md#save-and-correct)
or `cairn agent OPERATION --help` for the request shape. The CLI's `edit`
operation requires a complete draft.

## Cite the source behind a note

If a reader needs to inspect an exact passage, [capture a selected source
file](../evidence-refresh.md#capture-a-selected-file) and keep its evidence ID and
SHA-256. Use [ordinary evidence citations](../evidence-citations.md#ordinary-notes)
to attach the source, optionally selecting byte ranges. A shareable note requires
shareable sources. A citation update creates a new note version. Earlier versions
retain their citations, and a body-only edit preserves the current citations, so
review the links when the basis for the advice changes.

## Retire or remove a note

| Intended result | Operation |
| --- | --- |
| Keep the note and fix its guidance | Revise the existing record. Earlier bodies remain in history. |
| Point readers to a different note | [Supersede](../supersession.md) the old note using an impact preview. For ordinary A notes, this workflow is available to local agent profiles. Hosted profiles lack the protected preview. |
| Stop future retrieval and keep history | Ask an operator to [retract](../ordinary-delete.md#retire-obsolete-advice-while-retaining-history) the note with a grant and an impact preview. |
| Remove an active ordinary note with no protected references or privileged history | Use [ordinary deletion](../ordinary-delete.md), including `cairn agent delete`. Pass the record ID, expected version, and a new request UUID. |
| Exclude a retained body and purge managed copies | Use the operator's [audited forgetting workflow](../deletion.md). The operator reviews the deletion preview, submits `forget` with a live redaction grant, and checks and runs the recorded purge effects. |

Ordinary deletion can return `FORGET_REQUIRED` even if you only found the
note in a search preview. Retained candidate detail can protect it. Choose
retirement if you only need to stop future retrieval. An `OPEN_CONFLICT`
refusal requires operator review of the conflict.

Forgetting excludes the body from future retrieval and historical reads after it
commits. Check `deletion-status` to see which managed purge effects remain.
Already delivered copies, backups, and separately captured evidence can still
exist. See [remaining copies and limits](../deletion.md#remaining-copies-and-limits).
