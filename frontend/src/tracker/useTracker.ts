import { useCallback, useEffect, useRef, useState } from "react";
import type { PoseLandmarker } from "@mediapipe/tasks-vision";
import { BODY, digest, peopleLines, Timeline, type Second } from "./timeline";
import { connectCamera } from "./whep";

/**
 * Where the picture comes from: nowhere, this computer's default camera, a particular camera plugged
 * into it, a network camera reached through a bridge, or a video file.
 */
export type Source = "off" | "camera" | { device: string } | { network: string } | File;
export type TrackerStatus = "off" | "starting" | "running" | "error";

const ANALYSED_PER_SECOND = 8;
const KEPT_SECONDS = 1200; // twenty minutes
const MODEL = "https://storage.googleapis.com/mediapipe-models/pose_landmarker/pose_landmarker_lite/float16/1/pose_landmarker_lite.task";
// Lines of the stick figure drawn over each person.
const BONES: [number, number][] = [[11, 12], [11, 13], [13, 15], [12, 14], [14, 16], [11, 23], [12, 24], [23, 24], [23, 25], [25, 27], [24, 26], [26, 28]];

let loading: Promise<PoseLandmarker> | null = null;
/** The pose model, loaded once. It runs in this browser: no video leaves the device. */
function poseModel(): Promise<PoseLandmarker> {
  loading ??= (async () => {
    const { FilesetResolver, PoseLandmarker } = await import("@mediapipe/tasks-vision");
    const files = await FilesetResolver.forVisionTasks("/mediapipe");
    return PoseLandmarker.createFromOptions(files, { baseOptions: { modelAssetPath: MODEL, delegate: "GPU" }, runningMode: "VIDEO", numPoses: 6 });
  })();
  loading.catch(() => (loading = null));
  return loading;
}

export interface Snapshot { frame: string; digest: string; people: string; window: number }

export interface Tracker {
  status: TrackerStatus;
  error: string;
  latest: Second | null;
  history: Second[];
  rate: number; // frames analysed per second
  /** One still frame (unless the camera is off) and the last `seconds` of the timeline, for a reflection. */
  snapshot: (seconds: number) => Snapshot;
}

