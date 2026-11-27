package api

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
)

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
