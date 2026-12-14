# Coordination demo

In the sample `Orchard` export fixture, architecture rules require UTC
timestamps ending in `Z`. Commit `c7a4f7a` emits `21:30:00+02:00`—the same
instant as `19:30:00Z`, but formatted with a numeric offset instead of `Z`.

An implementer session sends (and retries) a pinned-commit review request
through Cairn. Cairn deduplicates the retry into a single inbox delivery; the
independent reviewer detaches `HEAD` at `c7a4f7a`, catches the format failure,
and returns one causally linked `changes_required` response.

| File | Purpose |
| --- | --- |
| `coordination-demo.svg` | Self-contained CSS-animated vector terminal (`740×444`, 17.8 s loop, built-in `prefers-reduced-motion` static fallback). |
| `transcript.txt` | Plain text of every rendered line, with provenance disclosures. |
| `alt.txt` | Accessible summary text for `coordination-demo.svg`. |
| `timeline.json` | Step reveal schedule, cuts, and pacing disclosure. |
| `outcomes.json` | Verified assertions captured from a real disposable Cairn PostgreSQL run. |

## Alt text

Animated terminal, about 18 seconds, captured from scripted CLI roles on
synthetic data. An implementer session requests a review of Orchard commit
c7a4f7a through Cairn. The independent reviewer receives one request despite a
retry, checks the pinned commit, and catches an offset timestamp defect.
Orchard requires UTC timestamps ending in Z. 2026-07-01T21:30:00+02:00 and
2026-07-01T19:30:00Z represent the same instant, but only the second matches
the required format. The implementer receives and acknowledges one
changes_required reply causally linked to the request. Cairn source ed8ce4a1.

Embed directly in Markdown or HTML (reduced-motion readers automatically see
the complete final frame via the SVG's `@media (prefers-reduced-motion: reduce)`
rule):

```html
<img src="docs/images/coordination-demo/coordination-demo.svg" width="740" alt="(the alt text above)">
```

## What it shows, and what it does not

- **Real Cairn store assertions.** `capture.sh` ran real Cairn CLI commands
  against a disposable local PostgreSQL store built from source revision
  `ed8ce4a17cb5ed7901e63762415137cc165c7558`. Request deduplication, inbox
  claim, completion, causal reply linkage, acknowledgement, and delivery counts
  were asserted before writing `outcomes.json`.
- **Scripted roles.** Both sessions are scripted CLI steps in `capture.sh`; no
  live LLM inference ran during capture.
- **Synthetic fixture.** The `Orchard` repository, commit `c7a4f7a`, and
  timestamps are deterministic fixture data.
- **Independent verification.** The reviewer computes expected UTC output
  independently at the detached commit SHA rather than trusting implementer test
  status.
- **Paced for reading.** Store bootstrap, profile creation, and session
  registration are omitted; frame holds in `timeline.json` are paced for
  legibility and make no execution-timing claim. No operational UUIDs, host
  paths, or credentials appear in any asset.

## Regenerate and verify

1. Capture verified outcomes from a disposable store on Linux:

   ```sh
   scripts/coordination_demo/capture.sh docs/images/coordination-demo/outcomes.json
   ```

2. Render the deterministic SVG, transcript, alt text, and timeline (requires
   only the Python 3 standard library on any OS):

   ```sh
   python3 -B scripts/coordination_demo/render.py
   ```

3. Verify XML structure, GitHub CSP safety, sanitization, and byte-for-byte
   reproducibility:

   ```sh
   python3 -B scripts/coordination_demo/verify.py
   python3 -B -m unittest discover -s scripts/coordination_demo -p 'test_*.py'
   ```
