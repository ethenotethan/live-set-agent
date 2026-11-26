"""The fast loop: follow people in a video or camera feed and log what they do, once a second.

    .venv/bin/python watch.py corpus/clip.mp4              # a recording
    .venv/bin/python watch.py corpus/clip.mp4 --annotate   # also write a video with the boxes drawn
    .venv/bin/python watch.py --camera dji                 # a live camera, by part of its name

Writes one JSON line per second to timeline/<name>.jsonl:
    t        seconds into the recording (or clock time for a camera)
    people   how many people were followed during that second
    motion   0..1, how much they moved on average
    hands_up how many had a wrist above their shoulders
    tracks   per person: anonymous id, position in the frame (0..1), size, motion, activity, who is near

Nobody is identified: ids are numbers that restart at 1 on every run, and no frames are kept.
"""
import argparse
import json
import sys
import time
from collections import defaultdict
from pathlib import Path

import cv2
import numpy as np
from ultralytics import YOLO

HERE = Path(__file__).parent
# Untuned starting values. Motion is body-joint travel per second, in body heights.
STILL_BELOW, DANCING_ABOVE = 0.15, 0.6
MOTION_FULL_SCALE = 1.5      # body heights per second that count as motion = 1.0
NEAR_WITHIN = 1.0            # people closer than this many body heights are "near" each other
JOINT_CONFIDENCE = 0.4
L_SHOULDER, R_SHOULDER, L_WRIST, R_WRIST = 5, 6, 9, 10


def open_source(args):
    if args.video:
        capture = cv2.VideoCapture(str(args.video))
        name = Path(args.video).stem
    else:
        from camera import choose, list_cameras, open_camera
        names = list_cameras()
        index = choose(names, args.camera)
        print(f"Using: {names[index]}")
        capture = open_camera(index, 1920, 1080)
        name = time.strftime("live-%Y%m%d-%H%M%S")
    if not capture.isOpened():
        sys.exit(f"Could not open {args.video or 'the camera'}")
    return capture, name


def activity(motion: float) -> str:
    if motion < STILL_BELOW:
        return "still"
    return "dancing" if motion >= DANCING_ABOVE else "moving"


def summarise(second, samples, live_start):
    """Turn one second of per-frame observations into a timeline entry."""
    tracks = []
    for person, frames in samples.items():
        if len(frames) < 2:  # seen in a single frame: usually a flicker, not a person
            continue
        height = float(np.median([f["h"] for f in frames]))
        travel = sum(f["step"] for f in frames[1:])
        span = frames[-1]["t"] - frames[0]["t"]
        motion = min(1.0, (travel / span) / MOTION_FULL_SCALE) if span > 0 else 0.0
        last = frames[-1]
        tracks.append({
            "id": person, "x": round(last["x"], 2), "y": round(last["y"], 2), "size": round(height, 2),
            "motion": round(motion, 2), "activity": activity(motion * MOTION_FULL_SCALE),
            "hands_up": bool(sum(f["hands_up"] for f in frames) > len(frames) / 2),
            "_px": last["px"], "_hpx": last["hpx"],
        })
    for a in tracks:
        a["near"] = sorted(
            b["id"] for b in tracks if b is not a
            and np.hypot(a["_px"][0] - b["_px"][0], a["_px"][1] - b["_px"][1]) < NEAR_WITHIN * (a["_hpx"] + b["_hpx"]) / 2
        )
    for track in tracks:
        del track["_px"], track["_hpx"]
    tracks.sort(key=lambda track: track["id"])
    stamp = time.strftime("%H:%M:%S", time.localtime(live_start + second)) if live_start else second
    return {
        "t": stamp, "people": len(tracks),
        "motion": round(float(np.mean([t["motion"] for t in tracks])), 2) if tracks else 0.0,
        "hands_up": sum(t["hands_up"] for t in tracks), "tracks": tracks,
    }


