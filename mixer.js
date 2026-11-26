// The mixer: two decks, a crossfader, and an auto-mix that beat-matches each new track into the one playing.
// Tracks come from the server's tracks folder (/tracks, /track?name=) with a measured tempo and beat position.
(() => {
  const $ = (id) => document.getElementById(id);
  const MATCH_LIMIT = 0.08;   // the most a track is sped up or slowed to match: 8%, a bit over a semitone of pitch
  const FADE_BEATS = 32;      // length of a beat-matched crossfade
  const GLIDE_SECONDS = 16;   // after a mix, how long the new track takes to settle back to its own tempo
  const LEAD_SECONDS = 6;     // auto-mix starts this long before the fade has to begin

  let ctx = null, master = null;
  let tracks = [], cross = 0, fade = null, busy = false, auto = false, note = "", running = { on: false, note: "" };
  const played = [];          // track names in the order they were mixed in
  const decks = ["a", "b"].map((id, i) => ({ id, i, track: null, buffer: null, source: null, vol: null, xf: null,
    playing: false, mark: { time: 0, pos: 0, r0: 1, r1: 1, dur: 0 } }));

  function audio() {
    if (!ctx) {
      ctx = new AudioContext();
      master = ctx.createGain();
      master.connect(ctx.destination);
      for (const deck of decks) {
        deck.vol = ctx.createGain();
        deck.xf = ctx.createGain();
        deck.vol.connect(deck.xf).connect(master);
      }
      setCross(cross);
    }
    if (ctx.state === "suspended") ctx.resume();
    return ctx;
  }

  // A deck's speed is either steady or gliding in a straight line from r0 to r1 over `dur` seconds from `time`.
  function rateAt(deck, t) {
    const m = deck.mark, e = t - m.time;
    return e >= m.dur || m.dur === 0 ? m.r1 : e <= 0 ? m.r0 : m.r0 + (m.r1 - m.r0) * e / m.dur;
  }
  function posAt(deck, t) {  // seconds into the track at clock time t
    const m = deck.mark, e = t - m.time;
    if (e <= 0) return m.pos;
    if (m.dur === 0) return m.pos + m.r1 * e;
    const g = Math.min(e, m.dur);
    return m.pos + m.r0 * g + (m.r1 - m.r0) * g * g / (2 * m.dur) + m.r1 * Math.max(0, e - m.dur);
  }
  function setRate(deck, rate, over = 0) {
    const t = Math.max(ctx.currentTime, deck.mark.time), from = rateAt(deck, t);
    deck.mark = { time: t, pos: posAt(deck, t), r0: from, r1: rate, dur: over };
    if (!deck.source) return;
    const param = deck.source.playbackRate;
    param.cancelScheduledValues(t);
    param.setValueAtTime(from, t);
    if (over > 0) param.linearRampToValueAtTime(rate, t + over); else param.setValueAtTime(rate, t);
  }

  // Crossfader: 0 is all deck A, 1 is all deck B, on an equal-power curve so the middle is not quieter.
  const gains = (x) => [Math.cos(x * Math.PI / 2), Math.sin(x * Math.PI / 2)];
  function setCross(x) {
    cross = x; fade = null;
    if (!ctx) return;
    gains(x).forEach((g, i) => { decks[i].xf.gain.cancelScheduledValues(0); decks[i].xf.gain.setValueAtTime(g, ctx.currentTime); });
  }
  function fadeTo(target, at, seconds) {
    const from = cross, steps = 64;
    decks.forEach((deck, i) => {
      const curve = new Float32Array(steps);
      for (let s = 0; s < steps; s++) curve[s] = gains(from + (target - from) * s / (steps - 1))[i];
      deck.xf.gain.cancelScheduledValues(0);
      deck.xf.gain.setValueAtTime(curve[0], ctx.currentTime);
      deck.xf.gain.setValueCurveAtTime(curve, Math.max(at, ctx.currentTime + 0.01), seconds);
    });
    fade = { from, to: target, at, seconds };
  }
  function crossNow() {
    if (!fade) return cross;
    const done = Math.min(1, Math.max(0, (ctx.currentTime - fade.at) / fade.seconds));
    cross = fade.from + (fade.to - fade.from) * done;
    if (done >= 1) fade = null;
    return cross;
  }

  async function load(deck, track) {
    audio();
    const bytes = await (await fetch("/track?name=" + encodeURIComponent(track.name))).arrayBuffer();
    deck.buffer = await ctx.decodeAudioData(bytes);
    deck.track = track;
  }
  function start(deck, at, offset, rate) {
    stop(deck);
    const source = ctx.createBufferSource();
    source.buffer = deck.buffer;
    source.playbackRate.value = rate;
    source.connect(deck.vol);
    source.onended = () => { if (deck.source === source) { deck.playing = false; deck.source = null; } };
    source.start(at, offset);
    deck.source = source;
    deck.playing = true;
    deck.mark = { time: at, pos: offset, r0: rate, r1: rate, dur: 0 };
  }
  function stop(deck) {
    if (deck.source) { deck.source.onended = null; try { deck.source.stop(); } catch {} }
    deck.source = null; deck.playing = false;
  }

  const liveDeck = () => {  // the deck the room is hearing: the playing one the crossfader favours
    const on = decks.filter((deck) => deck.playing);
    if (on.length < 2) return on[0] || null;
    return decks[crossNow() < 0.5 ? 0 : 1];
  };

  // Bring a track in. With nothing playing it simply starts. Otherwise it is sped up or slowed to the tempo of the
  // track playing, started so its first beat lands on one of that track's beats, and crossfaded in over 32 beats;
  // once the old track is out, it glides back to its own tempo.
  async function mixInto(track) {
    if (busy || !track) return null;
    busy = true;
    try {
      audio();
      const live = liveDeck();
      const deck = live ? decks[1 - live.i] : decks[0];
      await load(deck, track);
      const plan = { track: track.name, matched: false, rate: 1, wait: 0, fade: 0 };
      if (!live) {
        setCross(deck.i);
        start(deck, ctx.currentTime + 0.05, 0, 1);
      } else {
        const t0 = ctx.currentTime + 0.25;
        const liveBpm = live.track.bpm ? live.track.bpm * rateAt(live, t0) : null;
        let startAt = t0, offset = 0, seconds = 12;
        if (liveBpm && track.bpm) {
          const rate = [1, 2, 0.5].map((f) => liveBpm * f / track.bpm).sort((a, b) => Math.abs(a - 1) - Math.abs(b - 1))[0];
          if (Math.abs(rate - 1) <= MATCH_LIMIT) {
            const beat = 60 / live.track.bpm, at = posAt(live, t0);
            const next = live.track.first_beat + Math.ceil((at - live.track.first_beat) / beat) * beat;
            plan.matched = true; plan.rate = rate; plan.wait = (next - at) / rateAt(live, t0);
            startAt = t0 + plan.wait; offset = track.first_beat || 0;
            seconds = Math.min(24, Math.max(8, FADE_BEATS * 60 / liveBpm));
          }
        }
        const left = (live.buffer.duration - posAt(live, startAt)) / rateAt(live, startAt);
        seconds = Math.max(1, Math.min(seconds, left - 0.5));
        plan.fade = seconds; plan.startAt = startAt; plan.offset = offset;
        start(deck, startAt, offset, plan.rate);
        fadeTo(deck.i, startAt, seconds);
        const out = live, source = live.source;
        setTimeout(() => {
          if (out.source === source) stop(out);
          if (plan.matched && deck.playing && Math.abs(plan.rate - 1) > 0.001) setRate(deck, 1, GLIDE_SECONDS);
        }, (startAt + seconds - ctx.currentTime) * 1000 + 200);
      }
      played.push(track.name);
      note = !live ? `Started "${track.title}".`
        : plan.matched ? `Mixing in "${track.title}" on the beat at ${(plan.rate * 100 - 100).toFixed(1)}% tempo, over ${plan.fade.toFixed(0)} s.`
        : `Fading in "${track.title}" without beat-matching: its tempo is too far from the one playing, or not measured.`;
      fetch("/playing?name=" + encodeURIComponent(track.name), { method: "POST" }).catch(() => {});
      return plan;
    } catch (error) {
      note = `Could not mix in "${track.title}": ${error.message}`;
      return null;
    } finally {
      busy = false;
    }
  }

  // What auto-mix plays next: the newest track not yet played, else the one played longest ago.
  function pick() {
    const live = liveDeck();
    const others = tracks.filter((t) => !live || t.name !== live.track.name);
    const fresh = others.filter((t) => !played.includes(t.name));
    if (fresh.length) return fresh[fresh.length - 1];
    const order = (t) => played.lastIndexOf(t.name);
    return others.sort((a, b) => order(a) - order(b))[0] || tracks[0] || null;
  }

  function autoStep() {
    if (!auto || busy || fade || !tracks.length) return;
    const live = liveDeck();
    if (!live) return void mixInto(pick());
    if (decks[1 - live.i].playing) return;
    const now = ctx.currentTime, rate = rateAt(live, now);
    const left = (live.buffer.duration - posAt(live, now)) / rate;
    const fadeLength = live.track.bpm ? Math.min(24, FADE_BEATS * 60 / (live.track.bpm * rate)) : 12;
    if (left < fadeLength + LEAD_SECONDS) mixInto(pick());
  }

  const clock = (s) => `${Math.floor(Math.max(0, s) / 60)}:${String(Math.floor(Math.max(0, s) % 60)).padStart(2, "0")}`;
  const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

  function render() {
    const now = ctx ? ctx.currentTime : 0;
    const live = ctx ? liveDeck() : null;
    for (const deck of decks) {
      const box = $("deck-" + deck.id);
      box.classList.toggle("live", deck === live);
      if (!deck.track) { $("title-" + deck.id).textContent = "Empty"; $("info-" + deck.id).textContent = ""; continue; }
      const rate = rateAt(deck, now), at = deck.playing ? posAt(deck, now) : 0, length = deck.buffer.duration;
      $("title-" + deck.id).textContent = deck.track.title;
      $("info-" + deck.id).textContent = !deck.playing ? "stopped"
        : `${deck.track.bpm ? (deck.track.bpm * rate).toFixed(1) + " BPM" : "tempo not measured"} · ${(rate * 100 - 100 >= 0 ? "+" : "") + (rate * 100 - 100).toFixed(1)}% · ${clock((length - at) / rate)} left`;
      $("bar-" + deck.id).style.width = `${Math.min(100, at / length * 100)}%`;
      if (document.activeElement !== $("tempo-" + deck.id)) $("tempo-" + deck.id).value = (rate * 100 - 100).toFixed(1);
    }
    if (ctx && document.activeElement !== $("cross")) $("cross").value = crossNow();
    $("mixnote").textContent = note
      || (tracks.length ? "" : "No tracks yet. Press Start the set, or download a song below.");
    $("setstatus").textContent = running.on ? `${running.note || "Starting…"} ${running.for_s ? "(" + clock(running.for_s) + ")" : ""}` : "";
    $("setgo").textContent = running.on ? "Stop the set" : "Start the set";
    $("setgo").classList.toggle("on", running.on);
    $("mixnext").disabled = busy || !tracks.length;
  }

  let listed = "";
  async function refresh() {
    try { const answer = await (await fetch("/tracks")).json(); tracks = answer.tracks; running = answer.set; } catch { return; }
    const live = ctx ? liveDeck() : null;
    const rows = tracks.slice().reverse().map((t) => `<tr><td>${esc(t.title)}${live && live.track.name === t.name ? ' <span class="pill on">playing</span>' : played.includes(t.name) ? ' <span class="pill">played</span>' : ""}</td>
      <td>${t.bpm ? t.bpm.toFixed(1) : t.analysed ? "not found" : "measuring…"}</td><td>${t.asked_bpm ?? ""}</td><td>${esc(t.key)}</td><td>${t.duration ? clock(t.duration) : ""}</td>
      <td><button class="small" data-track="${esc(t.name)}">Mix in</button></td></tr>`).join("");
    if (rows !== listed) { $("tracklist").innerHTML = rows || `<tr><td colspan="6" class="muted">The tracks folder is empty.</td></tr>`; listed = rows; }
  }

  $("tracklist").onclick = (event) => {
    const name = event.target.dataset?.track;
    if (name) mixInto(tracks.find((t) => t.name === name));
  };
  $("mixnext").onclick = () => mixInto(pick());
  const runSet = (on) => { running = { on, note: on ? "Starting…" : "", for_s: 0 }; return fetch("/set?on=" + (on ? 1 : 0), { method: "POST" }).catch(() => {}); };
  $("setgo").onclick = () => {  // one button: make tracks, download them, and keep mixing them in
    const on = !running.on;
    if (on) { audio(); auto = true; $("automix").checked = true; note = ""; }
    runSet(on);
  };
  $("mixstop").onclick = () => { auto = false; $("automix").checked = false; decks.forEach(stop); note = "Stopped."; runSet(false); };
  $("automix").onchange = (event) => { auto = event.target.checked; if (auto) audio(); };
  $("cross").oninput = (event) => { audio(); setCross(Number(event.target.value)); };
  for (const deck of decks) {
    $("tempo-" + deck.id).oninput = (event) => { audio(); setRate(deck, 1 + Number(event.target.value) / 100); };
    $("vol-" + deck.id).oninput = (event) => { audio(); deck.vol.gain.setValueAtTime(Number(event.target.value), ctx.currentTime); };
  }

  setInterval(() => { autoStep(); render(); }, 250);
  setInterval(refresh, 3000);
  refresh();
  window.mixer = { decks, mixInto, get master() { return master; }, pick, refresh, posAt, rateAt, liveDeck, audio, get tracks() { return tracks; }, get cross() { return ctx ? crossNow() : cross; } };
})();
