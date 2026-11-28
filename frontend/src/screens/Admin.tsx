import { useAdmin, useSetRole, type AdminOverview } from "../api";

const money = (usd: number) => (usd > 0 && usd < 0.01 ? "<$0.01" : `$${usd.toFixed(2)}`);
const hours = (h: number) => (h < 1 ? `${Math.round(h * 60)} m` : `${h.toFixed(1)} h`);
const day = (iso: string) => new Date(iso).toLocaleDateString(undefined, { day: "numeric", month: "short" });
const ago = (iso: string) => {
  const minutes = Math.round((Date.now() - new Date(iso).getTime()) / 60000);
  if (minutes < 60) return `${Math.max(minutes, 0)} m ago`;
  if (minutes < 48 * 60) return `${Math.round(minutes / 60)} h ago`;
  return `${Math.round(minutes / 1440)} d ago`;
};

/** Who has signed up, how much they use it, and what it costs. Served by the admin service, to people whose roles allow it. */
export function Admin({ onBack }: { onBack: () => void }) {
  const overview = useAdmin();
  return (
    <div className="account admin">
      <div className="row"><h1>Admin</h1><span className="grow" /><button onClick={onBack}>Back to music</button></div>
      {overview.isPending ? <p className="muted">Loading…</p>
        : overview.error ? <p className="error" role="alert">{overview.error.message}</p>
        : <Overview data={overview.data} />}
    </div>
  );
}

