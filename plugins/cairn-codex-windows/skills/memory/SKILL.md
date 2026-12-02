---
name: memory
description: Recall Cairn decisions, preferences, lessons, or handoffs when starting or resuming work. Save selected findings and correct existing notes when a durable change is worth sharing.
---

# Use shared Cairn memory

Discover the installed plugin’s Cairn MCP tools by operation name. Use the tool names reported by the current Codex session.

For recall, call `cairn_search` with the project and task terms. Pass each relevant result's complete `pull_arguments` to `cairn_pull`. Read required and competing records in full. Check saved guidance against current source and the user's latest direction before applying it.

For a lasting decision, correction, or reusable finding, search for an existing note first. If the same fact is already recorded, skip the write. To correct a record, pull its full body and call `cairn_edit` with its ID and current version. For a new note, call `cairn_remember` with the project, selected finding, and evidence in the body. Use `shareable: true` for material intended for hosted agents. Keep credentials, private Council content, and raw conversations out of shared memory.

Give each write a fresh UUID as its `request_id`. If the result is uncertain, retry with the same UUID and arguments. Confirm the returned record ID and version before reporting a save.
