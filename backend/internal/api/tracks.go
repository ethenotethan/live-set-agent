package api

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
)

// Backfill measures the key, bars and phrases of tracks stored before those were measured, so the
// mixer can treat old tracks like new ones. It runs in the background when a server starts.
// It works as the table owner: it is maintenance on the shared library, on nobody's behalf.
func (s *Server) Backfill(ctx context.Context) {
	// Every server runs this as it starts, and one is enough: whichever gets the lock does the work,
	// and the rest leave it. The lock belongs to the connection, so it is let go if this server dies.
	conn, err := s.DB.Pool.Acquire(ctx)
	if err != nil {
		log.Printf("backfill: %v", err)
		return
	}
	defer conn.Release()
	var mine bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtext('live-set-agent.backfill'))`).Scan(&mine); err != nil || !mine {
		return
	}
	defer conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock(hashtext('live-set-agent.backfill'))`)
	rows, err := s.DB.Pool.Query(ctx, `select id::text, file, coalesce(asked_bpm, 0) from tracks where downbeat is null order by created_at limit 500`)
	if err != nil {
		log.Printf("backfill: %v", err)
		return
	}
	type stored struct {
		id, file string
		asked    float64
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var one stored
		err := row.Scan(&one.id, &one.file, &one.asked)
		return one, err
	})
	if err != nil {
		log.Printf("backfill: %v", err)
		return
	}
	done := 0
	for _, track := range waiting {
		if ctx.Err() != nil {
			return
		}
		measured, err := s.Library.Remeasure(ctx, track.file, track.asked)
		if err != nil {
			log.Printf("backfill %s: %v", track.id, err)
			continue
		}
		if _, err := s.DB.Pool.Exec(ctx, `update tracks set bpm = $2, first_beat = $3, duration = $4, camelot = $5, downbeat = $6, phrase = $7,
			key = case when $8 <> '' then $8 else key end where id = $1::uuid`,
			track.id, measured.BPM, measured.FirstBeat, measured.Duration, measured.Camelot, measured.Downbeat, measured.Phrase, measured.Key); err != nil {
			log.Printf("backfill %s: %v", track.id, err)
			continue
		}
		done++
	}
	if len(waiting) > 0 {
		log.Printf("backfill: measured key, bars and phrases for %d of %d older tracks", done, len(waiting))
	}
}

func (s *Server) tracks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var list []library.Track
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		var err error
		list, err = library.List(ctx, tx)
		return err
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	if list == nil {
		list = []library.Track{}
	}
	reply(w, http.StatusOK, map[string]any{"tracks": list})
}

// audio streams a track's file. The library is shared, so any signed-in user may listen.
func (s *Server) audio(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var track library.Track
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		var err error
		track, err = library.Get(ctx, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		fail(w, http.StatusNotFound, "That track does not exist.")
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	s.Library.Serve(w, r, track)
}

// upload adds an audio file to the library. It is open only while the dev login is on: a hosted
// service needs to decide who may add to a library everyone hears.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.Cfg.DevLogin {
		fail(w, http.StatusForbidden, "Uploads are off on this server.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 80<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		fail(w, http.StatusBadRequest, "Send the audio as a form file named \"file\", up to 80 MB.")
		return
	}
	defer file.Close()
	audio, err := io.ReadAll(file)
	if err != nil {
		fail(w, http.StatusBadRequest, "The upload was cut short.")
		return
	}
	asked, _ := strconv.ParseFloat(r.FormValue("bpm"), 64)
	stored, measured, err := s.Library.Store(ctx, audio, filepath.Ext(header.Filename), asked)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	goal := r.FormValue("goal")
	if _, preset := reflect.Goals[goal]; !preset {
		goal = ""
	}
	title := clip(r.FormValue("title"), 200)
	if title == "" {
		title = clip(strings.TrimSuffix(filepath.Base(header.Filename), filepath.Ext(header.Filename)), 200)
	}
	draft := library.Draft{Title: title, Style: clip(r.FormValue("style"), 500), Goal: goal, Key: clip(r.FormValue("key"), 40),
		Source: "upload", AskedBPM: asked, Energy: r.FormValue("energy"), Mood: clip(r.FormValue("mood"), 80),
		Genre: clip(r.FormValue("genre"), 60)}
	if vocals := r.FormValue("instrumental"); vocals == "true" || vocals == "false" { // anything else leaves it unknown
		instrumental := vocals == "true"
		draft.Instrumental = &instrumental
	}
	var track library.Track
	err = s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		var err error
		track, err = library.Insert(ctx, tx, draft, stored, measured)
		return err
	})
	if err != nil {
		broken(w, r, errors.Join(errors.New("insert track"), err))
		return
	}
	reply(w, http.StatusCreated, track)
}
