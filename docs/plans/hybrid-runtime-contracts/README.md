# Hybrid runtime release contracts

Go lifecycle (`cmd/cairn-lifecycle`, `cmd/cairn-stage-lifecycle`,
`cmd/cairn-codex-launch`, `internal/lifecycle/*`) and the standalone Rust
semantic worker (`rust/semantic-backend/`, `scripts/semantic_package.py`,
`scripts/semantic_qualify.py`) are implemented, cut over on `proximal`
(`3740b723`, `42b45658`, `2046de3a`), and documented in maintained guides:

- [Architecture](../../developer/architecture.md) and [decision 0020](../../decisions/0020-hybrid-runtime.md)
- [Lifecycle capability map](../../reference/lifecycle-slices.md) and [installed lifecycle generations](../../lifecycle-bundles.md)
- [Stage lifecycle selections](../../operator/lifecycle-staging.md)
- [Offline Rust semantic package](../../semantic-package.md) and [persistent semantic retrieval](../../persistent-semantic-retrieval.md)

The remaining open contract in this directory is
[release.md](release.md), which holds the post-cutover observation-window,
semantic full-rebuild, per-harness behavior/recovery, multi-host scope,
maximum-document disposition, and final signoff gates (`R-08`, `R-09`, `HC-05`,
`HC-06`) that must be verified before closing `CAIRN-301`.
