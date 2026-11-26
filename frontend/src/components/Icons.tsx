// Small line icons, drawn inline so they take the colour of the text around them.
import type { GoalInfo } from "../brand";

const line = { fill: "none", stroke: "currentColor", strokeWidth: 2, strokeLinecap: "round", strokeLinejoin: "round" } as const;

export const Wave = ({ size = 20 }: { size?: number }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" {...line} strokeWidth={2.4} aria-hidden="true"><path d="M3 14c3-8 6 8 9 0s6 8 9 0" /></svg>
);
export const Check = () => <svg width="16" height="16" viewBox="0 0 24 24" {...line} strokeWidth={3} aria-hidden="true"><path d="M5 12l5 5L20 7" /></svg>;
export const Pause = () => <svg width="22" height="22" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="6" y="5" width="4" height="14" rx="1" /><rect x="14" y="5" width="4" height="14" rx="1" /></svg>;
export const Play = () => <svg width="22" height="22" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M7 4.500l13 7.500-13 7.500v-15z" /></svg>;
export const Skip = () => <svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M5 5l10 7-10 7V5z" /><rect x="17" y="5" width="2.500" height="14" rx="1" /></svg>;
export const ThumbUp = () => <svg width="20" height="20" viewBox="0 0 24 24" {...line} aria-hidden="true"><path d="M7 10v11h9.500a2 2 0 0 0 1.900-1.400L21 11a2 2 0 0 0-2-2.500h-5l1-4a2 2 0 0 0-2-2.500l-4 8zM7 10H4a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h3" /></svg>;
export const ThumbDown = () => <svg width="20" height="20" viewBox="0 0 24 24" {...line} aria-hidden="true"><path d="M17 14V3H7.500a2 2 0 0 0-1.900 1.400L3 13a2 2 0 0 0 2 2.500h5l-1 4a2 2 0 0 0 2 2.500l4-8zM17 14h3a1 1 0 0 0 1-1V4a1 1 0 0 0-1-1h-3" /></svg>;

export function GoalIcon({ icon }: { icon: GoalInfo["icon"] | undefined }) {
  const paths = {
    target: <><circle cx="12" cy="12" r="9" /><circle cx="12" cy="12" r="4" /><circle cx="12" cy="12" r=".6" fill="currentColor" /></>,
    bolt: <path d="M13 2L4 14h7l-1 8 9-12h-7l1-8z" />,
    moon: <path d="M20 14.500A8 8 0 1 1 9.500 4a6.500 6.500 0 0 0 10.500 10.500z" />,
    sun: <><circle cx="12" cy="12" r="4" /><path d="M12 2v2M12 20v2M2 12h2M20 12h2M5 5l1.500 1.500M17.500 17.500L19 19M5 19l1.500-1.500M17.500 6.500L19 5" /></>,
  };
  return <svg width="24" height="24" viewBox="0 0 24 24" {...line} aria-hidden="true">{icon ? paths[icon] : <circle cx="12" cy="12" r="9" />}</svg>;
}

export const GoogleMark = () => (
  <svg width="18" height="18" viewBox="0 0 48 48" aria-hidden="true">
    <path fill="#EA4335" d="M24 9.500c3.500 0 6.600 1.200 9.100 3.500l6.800-6.800C35.800 2.400 30.300 0 24 0 14.600 0 6.500 5.400 2.600 13.200l7.900 6.100C12.400 13.600 17.700 9.500 24 9.500z" />
    <path fill="#4285F4" d="M46.500 24.500c0-1.600-.1-3.100-.4-4.500H24v9h12.700c-.6 3-2.300 5.500-4.800 7.200l7.600 5.900c4.400-4.100 7-10.100 7-17.600z" />
    <path fill="#FBBC05" d="M10.500 28.700A14.500 14.500 0 0 1 9.700 24c0-1.600.3-3.200.8-4.700l-7.900-6.100A24 24 0 0 0 0 24c0 3.900.9 7.500 2.600 10.800l7.900-6.100z" />
    <path fill="#34A853" d="M24 48c6.500 0 11.900-2.100 15.900-5.800l-7.600-5.900c-2.100 1.400-4.900 2.300-8.300 2.300-6.300 0-11.600-4.200-13.500-9.900l-7.900 6.100C6.500 42.600 14.600 48 24 48z" />
  </svg>
);
