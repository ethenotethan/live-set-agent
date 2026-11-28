import { useState } from "react";
import { mayPlay, seesAdmin, useAccount, useBillingLink, useDeleteAccount, useLogout, type Config, type Me } from "../api";
import { goalLabel } from "../brand";

const listened = (seconds: number) => {
  const minutes = Math.round(seconds / 60);
  return minutes < 60 ? `${minutes} m` : `${Math.floor(minutes / 60)} h ${minutes % 60} m`;
};

const planLine = (config: Config, me: Me): string => {
  const until = me.subscription_period_end ? new Date(me.subscription_period_end).toLocaleDateString(undefined, { day: "numeric", month: "long" }) : "";
  if (!config.billing) return "No subscription is needed on this server.";
  switch (me.subscription_status) {
    case "trialing": return until ? `Free trial ends ${until}, then renews monthly.` : "On a free trial.";
    case "active": return until ? `Renews on ${until}.` : "Active.";
    case "past_due": return "The last payment did not go through. Update your card to keep listening.";
    case "canceled": return "Cancelled. Subscribe again to start a session.";
    default: return "Not subscribed yet.";
  }
};

export function Account({ config, me, onBack, onAdmin }: { config: Config; me: Me; onBack: () => void; onAdmin: () => void }) {
  const stats = useAccount();
  const manage = useBillingLink("portal");
  const subscribe = useBillingLink("checkout");
  const logout = useLogout();
  const remove = useDeleteAccount();
  const [confirming, setConfirming] = useState(false);
  const problem = manage.error ?? subscribe.error ?? logout.error ?? remove.error ?? stats.error;
  return (
    <div className="account">
      <div className="row"><h1>Account</h1><span className="grow" />{seesAdmin(me) && <button onClick={onAdmin}>Admin dashboard</button>}<button onClick={onBack}>Back to music</button></div>

      <div className="card plan">
        <div className="grow">
          <h3>Plan</h3>
          <div className="price">{!config.billing ? "Free" : mayPlay(config, me) ? "Subscribed" : "No plan"}</div>
          <div className="kv">{planLine(config, me)}</div>
        </div>
        {config.billing && (me.subscription_status
          ? <button disabled={manage.isPending} onClick={() => manage.mutate()}>Manage subscription</button>
          : <button className="primary" disabled={subscribe.isPending} onClick={() => subscribe.mutate()}>Subscribe</button>)}
      </div>

      <div className="two">
        <div className="card stat">
          <h3>This month</h3>
          <strong>{stats.data ? listened(stats.data.seconds) : "–"}</strong>
          <span className="kv">{stats.data ? `listened across ${stats.data.sessions === 1 ? "1 session" : `${stats.data.sessions} sessions`}` : stats.isPending ? "Loading…" : ""}</span>
        </div>
        <div className="card stat">
          <h3>Most used goal</h3>
          <strong>{stats.data?.sessions ? goalLabel(stats.data.top_goal) : "–"}</strong>
          <span className="kv">{stats.data?.sessions ? `in ${stats.data.top_goal_sessions} of ${stats.data.sessions} sessions · ${stats.data.tracks} tracks played` : "No sessions yet this month."}</span>
        </div>
      </div>

      <div className="card">
        <h3>Your data</h3>
        <div className="rows">
          <div><span>Signed in as</span><span>{me.email || me.name}</span></div>
          <div><span>Camera video</span><span>Never stored</span></div>
          <div><span>Session history</span><a className="link" href="/api/account/export" download="my-data.json">Download</a></div>
          <div>
            <span>Delete account and all data</span>
            {confirming
              ? <span className="row"><button className="danger small" disabled={remove.isPending} onClick={() => remove.mutate()}>Yes, delete everything</button><button className="small" onClick={() => setConfirming(false)}>Keep my account</button></span>
              : <button className="link danger" onClick={() => setConfirming(true)}>Delete…</button>}
          </div>
        </div>
        {confirming && <p className="kv">This removes your sessions, check-ins and history for good. It cannot be undone.</p>}
      </div>

      {problem && <p className="error" role="alert">{problem.message}</p>}
      <div><button className="quiet" disabled={logout.isPending} onClick={() => logout.mutate()}>Sign out</button></div>
    </div>
  );
}
