import { BRAND, GOALS } from "../brand";
import type { Me } from "../api";
import { GoalIcon, Wave } from "./Icons";

export const Brand = ({ size = 20 }: { size?: number }) => <div className="brand"><Wave size={size} />{BRAND}</div>;

/** Days of free trial left, or null when the person is not on a trial. */
function trialDays(me: Me): number | null {
  if (me.subscription_status !== "trialing" || !me.subscription_period_end) return null;
  return Math.max(0, Math.ceil((new Date(me.subscription_period_end).getTime() - Date.now()) / 86_400_000));
}

export function TopBar({ me, onHome, onAccount }: { me: Me; onHome: () => void; onAccount: () => void }) {
  const days = trialDays(me);
  const initials = (me.name || me.email || "?").split(/[\s@.]+/).filter(Boolean).slice(0, 2).map((part) => part[0]!.toUpperCase()).join("");
  return (
    <div className="top">
      <button className="bare" onClick={onHome} aria-label={`${BRAND} home`}><Brand /></button>
      <span className="grow" />
      {days != null && <span className="pill"><span className="dot" />Trial · {days === 1 ? "1 day" : `${days} days`} left</span>}
      <button className="avatar" onClick={onAccount} aria-label="Account">{initials}</button>
    </div>
  );
}

/** The goal cards and the "say it your way" box. `goal` is a preset name or the person's own sentence. */
export function GoalPicker({ presets, goal, onGoal }: { presets: string[]; goal: string; onGoal: (goal: string) => void }) {
  const own = presets.includes(goal) ? "" : goal;
  return (
    <>
      <div className="goals" role="group" aria-label="Goals">
        {presets.map((preset) => (
          <button key={preset} className="goal" aria-pressed={goal === preset} onClick={() => onGoal(preset)}>
            <GoalIcon icon={GOALS[preset]?.icon} />
            <strong>{GOALS[preset]?.label ?? preset}</strong>
            <span>{GOALS[preset]?.blurb}</span>
          </button>
        ))}
      </div>
      <form className="own" onSubmit={(event) => { event.preventDefault(); const text = new FormData(event.currentTarget).get("own")?.toString().trim(); if (text) onGoal(text); }}>
        <input name="own" key={own} defaultValue={own} aria-label="Your own goal" placeholder="Or say it your way: get me through this inbox…" maxLength={200} />
        <button>Use this</button>
      </form>
    </>
  );
}