/** Runs the camera (or a video file) through the pose model and keeps a per-second timeline. */
export function useTracker(video: React.RefObject<HTMLVideoElement>, overlay: React.RefObject<HTMLCanvasElement>, source: Source): Tracker {
  const [status, setStatus] = useState<TrackerStatus>("off");
  const [error, setError] = useState("");
  const [history, setHistory] = useState<Second[]>([]);
  const [rate, setRate] = useState(0);
  const kept = useRef<Second[]>([]);

  useEffect(() => {
    const element = video.current;
    if (source === "off" || !element) {
      setStatus("off");
      return;
    }
    let stopped = false;
    let stream: MediaStream | null = null;
    let hangUp = () => {};
    let fileUrl = "";
    let timer = 0;
    setStatus("starting");
    setError("");

    (async () => {
      const model = await poseModel();
      if (source === "camera" || "device" in source) {
        const wanted = { width: { ideal: 1280 }, height: { ideal: 720 } };
        const device = source === "camera" ? "" : source.device;
        try {
          stream = await navigator.mediaDevices.getUserMedia({ video: device ? { ...wanted, deviceId: { exact: device } } : wanted, audio: false });
        } catch (problem) {
          // The chosen camera has been unplugged since it was picked: fall back to whichever one there is.
          if (!device || !(problem instanceof DOMException) || problem.name !== "OverconstrainedError") throw problem;
          stream = await navigator.mediaDevices.getUserMedia({ video: wanted, audio: false });
        }
        if (stopped) return stream.getTracks().forEach((track) => track.stop());
        element.srcObject = stream;
      } else if ("network" in source) {
        const feed = await connectCamera(source.network);
        hangUp = feed.close;
        if (stopped) return hangUp();
        element.srcObject = feed.stream;
      } else {
        fileUrl = URL.createObjectURL(source as File);
        element.src = fileUrl;
        element.loop = true;
      }
      element.muted = true;
      await element.play();
      if (stopped) return;
      setStatus("running");

      const timeline = new Timeline();
      let second = Math.floor(performance.now() / 1000);
      let analysed = 0;
      let lastVideoTime = -1;
      timer = window.setInterval(() => {
        if (element.readyState < 2 || element.currentTime === lastVideoTime) return;
        lastVideoTime = element.currentTime;
        const now = performance.now();
        if (Math.floor(now / 1000) !== second) {
          kept.current = [...kept.current, timeline.summarise(new Date().toTimeString().slice(0, 8))].slice(-KEPT_SECONDS);
          setHistory(kept.current);
          setRate(analysed);
          [second, analysed] = [Math.floor(now / 1000), 0];
        }
        const poses = model.detectForVideo(element, now).landmarks;
        analysed++;
        const [width, height] = [element.videoWidth, element.videoHeight];
        const boxes = timeline.observe(poses, width, height, now / 1000);

        const canvas = overlay.current;
        const pen = canvas?.getContext("2d");
        if (!canvas || !pen) return;
        if (canvas.width !== width) [canvas.width, canvas.height] = [width, height];
        pen.clearRect(0, 0, width, height);
        pen.lineWidth = Math.max(2, width / 400);
        pen.strokeStyle = pen.fillStyle = "#e8683f";
        pen.font = `${Math.max(14, width / 60)}px ui-monospace, monospace`;
        for (const pose of poses) {
          const seen = (i: number) => (pose[i]?.visibility ?? 0) > 0.5;
          pen.beginPath();
          for (const [a, b] of BONES) {
            if (!seen(a) || !seen(b)) continue;
            pen.moveTo(pose[a].x * width, pose[a].y * height);
            pen.lineTo(pose[b].x * width, pose[b].y * height);
          }
          pen.stroke();
          for (const i of BODY) if (seen(i)) pen.fillRect(pose[i].x * width - 3, pose[i].y * height - 3, 6, 6);
        }
        for (const box of boxes) {
          pen.strokeRect(box.left, box.top, box.right - box.left, box.bottom - box.top);
          pen.fillText(String(box.id), box.left + 4, Math.max(16, box.top - 6));
        }
      }, 1000 / ANALYSED_PER_SECOND);
    })().catch((problem: unknown) => {
      if (stopped) return;
      const name = problem instanceof DOMException ? problem.name : "";
      setError(name === "NotAllowedError" ? "Camera access was not allowed. Allow it in the browser's site settings, then turn the camera on again."
        : name === "NotFoundError" ? "No camera was found."
        : typeof source === "object" && "network" in source ? "The network camera could not be reached: " + (problem instanceof Error ? problem.message : String(problem)) + "."
        : "The tracker could not start: " + (problem instanceof Error ? problem.message : String(problem)));
      setStatus("error");
    });

    return () => {
      stopped = true;
      window.clearInterval(timer);
      stream?.getTracks().forEach((track) => track.stop());
      hangUp();
      element.pause();
      element.srcObject = null;
      if (fileUrl) URL.revokeObjectURL(fileUrl);
      element.removeAttribute("src");
      kept.current = [];
      setHistory([]);
      setRate(0);
      const canvas = overlay.current;
      canvas?.getContext("2d")?.clearRect(0, 0, canvas.width, canvas.height);
    };
  }, [source, video, overlay]);

  const snapshot = useCallback((seconds: number): Snapshot => {
    const recent = kept.current.slice(-seconds);
    const element = video.current;
    let frame = "";
    if (element && element.videoWidth > 0 && !element.paused) {
      const scale = Math.min(1, 1280 / element.videoWidth);
      const still = document.createElement("canvas");
      [still.width, still.height] = [Math.round(element.videoWidth * scale), Math.round(element.videoHeight * scale)];
      still.getContext("2d")?.drawImage(element, 0, 0, still.width, still.height);
      frame = still.toDataURL("image/jpeg", 0.8).split(",")[1] ?? "";
    }
    return { frame, digest: digest(recent), people: peopleLines(recent[recent.length - 1] ?? null), window: recent.length };
  }, [video]);

  return { status, error, latest: history[history.length - 1] ?? null, history, rate, snapshot };
}
