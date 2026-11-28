// Package library is the shared collection of tracks: audio files on disk, and a row per track with
// its measured tempo and tags. Playing from it costs nothing, so the server looks here before it asks
// a music provider for anything new.
package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/blob"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
	"github.com/ethenotethan/live-set-agent/backend/internal/tempo"
)

type Track struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Style        string    `json:"style"`
	Goal         string    `json:"goal"`
	Key          string    `json:"key"`
	Lyrics       string    `json:"lyrics"`
	AskedBPM     *float64  `json:"asked_bpm"`
	BPM          *float64  `json:"bpm"`
	FirstBeat    *float64  `json:"first_beat"`
	Duration     *float64  `json:"duration"`
	Source       string    `json:"source"`
	Energy       string    `json:"energy"`       // low, medium, high, or "" when not known
	Mood         string    `json:"mood"`         // a few words
	Instrumental *bool     `json:"instrumental"` // null when it is not known whether there is singing
	Genre        string    `json:"genre"`        // a word or two
	Personal     bool      `json:"personal"`     // made about one listener's own moment, and only ever played to them
	Camelot      string    `json:"camelot"`      // the measured key on the Camelot wheel, or ""
	Downbeat     *float64  `json:"downbeat"`     // seconds to the first beat of the first full bar
	Phrase       *float64  `json:"phrase"`       // seconds to the start of the first eight-bar phrase
	File         string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

const columns = `id::text, title, style, goal, key, lyrics, asked_bpm, bpm, first_beat, duration, source, energy, mood, instrumental, genre, private_to is not null, camelot, downbeat, phrase, file, created_at`

func scan(row pgx.Row) (Track, error) {
	var t Track
	err := row.Scan(&t.ID, &t.Title, &t.Style, &t.Goal, &t.Key, &t.Lyrics, &t.AskedBPM, &t.BPM, &t.FirstBeat, &t.Duration, &t.Source, &t.Energy, &t.Mood, &t.Instrumental, &t.Genre, &t.Personal, &t.Camelot, &t.Downbeat, &t.Phrase, &t.File, &t.CreatedAt)
	return t, err
}

var extensions = map[string]bool{"mp3": true, "wav": true, "m4a": true, "flac": true, "aiff": true, "aif": true}

var contentTypes = map[string]string{"mp3": "audio/mpeg", "wav": "audio/wav", "m4a": "audio/mp4", "flac": "audio/flac", "aiff": "audio/aiff", "aif": "audio/aiff"}

type Library struct{ store blob.Store }

func New(store blob.Store) *Library { return &Library{store: store} }

// Serve streams a track's audio. File names are generated here, never taken from a request.
func (l *Library) Serve(w http.ResponseWriter, r *http.Request, t Track) { l.store.Serve(w, r, t.File) }

// Draft is a track about to join the library.
type Draft struct {
	Title, Style, Goal, Key, Lyrics, Source string
	AskedBPM                                float64
	Energy, Mood, Genre                     string
	Instrumental                            *bool // nil when not known
	Private                                 bool  // only the listener who had it made may ever be played it
}

// Store measures the audio and puts it in storage. It is slow (a decode, an analysis and an upload),
// so it runs outside any transaction; Insert then records the result.
func (l *Library) Store(ctx context.Context, audio []byte, extension string, askedBPM float64) (file string, measured *tempo.Result, err error) {
	extension = strings.ToLower(strings.TrimPrefix(extension, "."))
	if !extensions[extension] {
		return "", nil, errors.New("that is not an audio format the library takes (mp3, wav, m4a, flac, aiff)")
	}
	name := make([]byte, 16)
	if _, err := rand.Read(name); err != nil {
		return "", nil, err
	}
	file = hex.EncodeToString(name) + "." + extension
	// A track that cannot be measured still plays; it just is not beat-matched.
	if result, err := measure(audio, extension, askedBPM); err == nil {
		measured = &result
	}
	return file, measured, l.store.Put(ctx, file, audio, contentTypes[extension])
}

// measure analyses audio held in memory. The analysis reads a file, so the audio rests in a temporary
// one for as long as that takes.
func measure(audio []byte, extension string, askedBPM float64) (tempo.Result, error) {
	scratch, err := os.CreateTemp("", "track-*."+extension)
	if err != nil {
		return tempo.Result{}, err
	}
	defer os.Remove(scratch.Name())
	_, err = scratch.Write(audio)
	if closeErr := scratch.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return tempo.Result{}, err
	}
	return tempo.File(scratch.Name(), askedBPM)
}

// Remeasure analyses a track that is already stored, for tracks added before an analysis existed.
func (l *Library) Remeasure(ctx context.Context, file string, askedBPM float64) (tempo.Result, error) {
	audio, err := l.store.Get(ctx, file)
	if err != nil {
		return tempo.Result{}, err
	}
	return measure(audio, strings.TrimPrefix(filepath.Ext(file), "."), askedBPM)
}

