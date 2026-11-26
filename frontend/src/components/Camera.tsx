import type { Person } from "../api";
import type { Tracker } from "../tracker/useTracker";

const colours = { dancing: "var(--ember)", moving: "var(--warn)", still: "#5d584e" } as const;

export function SecondPanel({ tracker, people }: { tracker: Tracker; people: Person[] }) {
  const second = tracker.latest;
  const tracks = second?.tracks ?? [];
  const mix = { dancing: 0, moving: 0, still: 0 };
  tracks.forEach((track) => mix[track.activity]++);
  const history = tracker.history.slice(-180);
  const most = Math.max(1, ...history.map((entry) => entry.people));
  const x = (i: number) => (history.length > 1 ? (i / (history.length - 1)) * 600 : 0);
  const tags = new Map(people.filter((person) => person.id != null).map((person) => [person.id, person]));
  return (
    <section>
      <h2>This second</h2>
      <div className="stats">
        <div><strong>{second?.people ?? "–"}</strong><span>people tracked</span></div>
        <div><strong>{second ? second.motion.toFixed(2) : "–"}</strong><span>motion, 0 to 1</span></div>
        <div><strong>{second?.hands_up ?? "–"}</strong><span>hands up</span></div>
        <div><strong>{tracks.reduce((largest, track) => Math.max(largest, track.near.length + 1), 0) || "–"}</strong><span>largest group</span></div>
      </div>
      <div className="bar" title="dancing / moving / still">
        {(Object.keys(mix) as (keyof typeof mix)[]).map((kind) => <i key={kind} style={{ width: `${(mix[kind] / (tracks.length || 1)) * 100}%`, background: colours[kind] }} />)}
      </div>
      <div className="kv">dancing {mix.dancing} · moving {mix.moving} · still {mix.still}</div>
      <h2 className="gap">Motion (line) and people (dots), last 3 minutes</h2>
      <svg viewBox="0 0 600 60" preserveAspectRatio="none" role="img" aria-label="Motion and people over the last three minutes">
        {history.map((entry, i) => <circle key={i} cx={x(i)} cy={56 - (entry.people / most) * 52} r="1.2" fill="#a39e92" />)}
        {history.length > 1 && <polyline points={history.map((entry, i) => `${x(i).toFixed(1)},${(56 - entry.motion * 52).toFixed(1)}`).join(" ")} fill="none" stroke="#e8683f" strokeWidth="1.5" vectorEffect="non-scaling-stroke" />}
      </svg>
      <h2 className="gap">Each tracked person</h2>
      <div className="scroll">
        <table>
          <thead><tr><th>#</th><th>Activity</th><th>Motion</th><th>Hands</th><th>Near</th><th>Wearing</th><th>Holding</th><th>Doing</th></tr></thead>
          <tbody>
            {tracks.map((track) => (
              <tr key={track.id}>
                <td>{track.id}</td><td>{track.activity}</td><td>{track.motion.toFixed(2)}</td><td>{track.hands_up ? "up" : ""}</td><td>{track.near.join(", ")}</td>
                <td>{tags.get(track.id)?.wearing}</td><td>{tags.get(track.id)?.holding}</td><td>{tags.get(track.id)?.doing}</td>
              </tr>
            ))}
            {!tracks.length && <tr><td colSpan={8} className="muted">Nobody tracked this second.</td></tr>}
          </tbody>
        </table>
      </div>
    </section>
  );
}
