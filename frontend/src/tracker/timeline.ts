// What the tracker makes of the camera: per frame, where each person's joints are; per second, how
// many people there are, how much they moved, and whether hands are up. Nobody is identified: ids are
// numbers that restart at 1, and no frames are kept.

export interface Landmark { x: number; y: number; visibility?: number }

export type Activity = "still" | "moving" | "dancing";

export interface PersonSecond {
  id: number;
  x: number; // centre in the frame, 0..1
  y: number;
  size: number; // body height as a share of the frame height
  motion: number; // 0..1
  activity: Activity;
  hands_up: boolean;
  near: number[]; // ids of people within about a body height
}

export interface Second {
  t: string; // clock time, HH:MM:SS
  people: number;
  motion: number;
  hands_up: number;
  tracks: PersonSecond[];
}

// Untuned starting values. Motion is body-joint travel per second, in body heights.
const STILL_BELOW = 0.15;
const DANCING_ABOVE = 0.6;
const MOTION_FULL_SCALE = 1.5; // body heights per second that count as motion = 1.0
const NEAR_WITHIN = 1.0;
const JOINT_CONFIDENCE = 0.5;
// The joints that say how a body moves: nose, shoulders, elbows, wrists, hips, knees, ankles.
export const BODY = [0, 11, 12, 13, 14, 15, 16, 23, 24, 25, 26, 27, 28];
const [L_SHOULDER, R_SHOULDER, L_WRIST, R_WRIST] = [11, 12, 15, 16];

interface Sample { t: number; x: number; y: number; h: number; step: number; handsUp: boolean; px: [number, number]; hpx: number }
interface Followed { id: number; px: [number, number]; hpx: number; joints: Landmark[]; seen: number }

export interface Box { id: number; left: number; top: number; right: number; bottom: number }

/** Follows people from frame to frame and turns each second of frames into one timeline entry. */
export class Timeline {
  private followed: Followed[] = [];
  private nextId = 1;
  private samples = new Map<number, Sample[]>();