function Overview({ data }: { data: AdminOverview }) {
  const all = data.cost[data.cost.length - 1]!;
  const month = data.cost[2]!;
  const reused = data.usage.plays > 0 ? Math.max(0, 1 - data.library.generated / data.usage.plays) : 0;
  const busy = data.days.filter((d) => d.sets || d.new_users || d.check_ins || d.generated);
  return (
    <>
      <div className="stats four">
        <div className="card stat"><h3>Users</h3><strong>{data.users.total}</strong>
          <span className="kv">{data.users.new_7d} new this week{data.users.subscribed ? ` · ${data.users.subscribed} subscribed` : ""}</span></div>
        <div className="card stat"><h3>Active</h3><strong>{data.users.active_7d}</strong>
          <span className="kv">this week · {data.users.active_1d} today · {data.users.active_30d} this month</span></div>
        <div className="card stat"><h3>Listening</h3><strong>{hours(data.usage.hours)}</strong>
          <span className="kv">{data.usage.sets === 1 ? "1 session" : `${data.usage.sets} sessions`} · {data.usage.live_now} live now</span></div>
        <div className="card stat"><h3>Cost, 30 days</h3><strong>{money(month.total_usd)}</strong>
          <span className="kv">{month.hours > 0 ? `${money(month.total_usd / month.hours)} per hour listened` : "no listening yet"}</span></div>
      </div>

      <div className="card">
        <h3>Cost</h3>
        <div className="scroll wide">
          <table>
            <thead><tr><th>Period</th><th className="n">Check-ins</th><th className="n">Inference</th><th className="n">Tracks made</th><th className="n">Music</th><th className="n">Total</th><th className="n">Per hour</th></tr></thead>
            <tbody>
              {data.cost.map((row) => (
                <tr key={row.label}><td>{row.label}</td><td className="n">{row.check_ins}</td><td className="n">{money(row.inference_usd)}</td>
                  <td className="n">{row.generated}</td><td className="n">{money(row.music_usd)}</td><td className="n"><b>{money(row.total_usd)}</b></td>
                  <td className="n">{row.hours > 0 ? money(row.total_usd / row.hours) : "–"}</td></tr>
              ))}
            </tbody>
          </table>
        </div>
        <p className="kv">
          Music is counted at {money(data.music_price_usd)} per track made; tracks that failed are not counted.
          {all.check_ins > 0 && all.inference_usd === 0 ? " Inference shows $0 because the server has no token prices set (INFERENCE_PRICE_IN and INFERENCE_PRICE_OUT)." : ""}
        </p>
      </div>

      <div className="two">
        <div className="card">
          <h3>Library</h3>
          <div className="rows">
            <div><span>Tracks</span><span>{data.library.tracks}</span></div>
            <div><span>Generated · uploaded</span><span>{data.library.generated} · {data.library.uploads}</span></div>
            <div><span>Personal songs</span><span>{data.library.personal}</span></div>
            <div><span>Plays served without paying</span><span>{data.usage.plays ? `${Math.round(reused * 100)}% of ${data.usage.plays}` : "–"}</span></div>
          </div>
        </div>
        <div className="card">
          <h3>Generation queue</h3>
          <div className="rows">
            <div><span>Waiting</span><span>{data.queue.queued}</span></div>
            <div><span>Being made</span><span>{data.queue.running}</span></div>
            <div><span>Failed, last 7 days</span><span className={data.queue.failed_7d ? "bad" : undefined}>{data.queue.failed_7d}</span></div>
            <div><span>Limits per session</span><span>{data.generate_limit} tracks · {data.reflect_limit} check-ins</span></div>
          </div>
        </div>
      </div>

      <div className="card">
        <h3>By day, last 30 days</h3>
        {busy.length === 0 ? <p className="kv">Nothing yet.</p> : (
          <div className="scroll wide">
            <table>
              <thead><tr><th>Day</th><th className="n">New users</th><th className="n">Active</th><th className="n">Sessions</th><th className="n">Listened</th><th className="n">Check-ins</th><th className="n">Tracks made</th><th className="n">Plays</th><th className="n">Cost</th></tr></thead>
              <tbody>
                {busy.map((d) => (
                  <tr key={d.day}><td>{day(d.day)}</td><td className="n">{d.new_users}</td><td className="n">{d.active_users}</td><td className="n">{d.sets}</td>
                    <td className="n">{hours(d.hours)}</td><td className="n">{d.check_ins}</td><td className="n">{d.generated}</td><td className="n">{d.plays}</td><td className="n">{money(d.cost_usd)}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <p className="kv">Days are in UTC. Days with no activity are left out.</p>
      </div>

      <People data={data} />
    </>
  );
}

const ROLES = ["admin", "analyst"];

/** A row per account. Someone allowed to manage roles can give and take them here; nobody can take their own. */
function People({ data }: { data: AdminOverview }) {
  const setRole = useSetRole();
  return (
    <div className="card">
      <h3>People</h3>
      <div className="scroll wide tall">
        <table>
          <thead><tr><th>Account</th><th>Access</th><th>Joined</th><th>Last seen</th><th>Plan</th><th className="n">Sessions</th><th className="n">Listened</th><th className="n">Check-ins</th><th className="n">Tracks made</th><th className="n">Plays</th><th className="n">Cost</th></tr></thead>
          <tbody>
            {data.people.map((p) => (
              <tr key={p.id}>
                <td>{p.email || <span className="muted">no address</span>}{p.id === data.you && <span className="muted"> (you)</span>}</td>
                <td>
                  {data.can_manage_roles ? (
                    <span className="roles">
                      {ROLES.map((role) => {
                        const held = p.roles.includes(role);
                        return (
                          <button key={role} className="small chip" aria-pressed={held} disabled={setRole.isPending || (held && p.id === data.you)}
                            title={held && p.id === data.you ? "You cannot take a role away from yourself" : held ? `Take ${role} away` : `Make ${role}`}
                            onClick={() => setRole.mutate({ userId: p.id, role, held: !held })}>{role}</button>
                        );
                      })}
                    </span>
                  ) : p.roles.join(", ") || "–"}
                </td>
                <td>{day(p.joined)}</td><td>{ago(p.last_seen)}</td><td>{p.plan || "–"}</td>
                <td className="n">{p.sets}</td><td className="n">{hours(p.hours)}</td><td className="n">{p.check_ins}</td><td className="n">{p.generated}</td><td className="n">{p.plays}</td><td className="n">{money(p.cost_usd)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {setRole.error && <p className="error" role="alert">{setRole.error.message}</p>}
      <p className="kv">{data.can_manage_roles
        ? "Admin: sees this page and decides who else may. Analyst: sees this page only. A lit role is one the person holds; click to change it."
        : "Your role lets you see this page. Only an admin can change who has access."}</p>
    </div>
  );
}
