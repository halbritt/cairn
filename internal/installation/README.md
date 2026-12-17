# Installation record and checked generation management

`internal/installation` manages per-harness Cairn plugin installation records (`cairn.installation/1`) under `$CAIRN_HOME/installations/<id>.json` when `CAIRN_HOME` is set, otherwise `$XDG_CONFIG_HOME/cairn/installations/<id>.json` (`~/.config/cairn/installations/<id>.json`), and their checked Go-only lifecycle generations.

- Records are stored in `0700` owner-only directories as `0600` regular files under `flock`, decoded with `value.DecodeBytesWithObjectPolicy(..., value.DuplicateReject)` and checked to re-encode byte-for-byte (rejecting unknown, duplicate, case-variant, and non-UTF-8 fields).
- `Store.Update` enforces `CheckAccessNotWidened`, refusing collection, destination, or access widening (`read-only` < `memory` < `messaging`).
- `StageUnboundGeneration` builds a Go-only (`cairn.lifecycle-compatibility/2`, `cairn.inbox-recall-binding/3`, `enabled: false`) generation and checked Go launchers using `internal/lifecycle/install` and `memoryhost.CheckedLauncherBytes`.
- `AdoptBoundGeneration` verifies and adopts an existing bound `/2` generation unchanged without modifying its manifest, receipt, binding, binary, launchers, or profiles.
- `VerifyGeneration` delegates receipt, profile, and binding verification to `coordination.CompatibilityContext` and `binding.VerifyOrdinaryLauncher`, and requires every launcher pin to match the one rebuilt from that generation's receipt and anchors.
- `UpgradeUnboundGeneration` stages a new unbound generation, re-checks before save that the stored generation did not change, and retains the prior generation in `previous` without altering installed plugin package files.
