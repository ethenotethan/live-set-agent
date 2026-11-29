// The mixer: two decks, and the transitions between them, done the way a DJ does them.
//
// What a DJ works from, and what this works from:
//
//   Beatmatching   Both tracks at one tempo, beats landing together. A track is sped up or slowed by
//                  at most a semitone's worth, because without time-stretching speed is also pitch.
//   Phrasing       Music is built in eight-bar phrases, and a mix that starts where a phrase starts
//                  sounds meant. Transitions begin on the playing track's phrase boundary, and the
//                  new track starts from the first beat of its first bar.
//   Harmonic       Two tracks sound right together when their keys sit together on the Camelot wheel:
//   mixing         the same key, its relative, or a fifth away. A change of speed moves the key, so
//                  that is allowed for. Keys that clash are never left playing over each other.
//   EQ mixing      Two basslines at once is mud. The new track comes in without its bass, and the bass
//                  changes hands in one beat at the half-way point.
//   Levels         Every track is brought to the same loudness, and a limiter catches the peaks.
//
// From those it picks one of six transitions:
//
//   blend     Tempos match and keys mix: eight bars together, bass swapped half-way.
//   swap      Tempos match but the keys clash: only the new track's hi-hats ride over the old track
//             for four bars, then the two change places on the "one".
//   echo      Tempos too far apart, calm music: the old track echoes away and the new one drops in.
//   stutter   Tempos too far apart, high energy: the new track's first beat is punched in faster and
//             faster over the last bar (the cue button, hammered), then released on the "one".
//   scratch   Tempos too far apart, hip hop and its relatives: the new track's first beat is scratched
//             in over the last two beats, then let go.
//   brake     Tempos too far apart, otherwise: the old track is stopped like a turntable, and the new
//             one starts clean.
import type { LibraryTrack } from "../api";

const MATCH_LIMIT = 0.072; // the most a track is sped up or slowed to match: a semitone and a little
const IN_TUNE_CENTS = 20; // how far off a whole semitone a speed change may land and still count as in tune
const PHRASE_BEATS = 32; // eight bars
const GLIDE_SECONDS = 10; // after a tempo-matched mix, how long the new track takes to settle to its own tempo
const LEAD_SECONDS = 5; // a transition ends this long before the old track does, to stay clear of its last notes
const BASS_HZ = 180; // below this is "the bass" for the purposes of a swap
const BASS_CUT_DB = -26;
const OPEN_HZ = 10; // a high-pass filter down here lets everything through
const HATS_HZ = 2500; // a high-pass up here lets through hi-hats and little else
const TARGET_LOUDNESS = 0.2; // the RMS level every track is brought to

export type Style = "start" | "blend" | "swap" | "echo" | "stutter" | "scratch" | "brake";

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
  transitioning: boolean; // a transition is scheduled or under way
  locked: boolean; // the browser is holding the sound back until the page is clicked
  liveTrackId: string | null; liveTrack: LibraryTrack | null; live: DeckView | null;
}

