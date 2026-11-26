"""Live dashboard: the video with tracking drawn on it, every classification, the running log,
the agent's reflections, and the Suno request it would send.

    .venv/bin/python live.py                    # loop the clips in corpus/ as if they were live
    .venv/bin/python live.py --video set.mp4    # one long recording, played through once
    .venv/bin/python live.py --camera osmo      # a real camera, by part of its name
    .venv/bin/python live.py --reflect-every 0  # tracking only, no model calls
    .venv/bin/python live.py --camera --suno-auto   # also send a request to Suno whenever the room changes

Then open http://127.0.0.1:8770

The dashboard is also the mixer: two decks play the files in the tracks folder (--tracks-dir), each new track is
beat-matched and crossfaded into the one playing, and Auto-mix keeps going by itself. Sound comes out of this
computer's default output. "Start the set" runs the whole loop: read the room, have Suno make a track, download it,
mix it in, and start on the next one as soon as that one plays. Each track spends about 10 Suno credits and
1 download credit, up to --suno-limit tracks.

The reflection step runs the local `claude` command on one still frame plus a digest of the timeline.
Each call takes roughly 15-20 seconds and costs a few cents.

Suno is reached through its MCP connector (`claude mcp add --transport http --scope user suno https://api.suno.com/mcp`,
then sign in once). The "Send to Suno" button on the dashboard sends the latest request; --suno-auto sends one
whenever the setting, energy or phase changes. Every send makes 2 songs and spends about 10 Suno credits, and
--suno-limit caps how many sends one run may make.
"""
import argparse
import json
import re
import subprocess
import sys
import threading
import time
import urllib.parse
import urllib.request
from collections import Counter, defaultdict, deque
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import cv2
from ultralytics import YOLO

from mix import Library
from watch import observe, summarise

HERE = Path(__file__).parent
PAGE = (HERE / "dashboard.html")

REFLECT_PROMPT = """You are the slow loop of a music assistant. A camera watches a space with people in it. It may be a
packed dance floor, a house party, a few friends, a couple at home, or one person. Do not assume it is a club.
Read the still frame at {frame}. Below is a digest of what a people-tracker logged over the last {window} seconds,
the tracked people in the frame right now, and your running story of the session so far.

Rules:
- Describe the scene, never identify anyone. No names, ages, ethnicity, body descriptions or attractiveness.
- Only report what is visible. Write "unclear" instead of guessing, especially for drinks and small details.
- Motion is 0..1 (share of a body height travelled per second, scaled). The activity labels still / moving / dancing
  come from motion alone, so someone gesturing while they talk can be labelled "moving". Trust the frame over the label.
- With few people in view you can see more, so say more about each: posture, what they are doing, how they relate.

Tracker digest (oldest first):
{digest}

People tracked in this frame (id, position as x,y from 0..1 with 0,0 top-left, activity):
{tracks}

Story so far: {story}

{goal_block}

Reply with ONLY a JSON object, no code fence, in this shape:
{{
 "setting": "crowd|party|small group|couple|solo|empty",
 "place": "what kind of space it looks like, in a few words (club, living room, kitchen, rooftop, ...)",
 "scene": "one sentence on the space right now",
 "people": [{{"id": <tracker id or null if you cannot match>, "wearing": "...", "holding": "... or 'nothing visible' or 'unclear'", "doing": "..."}}],
 "drinks": ["what people are drinking, or 'unclear'"],
 "dress": "overall style of dress in a few words",
 "interactions": ["up to 3 short notes on how people group and interact"],
 "mood": "two or three words",
 "energy": "low|medium|high",
 "trend": "rising|steady|falling",
 "phase": "for a dance floor: warm-up|build|peak|cool-down; otherwise a short label such as winding down, getting ready, deep in conversation",
 "themes": ["up to 3 short themes"],
 "story": "the story so far, updated, 2-3 sentences",
 "goal_progress": "far|approaching|there, or null when there is no goal",
 "move": "one sentence on how the next track pushes the room toward the goal and what changed from the last track, or null",
 "suno": {{
   "title": "short track title",
   "style": "comma-separated style tags: genre, tempo feel, instruments, mood",
   "description": "one paragraph telling a music generator what to make for where this space is heading next",
   "instrumental": {instrumental},
   "lyrics": {lyrics_shape},
   "bpm": <integer>,
   "key": "for example A minor"
 }}
}}
List at most 6 people. {lyrics_rule} The music is always electronic, but fit it to the setting: a dance floor gets
club music a DJ can mix (clean 16-bar intro and outro); a couple or a few friends talking get something that sits
under conversation, such as downtempo, deep house or ambient, and quieter in feel the calmer the scene is."""


