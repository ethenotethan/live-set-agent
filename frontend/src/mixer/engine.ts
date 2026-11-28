// The mixer: two decks, and the transitions between them.
//
// Two tracks whose tempos are close are *blended* the way a DJ would: the new track is matched to the
// tempo of the one playing and comes in on the beat with its bass turned down, so two basslines never
// fight. Half-way through, the bass is swapped from the old track to the new one, and the old track is
// then thinned out from the bottom up as it fades. Afterwards the new track eases back to its own tempo.
//
// Two tracks whose tempos are far apart cannot be blended without a train wreck, so the old one is
// *echoed out*: its last beats repeat and thin into a fading tail, and the new track drops in on the
// beat underneath it.
//
// Every track is brought to the same loudness as it loads, and a limiter on the output catches peaks.
import type { LibraryTrack } from "../api";

const MATCH_LIMIT = 0.06; // the most a track is sped up or slowed to match: 6%, about a semitone of pitch
const BLEND_BEATS = 32; // length of a blend: eight bars
const GLIDE_SECONDS = 10; // after a blend, how long the new track takes to settle back to its own tempo
const LEAD_SECONDS = 5; // a transition ends this long before the old track does, to stay clear of its last notes
const BASS_HZ = 180; // below this is "the bass" for the purposes of a swap
const BASS_CUT_DB = -26;
const OPEN_HZ = 10; // a high-pass filter down here lets everything through
const TARGET_LOUDNESS = 0.2; // the RMS level every track is brought to

// A deck's speed is either steady or gliding in a straight line from r0 to r1 over `dur` seconds from `time`.
interface Mark { time: number; pos: number; r0: number; r1: number; dur: number }

interface Deck {
  i: 0 | 1;
  track: LibraryTrack | null;
  buffer: AudioBuffer | null;
  source: AudioBufferSourceNode | null;
  trim: GainNode; // evens out loudness between tracks
  bass: BiquadFilterNode; // a low shelf: turned down, it removes the bassline and kick
  sweep: BiquadFilterNode; // a high-pass: swept up, it thins the track out from the bottom
  vol: GainNode; // the volume slider
  xf: GainNode; // the crossfader, and what transitions fade
  echoSend: GainNode; // how much of the deck feeds its echo
  echo: DelayNode;
  feedback: GainNode; // how long the echo keeps repeating
  playing: boolean;
  mark: Mark;
}

export interface DeckView {
  title: string;
  playing: boolean;
  live: boolean;
  bpm: number | null; // as it sounds now, tempo change included
  rate: number;
  position: number;
  duration: number;
  left: number; // seconds of real time until it ends
}

export interface MixerView {
  decks: [DeckView, DeckView]; cross: number; busy: boolean; note: string; paused: boolean;
  liveTrackId: string | null; liveTrack: LibraryTrack | null; live: DeckView | null;
}

export interface MixPlan {
  kind: "start" | "blend" | "echo";
  rate: number; // speed the new track starts at
  startAt: number; // when the new track starts, on the audio clock
  offset: number; // where in the new track it starts
  seconds: number; // how long the transition lasts
}

const gains = (x: number): [number, number] => [Math.cos((x * Math.PI) / 2), Math.sin((x * Math.PI) / 2)];
const neutralMark = (): Mark => ({ time: 0, pos: 0, r0: 1, r1: 1, dur: 0 });

/** A curve of `steps` values from the function, for scheduling a fade with a particular shape. */
const curve = (shape: (t: number) => number, steps = 48) => Float32Array.from({ length: steps }, (_, i) => shape(i / (steps - 1)));
const fadeIn = curve((t) => Math.sin((t * Math.PI) / 2));
const fadeOut = curve((t) => Math.cos((t * Math.PI) / 2));

/** How loud a track is, from a sample of it, as the gain that brings it to the common level. */
function loudnessTrim(buffer: AudioBuffer): number {
  const data = buffer.getChannelData(0);
  let sum = 0, count = 0;
  for (let i = 0; i < data.length; i += 97) { sum += data[i] * data[i]; count++; }
  const rms = Math.sqrt(sum / Math.max(1, count));
  return rms > 0.001 ? Math.min(1.8, Math.max(0.5, TARGET_LOUDNESS / rms)) : 1;
}

export class Mixer {
  private ctx: AudioContext | null = null;
  private master: GainNode | null = null;
  private decks: Deck[] = [];
  private cross = 0;
  private fade: { from: number; to: number; at: number; seconds: number } | null = null;
  private busy = false;
  private paused = false;
  private note = "";
  private lastPlan: MixPlan | null = null;
  private listeners = new Set<() => void>();
  private view: MixerView;

