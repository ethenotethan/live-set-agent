package tempo

import (
	"math"
	"math/rand"
	"testing"
)

// drums makes a crude house loop: a kick on every beat, a hat on the off-beats, and noise.
func drums(bpm, first float64, seconds int) []float32 {
	random := rand.New(rand.NewSource(1))
	samples := make([]float32, rate*seconds)
	beat := 60 / bpm
	for k := 0; first+float64(k)*beat < float64(seconds-1); k++ {
		at := int((first + float64(k)*beat) * rate)
		for i := 0; i < rate/4; i++ { // kick: a falling sine
			t := float64(i) / rate
			samples[at+i] += float32(math.Sin(2*math.Pi*(120*math.Exp(-t*30)+45)*t) * math.Exp(-t*14))
		}
		off := int((first + (float64(k)+0.5)*beat) * rate)
		for i := 0; i < rate/25 && off+i < len(samples); i++ { // hat: a burst of noise
			samples[off+i] += float32(random.NormFloat64() * math.Exp(-float64(i)/rate*90) * 0.25)
		}
	}
	for i := range samples {
		samples[i] += float32(random.NormFloat64() * 0.01)
	}
	return samples
}

func TestAnalyseFindsTempoAndBeat(t *testing.T) {
	cases := []struct{ bpm, first, hint float64 }{
		{97.3, 0.21, 96},
		{120.6, 0.37, 118},
		{127.85, 0.05, 126},
		{124.0, 0.30, 0}, // nothing asked for
	}
	for _, c := range cases {
		got, err := Analyse(drums(c.bpm, c.first, 150), c.hint)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(got.BPM-c.bpm) > 0.05 {
			t.Errorf("tempo: made %v BPM, measured %v", c.bpm, got.BPM)
		}
		beat := 60 / c.bpm
		miss := math.Abs(got.FirstBeat - c.first)
		miss = math.Min(miss, beat-miss) // the grid repeats every beat
		if miss > 0.03 {
			t.Errorf("beat at %v BPM: made %v s, measured %v s", c.bpm, c.first, got.FirstBeat)
		}
		if got.Duration != 150 {
			t.Errorf("duration: got %v", got.Duration)
		}
	}
}

func TestAnalyseRejectsShortAudio(t *testing.T) {
	if _, err := Analyse(make([]float32, rate*3), 0); err == nil {
		t.Error("three seconds of audio should be refused")
	}
}
