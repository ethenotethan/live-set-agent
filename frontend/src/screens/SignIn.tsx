import { useDevLogin, type Config } from "../api";
import { Brand } from "../components/Chrome";
import { Check, GoogleMark } from "../components/Icons";
import { BRAND } from "../brand";

// What the server's short codes mean when a Google sign-in does not complete.
const problems: Record<string, string> = {
  cancelled: "Sign-in was cancelled.",
  state: "That sign-in did not start in this browser, or took too long. Try again.",
  unverified: "That Google account has no verified email address, so it cannot be used here.",
  unavailable: "Google sign-in is not available right now. Try again in a moment.",
};
const problem = (() => {
  const code = new URLSearchParams(window.location.search).get("signin");
  return code ? problems[code] ?? "Google could not confirm the sign-in. Try again." : "";
})();

export function SignIn({ config }: { config: Config }) {
  const devLogin = useDevLogin();
  return (
    <div className="signin">
      <div className="pitch">
        <Brand size={22} />
        <h1>Pick a goal.<br />Let the music <em>move you there.</em></h1>
        <p className="lede">{BRAND} watches how you're doing through your camera and steers the music, track by track, toward focus, energy or calm.</p>
        {problem && <p className="error" role="alert">{problem}</p>}
        <div className="row">
          {config.google && <a className="btn big google" href="/api/auth/google/start"><GoogleMark />Continue with Google</a>}
          {config.dev_login && <button className="big primary" disabled={devLogin.isPending} onClick={() => devLogin.mutate()}>Continue on this computer</button>}
        </div>
        {devLogin.error && <p className="error">{devLogin.error.message}</p>}
        <ul>
          <li><Check /><span>Your camera is read on your device. One still goes with each check-in and is never kept.</span></li>
          <li><Check /><span>Works with the camera off too, as a goal-driven mix.</span></li>
          <li><Check /><span>{config.billing ? "A subscription is needed to start. Cancel any time." : "Running on this computer: no account or payment is needed."}</span></li>
        </ul>
      </div>
      <div className="art" aria-hidden="true">
        <svg width="320" height="220" viewBox="0 0 320 220" fill="none" stroke="#e8683f" strokeLinecap="round">
          <path strokeWidth="3" opacity=".9" d="M10 120c30-90 60 90 90 0s60 90 90 0 60 90 120 0" />
          <path strokeWidth="2" opacity=".45" d="M10 140c30-60 60 60 90 0s60 60 90 0 60 60 120 0" />
          <path strokeWidth="2" opacity=".25" d="M10 100c30-110 60 110 90 0s60 110 90 0 60 110 120 0" />
        </svg>
      </div>
    </div>
  );
}