  constructor() {
    this.view = this.read();
    setInterval(() => this.publish(), 250);
  }

  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  };
  snapshot = () => this.view;
  private publish() {
    this.view = this.read();
    this.listeners.forEach((listener) => listener());
  }

  /** Create or wake the audio output. Browsers only allow this from a click, so call it from one. */
  audio(): AudioContext {
    if (!this.ctx) {
      const ctx = (this.ctx = new AudioContext());
      this.master = ctx.createGain();
      const limiter = ctx.createDynamicsCompressor(); // catches the peaks when two tracks overlap
      limiter.threshold.value = -3;
      limiter.knee.value = 3;
      limiter.ratio.value = 12;
      limiter.attack.value = 0.003;
      limiter.release.value = 0.2;
      this.master.connect(limiter).connect(ctx.destination);
      this.decks = ([0, 1] as const).map((i) => {
        const deck: Deck = { i, track: null, buffer: null, source: null, playing: false, mark: neutralMark(),
          trim: ctx.createGain(), bass: ctx.createBiquadFilter(), sweep: ctx.createBiquadFilter(), vol: ctx.createGain(), xf: ctx.createGain(),
          echoSend: ctx.createGain(), echo: ctx.createDelay(2), feedback: ctx.createGain() };
        deck.bass.type = "lowshelf";
        deck.bass.frequency.value = BASS_HZ;
        deck.sweep.type = "highpass";
        deck.sweep.frequency.value = OPEN_HZ;
        deck.sweep.Q.value = 0.7;
        deck.echoSend.gain.value = 0;
        deck.feedback.gain.value = 0;
        deck.trim.connect(deck.bass).connect(deck.sweep).connect(deck.vol).connect(deck.xf).connect(this.master!);
        // The echo leaves by its own route, past the crossfader, so its tail carries on after the deck is cut.
        deck.sweep.connect(deck.echoSend).connect(deck.echo).connect(this.master!);
        deck.echo.connect(deck.feedback).connect(deck.echo);
        return deck;
      });
      this.setCross(this.cross);
    }
    if (this.ctx.state === "suspended" && !this.paused) void this.ctx.resume();
    return this.ctx;
  }
  /** The mixed output before the limiter, for tests that want to listen in. */
  get output(): GainNode | null { return this.master; }

  /** Hold everything where it is: both decks, any transition in progress, and the clock they run on. */
  pause() {
    if (!this.ctx) return;
    this.paused = true;
    void this.ctx.suspend();
    this.publish();
  }
  resume() {
    this.paused = false;
    void this.ctx?.resume();
    this.publish();
  }

  private rateAt(deck: Deck, t: number): number {
    const m = deck.mark, e = t - m.time;
    return e >= m.dur || m.dur === 0 ? m.r1 : e <= 0 ? m.r0 : m.r0 + ((m.r1 - m.r0) * e) / m.dur;
  }
  /** Seconds into the track at clock time t. */
  private posAt(deck: Deck, t: number): number {
    const m = deck.mark, e = t - m.time;
    if (e <= 0) return m.pos;
    if (m.dur === 0) return m.pos + m.r1 * e;
    const g = Math.min(e, m.dur);
    return m.pos + m.r0 * g + ((m.r1 - m.r0) * g * g) / (2 * m.dur) + m.r1 * Math.max(0, e - m.dur);
  }

  setRate(index: 0 | 1, rate: number, over = 0) {
    const ctx = this.audio(), deck = this.decks[index];
    const t = Math.max(ctx.currentTime, deck.mark.time), from = this.rateAt(deck, t);
    deck.mark = { time: t, pos: this.posAt(deck, t), r0: from, r1: rate, dur: over };
    if (!deck.source) return;
    const param = deck.source.playbackRate;
    param.cancelScheduledValues(t);
    param.setValueAtTime(from, t);
    if (over > 0) param.linearRampToValueAtTime(rate, t + over);
    else param.setValueAtTime(rate, t);
  }
  setVolume(index: 0 | 1, volume: number) {
    const ctx = this.audio();
    this.decks[index].vol.gain.setValueAtTime(volume, ctx.currentTime);
  }
  /** Crossfader by hand: 0 is all deck A, 1 is all deck B, on an equal-power curve so the middle is not quieter. */
  setCross(x: number) {
    this.cross = x;
    this.fade = null;
    if (!this.ctx) return;
    gains(x).forEach((gain, i) => {
      this.decks[i].xf.gain.cancelScheduledValues(0);
      this.decks[i].xf.gain.setValueAtTime(gain, this.ctx!.currentTime);
    });
  }
  private crossNow(): number {
    if (!this.fade || !this.ctx) return this.cross;
    const done = Math.min(1, Math.max(0, (this.ctx.currentTime - this.fade.at) / this.fade.seconds));
    this.cross = this.fade.from + (this.fade.to - this.fade.from) * done;
    if (done >= 1) this.fade = null;
    return this.cross;
  }

  /** Put a deck's tone controls back to neutral, ready for its next track. */
  private clean(deck: Deck, at: number) {
    for (const [param, value] of [[deck.bass.gain, 0], [deck.sweep.frequency, OPEN_HZ], [deck.echoSend.gain, 0]] as const) {
      param.cancelScheduledValues(at);
      param.setValueAtTime(value, at);
    }
  }
  private start(deck: Deck, at: number, offset: number, rate: number) {
    this.stop(deck);
    const source = this.ctx!.createBufferSource();
    source.buffer = deck.buffer;
    source.playbackRate.value = rate;
    source.connect(deck.trim);
    source.onended = () => {
      if (deck.source === source) [deck.playing, deck.source] = [false, null];
    };
    source.start(at, offset);
    deck.source = source;
    deck.playing = true;
    deck.mark = { time: at, pos: offset, r0: rate, r1: rate, dur: 0 };
  }
  private stop(deck: Deck) {
    if (deck.source) {
      deck.source.onended = null;
      try { deck.source.stop(); } catch { /* it had already ended */ }
    }
    [deck.source, deck.playing] = [null, false];
  }
  stopAll() {
    this.decks.forEach((deck) => this.stop(deck));
    if (this.paused) this.resume();
    this.note = "Stopped.";
    this.publish();
  }

  /** The deck the room is hearing: the playing one the crossfader favours. */
  private live(): Deck | null {
    const on = this.decks.filter((deck) => deck.playing);
    if (on.length < 2) return on[0] ?? null;
    return this.decks[this.crossNow() < 0.5 ? 0 : 1];
  }

  /** True when the next track should be brought in: nothing is playing, or the playing track is near its end. */
  wantsNext(): boolean {
    if (this.busy || this.fade || this.paused) return false;
    if (!this.ctx) return true;
    const live = this.live();
    if (!live) return true;
    if (this.decks[1 - live.i].playing) return false;
    const now = this.ctx.currentTime, rate = this.rateAt(live, now);
    const left = (live.buffer!.duration - this.posAt(live, now)) / rate;
    const blend = live.track?.bpm ? (BLEND_BEATS * 60) / (live.track.bpm * rate) : 12;
    return left < blend + LEAD_SECONDS;
  }
  /** Tempo of what the room is hearing now, or 0. */
  liveBpm(): number {
    const live = this.ctx ? this.live() : null;
    return live?.track?.bpm ? live.track.bpm * this.rateAt(live, this.ctx!.currentTime) : 0;
  }

  /** Bring a track in: started if nothing is playing, blended if the tempos are close, echoed in if they are not. */
  async mixInto(track: LibraryTrack): Promise<MixPlan | null> {
    if (this.busy) return null;
    this.busy = true;
    try {
      const ctx = this.audio();
      const live = this.live();
      const deck = live ? this.decks[1 - live.i] : this.decks[0];
      const response = await fetch(`/api/tracks/${track.id}/audio`);
      if (!response.ok) throw new Error(`the server answered ${response.status}`);
      deck.buffer = await ctx.decodeAudioData(await response.arrayBuffer());
      deck.track = track;
      deck.trim.gain.setValueAtTime(loudnessTrim(deck.buffer), ctx.currentTime);
      this.clean(deck, ctx.currentTime);

      let plan: MixPlan;
      if (!live) {
        plan = { kind: "start", rate: 1, startAt: ctx.currentTime + 0.05, offset: 0, seconds: 0 };
        this.setCross(deck.i);
        this.start(deck, plan.startAt, 0, 1);
        this.note = `Started "${track.title}".`;
      } else {
        const now = ctx.currentTime + 0.25;
        const liveBpm = live.track!.bpm ? live.track!.bpm * this.rateAt(live, now) : 0;
        const rate = liveBpm && track.bpm ? [1, 2, 0.5].map((factor) => (liveBpm * factor) / track.bpm!).sort((a, b) => Math.abs(a - 1) - Math.abs(b - 1))[0] : 0;
        const matchable = rate > 0 && Math.abs(rate - 1) <= MATCH_LIMIT && live.track!.first_beat != null;
        plan = matchable ? this.blend(live, deck, track, rate, now) : this.echoOut(live, deck, track, now);
      }
      this.lastPlan = plan;
      return plan;
    } catch (problem) {
      this.note = `Could not mix in "${track.title}": ${problem instanceof Error ? problem.message : String(problem)}`;
      return null;
    } finally {
      this.busy = false;
      this.publish();
    }
  }

  /** When the playing track's next beat falls, at or after `from`, and how long its beats are in real time. */
  private nextBeat(live: Deck, from: number): { at: number; beat: number } {
    const rate = this.rateAt(live, from);
    if (!live.track?.bpm || live.track.first_beat == null) return { at: from, beat: 0.5 };
    const beat = 60 / live.track.bpm, position = this.posAt(live, from);
    const next = live.track.first_beat + Math.ceil((position - live.track.first_beat) / beat) * beat;
    return { at: from + (next - position) / rate, beat: beat / rate };
  }

  /** The blend: in on the beat with no bass, swap the bass half-way, thin the old track out as it fades. */
  private blend(out: Deck, into: Deck, track: LibraryTrack, rate: number, now: number): MixPlan {
    const ctx = this.ctx!;
    const { at: startAt, beat } = this.nextBeat(out, now);
    const left = (out.buffer!.duration - this.posAt(out, startAt)) / this.rateAt(out, startAt);
    const beats = left - 1 > BLEND_BEATS * beat ? BLEND_BEATS : Math.max(8, Math.floor((left - 1) / beat / 4) * 4); // whole bars that fit
    const seconds = beats * beat, swapAt = startAt + seconds / 2, endAt = startAt + seconds;

    this.start(into, startAt, track.first_beat ?? 0, rate);
    // The new track rises over the first quarter with its bass held down.
    into.bass.gain.setValueAtTime(BASS_CUT_DB, ctx.currentTime);
    into.xf.gain.cancelScheduledValues(0);
    into.xf.gain.setValueAtTime(0, ctx.currentTime);
    into.xf.gain.setValueCurveAtTime(fadeIn, startAt, seconds / 4);
    // Half-way, on the beat, the bass changes hands over a single beat.
    into.bass.gain.setValueAtTime(BASS_CUT_DB, swapAt);
    into.bass.gain.linearRampToValueAtTime(0, swapAt + beat);
    out.bass.gain.setValueAtTime(0, swapAt);
    out.bass.gain.linearRampToValueAtTime(BASS_CUT_DB, swapAt + beat);
    // The old track then loses its low end progressively and fades over the last three-eighths.
    out.sweep.frequency.setValueAtTime(OPEN_HZ, swapAt);
    out.sweep.frequency.exponentialRampToValueAtTime(1800, endAt);
    out.xf.gain.cancelScheduledValues(0);
    out.xf.gain.setValueAtTime(1, ctx.currentTime);
    out.xf.gain.setValueCurveAtTime(fadeOut, startAt + (seconds * 5) / 8, (seconds * 3) / 8);

    this.fade = { from: this.crossNow(), to: into.i, at: startAt, seconds };
    const source = out.source;
    window.setTimeout(() => {
      if (out.source === source) this.stop(out);
      this.clean(out, ctx.currentTime);
      if (into.playing && Math.abs(rate - 1) > 0.001) this.setRate(into.i, 1, GLIDE_SECONDS);
    }, (endAt - ctx.currentTime) * 1000 + 150);
    this.note = `Blending into "${track.title}" on the beat at ${(rate * 100 - 100).toFixed(1)}% tempo: bass swap half-way, over ${beats} beats.`;
    return { kind: "blend", rate, startAt, offset: track.first_beat ?? 0, seconds };
  }

  /** The echo-out: the old track's last two beats repeat and thin into a tail, and the new one drops on the beat. */
  private echoOut(out: Deck, into: Deck, track: LibraryTrack, now: number): MixPlan {
    const ctx = this.ctx!;
    const { at: washAt, beat } = this.nextBeat(out, now);
    const dropAt = washAt + 2 * beat; // two beats of wash, then the drop

    out.echo.delayTime.setValueAtTime(Math.min(1.9, beat * 0.75), ctx.currentTime); // a dotted-eighth echo
    out.feedback.gain.cancelScheduledValues(0);
    out.feedback.gain.setValueAtTime(0.62, ctx.currentTime);
    out.feedback.gain.setValueAtTime(0.62, dropAt);
    out.feedback.gain.linearRampToValueAtTime(0.4, dropAt + 4 * beat); // the tail dies away over a couple of bars
    out.feedback.gain.linearRampToValueAtTime(0, dropAt + 12 * beat);
    out.echoSend.gain.setValueAtTime(0, washAt);
    out.echoSend.gain.linearRampToValueAtTime(0.9, washAt + beat);
    out.echoSend.gain.setValueAtTime(0.9, dropAt);
    out.echoSend.gain.linearRampToValueAtTime(0, dropAt + 0.05); // nothing more is fed in; what is there keeps repeating
    out.sweep.frequency.setValueAtTime(OPEN_HZ, washAt);
    out.sweep.frequency.exponentialRampToValueAtTime(700, dropAt);
    out.xf.gain.cancelScheduledValues(0);
    out.xf.gain.setValueAtTime(1, ctx.currentTime);
    out.xf.gain.setValueAtTime(1, dropAt - 0.06);
    out.xf.gain.linearRampToValueAtTime(0, dropAt); // the old track itself is cut on the beat

    this.start(into, dropAt, track.first_beat ?? 0, 1);
    into.xf.gain.cancelScheduledValues(0);
    into.xf.gain.setValueAtTime(0, ctx.currentTime);
    into.xf.gain.setValueAtTime(0, dropAt);
    into.xf.gain.linearRampToValueAtTime(1, dropAt + 0.03);

    const seconds = dropAt - washAt + 0.05;
    this.fade = { from: this.crossNow(), to: into.i, at: washAt, seconds };
    const source = out.source;
    window.setTimeout(() => {
      if (out.source === source) this.stop(out);
      // The sweep and send go back to neutral; the echo itself is left to finish its tail.
      for (const [param, value] of [[out.bass.gain, 0], [out.sweep.frequency, OPEN_HZ]] as const) {
        param.cancelScheduledValues(ctx.currentTime);
        param.setValueAtTime(value, ctx.currentTime);
      }
    }, (dropAt - ctx.currentTime) * 1000 + 200);
    this.note = `Echoing out into "${track.title}": the tempos are too far apart to blend, so it drops in on the beat.`;
    return { kind: "echo", rate: 1, startAt: dropAt, offset: track.first_beat ?? 0, seconds };
  }

  private read(): MixerView {
    const now = this.ctx?.currentTime ?? 0;
    const live = this.ctx ? this.live() : null;
    const deckView = (deck: Deck | undefined): DeckView => {
      if (!deck) return { title: "", playing: false, live: false, bpm: null, rate: 1, position: 0, duration: 0, left: 0 };
      const rate = this.rateAt(deck, now), duration = deck.buffer?.duration ?? 0;
      const position = deck.playing ? Math.min(duration, Math.max(0, this.posAt(deck, now))) : 0;
      return { title: deck.track?.title ?? "", playing: deck.playing, live: deck === live, rate, position, duration,
        bpm: deck.track?.bpm ? deck.track.bpm * rate : null, left: deck.playing ? (duration - position) / rate : 0 };
    };
    const decks: [DeckView, DeckView] = [deckView(this.decks[0]), deckView(this.decks[1])];
    return { decks, cross: this.ctx ? this.crossNow() : this.cross, busy: this.busy, note: this.note, paused: this.paused,
      liveTrackId: live?.track?.id ?? null, liveTrack: live?.track ?? null, live: live ? decks[live.i] : null };
  }

  /** For tests: the state of each deck's controls right now, and the last transition's plan. */
  inspect() {
    const t = this.ctx?.currentTime ?? 0;
    return {
      plan: this.lastPlan,
      decks: this.decks.map((deck) => {
        const beats = deck.playing && deck.track?.bpm && deck.track.first_beat != null ? (this.posAt(deck, t) - deck.track.first_beat) / (60 / deck.track.bpm) : null;
        return { title: deck.track?.title ?? "", playing: deck.playing, gain: deck.xf.gain.value, bassDb: deck.bass.gain.value, sweepHz: deck.sweep.frequency.value,
          echoSend: deck.echoSend.gain.value, feedback: deck.feedback.gain.value, trim: deck.trim.gain.value,
          rate: this.rateAt(deck, t), beatPhase: beats == null ? null : beats - Math.floor(beats) };
      }),
    };
  }
}

export const mixer = new Mixer();
// Reachable from the browser console and from tests.
(window as unknown as { liveSet: { mixer: Mixer } }).liveSet = { mixer };