SUNO_PROMPT = """Call the mcp__suno__audio-create tool exactly once with exactly these arguments and no others:
{arguments}
Then call mcp__suno__audio-wait once with every id from clip_ids in `ids`. Never call audio-create a second time,
even if something fails. Reply with ONLY a JSON object, no code fence:
{{"songs": [{{"id": "...", "url": "<song_url>", "status": "..."}}], "error": null}}
If audio-create fails, reply with {{"songs": [], "error": "<what it said>"}}."""


GOALS = {  # the dashboard's buttons; any other text typed there is passed through as the goal
    "dance": "Make us dance: get people moving. Raise the energy track by track with a driving four-on-the-floor "
             "pulse, a rising tempo (heading for 122-130 BPM), builds and drops, and a hook people can shout.",
    "sad": "Make us sad: bring the room down into something tender and melancholy. Slow the tempo track by track "
           "(heading for 70-95 BPM), minor keys, space, fewer drums, lyrics about loss, distance and memory.",
    "happy": "Make us happy: lift the room. Major keys, bright chords, bouncy grooves (heading for 110-124 BPM), "
             "warm and playful lyrics about now, together, light.",
    "horny": "Make us horny: turn the room sultry. Slow-burning grooves (heading for 92-112 BPM), deep bass, breathy "
             "vocals, R&B-leaning house; lyrics flirtatious and suggestive about closeness and wanting, never explicit.",
}

GOAL_BLOCK = """GOAL. You are not matching the room, you are steering it. The goal: {goal}
Judge from the frame and the digest how far the room is from that goal, then write the track that moves it one step
closer from where it is now. People follow a change they can feel but not one that jars: move the tempo 4 to 10 BPM
toward the goal per track, never more than 12, and change key only to the same key, its relative major or minor, or
a fifth away. If the last tracks have not moved the room (see the digest), change the approach, not just the tempo.
When the room has reached the goal, hold it there with variety instead of pushing further."""

FOLLOW_BLOCK = """There is no goal: follow the room and write for where it is heading by itself."""

VARY_BLOCK = """VARIETY. The last tracks sent to the room, oldest first (the last one is what is playing now):
{recent}
The next one must differ from each of them: a new title, a new lyrical theme and hook, a tempo at least 3 BPM away
from the last one, and at least two different style tags. Never write the same track twice."""


LYRICS_RULE = """Write lyrics for the track from the mood, themes and story of the room, never about a person you can
see: nothing about anyone's looks, clothes or what one individual is doing. Use Suno's section tags on their own
lines ([Intro], [Verse], [Chorus], [Drop], [Outro]). Keep them sparse, as electronic music does: a short hook that
repeats and at most two short verses. Always write lyrics, whatever the scene: never null, never empty, never tags
with no words under them. At least 6 sung lines and at most 16; a calm scene gets gentler words, not fewer than 6."""


DOWNLOAD_PROMPT = """Call the mcp__suno__audio-download tool with id "{id}", format "mp3" and confirm true. The user has
approved spending one download credit on this song. If it answers `processing`, call it again with the same
arguments, at most 4 more times. Reply with ONLY a JSON object, no code fence: {{"url": "<the url>", "error": null}},
or {{"url": null, "error": "<what it said>"}} if there is no url."""