func Insert(ctx context.Context, tx pgx.Tx, n Draft, file string, measured *tempo.Result) (Track, error) {
	var asked, bpm, first, duration *float64
	if n.AskedBPM > 0 {
		asked = &n.AskedBPM
	}
	var downbeat, phrase *float64
	camelot := ""
	if measured != nil {
		bpm, first, duration = &measured.BPM, &measured.FirstBeat, &measured.Duration
		downbeat, phrase, camelot = &measured.Downbeat, &measured.Phrase, measured.Camelot
		if measured.Key != "" {
			n.Key = measured.Key // the key that was heard, not the one that was asked for
		}
	}
	return scan(tx.QueryRow(ctx, `
		insert into tracks (created_by, title, style, goal, key, lyrics, asked_bpm, bpm, first_beat, duration, source, file, energy, mood, instrumental, genre, private_to, camelot, downbeat, phrase)
		values (app_user_id(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, case when $16 then app_user_id() end, $17, $18, $19) returning `+columns,
		n.Title, n.Style, n.Goal, n.Key, n.Lyrics, asked, bpm, first, duration, n.Source, file, Energy(n.Energy), n.Mood, n.Instrumental, n.Genre, n.Private, camelot, downbeat, phrase))
}

func List(ctx context.Context, tx pgx.Tx) ([]Track, error) {
	rows, err := tx.Query(ctx, `select `+columns+` from tracks order by created_at desc limit 500`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Track, error) { return scan(row) })
}

func Get(ctx context.Context, tx pgx.Tx, id string) (Track, error) {
	return scan(tx.QueryRow(ctx, `select `+columns+` from tracks where id = $1::uuid`, id))
}

// Step is how far the tempo moves towards a goal from one track to the next, and Reach how far from
// the wanted tempo a track may be and still count as fitting.
const (
	Step  = 6.0
	Reach = 8.0
)

// Wanted is the tempo the next track should have: one step from what is playing towards the goal's
// range, or the middle of that range when nothing is playing. Zero means any tempo will do.
func Wanted(goal string, playing float64) float64 {
	heading, steering := reflect.TempoRange[goal]
	switch {
	case !steering:
		return playing
	case playing == 0:
		return (heading[0] + heading[1]) / 2
	case playing < heading[0]:
		return min(playing+Step, heading[1])
	case playing > heading[1]:
		return max(playing-Step, heading[0])
	}
	return playing
}

// Want is what the next track should be like.
type Want struct {
	Goal         string  // the set's goal: a preset name, a sentence, or ""
	Playing      float64 // tempo of what is playing now, or 0
	Nudge        int     // the listener's own correction: above 0 for more energy, below 0 for less
	Instrumental bool    // the listener asked for no singing
	Energy       string  // what the last check-in asked the next track to be: low, medium, high or ""
	Mood         string  // and its mood, in a few words
	Genre        string  // the kind of music the listener asked for, in their words; "" leaves it open
	Camelot      string  // the key of what is playing now, on the Camelot wheel; "" when not known
}

var energyLevel = map[string]int{"low": 0, "medium": 1, "high": 2}

// energy is the level the listener should get: what the check-in asked for, moved one level by a nudge.
func (w Want) energy() (level int, known bool) {
	level, known = energyLevel[w.Energy]
	if !known {
		return 0, false
	}
	switch {
	case w.Nudge > 0:
		level++
	case w.Nudge < 0:
		level--
	}
	return max(0, min(2, level)), true
}

// fits says whether a track may be offered at all. Tempo, plays and dislikes are settled by the
// query; these are the rest. A track is ruled out for having vocals when the listener asked for
// none, or for being at the opposite end of the energy scale from what was asked for. A track whose
// vocals or energy are not known is given the benefit of the doubt.
func (w Want) fits(t Track) bool {
	if w.Instrumental && t.Instrumental != nil && !*t.Instrumental {
		return false
	}
	wanted, known := w.energy()
	if have, labelled := energyLevel[t.Energy]; known && labelled && abs(have-wanted) == 2 {
		return false
	}
	// A listener who named a kind of music is not given another kind. A track that says nothing
	// about what it is cannot be judged, so it is let through.
	if kind := t.Genre + " " + t.Style; w.Genre != "" && strings.TrimSpace(kind) != "" && OfKind(w.Genre, kind) == 0 {
		return false
	}
	return true
}

