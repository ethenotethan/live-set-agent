package tempo

import (
	"math"
	"math/cmplx"
	"strings"
)

// What a DJ needs to know about a track beyond its tempo: its key, so that two tracks playing at
// once do not clash; where its bars begin, so that they line up; and where its phrases begin, so that
// a mix starts when the music itself turns a corner.

const (
	chromaWindow = 4096 // samples per frame: fine enough to tell neighbouring notes apart in the bass
	chromaHop    = 1024
)

var noteNames = []string{"C", "Db", "D", "Eb", "E", "F", "F#", "G", "Ab", "A", "Bb", "B"}

// How strongly each note of the scale is heard in a major and in a minor key, tonic first
// (Krumhansl and Kessler's probe-tone profiles). A track's key is the one whose profile its notes fit best.
var (
	majorProfile = [12]float64{6.35, 2.23, 3.48, 2.33, 4.38, 4.09, 2.52, 5.19, 2.39, 3.66, 2.29, 2.88}
	minorProfile = [12]float64{6.33, 2.68, 3.52, 5.38, 2.60, 3.53, 2.54, 4.75, 3.98, 2.69, 3.34, 3.17}
)

// Camelot gives a key its position on the Camelot wheel, the notation DJs use for harmonic mixing:
// a number from 1 to 12 around the circle of fifths, and A for minor or B for major. Keys that sit
// next to each other on the wheel share all but one of their notes.
func Camelot(tonic int, minor bool) string {
	offset, letter := 8, "B"
	if minor {
		offset, letter = 5, "A"
	}
	number := (7*tonic + offset) % 12
	if number == 0 {
		number = 12
	}
	return itoa(number) + letter
}

func itoa(n int) string {
	if n >= 10 {
		return string(rune('0'+n/10)) + string(rune('0'+n%10))
	}
	return string(rune('0' + n))
}

// CamelotOf reads a key written out in words ("A minor", "F# major", "Bbm") and returns its Camelot
// code, or "" when it cannot be read.
func CamelotOf(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	lower := strings.ToLower(key)
	minor := strings.Contains(lower, "min") || (strings.HasSuffix(lower, "m") && !strings.HasSuffix(lower, "maj"))
	name := strings.ToUpper(key[:1])
	if len(key) > 1 && (key[1] == '#' || key[1] == 'b') {
		name += key[1:2]
	}
	flats := map[string]string{"C#": "Db", "D#": "Eb", "G#": "Ab", "A#": "Bb", "Gb": "F#", "Cb": "B", "Fb": "E", "E#": "F", "B#": "C"}
	if same, ok := flats[name]; ok {
		name = same
	}
	for tonic, note := range noteNames {
		if note == name {
			return Camelot(tonic, minor)
		}
	}
	return ""
}

// Compatible reports whether two keys mix without clashing: the same key, its relative major or
// minor (same number, other letter), or one step either way round the wheel (a fifth up or down).
func Compatible(a, b string) bool {
	an, al, aok := parseCamelot(a)
	bn, bl, bok := parseCamelot(b)
	if !aok || !bok {
		return false
	}
	if an == bn {
		return true // the same key, or its relative
	}
	step := (an - bn + 12) % 12
	return al == bl && (step == 1 || step == 11)
}

// Transpose moves a Camelot key by whole semitones, which is what speeding a record up or slowing
// it down does to its pitch. One semitone up is seven steps round the wheel.
func Transpose(code string, semitones int) string {
	number, letter, ok := parseCamelot(code)
	if !ok {
		return ""
	}
	number = ((number-1+7*semitones)%12+12)%12 + 1
	return itoa(number) + string(letter)
}

func parseCamelot(code string) (number int, letter byte, ok bool) {
	if len(code) < 2 {
		return 0, 0, false
	}
	letter = code[len(code)-1]
	for _, digit := range code[:len(code)-1] {
		if digit < '0' || digit > '9' {
			return 0, 0, false
		}
		number = number*10 + int(digit-'0')
	}
	return number, letter, number >= 1 && number <= 12 && (letter == 'A' || letter == 'B')
}

// frame is one slice of the track: how much of each of the twelve notes it holds, and how loud it
// is in the bass, the middle and the top.
type frame struct {
	chroma [12]float64
	bands  [3]float64
}

// frames cuts the track into overlapping slices and measures each.
func frames(samples []float32) []frame {
	count := (len(samples)-chromaWindow)/chromaHop + 1
	if count < 1 {
		return nil
	}
	hann := make([]float64, chromaWindow)
	for i := range hann {
		hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/(chromaWindow-1))
	}
	// Which note each frequency bin belongs to, between the lowest bass note and the top of the melody range.
	bins := chromaWindow/2 + 1
	note := make([]int, bins)
	for bin := range note {
		note[bin] = -1
		if hz := float64(bin) * rate / chromaWindow; hz >= 55 && hz <= 2000 {
			note[bin] = ((int(math.Round(12*math.Log2(hz/440)))+9)%12 + 12) % 12 // A is nine semitones above C
		}
	}
	out := make([]frame, count)
	buffer := make([]complex128, chromaWindow)
	for f := range out {
		for i := 0; i < chromaWindow; i++ {
			buffer[i] = complex(float64(samples[f*chromaHop+i])*hann[i], 0)
		}
		fft(buffer)
		for bin := 1; bin < bins; bin++ {
			magnitude := cmplx.Abs(buffer[bin])
			if note[bin] >= 0 {
				out[f].chroma[note[bin]] += magnitude
			}
			hz := float64(bin) * rate / chromaWindow
			band := 1
			if hz < 200 {
				band = 0
			} else if hz > 2000 {
				band = 2
			}
			out[f].bands[band] += magnitude * magnitude
		}
	}
	return out
}

