import { useRef, useState } from "react";
import { mayPlay, useBillingLink, useConfig, useCurrentSet, useDevLogin, useLogout, useMe, useStartSet, useTracks, useUpdateSet, type Me } from "./api";
import { CameraPanel, SecondPanel } from "./components/Camera";
import { MixerPanel } from "./components/MixerPanel";
import { GoalPanel, LibraryPanel, ReflectionPanel, RequestPanel } from "./components/Panels";
import { mixer } from "./mixer/engine";
import { useConductor } from "./session/useConductor";
import { useTracker, type Source } from "./tracker/useTracker";

export function App() {
  const me = useMe();
  const config = useConfig();
  if (me.isPending || config.isPending) return <p className="centre muted">Loading…</p>;
  if (me.error || config.error || !config.data) return <p className="centre error">The server is not answering. Check that it is running, then reload.</p>;
  return me.data ? <Dashboard me={me.data} /> : <SignIn google={config.data.google} dev={config.data.dev_login} />;
}

// What the server's short codes mean when a Google sign-in does not complete.
const signInProblems: Record<string, string> = {
  cancelled: "Sign-in was cancelled.",
  state: "That sign-in did not start in this browser, or took too long. Try again.",
  unverified: "That Google account has no verified email address, so it cannot be used here.",
  unavailable: "Google sign-in is not available right now. Try again in a moment.",
};
const signInProblem = (() => {
  const code = new URLSearchParams(window.location.search).get("signin");
  return code ? signInProblems[code] ?? "Google could not confirm the sign-in. Try again." : "";
})();

function SignIn({ google, dev }: { google: boolean; dev: boolean }) {
  const devLogin = useDevLogin();
  return (
    <div className="centre">
      <h1>Live Set Agent</h1>
      <p className="muted">Turn your camera on, pick a goal, and the music moves the room toward it.</p>
      {signInProblem && <p className="error" role="alert">{signInProblem}</p>}
      {google && <a className="button big" href="/api/auth/google/start">Sign in with Google</a>}
      {dev && <button className="big" disabled={devLogin.isPending} onClick={() => devLogin.mutate()}>Continue on this computer</button>}
      {dev && <p className="kv">Local mode: no account is needed, and everything stays on this machine.</p>}
      {devLogin.error && <p className="error">{devLogin.error.message}</p>}
    </div>
  );
}

// Stripe sends people back with ?billing=success before its webhook has necessarily arrived.
const justPaid = new URLSearchParams(window.location.search).get("billing") === "success";

function Dashboard({ me }: { me: Me }) {
  const config = useConfig().data!;
  const allowed = mayPlay(config, me);
  useMe(justPaid && !allowed); // keep checking until the payment shows up
  const subscribe = useBillingLink("checkout");
  const manage = useBillingLink("portal");
  const current = useCurrentSet(true);
  const tracks = useTracks(true);
  const startSet = useStartSet();
  const updateSet = useUpdateSet();
  const logout = useLogout();

  const video = useRef<HTMLVideoElement>(null);
  const overlay = useRef<HTMLCanvasElement>(null);
  const [source, setSource] = useState<Source>("off");
  const tracker = useTracker(video, overlay, source);

  const set = current.data?.set ?? null;
  const [draftGoal, setDraftGoal] = useState(""); // the goal picked before a set is started
  const goal = set ? set.goal : draftGoal;
  const conductor = useConductor(set, tracker, tracks.data ?? []);
  const reflection = current.data?.reflection ?? null;

  const chooseGoal = (value: string) => (set ? updateSet.mutate({ id: set.id, goal: value }) : setDraftGoal(value));
  const start = () => {
    mixer.audio(); // sound has to be switched on from a click
    if (source === "off") setSource("camera");
    startSet.mutate(goal);
  };
  const stop = () => {
    if (set) updateSet.mutate({ id: set.id, status: "stopped" });
    mixer.stopAll();
  };
  const problem = startSet.error ?? updateSet.error ?? current.error ?? tracks.error ?? subscribe.error ?? manage.error;

  return (
    <>
      <header>
        <h1>Live Set Agent</h1>
        <span>{tracker.status === "running" ? `${tracker.rate} frames analysed per second` : "camera off"}</span>
        <span>{conductor.reflecting ? "reflecting…" : ""}</span>
        <span>Inference: {config.engine || "not connected"}</span>
        <span>Music: {config.provider || "library only"}</span>
        <span className="grow" />
        <span>{me.name || me.email}</span>
        {config.billing && me.subscription_status !== "" && <button className="plain small" disabled={manage.isPending} onClick={() => manage.mutate()}>Manage subscription</button>}
        <button className="plain small" onClick={() => logout.mutate()}>Sign out</button>
      </header>
      <main>
        <section className="wide">
          <div className="setbar">
            {allowed || set
              ? <button className={"big" + (set ? " on" : "")} disabled={startSet.isPending} onClick={set ? stop : start}>{set ? "Stop the set" : "Start the set"}</button>
              : <button className="big" disabled={subscribe.isPending || justPaid} onClick={() => subscribe.mutate()}>{justPaid ? "Confirming payment…" : "Subscribe to start"}</button>}
            <div>
              <div className="status" role="status">
                {set ? conductor.status : allowed ? "Pick a goal, then start. The camera turns on and music follows."
                  : justPaid ? "Thanks. Waiting for the payment to be confirmed; this takes a few seconds."
                  : me.subscription_status === "past_due" ? "The last payment did not go through. Update your card under Manage subscription."
                  : "A subscription is needed to start a set. You can cancel any time."}
              </div>
              {set && current.data && (
                <div className="kv">
                  {current.data.reflections_used} of {current.data.reflections_limit} reflections · {current.data.generated} of {current.data.generate_limit} tracks made
                </div>
              )}
              {problem && <div className="error">{problem.message}</div>}
            </div>
          </div>
          <MixerPanel onSkip={conductor.skip} canSkip={Boolean(set)} />
        </section>
        <div className="col">
          <CameraPanel video={video} overlay={overlay} tracker={tracker} source={source} onSource={setSource} />
          <SecondPanel tracker={tracker} people={reflection?.people ?? []} />
        </div>
        <div className="col">
          <GoalPanel presets={config.goals} goal={goal} onGoal={chooseGoal} reflection={reflection} running={Boolean(set)} />
          <RequestPanel reflection={reflection} />
          <ReflectionPanel reflection={reflection} story={set?.story ?? ""} />
          <LibraryPanel tracks={tracks.data ?? []} plays={current.data?.plays ?? []} uploads={config.uploads} />
        </div>
      </main>
    </>
  );
}
