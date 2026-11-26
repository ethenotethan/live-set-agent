// The product's name and the goals it offers, in one place so they are easy to change.
export const BRAND = "Sway";

export interface GoalInfo { label: string; blurb: string; icon: "target" | "bolt" | "moon" | "sun" }

/** How each preset the server offers is shown. A preset not listed here is shown by its own name. */
export const GOALS: Record<string, GoalInfo> = {
  focus: { label: "Focus", blurb: "Settle in and stay on one thing.", icon: "target" },
  move: { label: "Get moving", blurb: "Build energy, step by step.", icon: "bolt" },
  unwind: { label: "Wind down", blurb: "Slow the day to a stop.", icon: "moon" },
  lift: { label: "Lift my mood", blurb: "Brighter, warmer, lighter.", icon: "sun" },
};

export const goalLabel = (goal: string) => GOALS[goal]?.label ?? (goal || "Follow the room");