class State:
    def __init__(self):
        self.lock = threading.Lock()
        self.jpeg = None            # latest annotated frame, encoded
        self.raw = None             # latest frame without drawings, for the reflection
        self.second = None          # latest timeline entry
        self.timeline = deque(maxlen=600)
        self.reflections = deque(maxlen=30)
        self.log = deque(maxlen=300)
        self.tags = {}              # tracker id -> appearance tags from the last reflection
        self.story = "Nothing yet; this is the first look at the room."
        self.status = {"source": "", "analysed_per_second": 0.0, "reflecting": False, "suno": "ready", "suno_sending": False}
        self.songs = deque(maxlen=20)   # what Suno made, newest last
        self.suno_sends = 0
        self.suno_last = None       # (goal, setting, energy, phase) of the last request sent
        self.played = deque(maxlen=20)  # tracks the mixer has brought in, newest last
        self.played_names = set()   # their file names
        self.set_on = False         # "Start the set": make, download and queue tracks without being asked
        self.set_stage = ""         # "", "generating" or "downloading"
        self.set_note = ""
        self.set_files = []         # files the running set has downloaded
        self.set_wait_until = 0.0   # after a failure, do not try again before this time
        self.set_woke = 0.0
        self.set_shown = ("", 0.0)  # the note last reported to the page, and when it first appeared
        self.set_pending = None     # a song Suno made for the set that is not downloaded yet
        self.goal = ""              # a key of GOALS, free text, or "" to follow the room
        self.wake = threading.Event()   # set to reflect now instead of waiting out the interval

    def say(self, kind, text):
        with self.lock:
            self.log.append({"t": time.strftime("%H:%M:%S"), "kind": kind, "text": text})


def sources(args):
    """Yield (name, capture, is_live) forever: the camera once, or the corpus clips on a loop."""
    if args.camera is not None:
        from camera import choose, list_cameras, open_camera
        names = list_cameras()
        index = choose(names, args.camera or None)
        yield names[index], open_camera(index, 1920, 1080), True
        return
    if args.video:  # one continuous recording, played once from start to end
        capture = cv2.VideoCapture(args.video)
        if not capture.isOpened():
            sys.exit(f"Could not open {args.video}")
        if args.start:
            capture.set(cv2.CAP_PROP_POS_MSEC, args.start * 60_000)
        yield Path(args.video).name, capture, False
        return
    clips = sorted((HERE / "corpus").glob("*.mp4"))
    if not clips:
        sys.exit("No clips in corpus/ and no --camera given.")
    while True:
        for clip in clips:
            yield clip.name, cv2.VideoCapture(str(clip)), False


def watch_loop(state: State, args):
    model = YOLO(args.model)
    (HERE / "timeline").mkdir(exist_ok=True)
    out = (HERE / "timeline" / time.strftime("live-%Y%m%d-%H%M%S.jsonl")).open("w")
    session_start = time.time()
    samples = defaultdict(list)
    current_second, analysed, rate_mark = 0, 0, time.time()

    for name, capture, is_live in sources(args):
        state.say("source", f"Now watching: {name}")
        with state.lock:
            state.status["source"] = name
        fps = capture.get(cv2.CAP_PROP_FPS) or 30
        stride = max(1, round(fps / args.rate))
        previous, index, clip_start = {}, -1, time.time()
        while True:
            ok, frame = capture.read()
            if not ok:
                break
            index += 1
            if not is_live:  # play a recording at its real speed
                delay = clip_start + index / fps - time.time()
                if delay > 0:
                    time.sleep(delay)
            if index % stride:
                continue
            t = time.time() - session_start
            if int(t) != current_second:
                entry = summarise(current_second, samples, session_start)
                samples.clear()
                out.write(json.dumps(entry) + "\n")
                out.flush()
                mix = Counter(track["activity"] for track in entry["tracks"])
                with state.lock:
                    state.second = entry
                    state.timeline.append(entry)
                state.say("second", f'people {entry["people"]:>2}  motion {entry["motion"]:.2f}  hands up {entry["hands_up"]}  '
                                    + "  ".join(f"{k} {v}" for k, v in sorted(mix.items())))
                current_second = int(t)

            result = model.track(frame, persist=True, classes=[0], tracker="bytetrack.yaml", verbose=False)[0]
            height, width = frame.shape[:2]
            previous = observe(result, width, height, previous, samples, t)
            drawn = result.plot()
            scale = 960 / width
            small = cv2.resize(drawn, (960, int(height * scale))) if scale < 1 else drawn
            ok, encoded = cv2.imencode(".jpg", small, [cv2.IMWRITE_JPEG_QUALITY, 75])
            analysed += 1
            now = time.time()
            with state.lock:
                if ok:
                    state.jpeg = encoded.tobytes()
                state.raw = frame
                if now - rate_mark >= 2:
                    state.status["analysed_per_second"] = round(analysed / (now - rate_mark), 1)
                    analysed, rate_mark = 0, now
        capture.release()
    state.say("source", "The recording has ended.")


