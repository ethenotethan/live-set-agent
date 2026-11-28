import { useEffect, useState } from "react";
import { mayPlay, seesAdmin, useConfig, useCurrentSet, useMe, type Config, type Me } from "./api";
import { TopBar } from "./components/Chrome";
import { Account } from "./screens/Account";
import { Admin } from "./screens/Admin";
import { Session } from "./screens/Session";
import { SignIn } from "./screens/SignIn";
import { justPaid, Start, type Prefs } from "./screens/Start";

export function App() {
  const me = useMe();
  const config = useConfig();
  if (me.isPending || config.isPending) return <p className="centre muted">Loading…</p>;
  if (me.error || config.error || !config.data) return <p className="centre error">The server is not answering. Check that it is running, then reload.</p>;
  return me.data ? <Shell me={me.data} config={config.data} /> : <SignIn config={config.data} />;
}

/** Which screen is showing, kept in the address so the back button works. */
type View = "home" | "account" | "admin";
function useView(): [View, (view: View) => void] {
  const read = (): View => (window.location.hash === "#account" ? "account" : window.location.hash === "#admin" ? "admin" : "home");
  const [view, setView] = useState<View>(read);
  useEffect(() => {
    const onChange = () => setView(read());
    window.addEventListener("hashchange", onChange);
    return () => window.removeEventListener("hashchange", onChange);
  }, []);
  return [view, (next) => { window.location.hash = next === "home" ? "" : next; }];
}

function Shell({ me, config }: { me: Me; config: Config }) {
  useMe(justPaid && !mayPlay(config, me)); // after paying, keep checking until the payment shows up
  const current = useCurrentSet(true);
  const [view, setView] = useView();
  const [prefs, setPrefs] = useState<Prefs>(() => ({ goal: config.goals[0] ?? "", cameraOn: true, instrumental: true, genre: "",
    camera: localStorage.getItem("camera") ?? "" }));
  const change = (next: Partial<Prefs>) => {
    // Which camera this device uses is remembered here; the cameras themselves are saved on the account.
    if (next.camera !== undefined) localStorage.setItem("camera", next.camera);
    setPrefs((before) => ({ ...before, ...next }));
  };
  const set = current.data?.set ?? null;
  const admin = seesAdmin(me); // without the permission the admin page does not exist: its address shows the music

  return (
    <div className="app">
      <TopBar me={me} onHome={() => setView("home")} onAccount={() => setView("account")} />
      {view === "account" && <Account config={config} me={me} onBack={() => setView("home")} onAdmin={() => setView("admin")} />}
      {view === "admin" && admin && <Admin onBack={() => setView("home")} />}
      {/* The session stays mounted behind the account and admin pages, so the music and the camera carry on. */}
      <div className="home" hidden={view === "account" || (view === "admin" && admin)}>
        {current.isPending ? <p className="centre muted">Loading…</p>
          : current.error ? <p className="centre error" role="alert">{current.error.message}</p>
          : set && current.data ? <Session key={set.id} set={set} current={current.data} config={config} prefs={prefs} onPrefs={change} />
          : <Start config={config} me={me} prefs={prefs} onPrefs={change} />}
      </div>
    </div>
  );
}
