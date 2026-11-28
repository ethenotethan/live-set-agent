// Package tempo measures a track's tempo and where its beats fall, which is what lets the mixer line
// two tracks up. Generators treat the tempo in a request as a suggestion, so the number asked for is
// only a hint here; the answer comes from the audio.
package tempo

import (
	"encoding/binary"
	"errors"
	"math"
	"math/cmplx"
	"os/exec"
)

const (
	rate    = 11025 // analysis sample rate
	hop     = 64    // samples between frames
	window  = 512   // samples per frame
	lowBins = 9     // the bins under about 170 Hz, where a kick drum lives
	fps     = float64(rate) / hop
)

type Result struct {
	BPM       float64 `json:"bpm"`
	FirstBeat float64 `json:"first_beat"` // seconds from the start to the first beat of the grid
	Duration  float64 `json:"duration"`
	Key       string  `json:"key"`      // for example "A minor"; "" when the track is not pitched enough to tell
	Camelot   string  `json:"camelot"`  // the same key on the Camelot wheel, for example "8A"
	Downbeat  float64 `json:"downbeat"` // seconds to the first beat of the first full bar
	Phrase    float64 `json:"phrase"`   // seconds to the start of the first eight-bar phrase
}

// File decodes an audio file with ffmpeg and analyses it. hint is the tempo that was asked for, or 0.
func File(path string, hint float64) (Result, error) {
	raw, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-ac", "1", "-ar", "11025", "-f", "f32le", "-").Output()
	if err != nil {
		return Result{}, errors.New("ffmpeg could not decode the file")
	}
	samples := make([]float32, len(raw)/4)
	for i := range samples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return Analyse(samples, hint)
}

// Analyse measures mono samples at 11025 Hz.
func Analyse(samples []float32, hint float64) (Result, error) {
	if len(samples) < rate*8 {
		return Result{}, errors.New("under 8 seconds of audio")
	}
	every, bass := onsetEnvelopes(samples)
	duration := float64(len(samples)) / rate

	// A grid at half or double the tempo fits the same drum hits, so lean towards the tempo that was
	// asked for, or towards 120 when nothing was.
	centre, width := 120.0, 0.6
	if hint > 0 {
		centre, width = hint, 0.25
	}
	// Three passes, each over a longer stretch with a finer grid: a tempo that is a little off drifts
	// away from the beats over a whole track, so the wide search has to look at a short stretch.
	short := middle(every, 30, 9)
	bpm, best := 0.0, -1.0
	for candidate := 70.0; candidate <= 180.0; candidate += 0.25 {
		height, _ := comb(short, candidate)
		score := height * math.Exp(-0.5*math.Pow(math.Log2(candidate/centre)/width, 2))
		if score > best {
			bpm, best = candidate, score
		}
	}
	for _, pass := range []struct {
		seconds, reach, step float64
		blur                 int
	}{{90, 0.4, 0.05, 5}, {duration, 0.08, 0.01, 3}} {
		stretch := middle(every, pass.seconds, pass.blur)
		from, top := bpm-pass.reach, -1.0
		for candidate := from; candidate <= from+2*pass.reach+pass.step/2; candidate += pass.step {
			if height, _ := comb(stretch, candidate); height > top {
				bpm, top = candidate, height
			}
		}
	}
	kicks := bass
	if sum(bass) == 0 {
		kicks = every
	}
	_, offset := comb(blur(kicks, 3), bpm)
	beat := 60 / bpm
	first := math.Mod((offset*hop+window/2)/rate, beat) // a frame's rise is heard about half a window in
	result := Result{BPM: round(bpm, 2), FirstBeat: round(first, 3), Duration: round(duration, 2)}
	heard := frames(samples)
	result.Key, result.Camelot = key(heard)
	result.Downbeat, result.Phrase = structure(heard, result.BPM, result.FirstBeat, duration)
	return result, nil
}

// onsetEnvelopes says how sharply the sound gets louder, frame by frame, so drum hits stand out as
// peaks: once over every frequency (for tempo) and once for the bass alone (kicks, for the beat).
func onsetEnvelopes(samples []float32) (every, bass []float64) {
	frames := (len(samples)-window)/hop + 1
	every, bass = make([]float64, frames), make([]float64, frames)
	hann := make([]float64, window)
	for i := range hann {
		hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/(window-1))
	}
	bins := window/2 + 1
	before, loud := make([]float64, bins), make([]float64, bins)
	buffer := make([]complex128, window)
	for f := 0; f < frames; f++ {
		for i := 0; i < window; i++ {
			buffer[i] = complex(float64(samples[f*hop+i])*hann[i], 0)
		}
		fft(buffer)
		for b := 0; b < bins; b++ {
			loud[b] = math.Log1p(10 * cmplx.Abs(buffer[b]))
			if f > 0 && loud[b] > before[b] {
				every[f] += loud[b] - before[b]
				if b >= 1 && b < lowBins {
					bass[f] += loud[b] - before[b]
				}
			}
		}
		before, loud = loud, before
	}
	return peaks(every), peaks(bass)
}

// peaks keeps what stands above the average of the surrounding second.
func peaks(envelope []float64) []float64 {
	span := rate / hop // one second of frames
	prefix := make([]float64, len(envelope)+1)
	for i, v := range envelope {
		prefix[i+1] = prefix[i] + v
	}
	out := make([]float64, len(envelope))
	for i := range envelope {
		from, to := max(0, i-span/2), min(len(envelope), i+span/2)
		if v := envelope[i] - (prefix[to]-prefix[from])/float64(span); v > 0 {
			out[i] = v
		}
	}
	return out
}

// middle returns the middle stretch of an envelope, blurred so a grid that is slightly off still lands on the peaks.
func middle(envelope []float64, seconds float64, width int) []float64 {
	half, centre := int(seconds*fps/2), len(envelope)/2
	return blur(envelope[max(0, centre-half):min(len(envelope), centre+half)], width)
}

func blur(envelope []float64, width int) []float64 {
	kernel := make([]float64, width)
	for i := range kernel {
		kernel[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i+1)/float64(width+1))
	}
	out := make([]float64, len(envelope))
	for i := range envelope {
		for k, weight := range kernel {
			if j := i + k - width/2; j >= 0 && j < len(envelope) {
				out[i] += envelope[j] * weight
			}
		}
	}
	return out
}

// comb says how well a beat grid at this tempo sits on the peaks: the average peak height on the
// beats, and the grid offset (in frames) that gives it.
func comb(envelope []float64, bpm float64) (height, offset float64) {
	period := fps * 60 / bpm
	beats := int((float64(len(envelope)-1) - period) / period)
	if beats < 1 {
		return 0, 0
	}
	height = -1
	for start := 0.0; start < period; start++ {
		total := 0.0
		for k := 0; k < beats; k++ {
			total += envelope[int(math.RoundToEven(start+float64(k)*period))]
		}
		if mean := total / float64(beats); mean > height {
			height, offset = mean, start
		}
	}
	return height, offset
}

// fft is an in-place radix-2 transform; len(x) must be a power of two.
func fft(x []complex128) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		step := cmplx.Rect(1, -2*math.Pi/float64(size))
		for start := 0; start < n; start += size {
			w := complex(1, 0)
			for k := 0; k < size/2; k++ {
				a, b := x[start+k], x[start+k+size/2]*w
				x[start+k], x[start+k+size/2] = a+b, a-b
				w *= step
			}
		}
	}
}

func sum(values []float64) (total float64) {
	for _, v := range values {
		total += v
	}
	return total
}

func round(v float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(v*scale) / scale
}
