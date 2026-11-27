package library

import "testing"

func track(title string, bpm float64, energy, mood, goal string, instrumental *bool) Track {
	return Track{Title: title, BPM: &bpm, Energy: energy, Mood: mood, Goal: goal, Instrumental: instrumental}
}

var yes, no = true, false

func title(t *Track) string {
	if t == nil {
		return "(nothing fits)"
	}
	return t.Title
}

func TestBestHonoursWhatWasAskedFor(t *testing.T) {
	library := []Track{ // newest first, as the query returns them
		track("Sung, driving", 120, "high", "bright euphoric", "move", &no),
		track("Quiet keys", 121, "low", "calm warm", "focus", &yes),
		track("Steady pulse", 119, "medium", "steady warm", "focus", &yes),
		track("Peak hour", 122, "high", "driving dark", "move", &yes),
		track("Old upload", 120, "", "", "", nil),
	}
	cases := []struct {
		name string
		want Want
		pick string
	}{
		{"an instrumental listener is never given singing, however well it otherwise fits",
			Want{Goal: "move", Instrumental: true, Energy: "high", Mood: "bright euphoric"}, "Peak hour"},
		{"low energy asked for: the calm track, and never the high-energy ones",
			Want{Goal: "focus", Instrumental: true, Energy: "low", Mood: "calm"}, "Quiet keys"},
		{"a nudge for more energy moves the pick up a level",
			Want{Goal: "focus", Instrumental: true, Energy: "low", Mood: "calm", Nudge: 1}, "Steady pulse"},
		{"a nudge for less energy moves it down a level",
			Want{Goal: "move", Instrumental: true, Energy: "high", Nudge: -1}, "Steady pulse"},
		{"mood breaks a tie between two tracks at the same energy and goal",
			Want{Instrumental: true, Energy: "medium", Mood: "steady"}, "Steady pulse"},
		{"with vocals allowed, the sung track can win",
			Want{Goal: "move", Energy: "high", Mood: "bright euphoric"}, "Sung, driving"},
		{"with no check-in yet, anything that fits the vocals choice will do; newest wins a tie",
			Want{Instrumental: true}, "Quiet keys"},
	}
	for _, c := range cases {
		if got := title(c.want.Best(library, 120)); got != c.pick {
			t.Errorf("%s: picked %q, want %q", c.name, got, c.pick)
		}
	}

	// When everything on offer is wrong, nothing is picked, which is what sends the server to generate.
	onlyWrong := []Track{track("Sung", 120, "medium", "", "", &no), track("Frantic", 120, "high", "", "", &yes)}
	if got := (Want{Instrumental: true, Energy: "low"}).Best(onlyWrong, 120); got != nil {
		t.Errorf("picked %q when one track had vocals and the other was the opposite energy", got.Title)
	}
	// A track nobody has labelled is still usable: unknown is not a mismatch.
	if got := (Want{Instrumental: true, Energy: "low"}).Best([]Track{track("Old upload", 120, "", "", "", nil)}, 120); got == nil {
		t.Error("an unlabelled track was refused")
	}
}

func TestEnergyAcceptsOnlyTheThreeLevels(t *testing.T) {
	for in, want := range map[string]string{"low": "low", " High ": "high", "medium": "medium", "frantic": "", "": ""} {
		if got := Energy(in); got != want {
			t.Errorf("Energy(%q) = %q, want %q", in, got, want)
		}
	}
}