// key finds the key whose profile best fits the notes heard across the whole track.
func key(all []frame) (name, camelot string) {
	var total [12]float64
	for _, f := range all {
		sum := 0.0
		for _, v := range f.chroma {
			sum += v
		}
		if sum == 0 {
			continue
		}
		for i, v := range f.chroma { // each frame counts the same, so a loud section does not decide the key alone
			total[i] += v / sum
		}
	}
	best, bestTonic, bestMinor := -2.0, 0, false
	for tonic := 0; tonic < 12; tonic++ {
		for _, minor := range []bool{false, true} {
			profile := majorProfile
			if minor {
				profile = minorProfile
			}
			var rotated [12]float64
			for i := range rotated {
				rotated[i] = total[(i+tonic)%12]
			}
			if fit := correlation(rotated[:], profile[:]); fit > best {
				best, bestTonic, bestMinor = fit, tonic, minor
			}
		}
	}
	if best <= 0 {
		return "", "" // nothing pitched enough to call
	}
	mode := " major"
	if bestMinor {
		mode = " minor"
	}
	return noteNames[bestTonic] + mode, Camelot(bestTonic, bestMinor)
}

func correlation(a, b []float64) float64 {
	var meanA, meanB float64
	for i := range a {
		meanA += a[i] / float64(len(a))
		meanB += b[i] / float64(len(b))
	}
	var top, sumA, sumB float64
	for i := range a {
		top += (a[i] - meanA) * (b[i] - meanB)
		sumA += (a[i] - meanA) * (a[i] - meanA)
		sumB += (b[i] - meanB) * (b[i] - meanB)
	}
	if sumA == 0 || sumB == 0 {
		return 0
	}
	return top / math.Sqrt(sumA*sumB)
}

// structure finds where bars and phrases begin, given the beat grid.
//
// The first beat of a bar is where the harmony moves: chords and bass notes change on the "one" far
// more often than on any other beat. So the beats are sorted into four groups by their place in the
// bar, and the group where the notes change most from the beat before is taken as the downbeat.
//
// Phrases are found the same way one level up. Dance and pop music is built in blocks of eight bars,
// and something changes where a block begins: drums come in, a part drops out, a section starts. The
// bars are sorted into eight groups, and the group where the sound changes most from the bar before
// marks the start of a phrase.
//
// Both return a time in seconds from the start of the track. Four beats to the bar is assumed.
func structure(all []frame, bpm, firstBeat, duration float64) (downbeat, phrase float64) {
	beat := 60 / bpm
	perSecond := float64(rate) / chromaHop
	// What each beat holds: its notes, and its loudness in three bands.
	count := int((duration - firstBeat) / beat)
	if count < 16 {
		return firstBeat, firstBeat
	}
	beats := make([]frame, count)
	for i := range beats {
		from := int((firstBeat + float64(i)*beat) * perSecond)
		to := int((firstBeat + float64(i+1)*beat) * perSecond)
		for f := from; f < to && f < len(all); f++ {
			for n, v := range all[f].chroma {
				beats[i].chroma[n] += v
			}
			for b, v := range all[f].bands {
				beats[i].bands[b] += v
			}
		}
	}

	var moved [4]float64
	var seen [4]int
	for i := 1; i < count; i++ {
		moved[i%4] += 1 - cosine(beats[i].chroma[:], beats[i-1].chroma[:])
		seen[i%4]++
	}
	one := 0
	for place := range moved {
		if moved[place]/float64(max(1, seen[place])) > moved[one]/float64(max(1, seen[one])) {
			one = place
		}
	}
	downbeat = firstBeat + float64(one)*beat

	// The same question for bars: where does the sound change most from the bar before?
	bars := (count - one) / 4
	if bars < 16 {
		return round(downbeat, 3), round(downbeat, 3)
	}
	whole := make([]frame, bars)
	for b := range whole {
		for i := one + b*4; i < one+b*4+4; i++ {
			for n, v := range beats[i].chroma {
				whole[b].chroma[n] += v
			}
			for band, v := range beats[i].bands {
				whole[b].bands[band] += v
			}
		}
	}
	var turned [8]float64
	var counted [8]int
	for b := 1; b < bars; b++ {
		change := 1 - cosine(whole[b].chroma[:], whole[b-1].chroma[:])
		for band := range whole[b].bands { // a part entering or leaving shows as a jump in one band's loudness
			change += math.Abs(math.Log((whole[b].bands[band] + 1e-9) / (whole[b-1].bands[band] + 1e-9)))
		}
		turned[b%8] += change
		counted[b%8]++
	}
	first := 0
	for place := range turned {
		if turned[place]/float64(max(1, counted[place])) > turned[first]/float64(max(1, counted[first])) {
			first = place
		}
	}
	return round(downbeat, 3), round(downbeat+float64(first)*4*beat, 3)
}

func cosine(a, b []float64) float64 {
	var dot, sumA, sumB float64
	for i := range a {
		dot += a[i] * b[i]
		sumA += a[i] * a[i]
		sumB += b[i] * b[i]
	}
	if sumA == 0 || sumB == 0 {
		return 1 // silence is not a change
	}
	return dot / math.Sqrt(sumA*sumB)
}
