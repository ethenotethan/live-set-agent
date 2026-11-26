// The mixer: two decks and a crossfader. A new track is sped up or slowed to the tempo of the one
// playing, started so its first beat lands on one of that track's beats, crossfaded in over 32 beats,
// and then eased back to its own tempo.
import type { LibraryTrack } from "../api";

const MATCH_LIMIT = 0.08; // the most a track is sped up or slowed to match: 8%, a bit over a semitone of pitch
const FADE_BEATS = 32; // length of a beat-matched crossfade
const GLIDE_SECONDS = 16; // after a mix, how long the new track takes to settle back to its own tempo
const LEAD_SECONDS = 6; // the next track is wanted this long before the fade has to begin

// A deck's speed is either steady or gliding in a straight line from r0 to r1 over `dur` seconds from `time`.
interface Mark { time: number; pos: number; r0: number; r1: number; dur: number }

interface Deck {
  i: 0 | 1;
  track: LibraryTrack | null;
  buffer: AudioBuffer | null;
  source: AudioBufferSourceNode | null;
  vol: GainNode | null;
  xf: GainNode | null;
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

export interface MixPlan { matched: boolean; rate: number; wait: number; fade: number; startAt: number; offset: number }

const gains = (x: number): [number, number] => [Math.cos((x * Math.PI) / 2), Math.sin((x * Math.PI) / 2)];
const newDeck = (i: 0 | 1): Deck => ({ i, track: null, buffer: null, source: null, vol: null, xf: null, playing: false, mark: { time: 0, pos: 0, r0: 1, r1: 1, dur: 0 } });

export class Mixer {
  private ctx: AudioContext | null = null;
  private master: GainNode | null = null;
  private decks: [Deck, Deck] = [newDeck(0), newDeck(1)];
  private cross = 0;
  private fade: { from: number; to: number; at: number; seconds: number } | null = null;
  private busy = false;
  private paused = false;
  private note = "";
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
      this.ctx = new AudioContext();
      this.master = this.ctx.createGain();
      this.master.connect(this.ctx.destination);
      for (const deck of this.decks) {
        deck.vol = this.ctx.createGain();
        deck.xf = this.ctx.createGain();
        deck.vol.connect(deck.xf).connect(this.master);
      }
      this.setCross(this.cross);
    }
    if (this.ctx.state === "suspended" && !this.paused) void this.ctx.resume();
    return this.ctx;
  }
  /** Hold everything where it is: both decks, any crossfade in progress, and the clock they run on. */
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
  /** The final output node, for tests that want to listen in. */
  get output(): GainNode | null { return this.master; }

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
    this.decks[index].vol!.gain.setValueAtTime(volume, ctx.currentTime);
  }
  /** Crossfader: 0 is all deck A, 1 is all deck B, on an equal-power curve so the middle is not quieter. */
  setCross(x: number) {
    this.cross = x;
    this.fade = null;
    if (!this.ctx) return;
    gains(x).forEach((gain, i) => {
      this.decks[i].xf!.gain.cancelScheduledValues(0);
      this.decks[i].xf!.gain.setValueAtTime(gain, this.ctx!.currentTime);
    });
  }
  private fadeTo(target: number, at: number, seconds: number) {
    const ctx = this.ctx!, from = this.crossNow(), steps = 64;
    this.decks.forEach((deck, i) => {
      const curve = new Float32Array(steps);
      for (let s = 0; s < steps; s++) curve[s] = gains(from + ((target - from) * s) / (steps - 1))[i];
      deck.xf!.gain.cancelScheduledValues(0);
      deck.xf!.gain.setValueAtTime(curve[0], ctx.currentTime);
      deck.xf!.gain.setValueCurveAtTime(curve, Math.max(at, ctx.currentTime + 0.01), seconds);
    });
    this.fade = { from, to: target, at, seconds };
  }
  private crossNow(): number {
    if (!this.fade || !this.ctx) return this.cross;
    const done = Math.min(1, Math.max(0, (this.ctx.currentTime - this.fade.at) / this.fade.seconds));
    this.cross = this.fade.from + (this.fade.to - this.fade.from) * done;
    if (done >= 1) this.fade = null;
    return this.cross;
  }

  private start(deck: Deck, at: number, offset: number, rate: number) {
    this.stop(deck);
    const source = this.ctx!.createBufferSource();
    source.buffer = deck.buffer;
    source.playbackRate.value = rate;
    source.connect(deck.vol!);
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
    const fadeLength = live.track?.bpm ? Math.min(24, (FADE_BEATS * 60) / (live.track.bpm * rate)) : 12;
    return left < fadeLength + LEAD_SECONDS;
  }
  /** Tempo of what the room is hearing now, or 0. */
  liveBpm(): number {
    const live = this.ctx ? this.live() : null;
    return live?.track?.bpm ? live.track.bpm * this.rateAt(live, this.ctx!.currentTime) : 0;
  }

  /** Bring a track in. With nothing playing it simply starts; otherwise it is beat-matched when the tempos allow. */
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

      const plan: MixPlan = { matched: false, rate: 1, wait: 0, fade: 0, startAt: ctx.currentTime + 0.05, offset: 0 };
      if (!live) {
        this.setCross(deck.i);
        this.start(deck, plan.startAt, 0, 1);
        this.note = `Started "${track.title}".`;
      } else {
        const t0 = ctx.currentTime + 0.25;
        const liveBpm = live.track!.bpm ? live.track!.bpm * this.rateAt(live, t0) : 0;
        let seconds = 12;
        plan.startAt = t0;
        if (liveBpm && track.bpm && live.track!.first_beat != null) {
          const rate = [1, 2, 0.5].map((factor) => (liveBpm * factor) / track.bpm!).sort((a, b) => Math.abs(a - 1) - Math.abs(b - 1))[0];
          if (Math.abs(rate - 1) <= MATCH_LIMIT) {
            const beat = 60 / live.track!.bpm!, at = this.posAt(live, t0);
            const next = live.track!.first_beat + Math.ceil((at - live.track!.first_beat) / beat) * beat;
            plan.matched = true;
            plan.rate = rate;
            plan.wait = (next - at) / this.rateAt(live, t0);
            plan.startAt = t0 + plan.wait;
            plan.offset = track.first_beat ?? 0;
            seconds = Math.min(24, Math.max(8, (FADE_BEATS * 60) / liveBpm));
          }
        }
        const left = (live.buffer!.duration - this.posAt(live, plan.startAt)) / this.rateAt(live, plan.startAt);
        plan.fade = Math.max(1, Math.min(seconds, left - 0.5));
        this.start(deck, plan.startAt, plan.offset, plan.rate);
        this.fadeTo(deck.i, plan.startAt, plan.fade);
        const [out, source] = [live, live.source];
        window.setTimeout(() => {
          if (out.source === source) this.stop(out);
          if (plan.matched && deck.playing && Math.abs(plan.rate - 1) > 0.001) this.setRate(deck.i, 1, GLIDE_SECONDS);
        }, (plan.startAt + plan.fade - ctx.currentTime) * 1000 + 200);
        this.note = plan.matched
          ? `Mixing in "${track.title}" on the beat at ${(plan.rate * 100 - 100).toFixed(1)}% tempo, over ${plan.fade.toFixed(0)} s.`
          : `Fading in "${track.title}" without beat-matching: its tempo is too far from the one playing, or was not measured.`;
      }
      return plan;
    } catch (problem) {
      this.note = `Could not mix in "${track.title}": ${problem instanceof Error ? problem.message : String(problem)}`;
      return null;
    } finally {
      this.busy = false;
      this.publish();
    }
  }

  private read(): MixerView {
    const now = this.ctx?.currentTime ?? 0;
    const live = this.ctx ? this.live() : null;
    const deckView = (deck: Deck): DeckView => {
      const rate = this.rateAt(deck, now), duration = deck.buffer?.duration ?? 0;
      const position = deck.playing ? Math.min(duration, this.posAt(deck, now)) : 0;
      return { title: deck.track?.title ?? "", playing: deck.playing, live: deck === live, rate, position, duration,
        bpm: deck.track?.bpm ? deck.track.bpm * rate : null, left: deck.playing ? (duration - position) / rate : 0 };
    };
    const decks: [DeckView, DeckView] = [deckView(this.decks[0]), deckView(this.decks[1])];
    return { decks, cross: this.ctx ? this.crossNow() : this.cross, busy: this.busy, note: this.note, paused: this.paused,
      liveTrackId: live?.track?.id ?? null, liveTrack: live?.track ?? null, live: live ? decks[live.i] : null };
  }

  /** For tests: where each playing deck is within its beat, 0..1. Matched decks report the same number. */
  beatPhases(at?: number): (number | null)[] {
    const t = at ?? this.ctx?.currentTime ?? 0;
    return this.decks.map((deck) => {
      if (!deck.playing || !deck.track?.bpm || deck.track.first_beat == null) return null;
      const beats = (this.posAt(deck, t) - deck.track.first_beat) / (60 / deck.track.bpm);
      return beats - Math.floor(beats);
    });
  }
}

export const mixer = new Mixer();
// Reachable from the browser console and from tests.
(window as unknown as { liveSet: { mixer: Mixer } }).liveSet = { mixer };
