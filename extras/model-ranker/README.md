# Cairn Extra: `model-ranker`

Optional add-on that discovers models currently offered across local
subscription harnesses (`codex`, `claude`, `agy`, `muse`), fetches live
[Artificial Analysis](https://artificialanalysis.ai/) Intelligence Index and
Coding Agent Index benchmarks, ranks models by role, and optionally syncs
`preferred_models` into Cairn's campaign staffing preferences.

## Role rubric

- **Workers (`builder`, `documentarian`):** lowest **cost per solved task**
  (`coding_agent_cost_usd / coding_agent_score`) on AA Coding Agents among
  models clearing a quality floor (`max(40%, top_subscribed_coding_score - 15%)`).
  All qualifying effort tiers are ranked.
- **Leads / Orchestrators (`lead`, `dispatch`):** highest **AA Intelligence Index**
  score (best effort per harness + release).
- **Reviewers (`reviewer`):** highest **AA Coding Agent Index** score, matched
  strictly within the same harness (`codex`, `claude-code`, `antigravity-cli`,
  `muse-code`).

Subscription-only: never reads credentials and never queries OpenRouter or paid
API fallbacks.

## Subscription staffing

Use [the staffing guide](STAFFING.md) to check the synced order against live
quota, reservations and approved subscription launchers. The `staff` command
proposes a complete team and can recheck it before a campaign start.

## Install

```sh
./extras/model-ranker/install.sh --enable-timer
```

Or run directly without installing:

```sh
PYTHONPATH=extras/model-ranker/src python3 -m model_ranker.cli run --print
```

## Usage

```sh
model-ranker run --print
model-ranker run --sync-cairn
model-ranker sync-cairn --dry-run
model-ranker show
model-ranker show --role workers --json
```

Artifacts are written atomically to `~/.local/share/model-ranker/`:
- `latest.md` and `latest.json`
- `history/YYYY-MM-DD.md` and `history/YYYY-MM-DD.json`

## Tests

```sh
PYTHONPATH=extras/model-ranker/src python3 -m unittest discover -s extras/model-ranker/tests -v
```

## Disable / rollback

```sh
systemctl --user disable --now model-ranker.timer
```
