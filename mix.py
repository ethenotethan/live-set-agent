"""The mixer's track library: every audio file in the tracks folder, with its measured tempo and beat position.

    .venv/bin/python mix.py "~/Music/Live Set Agent"     # analyse the folder and print what was measured

Suno treats the tempo in a request as a suggestion, so the mixer never trusts the number in the file name. It
measures the tempo from the audio and finds where the beats fall, which is what lets two tracks be lined up.
"""
import json
import queue
import re
import subprocess
import sys
import threading
from pathlib import Path

import numpy as np

RATE, HOP, FFT = 11025, 64, 512          # analysis sample rate, hop and window, in samples
FPS = RATE / HOP                         # onset-envelope frames per second (about 172)
AUDIO = {".mp3", ".wav", ".m4a", ".flac", ".aiff", ".aif"}
NAME = re.compile(r"^(?P<title>.+?)(?: v\d+)? - (?P<bpm>\d+(?:\.\d+)?) BPM(?: - (?P<key>.+))?$")


LOW_BINS = 9                             # the bins under about 170 Hz, where a kick drum lives


def onset_envelopes(path: Path) -> tuple[np.ndarray, np.ndarray, float]:
    """How sharply the sound gets louder, frame by frame, so drum hits stand out as peaks: once over every
    frequency (for tempo) and once for the bass alone (kicks, for where the beat falls). Also the length in seconds."""
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", str(path), "-ac", "1", "-ar", str(RATE), "-f", "f32le", "-"],
                         capture_output=True).stdout
    audio = np.frombuffer(raw, dtype=np.float32)
    if len(audio) < RATE * 8:
        raise ValueError("under 8 seconds of audio")
    frames = np.lib.stride_tricks.sliding_window_view(audio, FFT)[::HOP]
    window = np.hanning(FFT).astype(np.float32)
    every, bass, before = [], [], None
    for start in range(0, len(frames), 4096):  # in blocks, to keep memory flat on long tracks
        loud = np.log1p(10 * np.abs(np.fft.rfft(frames[start:start + 4096] * window, axis=1)))
        joined = loud if before is None else np.vstack([before, loud])
        rise = np.maximum(0, np.diff(joined, axis=0))
        pad = [] if before is not None else [[0.0]]
        every.append(np.concatenate(pad + [rise.sum(axis=1)]))
        bass.append(np.concatenate(pad + [rise[:, 1:LOW_BINS].sum(axis=1)]))
        before = loud[-1:]
    second = int(FPS)

    def peaks(envelope):
        return np.maximum(0, envelope - np.convolve(envelope, np.ones(second) / second, mode="same"))

    return peaks(np.concatenate(every)), peaks(np.concatenate(bass)), len(audio) / RATE


def middle(envelope: np.ndarray, seconds: float, blur: int) -> np.ndarray:
    """The middle stretch of an envelope, blurred so a grid that is slightly off still lands on the peaks."""
    half = int(seconds * FPS / 2)
    centre = len(envelope) // 2
    cut = envelope[max(0, centre - half):centre + half]
    return np.convolve(cut, np.hanning(blur + 2)[1:-1], mode="same")


def comb(envelope: np.ndarray, bpm: float) -> tuple[float, float]:
    """How well a beat grid at this tempo sits on the peaks: (average peak height on the beats, best offset in frames)."""
    period = FPS * 60 / bpm
    offsets = np.arange(0, period, 1.0)
    beats = np.arange(0, int((len(envelope) - 1 - period) / period))
    at = np.rint(offsets[:, None] + beats[None, :] * period).astype(int)
    height = envelope[at].mean(axis=1)
    best = int(height.argmax())
    return float(height[best]), float(offsets[best])


