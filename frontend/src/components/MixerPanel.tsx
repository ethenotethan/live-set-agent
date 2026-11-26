import { useSyncExternalStore } from "react";
import { mixer, type DeckView } from "../mixer/engine";
import { clock } from "../session/useConductor";

function Deck({ index, deck }: { index: 0 | 1; deck: DeckView }) {
  const percent = deck.rate * 100 - 100;
  return (
    <div className={"deck" + (deck.live ? " live" : "")}>
      <div className="kv">Deck {index === 0 ? "A" : "B"}</div>
      <h3>{deck.title || "Empty"}</h3>
      <div className="kv">
        {!deck.title ? "" : !deck.playing ? "stopped" : `${deck.bpm ? deck.bpm.toFixed(1) + " BPM" : "tempo not measured"} · ${percent >= 0 ? "+" : ""}${percent.toFixed(1)}% · ${clock(deck.left)} left`}
      </div>
      <div className="bar"><i style={{ width: `${deck.duration ? (deck.position / deck.duration) * 100 : 0}%`, background: "var(--ember)" }} /></div>
      <label className="kv">Tempo %<input type="range" min="-8" max="8" step="0.1" value={percent.toFixed(1)} onChange={(event) => mixer.setRate(index, 1 + Number(event.target.value) / 100)} /></label>
      <label className="kv">Volume<input type="range" min="0" max="1" step="0.01" defaultValue="1" onChange={(event) => mixer.setVolume(index, Number(event.target.value))} /></label>
    </div>
  );
}

export function MixerPanel({ onSkip, canSkip }: { onSkip: () => void; canSkip: boolean }) {
  const view = useSyncExternalStore(mixer.subscribe, mixer.snapshot);
  return (
    <>
      <div className="mix">
        <Deck index={0} deck={view.decks[0]} />
        <div className="mid">
          <label className="kv">A<input type="range" min="0" max="1" step="0.01" value={view.cross} aria-label="Crossfader" onChange={(event) => { mixer.audio(); mixer.setCross(Number(event.target.value)); }} />B</label>
          <div className="row">
            <button className="plain" disabled={!canSkip || view.busy} onClick={onSkip}>Mix in next</button>
            <button className="plain" onClick={() => mixer.stopAll()}>Stop sound</button>
          </div>
        </div>
        <Deck index={1} deck={view.decks[1]} />
      </div>
      <p className="kv">{view.note}</p>
    </>
  );
}
