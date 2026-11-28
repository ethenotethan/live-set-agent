// The animation behind the track that is playing. One continuous picture, drawn on the graphics
// card, that never repeats and never cuts: what changes it is the music, the room and the track.
//
//   the music   bass swells the shapes, treble adds sparkle, and each beat sends out a pulse
//   the room    the more people move the faster it flows; each person in view is a glow that
//               follows them, and hands in the air brighten it
//   the track   its key sets the colours, its energy the pace and detail, its mood the warmth;
//               a new track's look drifts in over a few seconds
//
// Nothing here leaves the browser: it reads the same tracker numbers the page already shows.
import { useEffect, useRef, useState } from "react";
import type { LibraryTrack } from "../api";
import { mixer } from "../mixer/engine";
import type { Second } from "../tracker/timeline";
import { blend, RESTING, themeFor, type Theme } from "./theme";

const VERTEX = `#version 300 es
in vec2 corner;
void main() { gl_Position = vec4(corner, 0.0, 1.0); }`;

const FRAGMENT = `#version 300 es
precision highp float;
out vec4 colour;
uniform vec2 size;
uniform float flow;      // time, already scaled by pace and by how much the room moves
uniform float seed;
uniform float bass, mid, treble, beat, lift, grain, calm;
uniform vec3 dark, body, light;
uniform vec3 people[4];  // x, y in 0..1 and strength; strength 0 for nobody

float hash(vec2 p) { return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453); }
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p);
  vec2 u = f * f * (3.0 - 2.0 * f);
  return mix(mix(hash(i), hash(i + vec2(1, 0)), u.x), mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), u.x), u.y);
}
float fbm(vec2 p) {
  float sum = 0.0, weight = 0.5;
  for (int i = 0; i < 5; i++) { sum += weight * noise(p); p = p * 2.03 + vec2(17.0, 9.2); weight *= 0.5; }
  return sum;
}

void main() {
  vec2 uv = gl_FragCoord.xy / size;
  vec2 p = (gl_FragCoord.xy - 0.5 * size) / size.y;
  float scale = mix(1.6, 3.4, grain);

  // Ink folding into itself: the pattern is bent by a second pattern, which is bent by a third.
  // The bass decides how hard it folds.
  vec2 q = vec2(fbm(p * scale + seed + vec2(0.0, flow * 0.11)), fbm(p * scale + seed + vec2(5.2, -flow * 0.09)));
  vec2 r = vec2(fbm(p * scale + (1.6 + 2.2 * bass) * q + vec2(1.7, 9.2) + flow * 0.07),
                fbm(p * scale + (1.6 + 2.2 * bass) * q + vec2(8.3, 2.8) - flow * 0.06));
  float ink = fbm(p * scale + 2.4 * r + seed);

  vec3 shade = mix(dark, body, smoothstep(0.15, 0.75, ink + 0.25 * mid));
  shade = mix(shade, light, smoothstep(0.55, 1.0, length(r)) * (0.45 + 0.55 * mid));

  // People: each is a soft glow where they stand, and the beat sends a ring out from them.
  float glow = 0.0, rings = 0.0;
  float any = 0.0;
  for (int i = 0; i < 4; i++) {
    float strength = people[i].z;
    if (strength <= 0.0) continue;
    any = 1.0;
    vec2 at = (people[i].xy - 0.5) * vec2(size.x / size.y, 1.0);
    float d = length(p - at);
    glow += strength * exp(-d * d * 9.0);
    rings += strength * exp(-pow((d - (1.0 - beat) * 0.9) * 9.0, 2.0)) * beat;
  }
  if (any == 0.0) { // nobody in view: the beat comes from the middle
    float d = length(p);
    rings += 0.7 * exp(-pow((d - (1.0 - beat) * 0.9) * 9.0, 2.0)) * beat;
  }
  shade += light * (0.35 * glow + 0.3 * rings * (1.0 - calm));
  shade *= 1.0 + (0.22 * beat * (1.0 - calm)) + 0.35 * lift;

  // Treble: fine sparks on the bright parts.
  float spark = step(0.985 - 0.02 * treble, hash(floor(gl_FragCoord.xy / 2.0) + floor(flow * 6.0)));
  shade += light * spark * treble * smoothstep(0.5, 0.9, ink) * 0.6 * (1.0 - calm);

  shade *= smoothstep(1.25, 0.25, length((uv - 0.5) * vec2(1.0, 1.25))); // darker towards the edges
  colour = vec4(pow(shade, vec3(0.9)), 1.0);
}`;