def digest(entries, bucket=5):
    """Timeline entries squeezed into one line per `bucket` seconds."""
    lines = []
    for start in range(0, len(entries), bucket):
        chunk = entries[start:start + bucket]
        mix = Counter(track["activity"] for entry in chunk for track in entry["tracks"])
        total = sum(mix.values()) or 1
        group = max((len(track["near"]) + 1 for entry in chunk for track in entry["tracks"]), default=0)
        lines.append(
            f'{chunk[0]["t"]}: people {round(sum(e["people"] for e in chunk) / len(chunk))}, '
            f'motion {sum(e["motion"] for e in chunk) / len(chunk):.2f}, '
            f'hands up {max(e["hands_up"] for e in chunk)}, '
            f'dancing {mix["dancing"] * 100 // total}% moving {mix["moving"] * 100 // total}% still {mix["still"] * 100 // total}%, '
            f'largest group {group}')
    return "\n".join(lines) or "(nothing logged yet)"


def reflect_loop(state: State, args):
    (HERE / "frames").mkdir(exist_ok=True)
    (HERE / "requests").mkdir(exist_ok=True)
    frame_path = HERE / "frames" / "reflect.jpg"   # overwritten every time; no other frames are kept
    record = (HERE / "timeline" / time.strftime("reflections-%Y%m%d-%H%M%S.jsonl")).open("w")
    time.sleep(min(15, args.reflect_every))
    for _ in range(args.reflect_limit):
        started = time.time()
        with state.lock:
            frame, second = state.raw, state.second
            recent = list(state.timeline)[-args.reflect_every:]
            story, goal = state.story, state.goal
            # step from what the mixer actually played; failing that from what was sent to Suno, then the last request
            asked = list(state.played)[-4:] or list(state.songs)[-4:] or [r.get("suno") or {} for r in list(state.reflections)[-1:]]
        if frame is not None and second is not None:
            height, width = frame.shape[:2]
            scale = min(1.0, 1280 / width)
            cv2.imwrite(str(frame_path), cv2.resize(frame, (int(width * scale), int(height * scale))))
            tracks = "\n".join(f'{t["id"]}: {t["x"]},{t["y"]} {t["activity"]}' for t in second["tracks"]) or "(none)"
            goal_block = GOAL_BLOCK.format(goal=GOALS.get(goal, goal)) if goal else FOLLOW_BLOCK
            if asked:
                goal_block += "\n\n" + VARY_BLOCK.format(recent="\n".join(
                    f'- "{a.get("title")}", {a.get("bpm")} BPM, {a.get("key")}, {a.get("style")}' for a in asked))
            prompt = REFLECT_PROMPT.format(
                frame=frame_path, window=len(recent), digest=digest(recent), tracks=tracks, story=story, goal_block=goal_block,
                instrumental="true" if args.instrumental else "false",
                lyrics_shape="null" if args.instrumental else '"the lyrics, with \\n between lines"',
                lyrics_rule="The track is instrumental, with no vocals." if args.instrumental else LYRICS_RULE)
            state.say("reflect", f"Reflecting on the last {len(recent)} s and one frame…")
            with state.lock:
                state.status["reflecting"] = True
            try:
                run = subprocess.run(
                    ["claude", "-p", prompt, "--model", args.reflect_model, "--allowedTools", "Read", "--output-format", "json"],
                    capture_output=True, text=True, stdin=subprocess.DEVNULL, timeout=120, cwd=HERE)
                outer = json.loads(run.stdout)
                text = re.sub(r"^```(?:json)?\s*|\s*```$", "", outer["result"].strip())
                reflection = json.loads(text[text.index("{"):text.rindex("}") + 1])
                reflection["at"] = time.strftime("%H:%M:%S")
                reflection["took_s"] = round(time.time() - started, 1)
                reflection["cost_usd"] = round(outer.get("total_cost_usd") or 0, 4)
                reflection["suno_status"] = "Not sent"
                reflection["goal"] = goal
                record.write(json.dumps(reflection) + "\n")
                record.flush()
                (HERE / "requests" / f'{time.strftime("%H%M%S")}.json').write_text(json.dumps(reflection.get("suno", {}), indent=2))
                with state.lock:
                    state.reflections.append(reflection)
                    state.story = reflection.get("story") or story
                    state.tags = {p["id"]: p for p in reflection.get("people", []) if p.get("id") is not None}
                state.say("reflect", f'{reflection.get("energy")} energy, {reflection.get("trend")}, {reflection.get("phase")}: '
                                     f'{reflection.get("scene")} ({reflection["took_s"]} s, ${reflection["cost_usd"]})')
                suno = reflection.get("suno") or {}
                state.say("suno", f'Request written: "{suno.get("title")}" · {suno.get("bpm")} BPM · {suno.get("key")} · {suno.get("style")}')
                changed = (goal, reflection.get("setting"), reflection.get("energy"), reflection.get("phase")) != state.suno_last
                if args.suno_auto and changed:
                    refused = send_to_suno(state, args, reflection)
                    if refused:
                        state.say("suno", f"Not sent: {refused}")
            except Exception as error:  # the dashboard keeps running whatever the model call does
                state.say("error", f"Reflection failed: {type(error).__name__}: {str(error)[:200]}")
            finally:
                with state.lock:
                    state.status["reflecting"] = False
        state.wake.wait(max(1.0, args.reflect_every - (time.time() - started)))  # a new goal cuts the wait short
        state.wake.clear()
    state.say("reflect", f"Stopped reflecting after {args.reflect_limit} calls (the spending cap). Restart to continue.")


