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

func TestBestKeepsToTheKindOfMusicAskedFor(t *testing.T) {
	kind := func(title, genre, style string) Track {
		made := track(title, 120, "", "", "", &yes)
		made.Genre, made.Style = genre, style
		return made
	}
	library := []Track{kind("Techno", "techno", "driving, dark"), kind("Trio", "jazz", "piano trio, brushed drums"),
		kind("Beat tape", "lo-fi hip-hop", "dusty drums"), kind("Unlabelled", "", "")}
	cases := map[string]string{"jazz": "Trio", "Lo-Fi": "Beat tape", "lofi": "Beat tape", "hip hop": "Beat tape", "hiphop": "Beat tape",
		"piano trio": "Trio", "country, jazz": "Trio", "": "Techno"}
	for asked, want := range cases {
		if got := title((Want{Instrumental: true, Genre: asked}).Best(library, 120)); got != want {
			t.Errorf("asked for %q: picked %q, want %q", asked, got, want)
		}
	}
	// Nothing of that kind: only the track that says nothing about itself is left, and it is allowed.
	if got := title((Want{Genre: "country"}).Best(library, 120)); got != "Unlabelled" {
		t.Errorf("asked for country: picked %q, want the unlabelled track", got)
	}
	// And with no unlabelled track either, nothing fits, which sends the server to generate.
	if got := (Want{Genre: "country"}).Best(library[:3], 120); got != nil {
		t.Errorf("asked for country: picked %q from a library with none", got.Title)
	}
}

func TestBestPrefersAKeyThatMixes(t *testing.T) {
	in := func(title, camelot string) Track {
		made := track(title, 120, "", "", "", &yes)
		made.Camelot = camelot
		return made
	}
	library := []Track{in("Clashes", "2A"), in("A fifth up", "9A"), in("Unknown key", "")}
	if got := title((Want{Instrumental: true, Camelot: "8A"}).Best(library, 120)); got != "A fifth up" {
		t.Errorf("playing in 8A: picked %q, want the track a fifth away", got)
	}
	// A track whose key is not known ranks between one that mixes and one that clashes.
	if got := title((Want{Instrumental: true, Camelot: "8A"}).Best(library[:1:1], 120)); got != "Clashes" {
		t.Errorf("a clashing key should still be playable when it is all there is: picked %q", got)
	}
	if got := title((Want{Instrumental: true, Camelot: "8A"}).Best([]Track{in("Clashes", "2A"), in("Unknown key", "")}, 120)); got != "Unknown key" {
		t.Errorf("picked %q, want the unknown key over the clashing one", got)
	}
}

func TestOfKindMatchesWholePhrases(t *testing.T) {
	cases := []struct {
		asked, description string
		want               float64
	}{
		{"hip hop", "lo-fi jazz, trip-hop influenced, muted trumpet", 0}, // shares the word "hop", and is not hip hop
		{"hip hop", "boom bap hip-hop, dusty drums", 1},
		{"Hip-Hop", "hiphop soul", 1},
		{"jazz", "lo-fi jazz, trip-hop influenced", 1},
		{"rock", "rockabilly", 0},
		{"house, techno", "deep house, warm pads", 0.5},
		{"", "anything", 0},
		{" , ", "anything", 0},
	}
	for _, c := range cases {
		if got := OfKind(c.asked, c.description); got != c.want {
			t.Errorf("OfKind(%q, %q) = %v, want %v", c.asked, c.description, got, c.want)
		}
	}
}

func TestEnergyAcceptsOnlyTheThreeLevels(t *testing.T) {
	for in, want := range map[string]string{"low": "low", " High ": "high", "medium": "medium", "frantic": "", "": ""} {
		if got := Energy(in); got != want {
			t.Errorf("Energy(%q) = %q, want %q", in, got, want)
		}
	}
}