function build(gl: WebGL2RenderingContext): WebGLProgram | null {
  const compile = (type: number, source: string) => {
    const shader = gl.createShader(type)!;
    gl.shaderSource(shader, source);
    gl.compileShader(shader);
    if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) { console.error(gl.getShaderInfoLog(shader)); return null; }
    return shader;
  };
  const vertex = compile(gl.VERTEX_SHADER, VERTEX), fragment = compile(gl.FRAGMENT_SHADER, FRAGMENT);
  if (!vertex || !fragment) return null;
  const program = gl.createProgram()!;
  gl.attachShader(program, vertex);
  gl.attachShader(program, fragment);
  gl.linkProgram(program);
  if (!gl.getProgramParameter(program, gl.LINK_STATUS)) { console.error(gl.getProgramInfoLog(program)); return null; }
  return program;
}

/** The average loudness, 0..1, of the part of the spectrum between two frequencies. */
function band(bins: Uint8Array, hzPerBin: number, from: number, to: number): number {
  const first = Math.max(1, Math.floor(from / hzPerBin)), last = Math.min(bins.length - 1, Math.ceil(to / hzPerBin));
  let sum = 0;
  for (let i = first; i <= last; i++) sum += bins[i]!;
  return sum / ((last - first + 1) * 255);
}

const ease = (now: number, target: number, rate: number, dt: number) => now + (target - now) * (1 - Math.exp(-rate * dt));