def observe(result, frame_w, frame_h, previous, samples, t):
    """Add one analysed frame's people to `samples`; returns the joints to compare the next frame against."""
    seen = {}
    if result.boxes.id is None:
        return seen
    ids = result.boxes.id.int().tolist()
    boxes = result.boxes.xyxy.cpu().numpy()
    joints = result.keypoints.xy.cpu().numpy()
    confidence = result.keypoints.conf.cpu().numpy()
    for person, box, xy, conf in zip(ids, boxes, joints, confidence):
        height_px = float(max(1.0, box[3] - box[1]))
        good = conf > JOINT_CONFIDENCE
        step = 0.0
        if person in previous:
            before_xy, before_good = previous[person]
            both = good & before_good
            if both.sum() >= 4:  # joint travel since the last frame, in body heights
                step = float(np.linalg.norm(xy[both] - before_xy[both], axis=1).mean() / height_px)
        seen[person] = (xy, good)
        up = any(good[w] and good[s] and xy[w][1] < xy[s][1]
                 for w, s in ((L_WRIST, L_SHOULDER), (R_WRIST, R_SHOULDER)))
        centre = (float(box[0] + box[2]) / 2, float(box[1] + box[3]) / 2)
        samples[person].append({
            "t": t, "x": float(centre[0] / frame_w), "y": float(centre[1] / frame_h), "h": float(height_px / frame_h),
            "step": step, "hands_up": up, "px": centre, "hpx": height_px,
        })
    return seen


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("video", nargs="?", help="a video file; leave out to use a camera")
    parser.add_argument("--camera", help="part of the camera's name")
    parser.add_argument("--rate", type=float, default=8, help="frames analysed per second")
    parser.add_argument("--model", default="yolo11s-pose.pt")
    parser.add_argument("--annotate", action="store_true", help="write a copy of the video with boxes drawn")
    args = parser.parse_args()

    capture, name = open_source(args)
    live_start = None if args.video else time.time()
    source_fps = capture.get(cv2.CAP_PROP_FPS) or 30
    stride = max(1, round(source_fps / args.rate))
    model = YOLO(args.model)

    (HERE / "timeline").mkdir(exist_ok=True)
    out_path = HERE / "timeline" / f"{name}.jsonl"
    writer = None
    previous = {}                  # person -> joints from the last analysed frame
    samples = defaultdict(list)    # person -> observations in the current second
    current_second, frame_index, entries = 0, -1, 0
    started = time.time()

    with out_path.open("w") as out:
        def flush(second):
            nonlocal entries
            out.write(json.dumps(summarise(second, samples, live_start)) + "\n")
            out.flush()
            samples.clear()
            entries += 1

        try:
            while True:
                ok, frame = capture.read()
                if not ok:
                    break
                frame_index += 1
                if frame_index % stride:
                    continue
                t = (time.time() - live_start) if live_start else frame_index / source_fps
                if int(t) != current_second:
                    flush(current_second)
                    current_second = int(t)

                result = model.track(frame, persist=True, classes=[0], tracker="bytetrack.yaml", verbose=False)[0]
                frame_h, frame_w = frame.shape[:2]
                previous = observe(result, frame_w, frame_h, previous, samples, t)

                if args.annotate:
                    drawn = result.plot()
                    if writer is None:
                        writer = cv2.VideoWriter(str(HERE / "timeline" / f"{name}-annotated.mp4"),
                                                 cv2.VideoWriter_fourcc(*"mp4v"), source_fps / stride, (frame_w, frame_h))
                    writer.write(drawn)
        except KeyboardInterrupt:
            pass
        finally:
            if samples:
                flush(current_second)
            capture.release()
            if writer is not None:
                writer.release()

    analysed = frame_index // stride + 1
    elapsed = time.time() - started
    print(f"{out_path}: {entries} seconds logged, {analysed} frames analysed in {elapsed:.1f}s "
          f"({analysed / elapsed:.1f} per second)")


if __name__ == "__main__":
    main()
