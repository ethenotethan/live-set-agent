import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { sendFeedback, useTracks, useUpdateSet, type Config, type CurrentSet, type SetInfo, useAddCamera, useCameras, useRemoveCamera } from "../api";
import { goalLabel } from "../brand";
import { SecondPanel } from "../components/Camera";
import { GoalPicker } from "../components/Chrome";
import { Pause, Play, Skip, ThumbDown, ThumbUp } from "../components/Icons";
import { MixerPanel } from "../components/MixerPanel";
import { LibraryPanel, ReflectionPanel, RequestPanel } from "../components/Panels";
import { mixer } from "../mixer/engine";
import { clock, useConductor } from "../session/useConductor";
import { useDevices } from "../tracker/useDevices";
import { useTracker, type Source } from "../tracker/useTracker";
import { Visuals } from "../visuals/Visuals";
import type { Second } from "../tracker/timeline";
import type { Prefs } from "./Start";

const STILL = 0.15; // motion below this counts as sitting still
const energyWords = ["much less energy", "a little less energy", "", "a little more energy", "much more energy"];

/** How long the person has been still, counting back from now, in whole minutes. */
function stillMinutes(history: Second[]): number {
  let seconds = 0;
  for (let i = history.length - 1; i >= 0 && history[i].people > 0 && history[i].motion < STILL; i--) seconds++;
  return Math.floor(seconds / 60);
}

/** The time since `since`, ticking once a second. */
function useElapsed(since: string): number {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return Math.max(0, (now - new Date(since).getTime()) / 1000);
}