// score ranks the tracks that fit; higher is better. In order of weight: the energy asked for (which
// is also where the listener's own nudge lands, so it counts for most), made for the same goal, a mood
// in common, known to match the vocals choice, and closeness in tempo.
func (w Want) score(t Track, wantedBPM float64) float64 {
	score := 0.0
	if w.Goal != "" && t.Goal == w.Goal {
		score += 2.5
	}
	if wanted, known := w.energy(); known {
		if have, labelled := energyLevel[t.Energy]; labelled {
			score += 4 - 2.5*float64(abs(have-wanted)) // exact 4, one level off 1.5
		} else {
			score += 0.75 // unknown: better than a mismatch, worse than a match
		}
	}
	score += 2 * shared(w.Mood, t.Mood)
	score += 3 * OfKind(w.Genre, t.Genre+" "+t.Style)
	// Harmonic mixing: a track in the same key as the one playing, its relative, or a fifth away will
	// sit with it; any other key will clash while the two overlap.
	if w.Camelot != "" && t.Camelot != "" {
		if tempo.Compatible(w.Camelot, t.Camelot) {
			score += 2
		} else {
			score--
		}
	}
	if t.Instrumental != nil && *t.Instrumental == w.Instrumental {
		score++
	}
	if wantedBPM > 0 && t.BPM != nil {
		score -= 2 * math.Abs(*t.BPM-wantedBPM) / Reach
	}
	return score
}

// shared is the share of the wanted mood's words that the track's mood also has, 0 to 1.
func shared(wanted, have string) float64 {
	words := strings.Fields(strings.ToLower(wanted))
	if len(words) == 0 {
		return 0
	}
	has := map[string]bool{}
	for _, word := range split(have) {
		has[word] = true
	}
	words = split(wanted)
	matches := 0
	for _, word := range words {
		if has[word] {
			matches++
		}
	}
	return float64(matches) / float64(len(words))
}

// OfKind says how much of the kind of music a listener asked for a track is: the share, 0 to 1, of the
// kinds they named (separated by commas) that appear in the track's own description as a whole phrase.
// Whole phrases matter: someone who asks for "hip hop" has not asked for "trip-hop", though the two
// share a word.
func OfKind(asked, description string) float64 {
	have := split(description)
	named, found := 0, 0
	for _, kind := range strings.Split(asked, ",") {
		words := split(kind)
		if len(words) == 0 {
			continue
		}
		named++
		if containsWord(have, strings.Join(words, "")) {
			found++
		}
	}
	if named == 0 {
		return 0
	}
	return float64(found) / float64(named)
}

// containsWord reports whether joined, a phrase with its spaces removed, appears as one whole word or
// as consecutive whole words: "hiphop" is found in ["lo", "fi", "hip", "hop"] and in ["hiphop", "soul"],
// and not in ["trip", "hop"].
func containsWord(words []string, joined string) bool {
	for start := range words {
		run := ""
		for _, word := range words[start:] {
			run += word
			if run == joined {
				return true
			}
			if len(run) >= len(joined) {
				break
			}
		}
	}
	return false
}

// split breaks a label into lower-case words, treating commas, slashes and hyphens as spaces, so
// "Lo-Fi / hip-hop" and "lo fi, hip hop" compare equal.
func split(label string) []string {
	return strings.FieldsFunc(strings.ToLower(label), func(r rune) bool { return r == ' ' || r == ',' || r == '-' || r == '/' || r == '&' })
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Rest is how many other tracks a set plays before one it has already played may come round again.
// Without this a long session would never reuse anything, and would keep paying for new tracks.
const Rest = 10

// Pick chooses the next track for a set from what the library already holds. The query keeps the
// tracks this set has not played in its last Rest plays, that the listener has never marked "not
// for me", and that are close to the wanted tempo. Of those, the ones that fit the listener's choices are ranked, and the
// best is returned. It returns nil when nothing fits, which is the cue to generate.
func Pick(ctx context.Context, tx pgx.Tx, setID string, want Want) (*Track, error) {
	wantedBPM := Wanted(want.Goal, want.Playing)
	if wantedBPM > 0 {
		wantedBPM += float64(want.Nudge) * Step
	}
	rows, err := tx.Query(ctx, `
		select `+columns+` from tracks t
		where t.id not in (select p.track_id from plays p where p.set_id = $1::uuid order by p.started_at desc limit $4)
		  and not exists (select from plays d where d.track_id = t.id and d.feedback = -1)
		  and ($2::float8 = 0 or abs(t.bpm - $2::float8) <= $3::float8)
		order by (select max(p.started_at) from plays p where p.set_id = $1::uuid and p.track_id = t.id) nulls first, t.created_at desc
		limit 500`, setID, wantedBPM, Reach, Rest)
	if err != nil {
		return nil, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Track, error) { return scan(row) })
	if err != nil {
		return nil, err
	}
	return want.Best(candidates, wantedBPM), nil
}

// Best returns the highest-scoring candidate that fits, or nil. Candidates arrive with the ones this
// set has never played first, then the ones it played longest ago, and a tie goes to the earlier one.
func (w Want) Best(candidates []Track, wantedBPM float64) *Track {
	var best *Track
	top := math.Inf(-1)
	for i := range candidates {
		if !w.fits(candidates[i]) {
			continue
		}
		if score := w.score(candidates[i], wantedBPM); score > top {
			best, top = &candidates[i], score
		}
	}
	return best
}

// Energy is a valid energy label, or "" for anything else.
func Energy(label string) string {
	label = strings.ToLower(strings.TrimSpace(label))
	if _, ok := energyLevel[label]; ok {
		return label
	}
	return ""
}