def send_to_suno(state: State, args, reflection, for_set=False) -> str:
    """Send one reflection's request to Suno in the background. Returns why not, or "" if it started."""
    suno = reflection.get("suno") or {}
    if not suno.get("style"):
        return "There is no request to send yet."
    with state.lock:
        if state.status["suno_sending"]:
            return "A request is already on its way."
        if state.suno_sends >= args.suno_limit:
            return f"This run has reached its cap of {args.suno_limit} sends. Restart to continue."
        state.status["suno_sending"] = True
        state.suno_sends += 1
        sends = state.suno_sends
        state.suno_last = (reflection.get("goal"), reflection.get("setting"), reflection.get("energy"), reflection.get("phase"))

    def work():
        started = time.time()
        style = f'{suno["style"]}, {suno.get("bpm")} BPM, {suno.get("key")}'
        lyrics = "" if args.instrumental else (suno.get("lyrics") or "").strip()
        arguments = {"title": suno.get("title") or "Untitled", "style": style[:1000], "instrumental": not lyrics,
                     **({"lyrics": lyrics[:5000]} if lyrics else {}),
                     "idempotency_key": f'live-set-{time.strftime("%Y%m%d")}-{reflection.get("at", "").replace(":", "")}'}
        state.say("suno", f'Sending "{arguments["title"]}" to Suno ({sends} of {args.suno_limit})…')
        try:
            run = subprocess.run(
                ["claude", "-p", SUNO_PROMPT.format(arguments=json.dumps(arguments, indent=2)), "--model", args.reflect_model,
                 "--allowedTools", "mcp__suno__audio-create,mcp__suno__audio-wait", "--output-format", "json"],
                capture_output=True, text=True, stdin=subprocess.DEVNULL, timeout=240, cwd=HERE)
            text = json.loads(run.stdout)["result"]
            answer = json.loads(text[text.index("{"):text.rindex("}") + 1])
            songs = [song for song in answer.get("songs") or [] if song.get("url")]
            if not songs:
                raise RuntimeError(answer.get("error") or "Suno returned no songs")
            made = {"at": time.strftime("%H:%M:%S"), "title": arguments["title"], "style": style, "songs": songs,
                    "bpm": suno.get("bpm"), "key": suno.get("key"),
                    "took_s": round(time.time() - started, 1)}
            with (HERE / "requests" / "sent.jsonl").open("a") as sent:
                sent.write(json.dumps(made) + "\n")
            with state.lock:
                state.songs.append(made)
                if for_set:
                    state.set_stage, state.set_note = "downloading", f'Downloading "{made["title"]}"…'
                reflection["suno_status"] = f'Sent at {made["at"]}: {len(songs)} songs'
            state.say("suno", f'Suno made {len(songs)} songs for "{made["title"]}" in {made["took_s"]} s: '
                              + "  ".join(song["url"] for song in songs))
            if for_set:  # the set plays the first version; the second stays on Suno
                state.set_pending = songs[0]["id"]
                refused = download_song(state, args, songs[0]["id"], for_set=True)
                if refused:
                    set_failed(state, refused)
        except Exception as error:
            state.say("error", f"Suno send failed: {type(error).__name__}: {str(error)[:200]}")
            if for_set:
                set_failed(state, "Suno did not make the track")
        finally:
            with state.lock:
                state.status["suno_sending"] = False
                state.status["suno"] = f"{state.suno_sends} of {args.suno_limit} sends used"

    threading.Thread(target=work, daemon=True).start()
    return ""


