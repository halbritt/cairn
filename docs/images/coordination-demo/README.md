# Coordination demo

Orchard requires UTC timestamps ending in `Z`. The export shows
`21:30:00+02:00`, the same instant as `19:30:00Z`. The reviewer requests
changes because the export uses an offset instead of the required `Z`.

In this scripted demo, the implementer retries the review request. Cairn
delivers it once, and the implementer receives one reply linked to the request.

| File | Purpose |
| --- | --- |
| `coordination-demo.gif` | The animation: 600×568, 11 frames, 18.7 s, loops. |
| `coordination-demo.png` | Static fallback: the final frame. |
| `transcript.txt` | Plain text of every line shown, with the disclosures. |
| `alt.txt` | Alt text for the animation. |
| `timeline.json` | Each frame's added lines and hold time, the cuts and the speed note. |
| `outcomes.json` | The verified facts the frames are drawn from. |

## Alt text

Animated terminal, about 19 seconds, with scripted roles and synthetic data.
The implementer requests a review of Orchard commit c7a4f7a through Cairn.
The reviewer receives one request despite a retry and checks the export
independently. Orchard requires UTC timestamps ending in Z.
2026-07-01T21:30:00+02:00 and 2026-07-01T19:30:00Z represent the same
instant, but only the second matches the required format. The implementer
receives and acknowledges one changes_required reply linked to the request.
Cairn source ed8ce4a1.

To embed it, with the static frame for readers who reduce motion:

```html
<picture>
  <source media="(prefers-reduced-motion: reduce)" srcset="docs/images/coordination-demo/coordination-demo.png">
  <img src="docs/images/coordination-demo/coordination-demo.gif" width="600" alt="(the alt text above)">
</picture>
```

## What it shows, and what it does not

- **Real.** The Cairn CLI commands ran on a disposable local store built from
  source revision `ed8ce4a17cb5ed7901e63762415137cc165c7558`. The request,
  claim, completion, reply, acknowledgement and counts are what those commands
  returned. The capture asserted each value before writing it.
- **Scripted.** Both roles are shell steps in `capture.sh`, labeled
  "(scripted)" on every role line. No live agent, model or inference ran.
  This is not proof that live agents coordinate this way.
- **Synthetic.** The Orchard repository, its commit and the timestamps are
  generated fixture data. The commit ID is stable because the fixture uses a
  fixed author and date.
- **Independent check.** The reviewer computes the expected UTC value with its
  own code and compares it with the implementer's function. It does not run
  the implementer's test.
- **Counted reply.** The reply's causation names the request, and both events
  have one delivery. The implementer's inbox is empty after one
  acknowledgement.
- **Not shown.** Store setup, profile creation, server start, agent
  registration and fixture commits are cut. The send retry, event-status
  checks and the empty-inbox check ran but appear only as counts. The
  recording shows no event, record, delivery or agent IDs, paths, prompts or
  personal data.
- **Not real time.** The terminal is drawn by `render.py`, not recorded from a
  screen. Each step appears whole and is held for a fixed reading time, listed
  in `timeline.json`. The recording makes no timing claim.

## Regenerate

From the repository root, on a clean checkout of the revision to show:

1. Capture verified outcomes from a real run. This builds the CLI, uses a
   private temporary store and removes it afterwards:

   ```sh
   mise run host:exec --timeout 8m --weight 1 -- \
     scripts/coordination_demo/capture.sh docs/images/coordination-demo/outcomes.json
   ```

2. Render the frames, GIF, fallback, transcript, alt text and timeline:

   ```sh
   python3 -B scripts/coordination_demo/render.py
   ```

   Rendering refuses unless `rsvg-convert`, ImageMagick and the DejaVu Sans
   Mono fonts match `scripts/coordination_demo/pins.json`.

3. Verify the assets, including a byte-for-byte re-render:

   ```sh
   python3 -B scripts/coordination_demo/verify.py --frames FRAMES_DIR
   python3 -B -m unittest discover -s scripts/coordination_demo -p 'test_*.py'
   ```

4. Look at the frames in `FRAMES_DIR` at full size and at 360 px wide. Update
   the alt text above from `alt.txt` when the revision or commit changes.

A new capture changes `outcomes.json` only when the source revision changes.
The fixture commit, check values and counts are the same on every run.
