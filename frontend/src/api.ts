// Everything the page asks the server, as React Query hooks plus the plain calls the session loop makes.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

export interface Config { dev_login: boolean; google: boolean; engine: string; provider: string; uploads: boolean; billing: boolean; goals: string[] }
export interface Me { id: string; email: string; name: string; subscription_status: string; subscription_period_end: string | null; permissions: string[] }

/** Whether this person's roles let them open the admin dashboard. The admin service checks again for itself. */
export const seesAdmin = (me: Me) => me.permissions?.includes("admin.overview.read") ?? false;

/** Whether someone may start a set: always when the server does not charge, otherwise with a live subscription. */
export const mayPlay = (config: Config, me: Me) => !config.billing || me.subscription_status === "active" || me.subscription_status === "trialing";
export interface SetInfo { id: string; status: "running" | "stopped"; goal: string; story: string; started_at: string }
export interface TrackRequest { title: string; style: string; description: string; lyrics: string | null; bpm: number; key: string; instrumental: boolean }
export interface Person { id: number | null; wearing: string; holding: string; doing: string }
export interface Reflection {
  id: string; at: string; cost_usd: number; took_s: number; used: boolean; goal: string;
  setting?: string; place?: string; scene?: string; mood?: string; energy?: string; trend?: string; phase?: string;
  dress?: string; drinks?: string[]; interactions?: string[]; themes?: string[]; people?: Person[];
  goal_progress?: string | null; move?: string | null; track?: TrackRequest;
}
export interface Play { track_id: string; title: string; at: string }
/** A network camera saved on the signed-in person's account. */
export interface SavedCamera { id: string; name: string; url: string; created_at: string }
export interface AccountStats { sessions: number; seconds: number; tracks: number; top_goal: string; top_goal_sessions: number }
export interface CurrentSet {
  set: SetInfo | null; reflection?: Reflection | null; plays?: Play[];
  reflections_used?: number; reflections_limit?: number; generated?: number; generate_limit?: number;
}
export interface LibraryTrack {
  id: string; title: string; style: string; goal: string; key: string; lyrics: string; source: string; created_at: string;
  asked_bpm: number | null; bpm: number | null; first_beat: number | null; duration: number | null;
  energy: "" | "low" | "medium" | "high"; mood: string; instrumental: boolean | null; // "" and null mean not known
  genre: string;
  personal: boolean; // made about this listener's own moment, and only ever played to them
  camelot: string; // the measured key on the Camelot wheel, for example "8A"; "" when not known
  downbeat: number | null; // seconds to the first beat of the first full bar
  phrase: number | null; // seconds to the start of the first eight-bar phrase
}
export type Next =
  | { kind: "track"; track: LibraryTrack; from: "library" | "generated" }
  | { kind: "generating"; title: string; for_s: number }
  | { kind: "need"; need: "tracks" | "limit" | "reflection"; message: string };

/** A failed request, with the server's own words for what went wrong. */
export class ApiError extends Error {
  constructor(public status: number, message: string, public body: Record<string, unknown> = {}) { super(message); }
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const form = body instanceof FormData;
  const response = await fetch(path, {
    method, credentials: "same-origin",
    headers: body === undefined || form ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : form ? body : JSON.stringify(body),
  });
  const text = await response.text();
  let parsed: Record<string, unknown> = {};
  try { parsed = text ? JSON.parse(text) : {}; } catch { /* not JSON: the status says enough */ }
  if (!response.ok) throw new ApiError(response.status, typeof parsed.error === "string" ? parsed.error : `The server answered ${response.status}.`, parsed);
  return parsed as T;
}

export const useConfig = () => useQuery({ queryKey: ["config"], queryFn: () => call<Config>("GET", "/api/config"), staleTime: Infinity });

/** The signed-in user, or null when nobody is signed in. `watch` re-reads every few seconds, for the moments after paying. */
export const useMe = (watch = false) => useQuery({
  queryKey: ["me"], retry: false, staleTime: watch ? 0 : 60_000, refetchInterval: watch ? 2000 : false,
  queryFn: () => call<Me>("GET", "/api/me").catch((problem) => { if (problem instanceof ApiError && problem.status === 401) return null; throw problem; }),
});

export const useCurrentSet = (enabled: boolean) => useQuery({
  queryKey: ["set"], enabled, queryFn: () => call<CurrentSet>("GET", "/api/sets/current"),
  refetchInterval: (query) => (query.state.data?.set ? 5000 : false),
});

export const useTracks = (enabled: boolean) => useQuery({
  queryKey: ["tracks"], enabled, refetchInterval: 15_000,
  queryFn: () => call<{ tracks: LibraryTrack[] }>("GET", "/api/tracks").then((answer) => answer.tracks),
});

