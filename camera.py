"""Open a camera by name and read frames from it.

    python3 camera.py --list                 # show the cameras this Mac sees
    python3 camera.py                        # prefer a DJI camera, else the built-in one
    python3 camera.py --camera "osmo"        # pick by part of the name
    python3 camera.py --seconds 10 --show    # preview window; q quits

Every run saves the last frame to frames/latest.jpg so you can check what the camera sees.
"""
import argparse
import re
import subprocess
import sys
import time
from pathlib import Path

import cv2

PREFERRED = ("dji", "osmo")  # tried in order when --camera is not given
FRAMES_DIR = Path(__file__).parent / "frames"


def list_cameras() -> list[str]:
    """Camera names in the order macOS reports them (screen capture entries dropped)."""
    out = subprocess.run(
        ["ffmpeg", "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", ""],
        capture_output=True, text=True,
    ).stderr
    video = out.split("AVFoundation audio devices")[0]
    names = re.findall(r"\[\d+\] (.+)", video)
    return [name.strip() for name in names if not name.startswith("Capture screen")]


def choose(names: list[str], wanted: str | None) -> int:
    if wanted:
        matches = [i for i, name in enumerate(names) if wanted.lower() in name.lower()]
        if not matches:
            sys.exit(f'No camera matching "{wanted}". Found: {", ".join(names) or "none"}')
        return matches[0]
    for hint in PREFERRED:
        for i, name in enumerate(names):
            if hint in name.lower():
                return i
    if not names:
        sys.exit("No cameras found.")
    return 0


def open_camera(index: int, width: int, height: int) -> cv2.VideoCapture:
    capture = cv2.VideoCapture(index, cv2.CAP_AVFOUNDATION)
    capture.set(cv2.CAP_PROP_FRAME_WIDTH, width)
    capture.set(cv2.CAP_PROP_FRAME_HEIGHT, height)
    if not capture.isOpened():
        sys.exit("The camera would not open. If macOS asked for camera access, allow it for your "
                 "terminal in System Settings > Privacy & Security > Camera, then run this again.")
    return capture


def frames(capture: cv2.VideoCapture):
    """Yield (timestamp, frame) until the camera stops delivering."""
    misses = 0
    while misses < 30:
        ok, frame = capture.read()
        if not ok:
            misses += 1
            time.sleep(0.05)
            continue
        misses = 0
        yield time.time(), frame


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--list", action="store_true", help="list cameras and exit")
    parser.add_argument("--camera", help="part of the camera's name")
    parser.add_argument("--width", type=int, default=1920)
    parser.add_argument("--height", type=int, default=1080)
    parser.add_argument("--seconds", type=float, default=5, help="how long to read for (0 = until stopped)")
    parser.add_argument("--show", action="store_true", help="open a preview window")
    args = parser.parse_args()

    names = list_cameras()
    if args.list:
        for name in names:
            print(name)
        return

    index = choose(names, args.camera)
    print(f"Using: {names[index]}")
    capture = open_camera(index, args.width, args.height)
    FRAMES_DIR.mkdir(exist_ok=True)

    started, count, last = time.time(), 0, None
    try:
        for stamp, frame in frames(capture):
            count, last = count + 1, frame
            if args.show:
                cv2.imshow("camera (q quits)", frame)
                if cv2.waitKey(1) & 0xFF == ord("q"):
                    break
            if args.seconds and stamp - started >= args.seconds:
                break
    except KeyboardInterrupt:
        pass
    finally:
        capture.release()
        cv2.destroyAllWindows()

    if last is None:
        sys.exit("The camera opened but delivered no frames.")
    elapsed = time.time() - started
    height, width = last.shape[:2]
    cv2.imwrite(str(FRAMES_DIR / "latest.jpg"), last)
    print(f"{width}x{height}, {count} frames in {elapsed:.1f}s ({count / elapsed:.1f} per second)")
    print(f"Last frame saved to {FRAMES_DIR / 'latest.jpg'}")


if __name__ == "__main__":
    main()