def set_failed(state: State, what: str):
    with state.lock:
        state.set_stage, state.set_wait_until = "", time.time() + 60
        state.set_note = f"{what}. Trying again in a minute."


def download_song(state: State, args, song_id: str, for_set=False) -> str:
    """Save one Suno song as an mp3 in the tracks folder, in the background. Spends one download credit."""
    with state.lock:
        found = next(((made, i, song) for made in state.songs for i, song in enumerate(made["songs"]) if song["id"] == song_id), None)
        if not found:
            return "That song is not in this run's list."
        made, number, song = found
        if song.get("file") or song.get("downloading"):
            return "That song is already downloaded or on its way."
        song["downloading"] = True

    def work():
        state.say("suno", f'Downloading "{made["title"]}" version {number + 1} (1 download credit)…')
        try:
            run = subprocess.run(
                ["claude", "-p", DOWNLOAD_PROMPT.format(id=song_id), "--model", args.reflect_model,
                 "--allowedTools", "mcp__suno__audio-download", "--output-format", "json"],
                capture_output=True, text=True, stdin=subprocess.DEVNULL, timeout=300, cwd=HERE)
            text = json.loads(run.stdout)["result"]
            answer = json.loads(text[text.index("{"):text.rindex("}") + 1])
            if not answer.get("url"):
                raise RuntimeError(answer.get("error") or "Suno gave no download link")
            folder = Path(args.tracks_dir).expanduser()
            folder.mkdir(parents=True, exist_ok=True)
            parts = [f'{made["title"]} v{number + 1}'] + ([f'{made["bpm"]} BPM'] if made.get("bpm") else []) + ([made["key"]] if made.get("key") else [])
            name = re.sub(r'[\\/:*?"<>|]+', " ", " - ".join(parts)).strip()
            target = folder / f"{name}.mp3"
            request = urllib.request.Request(answer["url"], headers={"User-Agent": "Mozilla/5.0"})
            with urllib.request.urlopen(request, timeout=120) as response:
                data = response.read()
            if len(data) < 50_000:
                raise RuntimeError(f"the file was only {len(data)} bytes")
            target.write_bytes(data)
            with state.lock:
                song["file"] = str(target)
                if for_set:
                    state.set_files.append(target.name)
                    state.set_pending = None
                    state.set_stage, state.set_note = "", f'Next track is ready: "{made["title"]}".'
            state.say("suno", f"Saved {target} ({len(data) / 1e6:.1f} MB)")
        except Exception as error:
            state.say("error", f"Download failed: {type(error).__name__}: {str(error)[:200]}")
            if for_set:
                set_failed(state, "The download failed")
        finally:
            with state.lock:
                song["downloading"] = False

    threading.Thread(target=work, daemon=True).start()
    return ""