export function useDevLogin() {
  const client = useQueryClient();
  return useMutation({ mutationFn: () => call<void>("POST", "/api/auth/dev"), onSuccess: () => client.invalidateQueries() });
}
export function useLogout() {
  const client = useQueryClient();
  return useMutation({ mutationFn: () => call<void>("POST", "/api/auth/logout"), onSuccess: () => client.invalidateQueries() });
}
export function useStartSet() {
  const client = useQueryClient();
  return useMutation({ mutationFn: (goal: string) => call<SetInfo>("POST", "/api/sets", { goal }), onSuccess: () => client.invalidateQueries({ queryKey: ["set"] }) });
}
export function useUpdateSet() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...change }: { id: string; goal?: string; status?: "stopped" }) => call<SetInfo>("PATCH", `/api/sets/${id}`, change),
    onSuccess: () => client.invalidateQueries({ queryKey: ["set"] }),
  });
}
/** Ask the server for a Stripe page (to subscribe, or to manage the subscription) and go there. */
export function useBillingLink(kind: "checkout" | "portal") {
  return useMutation({
    mutationFn: () => call<{ url: string }>("POST", `/api/billing/${kind}`),
    onSuccess: ({ url }) => window.location.assign(url),
  });
}
/** What the admin dashboard shows: counts, times and costs across every account. */
export interface AdminOverview {
  music_price_usd: number; generate_limit: number; reflect_limit: number;
  can_manage_roles: boolean; you: string; // whether the person looking may change roles, and their own account id
  users: { total: number; new_7d: number; active_1d: number; active_7d: number; active_30d: number; subscribed: number };
  usage: { sets: number; live_now: number; hours: number; plays: number };
  library: { tracks: number; generated: number; uploads: number; personal: number };
  cost: { label: string; inference_usd: number; music_usd: number; total_usd: number; check_ins: number; generated: number; hours: number }[];
  days: { day: string; new_users: number; active_users: number; sets: number; hours: number; check_ins: number; generated: number; plays: number; cost_usd: number }[];
  people: { id: string; email: string; joined: string; last_seen: string; plan: string; roles: string[]; sets: number; hours: number; check_ins: number; generated: number; plays: number; cost_usd: number }[];
  queue: { queued: number; running: number; ready: number; failed: number; failed_7d: number };
}
// The admin dashboard is served by a separate service, at /admin-api.
export const useAdmin = () => useQuery({ queryKey: ["admin"], queryFn: () => call<AdminOverview>("GET", "/admin-api/overview"), refetchInterval: 60_000 });
export function useSetRole() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: ({ userId, role, held }: { userId: string; role: string; held: boolean }) =>
      call<void>(held ? "PUT" : "DELETE", `/admin-api/users/${userId}/roles/${role}`),
    onSuccess: () => client.invalidateQueries({ queryKey: ["admin"] }),
  });
}

export const useAccount = () => useQuery({ queryKey: ["account"], queryFn: () => call<AccountStats>("GET", "/api/account") });

export function useDeleteAccount() {
  const client = useQueryClient();
  return useMutation({ mutationFn: () => call<void>("DELETE", "/api/account"), onSuccess: () => client.invalidateQueries() });
}
export const useCameras = () => useQuery({
  queryKey: ["cameras"], queryFn: () => call<{ cameras: SavedCamera[] }>("GET", "/api/cameras").then((answer) => answer.cameras),
});
export function useAddCamera() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (camera: { name: string; url: string }) => call<SavedCamera>("POST", "/api/cameras", camera),
    onSuccess: () => client.invalidateQueries({ queryKey: ["cameras"] }),
  });
}
export function useRemoveCamera() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => call<void>("DELETE", `/api/cameras/${id}`),
    onSuccess: () => client.invalidateQueries({ queryKey: ["cameras"] }),
  });
}
export function useUpload() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (file: File) => { const form = new FormData(); form.append("file", file); return call<LibraryTrack>("POST", "/api/tracks", form); },
    onSuccess: () => client.invalidateQueries({ queryKey: ["tracks"] }),
  });
}

// The session loop's own calls. They are writes made on a timer, so they are plain functions.
export const reflect = (setId: string, snapshot: { frame: string; digest: string; people: string; window: number; instrumental: boolean; nudge: number; genre: string; personal: boolean }) =>
  call<Reflection>("POST", `/api/sets/${setId}/reflections`, snapshot);

export const recordPlay = (setId: string, trackId: string) => call<void>("POST", `/api/sets/${setId}/plays`, { track_id: trackId });

/** Say what the listener thought of a track this set played. */
export const sendFeedback = (setId: string, trackId: string, liked: boolean) => call<void>("POST", `/api/sets/${setId}/feedback`, { track_id: trackId, liked });

export async function nextTrack(setId: string, playingBpm: number, choices: { nudge: number; instrumental: boolean; genre: string; personal: boolean; playing_camelot: string }): Promise<Next> {
  try {
    const answer = await call<{ track?: LibraryTrack; from?: "library" | "generated"; title?: string; for_s?: number }>("POST", `/api/sets/${setId}/next`, { playing_bpm: playingBpm, ...choices });
    if (answer.track) return { kind: "track", track: answer.track, from: answer.from ?? "library" };
    return { kind: "generating", title: answer.title ?? "", for_s: answer.for_s ?? 0 };
  } catch (problem) {
    if (problem instanceof ApiError && problem.status === 409 && typeof problem.body.need === "string") {
      return { kind: "need", need: problem.body.need as "tracks" | "limit" | "reflection", message: problem.message };
    }
    throw problem;
  }
}
