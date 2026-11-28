// Turns a track into the look of its animation: colours, pace and texture. The same track always
// looks the same, and two tracks that would mix well (neighbouring keys) look related.
import type { LibraryTrack } from "../api";

export interface Theme {
  a: [number, number, number]; // three colours, each r, g, b in 0..1: the dark, the body and the highlight
  b: [number, number, number];
  c: [number, number, number];
  pace: number; // how fast the pattern flows, around 1
  grain: number; // 0 smooth and wide, 1 fine and busy
  seed: number; // where in the pattern this track lives
}

/** Hue, saturation, lightness (each 0..1) to r, g, b. */
function hsl(h: number, s: number, l: number): [number, number, number] {
  const k = (n: number) => (n + h * 12) % 12;
  const a = s * Math.min(l, 1 - l);
  const f = (n: number) => l - a * Math.max(-1, Math.min(k(n) - 3, Math.min(9 - k(n), 1)));
  return [f(0), f(8), f(4)];
}

/** A number in 0..1 from any text, the same every time. */
function hash(text: string): number {
  let h = 2166136261;
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619);
  return ((h >>> 0) % 100000) / 100000;
}

// Words in a track's mood that pull its colours one way or the other.
const WARM = ["warm", "sunny", "bright", "happy", "joy", "playful", "uplift", "hope", "golden", "tender", "romantic", "sultry"];
const COOL = ["cool", "calm", "dream", "float", "night", "deep", "melanchol", "sad", "distant", "hazy", "still", "focus"];
const DARK = ["dark", "brood", "tense", "heavy", "gritty", "moody", "menac", "shadow"];
const has = (text: string, words: string[]) => words.some((word) => text.includes(word));

export const RESTING: Theme = { a: hsl(0.05, 0.3, 0.05), b: hsl(0.04, 0.55, 0.3), c: hsl(0.08, 0.7, 0.6), pace: 0.5, grain: 0.3, seed: 0 };

export function themeFor(track: LibraryTrack | null): Theme {
  if (!track) return RESTING;
  // The key picks the colour: the twelve positions of the Camelot wheel are twelve hues, so a
  // move to a neighbouring key is a small step in colour. A track with no measured key gets a hue of its own.
  const wheel = /^(\d{1,2})([AB])$/.exec(track.camelot);
  let hue = wheel ? (Number(wheel[1]) - 1) / 12 : hash(track.id);
  const minor = wheel ? wheel[2] === "A" : /minor/i.test(track.key);
  const mood = `${track.mood} ${track.style}`.toLowerCase();
  // A mood that reads as warm or cool overrides the family of colour; the key still picks the shade within it.
  if (has(mood, WARM)) hue = (0.96 + hue * 0.16) % 1; // reds through ambers
  else if (has(mood, COOL)) hue = 0.5 + hue * 0.22; // teals through violets
  const energy = track.energy === "high" ? 1 : track.energy === "low" ? 0 : 0.5;
  const dark = has(mood, DARK) || minor;
  const sat = 0.45 + 0.4 * energy;
  return {
    a: hsl((hue + 0.92) % 1, 0.5, dark ? 0.035 : 0.07),
    b: hsl(hue, sat, dark ? 0.3 : 0.42),
    c: hsl((hue + (minor ? 0.1 : 0.06)) % 1, Math.min(1, sat + 0.15), dark ? 0.62 : 0.72),
    pace: 0.55 + 0.9 * energy,
    grain: 0.2 + 0.6 * energy,
    seed: hash(track.id) * 40,
  };
}

const mix = (from: number, to: number, t: number) => from + (to - from) * t;
const mix3 = (from: [number, number, number], to: [number, number, number], t: number): [number, number, number] =>
  [mix(from[0], to[0], t), mix(from[1], to[1], t), mix(from[2], to[2], t)];

/** Part of the way from one theme to another, so a new track's look arrives gradually. */
export const blend = (from: Theme, to: Theme, t: number): Theme => ({
  a: mix3(from.a, to.a, t), b: mix3(from.b, to.b, t), c: mix3(from.c, to.c, t),
  pace: mix(from.pace, to.pace, t), grain: mix(from.grain, to.grain, t), seed: mix(from.seed, to.seed, t),
});
