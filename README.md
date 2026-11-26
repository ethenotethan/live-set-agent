# Live Set Agent

A camera watches a room, an agent reads what the people in it are doing, and music is written and mixed to move
the room toward a goal you pick: make us dance, make us sad, make us happy, or any sentence you type.

This is a working prototype that runs on one laptop.

## How it works

1. **Fast loop** (`watch.py`): a pose model follows each person and logs, once a second, how many people there
   are, how much they move, and whether hands are up. People are anonymous numbers, and no frames are kept.
2. **Slow loop** (`live.py`): every 45 seconds an agent looks at one still frame plus a digest of that log,
   describes the scene, and writes the next track: title, style, tempo, key and lyrics. With a goal set, it
   writes the track that moves the room one step closer to it.
3. **Music**: the request goes to Suno through its MCP connector, and the finished track is downloaded.
4. **Mixer** (`mix.py`, `mixer.js`): two decks in the dashboard. Each track's tempo and beat are measured from
   the audio, and the next track is beat-matched and crossfaded into the one playing.

## Run it

Needs Python 3.12, `ffmpeg`, and the `claude` command signed in.

```bash
python3 -m venv .venv && .venv/bin/pip install -r requirements.txt
.venv/bin/python live.py --camera          # the built-in camera; add part of a name to pick another
.venv/bin/python live.py --video set.mp4   # or a recording
```

Then open http://127.0.0.1:8770.

For Suno, add its connector once and sign in:

```bash
claude mcp add --transport http --scope user suno https://api.suno.com/mcp
```

Useful flags: `--goal dance`, `--instrumental`, `--reflect-every 90`, `--reflect-limit`, `--suno-limit`,
`--tracks-dir`. Run `live.py --help` for the rest.

## What it costs

- Each reflection is a model call of about $0.06.
- Each track sent to Suno makes 2 songs for about 10 credits, and each download spends 1 download credit.
- `--reflect-limit` and `--suno-limit` cap both per run.

## State of the prototype

- Tested: tracking, reflections, goals, sending to Suno, tempo measurement and the mixer (on synthetic tracks).
- Not yet run end to end: download into the mixer with real Suno audio, and "Start the set".
- Suno's terms do not allow reselling its service, so a product needs a music engine with a commercial API.

## Direction

- A browser product: sign in, turn the camera on, set a goal, and the music adjusts in the background.
- Sign-in with Google.
- The agent runs on a cloud agent runtime instead of the local `claude` command.
- Camera tracking runs in the browser, so no video leaves the device.
- A shared library of tracks tagged by mood and tempo, with generation only when nothing fits.

`plan.html` is the original design document.