def analyse(path: Path, hint: float | None = None) -> dict:
    """Measure a track: tempo in BPM, where its first beat falls in seconds, and its length."""
    envelope, bass, duration = onset_envelopes(path)
    # A grid at half or double the tempo fits the same peaks, so lean towards the tempo that was asked for,
    # or towards 120 when nothing was.
    centre, width = (hint, 0.25) if hint else (120.0, 0.6)
    # Three passes, each over a longer stretch with a finer grid: a tempo that is a little off drifts away from
    # the beats over a whole track, so the wide search has to look at a short stretch.
    short = middle(envelope, 30, 9)
    candidates = np.arange(70, 180.01, 0.25)
    scores = [comb(short, bpm)[0] * np.exp(-0.5 * (np.log2(bpm / centre) / width) ** 2) for bpm in candidates]
    bpm = float(candidates[int(np.argmax(scores))])
    for seconds, blur, reach, step in ((90, 5, 0.4, 0.05), (duration, 3, 0.08, 0.01)):
        stretch = middle(envelope, seconds, blur)
        grid = np.arange(bpm - reach, bpm + reach + step / 2, step)
        bpm = float(grid[int(np.argmax([comb(stretch, each)[0] for each in grid]))])
    kicks = np.convolve(bass if bass.sum() > 0 else envelope, np.hanning(5)[1:-1], mode="same")
    offset = comb(kicks, bpm)[1]
    first_beat = (offset * HOP + FFT / 2) / RATE   # a frame's rise is heard about half a window in
    return {"bpm": round(bpm, 2), "first_beat": round(first_beat % (60 / bpm), 3), "duration": round(duration, 2)}


class Library:
    """The tracks folder. Files are measured once, in the background, and the result is kept beside them."""

    def __init__(self, folder: str):
        self.folder = Path(folder).expanduser()
        self.cache_path = self.folder / ".analysis.json"
        self.lock = threading.Lock()
        self.cache = {}
        self.waiting = set()
        self.jobs = queue.Queue()
        try:
            self.cache = json.loads(self.cache_path.read_text())
        except (OSError, ValueError):
            pass
        threading.Thread(target=self._work, daemon=True).start()

    def _work(self):
        while True:
            path, stamp, hint = self.jobs.get()
            try:
                measured = analyse(path, hint)
            except Exception as error:  # a file that cannot be read still plays; it just is not beat-matched
                measured = {"bpm": None, "first_beat": None, "duration": None, "error": str(error)[:120]}
            with self.lock:
                self.cache[path.name] = dict(measured, stamp=stamp)
                self.waiting.discard(path.name)
                try:
                    self.cache_path.write_text(json.dumps(self.cache, indent=1))
                except OSError:
                    pass

    def path(self, name: str) -> Path | None:
        """The file for a track name, or None. Only files directly inside the folder are ever served."""
        candidate = self.folder / Path(name).name
        return candidate if candidate.suffix.lower() in AUDIO and candidate.is_file() else None

    def tracks(self) -> list[dict]:
        """Every track, oldest first, with what has been measured so far."""
        if not self.folder.is_dir():
            return []
        files = sorted((f for f in self.folder.iterdir() if f.suffix.lower() in AUDIO and f.is_file()),
                       key=lambda f: f.stat().st_mtime)
        listed = []
        for file in files:
            stamp = file.stat().st_mtime
            named = NAME.match(file.stem)
            asked = float(named["bpm"]) if named else None
            with self.lock:
                known = self.cache.get(file.name)
                if (not known or known.get("stamp") != stamp) and file.name not in self.waiting:
                    self.waiting.add(file.name)
                    self.jobs.put((file, stamp, asked))
                    known = None
                elif known and known.get("stamp") != stamp:
                    known = None
            listed.append({
                "name": file.name, "title": named["title"] if named else file.stem, "key": named["key"] if named else None,
                "asked_bpm": asked, "added": stamp, "analysed": known is not None,
                "bpm": (known or {}).get("bpm"), "first_beat": (known or {}).get("first_beat"),
                "duration": (known or {}).get("duration"),
            })
        return listed


if __name__ == "__main__":
    folder = Path(sys.argv[1] if len(sys.argv) > 1 else "~/Music/Live Set Agent").expanduser()
    for file in sorted(folder.iterdir()):
        if file.suffix.lower() in AUDIO:
            named = NAME.match(file.stem)
            print(file.name, analyse(file, float(named["bpm"]) if named else None))
