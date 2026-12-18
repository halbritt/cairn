# Hybrid runtime release contracts

Go lifecycle (`cmd/cairn-lifecycle`, `cmd/cairn-stage-lifecycle`,
`cmd/cairn-codex-launch`, `internal/lifecycle/*`) and the standalone Rust
semantic worker (`rust/semantic-backend/`, `scripts/semantic_package.py`,
`scripts/semantic_qualify.py`) are covered in these guides.

- [Architecture](../../developer/architecture.md) and [decision 0020](../../decisions/0020-hybrid-runtime.md)
- [Lifecycle capability map](../../reference/lifecycle-slices.md) and [installed lifecycle generations](../../lifecycle-bundles.md)
- [Stage lifecycle selections](../../operator/lifecycle-staging.md)
- [Offline Rust semantic package](../../semantic-package.md) and [persistent semantic retrieval](../../persistent-semantic-retrieval.md)

[Release verification](release.md) describes the accepted scope of
`CAIRN-301`, the follow-up for deferred clients in `CAIRN-991` and the
checks to repeat when a release changes.