export interface MixPlan {
  kind: Style;
  why: string; // the reason this transition was chosen, in a few words
  aligned: "phrase" | "bar" | "beat" | "now"; // what the transition was lined up with
  rate: number; // speed the new track starts at
  begins: number; // when the first change is heard, on the audio clock
  startAt: number; // when the new track itself starts
  offset: number; // where in the new track it starts
  seconds: number; // from `begins` until the old track is gone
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

// The Camelot wheel: keys are numbered 1 to 12 round the circle of fifths, A for minor and B for major.
const camelot = (code: string) => {
  const match = /^(\d{1,2})([AB])$/.exec(code);
  return match ? { number: Number(match[1]), letter: match[2] } : null;
};
/** Whether two keys mix without clashing: the same key, its relative, or one step round the wheel. */
export function keysMix(a: string, b: string): boolean {
  const x = camelot(a), y = camelot(b);
  if (!x || !y) return false;
  if (x.number === y.number) return true;
  const step = (x.number - y.number + 12) % 12;
  return x.letter === y.letter && (step === 1 || step === 11);
}
/** A key moved by whole semitones, which is what a change of speed does to it: seven steps round the wheel each. */
export function transposeKey(code: string, semitones: number): string {
  const key = camelot(code);
  return key ? `${((((key.number - 1 + 7 * semitones) % 12) + 12) % 12) + 1}${key.letter}` : "";
}

export class Mixer {
  private ctx: AudioContext | null = null;
  private master: GainNode | null = null;
  private analyser: AnalyserNode | null = null;
  private decks: Deck[] = [];
  private cross = 0;
  private fade: { from: number; to: number; at: number; seconds: number } | null = null;
  private busy = false;
  private paused = false;
  private note = "";
  private lastPlan: MixPlan | null = null;
  private turn = 0; // alternates between two transitions when either would do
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
      ctx.onstatechange = () => this.publish();
      this.master = ctx.createGain();
      const limiter = ctx.createDynamicsCompressor(); // catches the peaks when two tracks overlap
      limiter.threshold.value = -3;
      limiter.knee.value = 3;
      limiter.ratio.value = 12;
      limiter.attack.value = 0.003;
      limiter.release.value = 0.2;
      this.master.connect(limiter).connect(ctx.destination);
      // A tap on what is being heard, for the animation. It only listens; nothing passes through it.
      this.analyser = ctx.createAnalyser();
      this.analyser.fftSize = 2048;
      this.analyser.smoothingTimeConstant = 0.6;
      limiter.connect(this.analyser);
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
  /**
   * Let the sound out. A browser will not play anything on a page nobody has clicked yet, which is
   * what happens when someone signs in and lands in a session that is already running. Call this
   * from any click or key press.
   */
  wake() {
    if (this.ctx && this.ctx.state === "suspended" && !this.paused) void this.ctx.resume();
  }

  /** The spectrum of what is being heard right now, or null before the first click has started the audio. */
  listen(): AnalyserNode | null { return this.paused ? null : this.analyser; }