export function Visuals({ track, second, resting }: { track: LibraryTrack | null; second: Second | null; resting: boolean }) {
  const frame = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const [failed, setFailed] = useState(false);
  const [full, setFull] = useState(false);
  // The drawing loop reads these; it is not restarted when they change.
  const inputs = useRef({ track, second, resting });
  inputs.current = { track, second, resting };

  useEffect(() => {
    const onChange = () => setFull(document.fullscreenElement === frame.current);
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  }, []);

  useEffect(() => {
    const element = canvas.current;
    const gl = element?.getContext("webgl2", { antialias: false, alpha: false, powerPreference: "low-power" });
    const program = gl ? build(gl) : null;
    if (!element || !gl || !program) { setFailed(true); return; }
    gl.useProgram(program);
    gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW); // one triangle that covers the view
    const corner = gl.getAttribLocation(program, "corner");
    gl.enableVertexAttribArray(corner);
    gl.vertexAttribPointer(corner, 2, gl.FLOAT, false, 0, 0);
    const at = (name: string) => gl.getUniformLocation(program, name);
    const u = { size: at("size"), flow: at("flow"), seed: at("seed"), bass: at("bass"), mid: at("mid"), treble: at("treble"), beat: at("beat"),
      lift: at("lift"), grain: at("grain"), calm: at("calm"), dark: at("dark"), body: at("body"), light: at("light"), people: at("people") };

    const calm = window.matchMedia("(prefers-reduced-motion: reduce)").matches ? 1 : 0; // no flashes or sparks for people who ask for less motion
    let bins = new Uint8Array(0);
    let theme: Theme = RESTING, from: Theme = RESTING, to: Theme = RESTING, since = 0, shownId: string | null = null;
    let bass = 0, mid = 0, treble = 0, motion = 0, lift = 0, flow = 0, last = performance.now(), raf = 0;
    const spots = Array.from({ length: 4 }, () => ({ x: 0.5, y: 0.5, strength: 0 }));
    const people = new Float32Array(12);

    const draw = (now: number) => {
      raf = requestAnimationFrame(draw);
      const dt = Math.min(0.1, (now - last) / 1000);
      last = now;
      const { track, second, resting } = inputs.current;

      // Half the screen's own resolution is plenty for something this soft, and leaves the
      // graphics card to the camera's pose model.
      const ratio = Math.min(window.devicePixelRatio || 1, 2) * 0.5;
      const [width, height] = [Math.max(2, Math.round(element.clientWidth * ratio)), Math.max(2, Math.round(element.clientHeight * ratio))];
      if (element.width !== width || element.height !== height) [element.width, element.height] = [width, height];
      gl.viewport(0, 0, width, height);

      // The track: its look drifts in over four seconds.
      const id = track?.id ?? null;
      if (id !== shownId) { shownId = id; from = theme; to = themeFor(track); since = now; }
      const arrived = Math.min(1, (now - since) / 4000);
      theme = blend(from, to, arrived * arrived * (3 - 2 * arrived));

      // The music.
      const heard = resting ? null : mixer.listen();
      let targetBass = 0, targetMid = 0, targetTreble = 0;
      if (heard) {
        if (bins.length !== heard.frequencyBinCount) bins = new Uint8Array(heard.frequencyBinCount);
        heard.getByteFrequencyData(bins);
        const hz = heard.context.sampleRate / heard.fftSize;
        targetBass = band(bins, hz, 30, 160);
        targetMid = band(bins, hz, 300, 2500) * 1.4;
        targetTreble = band(bins, hz, 5000, 12000) * 2.2;
      }
      bass = ease(bass, targetBass, targetBass > bass ? 30 : 6, dt); // quick to rise, slow to fall
      mid = ease(mid, Math.min(1, targetMid), 8, dt);
      treble = ease(treble, Math.min(1, targetTreble), 12, dt);
      const phase = resting ? null : mixer.beatPhase();
      const beat = phase == null ? 0 : Math.exp(-phase * 5) * Math.min(1, 0.35 + bass * 1.6);

      // The room.
      const seen = second?.tracks ?? [];
      motion = ease(motion, second?.motion ?? 0, 1.5, dt);
      lift = ease(lift, second && second.people ? second.hands_up / second.people : 0, 2, dt);
      const largest = [...seen].sort((a, b) => b.size - a.size).slice(0, 4);
      spots.forEach((spot, i) => {
        const person = largest[i];
        if (person) {
          spot.x = spot.strength < 0.02 ? 1 - person.x : ease(spot.x, 1 - person.x, 3, dt); // mirrored, as in a mirror
          spot.y = spot.strength < 0.02 ? 1 - person.y : ease(spot.y, 1 - person.y, 3, dt); // the picture's y runs down, the canvas's up
        }
        spot.strength = ease(spot.strength, person ? 0.5 + 0.5 * person.motion : 0, 2, dt);
        people.set([spot.x, spot.y, spot.strength], i * 3);
      });

      flow += dt * theme.pace * (resting ? 0.15 : 0.6 + 1.6 * motion + 0.8 * bass);

      gl.uniform2f(u.size, width, height);
      gl.uniform1f(u.flow, flow);
      gl.uniform1f(u.seed, theme.seed);
      gl.uniform1f(u.bass, bass);
      gl.uniform1f(u.mid, mid);
      gl.uniform1f(u.treble, treble);
      gl.uniform1f(u.beat, beat);
      gl.uniform1f(u.lift, lift);
      gl.uniform1f(u.grain, theme.grain);
      gl.uniform1f(u.calm, calm);
      gl.uniform3fv(u.dark, theme.a);
      gl.uniform3fv(u.body, theme.b);
      gl.uniform3fv(u.light, theme.c);
      gl.uniform3fv(u.people, people);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
    };
    raf = requestAnimationFrame(draw);
    return () => cancelAnimationFrame(raf);
  }, []);

  if (failed) return null; // no graphics card to draw on: the page carries on without the picture
  return (
    <div ref={frame} className={"visuals" + (full ? " full" : "")}>
      <canvas ref={canvas} aria-hidden="true" />
      <button className="quiet small" onClick={() => (full ? document.exitFullscreen() : frame.current?.requestFullscreen())}>{full ? "Exit full screen" : "Full screen"}</button>
    </div>
  );
}