def set_loop(state: State, args):
    """While the set is running, keep one new track ahead of the mixer: as soon as the last one made starts
    playing, take a fresh look at the room, send that request to Suno and download the first version."""
    while True:
        time.sleep(2)
        with state.lock:
            idle = state.set_on and not state.set_stage and not state.status["suno_sending"] and time.time() >= state.set_wait_until
            ahead = [name for name in state.set_files if name not in state.played_names]
            reflection = state.reflections[-1] if state.reflections else None
            reflecting = state.status["reflecting"]
        if not idle or ahead:
            continue
        if state.set_pending:  # made but not downloaded, after a failed download: fetch it, do not make another
            with state.lock:
                state.set_stage, state.set_note = "downloading", "Downloading the track Suno made…"
            refused = download_song(state, args, state.set_pending, for_set=True)
            if refused:
                state.set_pending = None
                set_failed(state, refused)
            continue
        if state.suno_sends >= args.suno_limit:
            with state.lock:
                state.set_note = f"The set has used its {args.suno_limit} sends to Suno. It keeps mixing what is in the folder; restart with a higher --suno-limit for more."
            continue
        if not reflection or reflection.get("suno_status") != "Not sent":
            if not reflecting and time.time() - state.set_woke > 90:  # ask for a look at the room as it is now
                state.set_woke = time.time()
                state.wake.set()
            with state.lock:
                state.set_note = "Reading the room for the next track…"
            continue
        with state.lock:
            state.set_stage, state.set_note = "generating", f'Suno is making "{(reflection.get("suno") or {}).get("title")}"…'
        refused = send_to_suno(state, args, reflection, for_set=True)
        if refused:
            set_failed(state, refused)


