import { useState } from "react";
import { useUpload, type LibraryTrack, type Play, type Reflection } from "../api";
import { clock } from "../session/useConductor";

const labels: Record<string, string> = { dance: "Make us dance", sad: "Make us sad", happy: "Make us happy", horny: "Make us horny" };

export function GoalPanel({ presets, goal, onGoal, reflection, running }: {
  presets: string[]; goal: string; onGoal: (goal: string) => void; reflection: Reflection | null; running: boolean;
}) {
  const [text, setText] = useState("");
  const custom = goal !== "" && !presets.includes(goal);
  const waiting = running && reflection != null && (reflection.goal ?? "") !== goal;
  return (
    <section>
      <h2>Goal: where to take the room</h2>
      <div>
        <button className={"goal" + (goal === "" ? " on" : "")} onClick={() => onGoal("")}>Follow the room</button>
        {presets.map((preset) => <button key={preset} className={"goal" + (goal === preset ? " on" : "")} onClick={() => onGoal(preset)}>{labels[preset] ?? preset}</button>)}
      </div>
      <form className="row" onSubmit={(event) => { event.preventDefault(); if (text.trim()) { onGoal(text.trim()); setText(""); } }}>
        <input aria-label="Your own goal" placeholder="or type your own: make us …" maxLength={200} value={text} onChange={(event) => setText(event.target.value)} />
        <button className="small">Set</button>
      </form>
      <p className="kv">
        {custom && `Goal: ${goal}. `}
        {waiting ? "Writing a track for the new goal…" : goal && reflection ? `Room is ${reflection.goal_progress ?? "unclear"} from the goal. ${reflection.move ?? ""}` : ""}
      </p>
    </section>
  );
}

export function RequestPanel({ reflection }: { reflection: Reflection | null }) {
  const track = reflection?.track;
  return (
    <section className="request">
      <h2>Next track request</h2>
      {!track ? <p className="muted">Waiting for the first reflection.</p> : (
        <>
          <h3>{track.title}</h3>
          <div><span className="pill on">{track.bpm} BPM</span><span className="pill on">{track.key}</span><span className="pill">{track.instrumental ? "instrumental" : "with vocals"}</span></div>
          <p><strong>Style:</strong> {track.style}</p>
          <p>{track.description}</p>
          {track.lyrics && <><h2 className="gap">Lyrics</h2><pre className="lyrics">{track.lyrics}</pre></>}
          <p className="kv">{reflection.used ? "Sent to the music provider" : "Not sent"} · written at {new Date(reflection.at).toLocaleTimeString()}</p>
        </>
      )}
    </section>
  );
}

export function ReflectionPanel({ reflection, story }: { reflection: Reflection | null; story: string }) {
  return (
    <section>
      <h2>Latest reflection</h2>
      {!reflection ? <p className="muted">The agent looks at one frame and the recent log about every 45 seconds.</p> : (
        <>
          <p>{reflection.scene}</p>
          <div>
            {[reflection.setting, `energy ${reflection.energy}`, reflection.trend, reflection.phase].map((pill) => <span key={pill} className="pill on">{pill}</span>)}
            {[reflection.place, reflection.mood, ...(reflection.themes ?? [])].map((pill) => <span key={pill} className="pill">{pill}</span>)}
          </div>
          <p><strong>Dress:</strong> {reflection.dress} &nbsp; <strong>Drinks:</strong> {(reflection.drinks ?? []).join(", ")}</p>
          <ul>{(reflection.interactions ?? []).map((line) => <li key={line}>{line}</li>)}</ul>
          <p className="kv">at {new Date(reflection.at).toLocaleTimeString()} · took {reflection.took_s.toFixed(1)} s · ${reflection.cost_usd.toFixed(4)}</p>
        </>
      )}
      <h2 className="gap">Story of the session</h2>
      <p>{story || <span className="muted">Nothing yet.</span>}</p>
    </section>
  );
}

export function LibraryPanel({ tracks, plays, uploads }: { tracks: LibraryTrack[]; plays: Play[]; uploads: boolean }) {
  const upload = useUpload();
  const played = new Set(plays.map((play) => play.track_id));
  return (
    <section>
      <h2>Track library</h2>
      <div className="scroll">
        <table>
          <thead><tr><th>Track</th><th>Measured BPM</th><th>Asked</th><th>Key</th><th>Length</th><th>From</th></tr></thead>
          <tbody>
            {tracks.map((track) => (
              <tr key={track.id}>
                <td>{track.title} {played.has(track.id) && <span className="pill">played</span>}</td>
                <td>{track.bpm ? track.bpm.toFixed(1) : "not found"}</td><td>{track.asked_bpm ?? ""}</td><td>{track.key}</td>
                <td>{track.duration ? clock(track.duration) : ""}</td><td>{track.source}</td>
              </tr>
            ))}
            {!tracks.length && <tr><td colSpan={6} className="muted">The library is empty. Tracks appear here as they are made{uploads ? ", or add your own below" : ""}.</td></tr>}
          </tbody>
        </table>
      </div>
      {uploads && (
        <p className="row">
          <label className="plain small button">{upload.isPending ? "Adding…" : "Add an audio file"}<input type="file" accept="audio/*" hidden disabled={upload.isPending} onChange={(event) => { const file = event.target.files?.[0]; if (file) upload.mutate(file); event.target.value = ""; }} /></label>
          {upload.error && <span className="error">{upload.error.message}</span>}
        </p>
      )}
    </section>
  );
}