  /** How far through the current beat the live track is, 0 on the beat up to 1 just before the next; null when its tempo is not known. */
  beatPhase(): number | null {
    const deck = this.ctx && !this.paused ? this.live() : null;
    if (!deck?.track?.bpm) return null;
    const beats = ((this.posAt(deck, this.ctx!.currentTime) - (deck.track.first_beat ?? 0)) * deck.track.bpm) / 60;
    return beats - Math.floor(beats);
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

  /** Put a deck's tone controls back to neutral. */
  private clean(deck: Deck, at: number, echoToo = true) {
    const params: [AudioParam, number][] = [[deck.bass.gain, 0], [deck.sweep.frequency, OPEN_HZ], [deck.echoSend.gain, 0]];
    if (echoToo) params.push([deck.feedback.gain, 0]);
    for (const [param, value] of params) {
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
    this.fade = null;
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

  /** How long one beat of a deck's track lasts in real time at clock time t; half a second when its tempo is unknown. */
  private beat(deck: Deck, t: number): number {
    return deck.track?.bpm ? 60 / deck.track.bpm / this.rateAt(deck, t) : 0.5;
  }

  /**
   * True when the next track should be brought in: nothing is playing, or the playing track is close
   * enough to its end that the last phrase boundary a transition could start on is coming up.
   */
  wantsNext(): boolean {
    if (this.busy || this.fade || this.paused) return false;
    if (!this.ctx) return true;
    const live = this.live();
    if (!live) return true;
    if (this.decks[1 - live.i].playing) return false;
    const now = this.ctx.currentTime;
    const left = (live.buffer!.duration - this.posAt(live, now)) / this.rateAt(live, now);
    // Room for the wait until a phrase begins, an eight-bar blend from there, and the load beforehand.
    const phrases = live.track?.phrase != null ? 2 : 1.25;
    return left < phrases * PHRASE_BEATS * this.beat(live, now) + LEAD_SECONDS + 4;
  }
  /** Tempo of what the room is hearing now, or 0. */
  liveBpm(): number {
    const live = this.ctx ? this.live() : null;
    return live?.track?.bpm ? live.track.bpm * this.rateAt(live, this.ctx!.currentTime) : 0;
  }
  /** Key of what the room is hearing now, on the Camelot wheel, or "". */
  liveKey(): string {
    return (this.ctx ? this.live() : null)?.track?.camelot ?? "";
  }

  /**
   * Bring a track in. `urgent` is for when the listener asked for it now: the transition then starts
   * on the next bar instead of waiting for the phrase to end.
   */
  async mixInto(track: LibraryTrack, urgent = false): Promise<MixPlan | null> {
    if (this.busy || this.fade) return null;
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
      if (!live || !live.playing) {
        plan = { kind: "start", why: "nothing was playing", aligned: "now", rate: 1, begins: ctx.currentTime + 0.05, startAt: ctx.currentTime + 0.05, offset: 0, seconds: 0 };
        this.setCross(deck.i);
        this.start(deck, plan.startAt, 0, 1);
        this.note = `Started "${track.title}".`;
      } else {
        plan = this.transition(live, deck, track, urgent);
        this.note = `${describe[plan.kind]} into "${track.title}": ${plan.why}. Lined up with the ${plan.aligned === "now" ? "moment" : plan.aligned}.`;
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

  /** Decide how to get from the playing track to the new one, and schedule it. */
  private transition(out: Deck, into: Deck, track: LibraryTrack, urgent: boolean): MixPlan {
    const ctx = this.ctx!, now = ctx.currentTime;
    const outBpm = out.track!.bpm ? out.track!.bpm * this.rateAt(out, now) : 0;
    // The speed that puts the new track on the playing track's tempo, or on half or double it.
    const rate = outBpm && track.bpm ? [1, 2, 0.5].map((factor) => (outBpm * factor) / track.bpm!).sort((a, b) => Math.abs(a - 1) - Math.abs(b - 1))[0] : 0;
    const matchable = rate > 0 && Math.abs(rate - 1) <= MATCH_LIMIT && out.track!.first_beat != null;

    let kind: Style, why: string;
    if (matchable) {
      // Speed is pitch: this change of speed moves the new track's key by so many cents.
      const cents = 1200 * Math.log2(rate), semitones = Math.round(cents / 100);
      const inTune = Math.abs(cents - semitones * 100) <= IN_TUNE_CENTS;
      const from = out.track!.camelot, to = transposeKey(track.camelot, semitones);
      if (inTune && from && to && keysMix(from, to)) {
        [kind, why] = ["blend", `the tempos match and the keys mix (${from} with ${to}${semitones ? `, after the speed change moves it from ${track.camelot}` : ""})`];
      } else {
        [kind, why] = ["swap", !from || !track.camelot ? "the tempos match but a key is unknown, so only the drums overlap"
          : !inTune ? `the tempos match, but matching them leaves the new track ${Math.abs(cents - semitones * 100).toFixed(0)} cents out of tune, so only the drums overlap`
          : `the tempos match but the keys clash (${from} against ${to}), so only the drums overlap`];
      }
    } else {
      const gap = outBpm && track.bpm ? `${outBpm.toFixed(0)} to ${track.bpm.toFixed(0)} BPM is too far to match` : "a tempo is unknown";
      const sound = `${track.genre} ${track.style}`.toLowerCase();
      if (/hip.?hop|\brap\b|boom.?bap|turntabl|funk|break.?beat|\bbreaks\b|\btrap\b|r&b/.test(sound)) [kind, why] = ["scratch", `${gap}, and this is music that gets scratched in`];
      else if (track.energy === "high") [kind, why] = ["stutter", `${gap}, and the new track hits hard`];
      else if (track.energy === "low") [kind, why] = ["echo", `${gap}, and the new track is calm`];
      else [kind, why] = [this.turn++ % 2 ? "brake" : "echo", gap];
    }

    // How many beats each transition needs before its pivot, and after it.
    const before = { start: 0, blend: 0, swap: 16, echo: 2, brake: 1, stutter: 4, scratch: 3 }[kind];
    const after = kind === "blend" ? PHRASE_BEATS : 0;
    const beat = this.beat(out, now);
    const ends = now + (out.buffer!.duration - this.posAt(out, now)) / this.rateAt(out, now) - LEAD_SECONDS;
    const { at: pivot, aligned } = this.pivot(out, now + 0.3 + before * beat, ends - after * beat, urgent);
    const lead = Math.min(before, Math.max(0, Math.floor((pivot - now - 0.2) / beat)));
    const offset = track.downbeat ?? track.first_beat ?? 0; // a DJ's cue point: the first beat of the first bar
    const plan: MixPlan = { kind, why, aligned, rate: 1, begins: pivot - lead * beat, startAt: pivot, offset, seconds: lead * beat };

    if (kind === "blend") this.blend(out, into, rate, pivot, beat, ends, plan);
    else if (kind === "swap") this.swap(out, into, rate, pivot, beat, lead, plan);
    else this.dropIn(kind, out, into, pivot, beat, lead, plan);
    return plan;
  }

  /**
   * Where a transition pivots: the last phrase boundary of the playing track that leaves room for
   * it, else (or when urgent) the next bar, else the next beat.
   */
  private pivot(out: Deck, earliest: number, latest: number, urgent: boolean): { at: number; aligned: MixPlan["aligned"] } {
    const track = out.track!;
    if (!track.bpm || track.first_beat == null) return { at: earliest, aligned: "now" };
    const next = (unit: number, anchor: number) => {
      const rate = this.rateAt(out, earliest), span = (unit * 60) / track.bpm!, position = this.posAt(out, earliest);
      return earliest + (anchor + Math.ceil((position - anchor) / span - 1e-6) * span - position) / rate;
    };
    const beat = this.beat(out, earliest);
    if (!urgent && track.phrase != null) {
      let at = next(PHRASE_BEATS, track.phrase);
      if (at <= latest) {
        while (at + PHRASE_BEATS * beat <= latest) at += PHRASE_BEATS * beat;
        return { at, aligned: "phrase" };
      }
    }
    if (track.downbeat != null) return { at: next(4, track.downbeat), aligned: "bar" };
    return { at: next(1, track.first_beat), aligned: "beat" };
  }

  /** Blend: in on the phrase with no bass, the bass swapped half-way, the old track thinned out as it fades. */
  private blend(out: Deck, into: Deck, rate: number, startAt: number, beat: number, ends: number, plan: MixPlan) {
    const ctx = this.ctx!;
    const beats = Math.min(PHRASE_BEATS, Math.max(8, Math.floor((ends - startAt) / beat / 4) * 4)); // whole bars that fit
    const seconds = beats * beat, swapAt = startAt + seconds / 2, endAt = startAt + seconds;

    this.start(into, startAt, plan.offset, rate);
    into.bass.gain.setValueAtTime(BASS_CUT_DB, ctx.currentTime);
    into.xf.gain.cancelScheduledValues(0);
    into.xf.gain.setValueAtTime(0, ctx.currentTime);
    into.xf.gain.setValueCurveAtTime(fadeIn, startAt, seconds / 4);
    // Half-way, on the bar, the bass changes hands over a single beat.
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

    Object.assign(plan, { rate, begins: startAt, seconds });
    this.fade = { from: out.i, to: into.i, at: startAt, seconds };
    this.finish(out, endAt, () => this.settle(into, rate));
  }

  /** Swap: the new track's hi-hats ride over the old track, then the two change places on the "one". */
  private swap(out: Deck, into: Deck, rate: number, pivot: number, beat: number, lead: number, plan: MixPlan) {
    const ctx = this.ctx!;
    const from = pivot - lead * beat;
    // Started `lead` beats early, so that at the pivot the new track is `lead` beats in: on a bar line.
    this.start(into, from, plan.offset, rate);
    into.bass.gain.setValueAtTime(BASS_CUT_DB, ctx.currentTime);
    into.sweep.frequency.setValueAtTime(HATS_HZ, ctx.currentTime);
    into.xf.gain.cancelScheduledValues(0);
    into.xf.gain.setValueAtTime(0, ctx.currentTime);
    if (lead > 0) into.xf.gain.setValueCurveAtTime(fadeIn, from, (lead * beat) / 2);
    else into.xf.gain.setValueAtTime(1, pivot);
    // On the "one": the new track opens up in a blink, and the old one is gone but for its echo.
    into.sweep.frequency.setValueAtTime(HATS_HZ, pivot - 0.02);
    into.sweep.frequency.exponentialRampToValueAtTime(OPEN_HZ, pivot + 0.03);
    into.bass.gain.setValueAtTime(BASS_CUT_DB, pivot - 0.02);
    into.bass.gain.linearRampToValueAtTime(0, pivot + 0.03);
    this.echoAway(out, pivot, beat, Math.min(1, lead));

    Object.assign(plan, { rate, begins: from, startAt: from, seconds: lead * beat });
    this.fade = { from: out.i, to: into.i, at: pivot - 0.05, seconds: 0.1 };
    this.finish(out, pivot, () => this.settle(into, rate), false);
  }

  /** The four ways in when the tempos cannot be matched: the old track leaves, and the new one starts on the "one". */
  private dropIn(kind: Style, out: Deck, into: Deck, pivot: number, beat: number, lead: number, plan: MixPlan) {
    const ctx = this.ctx!;
    const from = pivot - lead * beat;
    into.xf.gain.cancelScheduledValues(0);
    into.xf.gain.setValueAtTime(0, ctx.currentTime);

    if (kind === "echo") {
      this.echoAway(out, pivot, beat, lead);
    } else if (kind === "brake") {
      // A turntable stopped by hand: the record slows to nothing over a beat, pitch falling with it.
      const speed = out.source!.playbackRate, was = this.rateAt(out, from);
      speed.cancelScheduledValues(from);
      speed.setValueAtTime(was, from);
      speed.exponentialRampToValueAtTime(0.02, pivot);
      this.cut(out, pivot, Math.min(0.2, lead * beat));
    } else if (kind === "stutter") {
      // The cue button, hammered: the new track's first beat on the beat, then on the half, then on
      // the quarter, over the old track's last bar as it thins out underneath.
      const hits = [0, 1, 2, 2.5, 3, 3.25, 3.5, 3.75].map((at) => at - (4 - lead)).filter((at) => at >= 0);
      into.xf.gain.setValueAtTime(1, from);
      hits.forEach((at, i) => {
        const length = ((hits[i + 1] ?? lead) - at) * beat * 0.9;
        const hit = ctx.createBufferSource();
        hit.buffer = into.buffer;
        hit.connect(into.trim);
        hit.start(from + at * beat, plan.offset, Math.min(length, beat));
      });
      out.sweep.frequency.setValueAtTime(OPEN_HZ, from);
      out.sweep.frequency.exponentialRampToValueAtTime(1200, pivot);
      out.xf.gain.cancelScheduledValues(0);
      out.xf.gain.setValueAtTime(1, ctx.currentTime);
      out.xf.gain.setValueAtTime(1, from);
      out.xf.gain.linearRampToValueAtTime(0.7, pivot - 0.04);
      out.xf.gain.linearRampToValueAtTime(0, pivot);
    } else if (kind === "scratch") {
      // The old track echoes out a little early, and the new track's first beat is scratched in over
      // the gap: pushed forward and pulled back on the eighth notes, then let go on the "one".
      const strokes = Math.min(4, Math.max(0, Math.floor((lead - 1) * 2))); // two beats of eighth notes when there is room
      const scratchFrom = pivot - (strokes / 2) * beat;
      this.echoAway(out, scratchFrom, beat, Math.min(1, lead - strokes / 2));
      into.xf.gain.setValueAtTime(1, scratchFrom - 0.01);
      this.scratch(into, plan.offset, scratchFrom, beat / 4, strokes);
    }

    if (kind !== "stutter" && kind !== "scratch") {
      into.xf.gain.setValueAtTime(0, pivot);
      into.xf.gain.linearRampToValueAtTime(1, pivot + 0.02);
    }
    this.start(into, pivot, plan.offset, 1);
    Object.assign(plan, { begins: from, seconds: lead * beat });
    this.fade = { from: out.i, to: into.i, at: pivot - 0.05, seconds: 0.1 };
    this.finish(out, pivot, undefined, kind !== "echo" && kind !== "scratch");
  }

  /**
   * A baby scratch: the record pushed forward and pulled back under the needle. Each push plays a
   * sliver of the track from its cue point, fast then slowing; each pull plays the same sliver backwards.
   */
  private scratch(into: Deck, cue: number, from: number, stroke: number, pairs: number) {
    const ctx = this.ctx!, buffer = into.buffer!;
    const push = [1.7, 0.6], pull = [1.5, 0.8]; // speed at the start and end of each movement
    const travelled = ((push[0] + push[1]) / 2) * stroke; // how much of the track one push covers
    const frames = Math.min(buffer.length - Math.floor(cue * buffer.sampleRate), Math.ceil(travelled * buffer.sampleRate));
    if (frames <= 0) return;
    const forward = ctx.createBuffer(buffer.numberOfChannels, frames, buffer.sampleRate);
    const backward = ctx.createBuffer(buffer.numberOfChannels, frames, buffer.sampleRate);
    for (let channel = 0; channel < buffer.numberOfChannels; channel++) {
      const sliver = buffer.getChannelData(channel).subarray(Math.floor(cue * buffer.sampleRate), Math.floor(cue * buffer.sampleRate) + frames);
      forward.copyToChannel(sliver, channel);
      backward.copyToChannel(Float32Array.from(sliver).reverse(), channel);
    }
    const hand = ctx.createGain(); // rounds off the start and end of each movement, so it does not click
    hand.gain.value = 0;
    hand.connect(into.trim);
    for (let i = 0; i < pairs * 2; i++) {
      const at = from + i * stroke, [fast, slow] = i % 2 ? pull : push;
      const move = ctx.createBufferSource();
      move.buffer = i % 2 ? backward : forward;
      move.playbackRate.setValueAtTime(fast, at);
      move.playbackRate.linearRampToValueAtTime(slow, at + stroke);
      move.connect(hand);
      move.start(at);
      move.stop(at + stroke);
      hand.gain.setValueAtTime(0, at);
      hand.gain.linearRampToValueAtTime(1, at + 0.004);
      hand.gain.setValueAtTime(1, at + stroke - 0.006);
      hand.gain.linearRampToValueAtTime(0, at + stroke);
    }
  }

  /** The old track's exit by echo: its last beats feed a dotted-eighth echo and thin out, and it is cut at `at`. */
  private echoAway(out: Deck, at: number, beat: number, wash: number) {
    const ctx = this.ctx!, from = Math.max(ctx.currentTime, at - wash * beat);
    out.echo.delayTime.setValueAtTime(Math.min(1.9, beat * 0.75), ctx.currentTime);
    out.feedback.gain.cancelScheduledValues(0);
    out.feedback.gain.setValueAtTime(0.6, ctx.currentTime);
    out.feedback.gain.setValueAtTime(0.6, at);
    out.feedback.gain.linearRampToValueAtTime(0.38, at + 4 * beat); // the tail dies away over a couple of bars
    out.feedback.gain.linearRampToValueAtTime(0, at + 12 * beat);
    out.echoSend.gain.setValueAtTime(0, from);
    out.echoSend.gain.linearRampToValueAtTime(0.9, from + Math.max(0.02, (at - from) / 2));
    out.echoSend.gain.setValueAtTime(0.9, at);
    out.echoSend.gain.linearRampToValueAtTime(0, at + 0.05); // nothing more is fed in; what is there keeps repeating
    if (at - from > 0.05) {
      out.sweep.frequency.setValueAtTime(OPEN_HZ, from);
      out.sweep.frequency.exponentialRampToValueAtTime(700, at);
    }
    this.cut(out, at, 0.05);
  }

  /** Take a deck out of the mix at `at`, over `over` seconds. */
  private cut(deck: Deck, at: number, over: number) {
    deck.xf.gain.cancelScheduledValues(0);
    deck.xf.gain.setValueAtTime(1, this.ctx!.currentTime);
    deck.xf.gain.setValueAtTime(1, Math.max(this.ctx!.currentTime, at - Math.max(0.01, over)));
    deck.xf.gain.linearRampToValueAtTime(0, at);
  }

  /** Once the old track is out: stop it and put its controls back, leaving any echo to finish its tail. */
  private finish(out: Deck, at: number, then?: () => void, echoToo = false) {
    const source = out.source;
    window.setTimeout(() => {
      if (out.source === source) this.stop(out);
      this.clean(out, this.ctx!.currentTime, echoToo);
      then?.();
    }, (at - this.ctx!.currentTime) * 1000 + 150);
  }

  /** Let a tempo-matched track ease back to its own speed, and so its own key. */
  private settle(into: Deck, rate: number) {
    if (into.playing && Math.abs(rate - 1) > 0.001) this.setRate(into.i, 1, GLIDE_SECONDS);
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
      transitioning: this.fade != null,
      locked: this.ctx != null && this.ctx.state === "suspended" && !this.paused,
      liveTrackId: live?.track?.id ?? null, liveTrack: live?.track ?? null, live: live ? decks[live.i] : null };
  }

  /** For tests: the state of each deck's controls right now, and the last transition's plan. */
  inspect() {
    const t = this.ctx?.currentTime ?? 0;
    return {
      now: t,
      plan: this.lastPlan,
      decks: this.decks.map((deck) => {
        const track = deck.track;
        const within = (anchor: number | null | undefined, beats: number) => {
          if (!deck.playing || !track?.bpm || anchor == null) return null;
          const units = (this.posAt(deck, t) - anchor) / ((beats * 60) / track.bpm);
          return units - Math.floor(units);
        };
        return { title: track?.title ?? "", playing: deck.playing, gain: deck.xf.gain.value, bassDb: deck.bass.gain.value, sweepHz: deck.sweep.frequency.value,
          echoSend: deck.echoSend.gain.value, feedback: deck.feedback.gain.value, trim: deck.trim.gain.value, rate: this.rateAt(deck, t),
          position: deck.playing ? this.posAt(deck, t) : null,
          beatPhase: within(track?.first_beat, 1), barPhase: within(track?.downbeat, 4), phrasePhase: within(track?.phrase, PHRASE_BEATS) };
      }),
    };
  }
}

const describe: Record<Style, string> = {
  start: "Starting", blend: "Blending", swap: "Swapping", echo: "Echoing out", stutter: "Cue-stuttering", scratch: "Scratching", brake: "Braking",
};

export const mixer = new Mixer();
// Reachable from the browser console and from tests.
(window as unknown as { liveSet: { mixer: Mixer } }).liveSet = { mixer };