def serve(state: State, args):
    port = args.port
    library = args.library

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_GET(self):
            route = urllib.parse.urlparse(self.path)
            if self.path in ("/", "/mixer.js"):
                body = (PAGE if self.path == "/" else HERE / "mixer.js").read_bytes()
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8" if self.path == "/" else "text/javascript; charset=utf-8")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            elif route.path == "/tracks":
                with state.lock:
                    if state.set_shown[0] != state.set_note:
                        state.set_shown = (state.set_note, time.time())
                    running = {"on": state.set_on, "note": state.set_note if state.set_on else "",
                               "for_s": round(time.time() - state.set_shown[1])}
                body = json.dumps({"folder": str(library.folder), "tracks": library.tracks(), "set": running}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            elif route.path == "/track":
                file = library.path(urllib.parse.parse_qs(route.query).get("name", [""])[0])
                if not file:
                    return self.send_error(404)
                body = file.read_bytes()
                self.send_response(200)
                self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            elif self.path == "/state":
                with state.lock:
                    second = state.second
                    tracks = [dict(track, tags=state.tags.get(track["id"])) for track in (second or {}).get("tracks", [])]
                    body = json.dumps({
                        "status": state.status, "second": dict(second, tracks=tracks) if second else None,
                        "history": [{"t": e["t"], "people": e["people"], "motion": e["motion"]} for e in list(state.timeline)[-180:]],
                        "log": list(state.log)[-120:], "reflections": list(state.reflections)[-6:], "story": state.story,
                        "songs": list(state.songs)[-6:], "goal": state.goal,
                    }).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            elif self.path == "/video":
                self.send_response(200)
                self.send_header("Content-Type", "multipart/x-mixed-replace; boundary=frame")
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                last = None
                try:
                    while True:
                        with state.lock:
                            jpeg = state.jpeg
                        if jpeg is not None and jpeg is not last:
                            self.wfile.write(b"--frame\r\nContent-Type: image/jpeg\r\nContent-Length: " + str(len(jpeg)).encode() + b"\r\n\r\n" + jpeg + b"\r\n")
                            last = jpeg
                        time.sleep(0.05)
                except (BrokenPipeError, ConnectionResetError):
                    pass
            else:
                self.send_error(404)

        def do_POST(self):
            route = urllib.parse.urlparse(self.path)
            if route.path not in ("/suno", "/download", "/goal", "/playing", "/set"):
                return self.send_error(404)
            if self.headers.get("Origin") not in (None, f"http://127.0.0.1:{port}", f"http://localhost:{port}"):
                return self.send_error(403)  # only this page may spend credits
            with state.lock:
                reflection = state.reflections[-1] if state.reflections else None
            if route.path == "/set":  # the Start and Stop buttons
                on = urllib.parse.parse_qs(route.query).get("on", ["0"])[0] == "1"
                with state.lock:
                    changed, state.set_on = state.set_on != on, on
                    if on and changed:
                        state.set_wait_until, state.set_note = 0.0, "Starting: reading the room for the first track…"
                if changed:
                    state.say("source", "Set started: tracks are made, downloaded and mixed in without being asked." if on else "Set stopped.")
                refused = ""
            elif route.path == "/playing":  # the mixer says which track it just brought in
                name = urllib.parse.parse_qs(route.query).get("name", [""])[0]
                track = next((t for t in library.tracks() if t["name"] == name), None)
                if track:
                    with state.lock:
                        sent = next((m for m in state.songs if m["title"] == track["title"]), {})
                        state.played_names.add(name)
                        state.played.append({"title": track["title"], "bpm": track["bpm"] or track["asked_bpm"],
                                             "key": track["key"], "style": sent.get("style", "style not recorded")})
                    state.say("source", f'Mixer: now bringing in "{track["title"]}"' + (f' ({track["bpm"]} BPM measured)' if track["bpm"] else ""))
                refused = "" if track else "That track is not in the folder."
            elif route.path == "/goal":
                goal = urllib.parse.parse_qs(route.query).get("value", [""])[0].strip()[:200]
                with state.lock:
                    state.goal = goal
                state.say("reflect", f"Goal set: {GOALS.get(goal, goal).split(':')[0]}" if goal else "Goal cleared: following the room")
                state.wake.set()
                refused = ""
            elif route.path == "/download":
                refused = download_song(state, args, urllib.parse.parse_qs(route.query).get("id", [""])[0])
            else:
                refused = send_to_suno(state, args, reflection) if reflection else "There is no request to send yet."
            body = json.dumps({"ok": not refused, "message": refused}).encode()
            self.send_response(200 if not refused else 409)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--camera", nargs="?", const="", help="use a camera (optionally part of its name) instead of the corpus clips")
    parser.add_argument("--video", help="one continuous recording to play through once, instead of the corpus clips")
    parser.add_argument("--start", type=float, default=0, help="with --video, minutes to skip at the beginning")
    parser.add_argument("--rate", type=float, default=8, help="frames analysed per second")
    parser.add_argument("--model", default="yolo11s-pose.pt")
    parser.add_argument("--reflect-every", type=int, default=45, help="seconds between reflections; 0 turns them off")
    parser.add_argument("--reflect-model", default="sonnet")
    parser.add_argument("--reflect-limit", type=int, default=20, help="stop reflecting after this many calls, as a spending cap")
    parser.add_argument("--goal", default="", help="steer the room: dance, sad, happy, horny, or any sentence; empty follows the room")
    parser.add_argument("--instrumental", action="store_true", help="no lyrics: ask for instrumental tracks only")
    parser.add_argument("--suno-auto", action="store_true", help="send to Suno whenever the setting, energy or phase changes")
    parser.add_argument("--suno-limit", type=int, default=10, help="most sends to Suno in one run; each makes 2 songs for about 10 credits")
    parser.add_argument("--tracks-dir", default="~/Music/Live Set Agent", help="folder downloaded tracks are saved in; point your DJ software at it")
    parser.add_argument("--port", type=int, default=8770)
    args = parser.parse_args()

    state = State()
    state.goal = args.goal
    try:  # songs sent in earlier runs keep their Download buttons
        for line in (HERE / "requests" / "sent.jsonl").read_text().splitlines()[-20:]:
            made = json.loads(line)
            for song in made["songs"]:
                song.pop("downloading", None)
            state.songs.append(made)
    except (OSError, ValueError, KeyError):
        pass
    args.library = Library(args.tracks_dir)
    threading.Thread(target=set_loop, args=(state, args), daemon=True).start()
    threading.Thread(target=watch_loop, args=(state, args), daemon=True).start()
    if args.reflect_every > 0:
        threading.Thread(target=reflect_loop, args=(state, args), daemon=True).start()
    print(f"Dashboard: http://127.0.0.1:{args.port}")
    try:
        serve(state, args)
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
