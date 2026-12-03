# Verification records

The repository does not keep dated run logs, review receipts, or superseded
transition drafts; see
[decision 0023](../decisions/0023-repository-holds-current-contracts.md).

Maintained fixture contracts live under [developer docs](../developer/testing.md)
and [operator docs](../operator/lifecycle-staging.md):

- [Native Agy hook fixture](../developer/native-agy-hook-fixture.md) (`scripts/check_r04_native_agy.py`)
- [Native Claude hook fixture](../developer/native-claude-hook-fixture.md) (`scripts/check_r04_native_claude.py`)
- [Native Codex hook fixture](../developer/native-codex-hook-fixture.md) (`scripts/check_r04_native_codex.py`)
- [Stage lifecycle selections](../operator/lifecycle-staging.md#disposable-native-opencode-check) (`scripts/check_r04_native_opencode.py`)
- [Offline Rust semantic package](../semantic-package.md) (`scripts/check_semantic_offline_package.py`, `scripts/check_semantic_transition.py`)

Earlier dated CAIRN-301 characterization and pre-cutover drafts remain in Git
history (`git show 2046de3a:docs/verification/<name>`). Active post-cutover
verification evidence is tracked in the hosted Cairn campaign ledger and Plane rather
than committed markdown logs.
