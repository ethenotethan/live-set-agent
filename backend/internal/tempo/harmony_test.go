package tempo

import (
	"math"
	"math/rand"
	"testing"
)

// song synthesises a simple track: a kick on every beat, a bass note and a chord that change at the
// start of each bar, and hi-hats that come and go in eight-bar phrases. It begins with a pickup of
// `pickup` beats before the first full bar, and its first phrase starts `lead` bars after that.
func song(bpm float64, chords [][]int, pickup, lead, seconds int) (samples []float32, downbeat, phrase float64) {
	const first = 0.30
	random := rand.New(rand.NewSource(7))
	samples = make([]float32, rate*seconds)
	beat := 60 / bpm
	add := func(at float64, length float64, wave func(t float64) float64) {
		for i := 0; i < int(length*rate); i++ {
			if n := int(at*rate) + i; n < len(samples) {
				samples[n] += float32(wave(float64(i) / rate))
			}
		}
	}
	hz := func(note int) float64 { return 440 * math.Pow(2, float64(note-69)/12) } // MIDI note numbers
	for k := 0; first+float64(k)*beat < float64(seconds)-1; k++ {
		at := first + float64(k)*beat
		add(at, 0.2, func(t float64) float64 { return 0.5 * math.Sin(2*math.Pi*(110*math.Exp(-t*30)+45)*t) * math.Exp(-t*16) })
		bar := (k - pickup) / 4
		if k < pickup {
			continue
		}
		if (k-pickup)%4 == 0 { // the chord and its bass note sound for the whole bar
			chord := chords[bar%len(chords)]
			add(at, 4*beat, func(t float64) float64 {
				sum := 0.45 * math.Sin(2*math.Pi*hz(chord[0]-24)*t) // the root, two octaves down
				for _, note := range chord {
					sum += 0.12 * (math.Sin(2*math.Pi*hz(note)*t) + 0.4*math.Sin(4*math.Pi*hz(note)*t))
				}
				return sum * math.Min(1, t*40) * math.Min(1, (4*beat-t)*40)
			})
		}
		if bar >= lead && ((bar-lead)/8)%2 == 0 { // hats in every other phrase
			add(at+beat/2, 0.05, func(t float64) float64 { return 0.3 * random.NormFloat64() * math.Exp(-t*70) })
		}
	}
	downbeat = first + float64(pickup)*beat
	return samples, downbeat, downbeat + float64(lead)*4*beat
}

func TestKeyBarsAndPhrasesAreFound(t *testing.T) {
	cases := []struct {
		name         string
		bpm          float64
		chords       [][]int // as MIDI notes
		pickup, lead int
		key, camelot string
	}{
		{"A minor, a two-beat pickup, first phrase three bars in", 124, [][]int{{57, 60, 64}, {50, 53, 57}, {52, 55, 59}, {57, 60, 64}}, 2, 3, "A minor", "8A"},
		{"C major, no pickup, phrase from the top", 100, [][]int{{60, 64, 67}, {65, 69, 72}, {67, 71, 74}, {60, 64, 67}}, 0, 0, "C major", "8B"},
		{"F minor, a three-beat pickup, first phrase five bars in", 128, [][]int{{53, 56, 60}, {58, 61, 65}, {48, 51, 55}, {53, 56, 60}}, 3, 5, "F minor", "4A"},
	}
	for _, c := range cases {
		samples, downbeat, phrase := song(c.bpm, c.chords, c.pickup, c.lead, 150)
		got, err := Analyse(samples, c.bpm)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Key != c.key || got.Camelot != c.camelot {
			t.Errorf("%s: key %q (%s), want %q (%s)", c.name, got.Key, got.Camelot, c.key, c.camelot)
		}
		if math.Abs(got.Downbeat-downbeat) > 0.05 {
			t.Errorf("%s: first bar at %.3f s, want %.3f s", c.name, got.Downbeat, downbeat)
		}
		// Phrases repeat every eight bars, so a start one whole phrase out is the same answer.
		length := 32 * 60 / c.bpm
		miss := math.Mod(math.Abs(got.Phrase-phrase), length)
		if math.Min(miss, length-miss) > 0.05 {
			t.Errorf("%s: first phrase at %.3f s, want %.3f s (phrases are %.2f s long)", c.name, got.Phrase, phrase, length)
		}
	}
}

func TestCamelotWheel(t *testing.T) {
	for key, want := range map[string]string{"A minor": "8A", "C major": "8B", "F# minor": "11A", "Bb major": "6B", "Db": "3B",
		"G#m": "1A", "Ebm": "2A", "E major": "12B", "d minor": "7A", "": "", "H major": ""} {
		if got := CamelotOf(key); got != want {
			t.Errorf("CamelotOf(%q) = %q, want %q", key, got, want)
		}
	}
	mixes := []struct {
		a, b string
		ok   bool
	}{
		{"8A", "8A", true}, {"8A", "8B", true}, {"8A", "9A", true}, {"8A", "7A", true}, {"12A", "1A", true}, {"1B", "12B", true},
		{"8A", "10A", false}, {"8A", "9B", false}, {"8A", "2A", false}, {"8A", "", false}, {"", "", false},
	}
	for _, m := range mixes {
		if got := Compatible(m.a, m.b); got != m.ok {
			t.Errorf("Compatible(%s, %s) = %v, want %v", m.a, m.b, got, m.ok)
		}
	}
	// A minor up a semitone is Bb minor; down a semitone is Ab minor; an octave is home again.
	for _, c := range []struct {
		from      string
		semitones int
		want      string
	}{{"8A", 1, "3A"}, {"8A", -1, "1A"}, {"8B", 12, "8B"}, {"8A", 0, "8A"}, {"", 1, ""}} {
		if got := Transpose(c.from, c.semitones); got != c.want {
			t.Errorf("Transpose(%s, %d) = %q, want %q", c.from, c.semitones, got, c.want)
		}
	}
}