export function Session({ set, current, config, prefs, onPrefs }: {
  set: SetInfo; current: CurrentSet; config: Config; prefs: Prefs; onPrefs: (change: Partial<Prefs>) => void;
}) {
  const video = useRef<HTMLVideoElement>(null);
  const overlay = useRef<HTMLCanvasElement>(null);
  const saved = useCameras();
  const addCamera = useAddCamera();
  const removeCamera = useRemoveCamera();
  // The address of the saved camera this device is set to use, once the account's cameras have loaded.
  const networkAddress = prefs.camera.startsWith("saved:") ? saved.data?.find((camera) => camera.id === prefs.camera.slice(6))?.url : undefined;
  const source = useMemo<Source>(() => {
    if (!prefs.cameraOn) return "off";
    if (prefs.camera.startsWith("device:")) return { device: prefs.camera.slice(7) };
    if (prefs.camera.startsWith("saved:")) return networkAddress ? { network: networkAddress } : saved.isPending ? "off" : "camera";
    return "camera";
  }, [prefs.cameraOn, prefs.camera, networkAddress, saved.isPending]);
  const tracker = useTracker(video, overlay, source);
  const plugged = useDevices(tracker.status); // names appear once the camera has been allowed
  const choices = [...plugged.map((device) => ({ value: `device:${device.id}`, label: device.label })),
    ...(saved.data ?? []).map((camera) => ({ value: `saved:${camera.id}`, label: `${camera.name} (network)` }))];
  const tracks = useTracks(true);
  const updateSet = useUpdateSet();
  const [nudge, setNudge] = useState(0);
  const [changing, setChanging] = useState(false);
  const [liked, setLiked] = useState<Record<string, boolean>>({});
  const [personal, setPersonal] = useState(false); // a song about this moment has been asked for and is on its way
  const [personalNote, setPersonalNote] = useState("");
  const conductor = useConductor(set, tracker, tracks.data ?? [], {
    instrumental: prefs.instrumental, nudge, genre: prefs.genre, personal,
    onPersonal: (made, why) => {
      setPersonal(false);
      setPersonalNote(made ? "" : why ?? "A song about this moment could not be made right now.");
    },
  });
  const view = useSyncExternalStore(mixer.subscribe, mixer.snapshot);
  const elapsed = useElapsed(set.started_at);
  // Any click or key press lets the sound out, if the browser was holding it back.
  useEffect(() => {
    const wake = () => mixer.wake();
    window.addEventListener("pointerdown", wake);
    window.addEventListener("keydown", wake);
    return () => { window.removeEventListener("pointerdown", wake); window.removeEventListener("keydown", wake); };
  }, []);

  const track = view.liveTrack;
  const deck = view.live;
  const reflection = current.reflection ?? null;
  const progress = reflection?.goal_progress ?? null;
  const step = progress === "there" ? 3 : progress === "approaching" ? 2 : 1;
  const still = stillMinutes(tracker.history);
  const history = tracker.history.filter((_, i, all) => i % Math.max(1, Math.ceil(all.length / 120)) === 0);

  const rate = (isLiked: boolean) => {
    if (!track) return;
    setLiked((before) => ({ ...before, [track.id]: isLiked }));
    void sendFeedback(set.id, track.id, isLiked).catch(() => {});
    if (!isLiked) conductor.skip(); // "not for me" also moves on
  };
  const end = () => {
    updateSet.mutate({ id: set.id, status: "stopped" });
    mixer.stopAll();
  };

  return (
    <>
      <div className="session">
        <div className="card now">
          <div className="goalrow">
            <span className="pill on">Goal · {goalLabel(set.goal)}</span>
            {track?.personal && <span className="pill on">Just for you</span>}
            <button className="quiet small" aria-expanded={changing} onClick={() => setChanging(!changing)}>{changing ? "Close" : "Change"}</button>
            <span className="grow" />
            <span className="kv">{clock(elapsed)} in</span>
          </div>
          {changing && (
            <div className="changer">
              <GoalPicker presets={config.goals} goal={set.goal} onGoal={(goal) => { updateSet.mutate({ id: set.id, goal }); onPrefs({ goal }); setChanging(false); }} />
            </div>
          )}
          <h1>{track ? track.title : "Finding your first track…"}</h1>
          <div className="meta">
            {track ? [track.style, deck?.bpm ? `${deck.bpm.toFixed(0)} BPM` : "", track.key].filter(Boolean).join(" · ") : conductor.status}
          </div>
          {view.locked && <button className="primary wake" onClick={() => mixer.wake()}>Tap to start the music</button>}
          <Visuals track={track} second={prefs.cameraOn ? tracker.latest : null} resting={!deck?.playing || view.paused} />
          <div className="scrub" role="progressbar" aria-label="Track position" aria-valuemin={0} aria-valuemax={100} aria-valuenow={deck?.duration ? Math.round((deck.position / deck.duration) * 100) : 0}>
            <i style={{ width: `${deck?.duration ? (deck.position / deck.duration) * 100 : 0}%` }} />
          </div>
          <div className="times kv"><span>{clock(deck?.position ?? 0)}</span><span>{clock(deck?.duration ?? 0)}</span></div>
          <div className="controls">
            <button className={"round" + (track && liked[track.id] === false ? " chosen" : "")} disabled={!track} aria-label="Not for me" aria-pressed={track ? liked[track.id] === false : false} onClick={() => rate(false)}><ThumbDown /></button>
            <button className="round main" disabled={!track} aria-label={view.paused ? "Play" : "Pause"} onClick={() => (view.paused ? mixer.resume() : mixer.pause())}>{view.paused ? <Play /> : <Pause />}</button>
            <button className="round" disabled={view.busy} aria-label="Skip to the next track" onClick={conductor.skip}><Skip /></button>
            <button className={"round" + (track && liked[track.id] ? " chosen" : "")} disabled={!track} aria-label="More like this" aria-pressed={track ? liked[track.id] === true : false} onClick={() => rate(true)}><ThumbUp /></button>
          </div>
          <div className="energy">
            <button disabled={nudge <= -2} onClick={() => setNudge(nudge - 1)}>Less energy</button>
            <span role="status">{energyWords[nudge + 2] ? `Asking for ${energyWords[nudge + 2]}` : "Nudge it yourself"}</span>
            <button disabled={nudge >= 2} onClick={() => setNudge(nudge + 1)}>More energy</button>
          </div>
          <div className="energy">
            <div className="seg" role="group" aria-label="Vocals">
              <button className={prefs.instrumental ? "on" : ""} aria-pressed={prefs.instrumental} onClick={() => onPrefs({ instrumental: true })}>Instrumental</button>
              <button className={prefs.instrumental ? "" : "on"} aria-pressed={!prefs.instrumental} onClick={() => onPrefs({ instrumental: false })}>With vocals</button>
            </div>
            <span>{prefs.instrumental ? "New tracks are made without singing." : "New tracks are made with lyrics and singing."}</span>
          </div>
          <form className="energy" onSubmit={(event) => { event.preventDefault(); onPrefs({ genre: new FormData(event.currentTarget).get("genre")?.toString().trim() ?? "" }); }}>
            <label htmlFor="genre">Kind of music</label>
            <input id="genre" name="genre" key={prefs.genre} defaultValue={prefs.genre} maxLength={80} placeholder="Any kind, or name one: jazz, lo-fi…" />
            <button>Set</button>
          </form>
          <div className="energy">
            <button disabled={personal || !config.provider || !prefs.cameraOn} onClick={() => { setPersonalNote(""); setPersonal(true); }}>
              {personal ? "Writing a song about this moment…" : "Sing about this moment"}
            </button>
            <span role="status">
              {personalNote || (!config.provider ? "Needs a music provider to be connected."
                : !prefs.cameraOn ? "Turn the camera on so it can see the moment."
                : personal ? "It takes a few minutes, then comes straight in."
                : "A song about you: how you look, your mood, what you're doing. Only ever played to you.")}
            </span>
          </div>
        </div>

        <div className="side">
          <div className="card">
            <h3>How it's going</h3>
            <div className="steps">
              {["Far", "Getting there", "There"].map((label, i) => <div key={label} className={i + 1 < step || step === 3 ? "done" : i + 1 === step ? "here" : ""}>{label}</div>)}
            </div>
            <p className="saying">
              {!reflection ? "Taking a first look…"
                : <>{prefs.cameraOn && still >= 1 && <>You've been still for <b>{still === 1 ? "1 minute" : `${still} minutes`}</b>. </>}{reflection.move ?? reflection.scene}</>}
            </p>
            {prefs.cameraOn ? (
              <>
                <svg className="spark" viewBox="0 0 300 54" preserveAspectRatio="none" role="img" aria-label="How much you have moved over the last minutes">
                  {history.length > 1 && <polyline fill="none" stroke="#e8683f" strokeWidth="2" vectorEffect="non-scaling-stroke"
                    points={history.map((second, i) => `${((i / (history.length - 1)) * 300).toFixed(1)},${(50 - second.motion * 46).toFixed(1)}`).join(" ")} />}
                  <line x1="0" y1="53" x2="300" y2="53" stroke="#33302a" />
                </svg>
                <div className="kv between"><span>{clock(tracker.history.length)} ago</span><span>movement</span><span>now</span></div>
              </>
            ) : <p className="kv">The camera is off, so the music follows the goal on its own.</p>}
          </div>

          <div className="card">
            <h3>Camera</h3>
            <div className="cam">
              <div className="tile">
                <video ref={video} playsInline muted aria-label="Live camera picture" />
                <canvas ref={overlay} aria-hidden="true" />
              </div>
              <div>
                <p>{tracker.status === "running" ? <><span className="dot" /> <strong>On</strong> · read on this device</>
                  : tracker.status === "starting" ? "Starting…" : tracker.status === "error" ? <span className="error">{tracker.error}</span> : <><strong>Off</strong></>}</p>
                <p>{prefs.cameraOn ? "Video is never stored. One still goes with each check-in and is not kept." : "Turn it on to let the music respond to you."}</p>
                <button className="link" onClick={() => onPrefs({ cameraOn: !prefs.cameraOn })}>{prefs.cameraOn ? "Turn camera off" : "Turn camera on"}</button>
              </div>
            </div>
            {prefs.cameraOn && choices.length > 0 && (
              <label className="pick">Camera
                <select value={choices.some((choice) => choice.value === prefs.camera) ? prefs.camera : ""} onChange={(event) => onPrefs({ camera: event.target.value })}>
                  <option value="">This computer's default camera</option>
                  {choices.map((choice) => <option key={choice.value} value={choice.value}>{choice.label}</option>)}
                </select>
              </label>
            )}
            <details className="addcam">
              <summary>Network cameras on your account</summary>
              {(saved.data ?? []).map((camera) => (
                <div key={camera.id} className="kv between">
                  <span>{camera.name} · {camera.url}</span>
                  <button className="link danger" disabled={removeCamera.isPending} onClick={() => { removeCamera.mutate(camera.id); if (prefs.camera === `saved:${camera.id}`) onPrefs({ camera: "" }); }}>Remove</button>
                </div>
              ))}
              <form onSubmit={(event) => {
                event.preventDefault();
                const form = event.currentTarget, fields = new FormData(form);
                addCamera.mutate({ name: String(fields.get("name") ?? ""), url: String(fields.get("url") ?? "") },
                  { onSuccess: (camera) => { form.reset(); onPrefs({ camera: `saved:${camera.id}`, cameraOn: true }); } });
              }}>
                <input name="name" aria-label="Camera name" placeholder="Name, for example Living room" maxLength={60} required />
                <input name="url" aria-label="Stream address" placeholder="http://127.0.0.1:1984/api/webrtc?src=tapo" maxLength={500} required />
                <button disabled={addCamera.isPending}>Save to my account</button>
              </form>
              {(addCamera.error ?? removeCamera.error) && <p className="error" role="alert">{(addCamera.error ?? removeCamera.error)!.message}</p>}
              <p className="kv">For a room camera such as a Tapo. It is saved on your account, where only you can see it, and this browser connects to it directly through a small bridge program on your own network. The README explains the setup.</p>
            </details>
          </div>

          <div className="card">
            <h3>Up next</h3>
            {conductor.upNext
              ? <ul className="next"><li><span>{conductor.upNext.title}</span><span>{conductor.upNext.detail}</span></li></ul>
              : <p className="kv">{track ? "Choosing…" : conductor.status}</p>}
          </div>
        </div>
      </div>

      <div className="foot">
        <span>Session {clock(elapsed)}</span><span>·</span>
        <span>{current.plays?.length === 1 ? "1 track played" : `${current.plays?.length ?? 0} tracks played`}</span>
        {updateSet.error && <span className="error">{updateSet.error.message}</span>}
        <span className="grow" />
        <button disabled={updateSet.isPending} onClick={end}>End session</button>
      </div>

      <details className="hood">
        <summary>Under the hood</summary>
        <p className="kv">
          {tracker.status === "running" ? `${tracker.rate} frames analysed per second` : "camera off"} · inference: {config.engine || "not connected"} · music: {config.provider || "library only"}
          {current.reflections_limit != null && ` · ${current.reflections_used} of ${current.reflections_limit} check-ins · ${current.generated} of ${current.generate_limit} tracks made`}
        </p>
        <div className="hoodgrid">
          <section className="wide"><h2>Mixer</h2><MixerPanel onSkip={conductor.skip} canSkip /></section>
          <SecondPanel tracker={tracker} people={reflection?.people ?? []} />
          <div className="col">
            <RequestPanel reflection={reflection} />
            <ReflectionPanel reflection={reflection} story={set.story} />
          </div>
          <div className="wide"><LibraryPanel tracks={tracks.data ?? []} plays={current.plays ?? []} uploads={config.uploads} /></div>
        </div>
      </details>
    </>
  );
}
