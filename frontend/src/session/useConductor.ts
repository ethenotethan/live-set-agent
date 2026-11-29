// The session loop. While a set is running it does two things on a timer: sends the server a snapshot
// of the room every so often, and keeps one track ready so the mixer always has something to bring in.
import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { nextTrack, recordPlay, reflect, type LibraryTrack, type SetInfo } from "../api";
import { mixer } from "../mixer/engine";
import type { Tracker } from "../tracker/useTracker";

const REFLECT_EVERY = 45; // seconds between looks at the room
const REFLECT_NO_SOONER = 15; // even when one is asked for early
const ASK_EVERY = 3; // seconds between asking the server what is next

/** What the listener has chosen for this session. */
export interface Choices {
  instrumental: boolean;
  nudge: number;
  genre: string; // the kind of music asked for, or "" for any
  personal: boolean; // the next track should be a song about this moment
  /** Called when a personal song is ready to play, or with the reason it cannot be made. */
  onPersonal?: (made: boolean, why?: string) => void;
}

export interface Conductor {
  status: string; // one line on what the set is doing right now
  reflecting: boolean;
  upNext: { title: string; detail: string } | null;
  /** Bring the next track in now instead of waiting for the playing one to end. */
  skip: () => void;
}

export function useConductor(set: SetInfo | null, tracker: Tracker, library: LibraryTrack[], choices: Choices): Conductor {
  const client = useQueryClient();
  const [status, setStatus] = useState("");
  const [reflecting, setReflecting] = useState(false);
  const [upNext, setUpNext] = useState<Conductor["upNext"]>(null);
  // The loop reads the latest values through refs, so the timer is set up once per set.
  const latest = useRef({ tracker, library, choices });
  latest.current = { tracker, library, choices };
  const skipNow = useRef(false);
  const running = set?.status === "running" ? set : null;
  const [setId, goal] = [running?.id ?? "", running?.goal ?? ""];
  const goalRef = useRef(goal);
  const goalChanged = useRef(false);
  if (goalRef.current !== goal) [goalRef.current, goalChanged.current] = [goal, true];
  // A change of energy or vocals redirects the music just as a change of goal does.
  const steer = `${choices.nudge}|${choices.instrumental}|${choices.genre}`;
  const steerRef = useRef(steer);
  if (steerRef.current !== steer) [steerRef.current, goalChanged.current] = [steer, true];
  // Asking for a personal song redirects too. Its arrival switches the request off again, and that
  // must not count as a change, or the song would be thrown away the moment it was ready.
  const personalRef = useRef(choices.personal);
  if (choices.personal && !personalRef.current) goalChanged.current = true;
  personalRef.current = choices.personal;

  useEffect(() => {
    if (!setId) {
      setStatus("");
      setUpNext(null);
      return;
    }
    let stopped = false;
    const began = Date.now();
    let lastReflect = 0; // when the last reflection started, in ms
    let reflectingNow = false;
    let wantReflection = true; // the first look happens straight away
    let queued: LibraryTrack | null = null;
    let asking = false;
    let lastAsk = 0;
    let nothingNew = ""; // why the server has no new track, when it has none
    let waitingSince = 0; // when a track was first wanted and none was ready, in ms; 0 while not waiting
    const playedHere: string[] = [];

    const look = async () => {
      reflectingNow = true;
      lastReflect = Date.now();
      wantReflection = false;
      setReflecting(true);
      try {
        const { nudge, instrumental, genre, personal } = latest.current.choices;
        await reflect(setId, { ...latest.current.tracker.snapshot(REFLECT_EVERY), nudge, instrumental, genre, personal });
        void client.invalidateQueries({ queryKey: ["set"] });
      } catch (problem) {
        if (!stopped) setStatus(problem instanceof Error ? problem.message : "The reflection failed.");
      } finally {
        reflectingNow = false;
        if (!stopped) setReflecting(false);
      }
    };

    const ask = async () => {
      asking = true;
      lastAsk = Date.now();
      try {
        const { nudge, instrumental, genre, personal } = latest.current.choices;
        const answer = await nextTrack(setId, mixer.liveBpm(), { nudge, instrumental, genre, personal, playing_camelot: mixer.liveKey() });
        if (stopped) return;
        if (answer.kind === "track") {
          if (playedHere.includes(answer.track.id)) return; // asked before the last play was recorded
          if (personal && !answer.track.personal) return; // an earlier, ordinary track finished first: keep waiting for the personal one
          if (answer.track.personal) {
            latest.current.choices.onPersonal?.(true);
            skipNow.current = true; // it was asked for now, so it comes in now
          }
          queued = answer.track;
          nothingNew = "";
          setUpNext({ title: answer.track.title, detail: `${answer.track.bpm ? answer.track.bpm.toFixed(0) + " BPM · " : ""}${answer.from === "generated" ? "just made" : "from the library"}` });
          setStatus(`Next up: "${answer.track.title}"${answer.from === "generated" ? ", just made" : ", from the library"}.`);
          void client.invalidateQueries({ queryKey: ["tracks"] });
        } else if (answer.kind === "generating") {
          setStatus(`Making "${answer.title}"… (${clock(answer.for_s)})`);
          setUpNext({ title: answer.title, detail: "being made…" });
        } else if (answer.need === "reflection") {
          wantReflection = true;
          setStatus("Reading the room for the next track…");
        } else {
          nothingNew = answer.message;
          if (personal) { // no provider, or the session's limit is reached
            latest.current.choices.onPersonal?.(false, answer.need === "limit"
              ? "This session has made all the new tracks it is allowed. End the session and start a new one to make more."
              : "No music provider is connected, so a new song cannot be made.");
          }
        }
      } catch (problem) {
        if (!stopped) setStatus(problem instanceof Error ? problem.message : "Could not get the next track.");
      } finally {
        asking = false;
      }
    };

    const bringIn = async (track: LibraryTrack, urgent = false) => {
      const plan = await mixer.mixInto(track, urgent);
      if (!plan || stopped) return;
      playedHere.push(track.id);
      setStatus(`Playing "${track.title}".`);
      setUpNext(null);
      recordPlay(setId, track.id).then(() => client.invalidateQueries({ queryKey: ["set"] })).catch(() => {});
      wantReflection = true; // a new track is playing: time for a fresh look, and to line up the one after
    };

    const tick = () => {
      if (stopped) return;
      const since = (Date.now() - lastReflect) / 1000;
      if (goalChanged.current) { // a queued track was chosen for the old goal or the old energy
        [goalChanged.current, wantReflection, queued] = [false, true, null];
        setUpNext(null);
      }
      // Give the camera a few seconds to come up, so the first look has a frame to go on.
      const cameraComing = latest.current.tracker.status === "starting" && Date.now() - began < 8000;
      if (!reflectingNow && !cameraComing && (since >= REFLECT_EVERY || (wantReflection && since >= REFLECT_NO_SOONER))) void look();

      const view = mixer.snapshot();
      // A skip is acted on at once, but not while a transition is already scheduled or under way.
      const skipping = skipNow.current && !view.transitioning && !view.busy;
      const wanted = skipping || mixer.wantsNext();
      if (!wanted) waitingSince = 0;
      else if (!waitingSince) waitingSince = Date.now();
      // A new track can take minutes to make. The music does not wait in silence for it: after a
      // few seconds with nothing playing, or a little longer when the playing track is running out,
      // the library fills in, and the new track comes in after that.
      const overdue = wanted && Date.now() - waitingSince >= (view.liveTrackId ? 12_000 : 6_000);
      if (wanted && queued) {
        const track = queued;
        [queued, skipNow.current, waitingSince] = [null, false, 0];
        void bringIn(track, skipping);
      } else if (wanted && (nothingNew || latest.current.choices.personal || overdue)) {
        // Nothing new can be made, or it is still being made: rather than fall silent, replay
        // what the library holds, the track played longest ago.
        const live = view.liveTrackId;
        // Keep to the kind of music the listener asked for when the library has any of it.
        const asked = latest.current.choices.genre;
        const others = latest.current.library.filter((track) => track.id !== live);
        const ofKind = others.filter((track) => isOfKind(asked, `${track.genre} ${track.style}`));
        const again = (ofKind.length ? ofKind : others).sort((a, b) => playedHere.lastIndexOf(a.id) - playedHere.lastIndexOf(b.id))[0];
        skipNow.current = false;
        if (again) {
          const short = asked && !ofKind.length ? ` Nothing in the library is ${asked} yet.` : "";
          const why = nothingNew || (latest.current.choices.personal ? "Your song is still being written." : "The next new track is still being made.");
          setStatus(`${why}${short} Playing "${again.title}" meanwhile.`);
          waitingSince = 0;
          void bringIn(again);
        } else if (nothingNew) {
          setStatus(nothingNew);
        }
        nothingNew = "";
      }
      if (!queued && !asking && !mixer.snapshot().busy && Date.now() - lastAsk >= ASK_EVERY * 1000) void ask();
    };
    setStatus("Starting: reading the room for the first track…");
    const timer = window.setInterval(tick, 1000);
    tick();
    return () => {
      stopped = true;
      window.clearInterval(timer);
    };
  }, [setId, client]);

  return { status, reflecting, upNext, skip: () => { skipNow.current = true; } };
}

/**
 * Whether a track's description names any of the kinds of music asked for (separated by commas), as a
 * whole phrase: "hip hop" is in "boom bap hip-hop" and not in "trip-hop". With nothing asked, everything is.
 */
export function isOfKind(asked: string, description: string): boolean {
  const words = (text: string) => text.toLowerCase().split(/[\s,\-/&]+/).filter(Boolean);
  const kinds = asked.split(",").map((kind) => words(kind).join("")).filter(Boolean);
  if (!kinds.length) return true;
  const have = words(description);
  return kinds.some((kind) => have.some((_, start) => {
    let run = "";
    for (const word of have.slice(start)) {
      run += word;
      if (run === kind) return true;
      if (run.length >= kind.length) return false;
    }
    return false;
  }));
}

export const clock = (seconds: number) => `${Math.floor(Math.max(0, seconds) / 60)}:${String(Math.floor(Math.max(0, seconds) % 60)).padStart(2, "0")}`;
