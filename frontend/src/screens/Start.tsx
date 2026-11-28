import { mayPlay, useBillingLink, useStartSet, type Config, type Me } from "../api";
import { GoalPicker } from "../components/Chrome";
import { mixer } from "../mixer/engine";

/** What the person chose before starting, kept while they move between screens. */
export interface Prefs {
  goal: string; cameraOn: boolean; instrumental: boolean; genre: string;
  /** Which camera to use: "" for the browser's default, "device:<id>" for one plugged in, "saved:<id>" for one on the account. */
  camera: string;
}

// Stripe sends people back with ?billing=success before its webhook has necessarily arrived.
export const justPaid = new URLSearchParams(window.location.search).get("billing") === "success";

export function Start({ config, me, prefs, onPrefs }: { config: Config; me: Me; prefs: Prefs; onPrefs: (change: Partial<Prefs>) => void }) {
  const startSet = useStartSet();
  const subscribe = useBillingLink("checkout");
  const allowed = mayPlay(config, me);
  const start = () => {
    mixer.audio(); // sound has to be switched on from a click
    startSet.mutate(prefs.goal);
  };
  const problem = startSet.error ?? subscribe.error;
  return (
    <div className="setup">
      <h1>Where do you want to end up?</h1>
      <p className="sub">Pick a goal and press start. You can change it at any point.</p>
      <GoalPicker presets={config.goals} goal={prefs.goal} onGoal={(goal) => onPrefs({ goal })} />
      <div className="options">
        <div className="card option">
          <button className={"switch" + (prefs.cameraOn ? " on" : "")} role="switch" aria-checked={prefs.cameraOn} aria-label="Camera" onClick={() => onPrefs({ cameraOn: !prefs.cameraOn })} />
          <div><strong>Camera {prefs.cameraOn ? "on" : "off"}</strong><p>{prefs.cameraOn ? "Read on this device to steer the music. Video is never stored." : "The music follows the goal on its own."}</p></div>
        </div>
        <div className="card option">
          <div className="seg" role="group" aria-label="Vocals">
            <button className={prefs.instrumental ? "on" : ""} aria-pressed={prefs.instrumental} onClick={() => onPrefs({ instrumental: true })}>Instrumental</button>
            <button className={prefs.instrumental ? "" : "on"} aria-pressed={!prefs.instrumental} onClick={() => onPrefs({ instrumental: false })}>With vocals</button>
          </div>
          <div><strong>Vocals</strong><p>Instrumental suits focus best.</p></div>
        </div>
        <label className="card option wide">
          <div><strong>Kind of music</strong><p>Leave it open and the genre shifts with the room, or name what you like.</p></div>
          <input value={prefs.genre} onChange={(event) => onPrefs({ genre: event.target.value })} maxLength={80} placeholder="Any kind, or name one: jazz, lo-fi, 90s hip-hop…" />
        </label>
      </div>
      <div className="startrow">
        {allowed
          ? <button className="primary big" disabled={startSet.isPending} onClick={start}>Start</button>
          : <button className="primary big" disabled={subscribe.isPending || justPaid} onClick={() => subscribe.mutate()}>{justPaid ? "Confirming payment…" : "Subscribe to start"}</button>}
        <span className="kv">
          {allowed ? "Music begins once the first track is ready."
            : justPaid ? "Thanks. Waiting for the payment to be confirmed; this takes a few seconds."
            : me.subscription_status === "past_due" ? "The last payment did not go through. Update your card on the account page."
            : "A subscription is needed to start. You can cancel any time."}
        </span>
      </div>
      {problem && <p className="error" role="alert">{problem.message}</p>}
    </div>
  );
}
