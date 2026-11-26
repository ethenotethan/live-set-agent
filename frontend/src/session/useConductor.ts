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

export interface Conductor {
  status: string; // one line on what the set is doing right now
  reflecting: boolean;
  /** Bring the next track in now instead of waiting for the playing one to end. */
  skip: () => void;
}

export function useConductor(set: SetInfo | null, tracker: Tracker, library: LibraryTrack[]): Conductor {
  const client = useQueryClient();
  const [status, setStatus] = useState("");
  const [reflecting, setReflecting] = useState(false);
  // The loop reads the latest values through refs, so the timer is set up once per set.
  const latest = useRef({ tracker, library });
  latest.current = { tracker, library };
  const skipNow = useRef(false);
  const running = set?.status === "running" ? set : null;
  const [setId, goal] = [running?.id ?? "", running?.goal ?? ""];
  const goalRef = useRef(goal);
  const goalChanged = useRef(false);
  if (goalRef.current !== goal) [goalRef.current, goalChanged.current] = [goal, true];

  useEffect(() => {
    if (!setId) {
      setStatus("");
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
    const playedHere: string[] = [];

    const look = async () => {
      reflectingNow = true;
      lastReflect = Date.now();
      wantReflection = false;
      setReflecting(true);
      try {
        await reflect(setId, latest.current.tracker.snapshot(REFLECT_EVERY));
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
        const answer = await nextTrack(setId, mixer.liveBpm());
        if (stopped) return;
        if (answer.kind === "track") {
          if (playedHere.includes(answer.track.id)) return; // asked before the last play was recorded
          queued = answer.track;
          nothingNew = "";
          setStatus(`Next up: "${answer.track.title}"${answer.from === "generated" ? ", just made" : ", from the library"}.`);
          void client.invalidateQueries({ queryKey: ["tracks"] });
        } else if (answer.kind === "generating") {
          setStatus(`Making "${answer.title}"… (${clock(answer.for_s)})`);
        } else if (answer.need === "reflection") {
          wantReflection = true;
          setStatus("Reading the room for the next track…");
        } else {
          nothingNew = answer.message;
        }
      } catch (problem) {
        if (!stopped) setStatus(problem instanceof Error ? problem.message : "Could not get the next track.");
      } finally {
        asking = false;
      }
    };

    const bringIn = async (track: LibraryTrack) => {
      const plan = await mixer.mixInto(track);
      if (!plan || stopped) return;
      playedHere.push(track.id);
      setStatus(`Playing "${track.title}".`);
      recordPlay(setId, track.id).then(() => client.invalidateQueries({ queryKey: ["set"] })).catch(() => {});
      wantReflection = true; // a new track is playing: time for a fresh look, and to line up the one after
    };

    const tick = () => {
      if (stopped) return;
      const since = (Date.now() - lastReflect) / 1000;
      if (goalChanged.current) [goalChanged.current, wantReflection, queued] = [false, true, null]; // a queued track was for the old goal
      // Give the camera a few seconds to come up, so the first look has a frame to go on.
      const cameraComing = latest.current.tracker.status === "starting" && Date.now() - began < 8000;
      if (!reflectingNow && !cameraComing && (since >= REFLECT_EVERY || (wantReflection && since >= REFLECT_NO_SOONER))) void look();

      const wanted = skipNow.current || mixer.wantsNext();
      if (wanted && queued) {
        const track = queued;
        [queued, skipNow.current] = [null, false];
        void bringIn(track);
      } else if (wanted && nothingNew) {
        // Nothing new can be made, so replay what the library holds: the track played longest ago.
        const live = mixer.snapshot().liveTrackId;
        const again = latest.current.library.filter((track) => track.id !== live).sort((a, b) => playedHere.lastIndexOf(a.id) - playedHere.lastIndexOf(b.id))[0];
        skipNow.current = false;
        if (again) {
          setStatus(`${nothingNew} Replaying "${again.title}".`);
          void bringIn(again);
        } else {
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

  return { status, reflecting, skip: () => { skipNow.current = true; } };
}

export const clock = (seconds: number) => `${Math.floor(Math.max(0, seconds) / 60)}:${String(Math.floor(Math.max(0, seconds) % 60)).padStart(2, "0")}`;
