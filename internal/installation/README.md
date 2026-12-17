# Installation record and checked generation management

`internal/installation` manages per-harness Cairn plugin installation records (`cairn.installation/1`) under `$XDG_CONFIG_HOME/cairn/installations/<id>.json` (`~/.config/cairn/installations/<id>.json` by default) and their checked lifecycle generations.

- Records are stored in `0700` owner-only directories as `0600` regular files under `flock`, decoded strictly with unknown fields, duplicate keys, trailing data, and invalid Unicode refused.
- `StageUnboundGeneration` builds a Go-only (`cairn.lifecycle-compatibility/2`, `cairn.inbox-recall-binding/3`, `enabled: false`) generation and checked Go launchers using `internal/lifecycle/install`.
- `AdoptBoundGeneration` verifies and adopts an existing bound generation (`cairn.lifecycle-compatibility/2` or `/1`) without modifying its manifest, receipt, binding, binary, or profiles.
- `VerifyGeneration` verifies the manifest, receipt, binding, profiles, staged binary, and staged launchers on disk.
- `UpgradeUnboundGeneration` stages a new unbound generation and retains the prior generation in `previous` without altering installed plugin package files.
- `CheckAccessNotWidened` refuses widening collection, destination, or access level (`read-only` < `memory` < `messaging`).

Hook dispatch (`internal/lifecycle/harnesshook/`), `cmd/cairn-lifecycle`, `cmd/cairn mcp --installation`, and `cmd/cairn plugin` (`internal/plugininstall/`) remain separate pieces.
