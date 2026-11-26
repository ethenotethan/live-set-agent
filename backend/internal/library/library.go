// Package library is the shared collection of tracks: audio files on disk, and a row per track with
// its measured tempo and tags. Playing from it costs nothing, so the server looks here before it asks
// a music provider for anything new.
package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/blob"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
	"github.com/ethenotethan/live-set-agent/backend/internal/tempo"
)

type Track struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Style     string    `json:"style"`
	Goal      string    `json:"goal"`
	Key       string    `json:"key"`
	Lyrics    string    `json:"lyrics"`
	AskedBPM  *float64  `json:"asked_bpm"`
	BPM       *float64  `json:"bpm"`
	FirstBeat *float64  `json:"first_beat"`
	Duration  *float64  `json:"duration"`
	Source    string    `json:"source"`
	File      string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

const columns = `id::text, title, style, goal, key, lyrics, asked_bpm, bpm, first_beat, duration, source, file, created_at`

func scan(row pgx.Row) (Track, error) {
	var t Track
	err := row.Scan(&t.ID, &t.Title, &t.Style, &t.Goal, &t.Key, &t.Lyrics, &t.AskedBPM, &t.BPM, &t.FirstBeat, &t.Duration, &t.Source, &t.File, &t.CreatedAt)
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
	// The analysis reads a file, so the audio rests in a temporary one for as long as that takes.
	scratch, err := os.CreateTemp("", "track-*."+extension)
	if err != nil {
		return "", nil, err
	}
	defer os.Remove(scratch.Name())
	_, err = scratch.Write(audio)
	if closeErr := scratch.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", nil, err
	}
	// A track that cannot be measured still plays; it just is not beat-matched.
	if result, err := tempo.File(scratch.Name(), askedBPM); err == nil {
		measured = &result
	}
	return file, measured, l.store.Put(ctx, file, audio, contentTypes[extension])
}

func Insert(ctx context.Context, tx pgx.Tx, n Draft, file string, measured *tempo.Result) (Track, error) {
	var asked, bpm, first, duration *float64
	if n.AskedBPM > 0 {
		asked = &n.AskedBPM
	}
	if measured != nil {
		bpm, first, duration = &measured.BPM, &measured.FirstBeat, &measured.Duration
	}
	return scan(tx.QueryRow(ctx, `
		insert into tracks (created_by, title, style, goal, key, lyrics, asked_bpm, bpm, first_beat, duration, source, file)
		values (app_user_id(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) returning `+columns,
		n.Title, n.Style, n.Goal, n.Key, n.Lyrics, asked, bpm, first, duration, n.Source, file))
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

// Pick chooses the next track for a set from what the library already holds: one this set has not
// played, close to the wanted tempo, preferring tracks made for the same goal. It returns nil when
// nothing fits, which is the cue to generate.
//
// nudge is the listener's own correction, in tempo steps: above 0 for more energy, below 0 for less.
// Tracks the listener marked "not for me" in any set are never offered to them again.
func Pick(ctx context.Context, tx pgx.Tx, setID, goal string, playing float64, nudge int) (*Track, error) {
	wanted := Wanted(goal, playing)
	if wanted > 0 {
		wanted += float64(nudge) * Step
	}
	track, err := scan(tx.QueryRow(ctx, `
		select `+columns+` from tracks t
		where not exists (select from plays p where p.set_id = $1::uuid and p.track_id = t.id)
		  and not exists (select from plays d where d.track_id = t.id and d.feedback = -1)
		  and ($2::float8 = 0 or abs(t.bpm - $2::float8) <= $3::float8)
		order by (t.goal = $4::text and $4::text <> '') desc,
		         case when $2::float8 = 0 then 0 else abs(t.bpm - $2::float8) end, t.created_at desc
		limit 1`, setID, wanted, Reach, goal))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &track, nil
}