  /** Add one analysed frame. `poses` are normalised landmarks; `t` is seconds. Returns each person's box, for drawing. */
  observe(poses: Landmark[][], width: number, height: number, t: number): Box[] {
    const boxes: Box[] = [];
    const taken = new Set<number>();
    this.followed = this.followed.filter((person) => t - person.seen < 1.5);
    for (const pose of poses) {
      const good = (i: number) => (pose[i]?.visibility ?? 0) > JOINT_CONFIDENCE;
      const visible = pose.filter((point) => (point.visibility ?? 0) > JOINT_CONFIDENCE);
      if (visible.length < 4) continue;
      const xs = visible.map((point) => point.x * width);
      const ys = visible.map((point) => point.y * height);
      const [left, right, top, bottom] = [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
      const hpx = Math.max(1, bottom - top);
      const px: [number, number] = [(left + right) / 2, (top + bottom) / 2];

      // The same person as last frame is the nearest one not yet matched, within most of a body height.
      let match: Followed | undefined;
      let nearest = 0.6 * hpx;
      for (const person of this.followed) {
        const distance = Math.hypot(person.px[0] - px[0], person.px[1] - px[1]);
        if (!taken.has(person.id) && distance < nearest) [match, nearest] = [person, distance];
      }
      let step = 0;
      if (match) {
        const both = BODY.filter((i) => good(i) && (match!.joints[i]?.visibility ?? 0) > JOINT_CONFIDENCE);
        if (both.length >= 4) { // joint travel since the last frame, in body heights
          const travel = both.reduce((sum, i) => sum + Math.hypot((pose[i].x - match!.joints[i].x) * width, (pose[i].y - match!.joints[i].y) * height), 0);
          step = travel / both.length / hpx;
        }
        Object.assign(match, { px, hpx, joints: pose, seen: t });
      } else {
        match = { id: this.nextId++, px, hpx, joints: pose, seen: t };
        this.followed.push(match);
      }
      taken.add(match.id);
      const handsUp = ([[L_WRIST, L_SHOULDER], [R_WRIST, R_SHOULDER]] as const).some(([wrist, shoulder]) => good(wrist) && good(shoulder) && pose[wrist].y < pose[shoulder].y);
      const list = this.samples.get(match.id) ?? [];
      list.push({ t, x: px[0] / width, y: px[1] / height, h: hpx / height, step, handsUp, px, hpx });
      this.samples.set(match.id, list);
      boxes.push({ id: match.id, left, top, right, bottom });
    }
    return boxes;
  }

  /** Close the current second: summarise what was observed and start collecting the next one. */
  summarise(clock: string): Second {
    const tracks: (PersonSecond & { px: [number, number]; hpx: number })[] = [];
    for (const [id, frames] of this.samples) {
      if (frames.length < 2) continue; // seen in a single frame: usually a flicker, not a person
      const heights = frames.map((frame) => frame.h).sort((a, b) => a - b);
      const travel = frames.slice(1).reduce((sum, frame) => sum + frame.step, 0);
      const span = frames[frames.length - 1].t - frames[0].t;
      const perSecond = span > 0 ? travel / span : 0;
      const last = frames[frames.length - 1];
      tracks.push({
        id, x: round(last.x), y: round(last.y), size: round(heights[Math.floor(heights.length / 2)]),
        motion: round(Math.min(1, perSecond / MOTION_FULL_SCALE)),
        activity: perSecond < STILL_BELOW ? "still" : perSecond >= DANCING_ABOVE ? "dancing" : "moving",
        hands_up: frames.filter((frame) => frame.handsUp).length > frames.length / 2,
        near: [], px: last.px, hpx: last.hpx,
      });
    }
    this.samples.clear();
    for (const a of tracks) {
      a.near = tracks.filter((b) => b !== a && Math.hypot(a.px[0] - b.px[0], a.px[1] - b.px[1]) < (NEAR_WITHIN * (a.hpx + b.hpx)) / 2).map((b) => b.id).sort((x, y) => x - y);
    }
    tracks.sort((a, b) => a.id - b.id);
    return {
      t: clock, people: tracks.length,
      motion: tracks.length ? round(tracks.reduce((sum, track) => sum + track.motion, 0) / tracks.length) : 0,
      hands_up: tracks.filter((track) => track.hands_up).length,
      tracks: tracks.map(({ px: _px, hpx: _hpx, ...track }) => track),
    };
  }
}

/** Timeline entries squeezed into one line per `bucket` seconds, for the model to read. */
export function digest(entries: Second[], bucket = 5): string {
  const lines: string[] = [];
  for (let start = 0; start < entries.length; start += bucket) {
    const chunk = entries.slice(start, start + bucket);
    const all = chunk.flatMap((entry) => entry.tracks);
    const share = (activity: Activity) => Math.floor((all.filter((track) => track.activity === activity).length * 100) / (all.length || 1));
    lines.push(
      `${chunk[0].t}: people ${Math.round(chunk.reduce((sum, entry) => sum + entry.people, 0) / chunk.length)}, ` +
        `motion ${(chunk.reduce((sum, entry) => sum + entry.motion, 0) / chunk.length).toFixed(2)}, ` +
        `hands up ${Math.max(...chunk.map((entry) => entry.hands_up))}, ` +
        `dancing ${share("dancing")}% moving ${share("moving")}% still ${share("still")}%, ` +
        `largest group ${all.reduce((most, track) => Math.max(most, track.near.length + 1), 0)}`,
    );
  }
  return lines.join("\n");
}

/** The people in one second, as lines for the model: id, position, activity. */
export const peopleLines = (second: Second | null): string =>
  (second?.tracks ?? []).map((track) => `${track.id}: ${track.x},${track.y} ${track.activity}`).join("\n");

const round = (value: number) => Math.round(value * 100) / 100;
