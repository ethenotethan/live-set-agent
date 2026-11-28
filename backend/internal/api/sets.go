package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/music"
	"github.com/ethenotethan/live-set-agent/backend/internal/reflect"
)

// A set is one listening session: a goal, a running story, the reflections and the tracks played.
type set struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Goal      string    `json:"goal"`
	Story     string    `json:"story"`
	StartedAt time.Time `json:"started_at"`
}

// job is a track being generated for a set. Generation takes minutes, so the client asks again.
type job struct {
	Title   string
	Started time.Time
	Track   *library.Track
	Err     string
}

func (s *Server) loadSet(ctx context.Context, tx pgx.Tx, where string, args ...any) (set, error) {
	var found set
	var goal, story []byte
	err := tx.QueryRow(ctx, `select id::text, status, goal_enc, story_enc, started_at from sets where `+where, args...).
		Scan(&found.ID, &found.Status, &goal, &story, &found.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return found, errNotFound
	}
	if err != nil {
		return found, err
	}
	if found.Goal, err = s.Box.OpenString("sets.goal", goal); err != nil {
		return found, err
	}
	found.Story, err = s.Box.OpenString("sets.story", story)
	return found, err
}

// reflectionOut is one reflection as the client sees it.
func (s *Server) reflectionOut(id string, sealed []byte, cost float64, tookMS int, used *time.Time, at time.Time) (map[string]any, error) {
	plain, err := s.Box.Open("reflections.body", sealed)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(plain, &body); err != nil {
		return nil, err
	}
	body["id"], body["at"], body["cost_usd"], body["took_s"], body["used"] = id, at, cost, float64(tookMS)/1000, used != nil
	return body, nil
}

func (s *Server) latestReflection(ctx context.Context, tx pgx.Tx, setID string, unusedOnly bool) (map[string]any, error) {
	var id string
	var sealed []byte
	var cost float64
	var took int
	var used *time.Time
	var at time.Time
	query := `select id::text, body_enc, cost_usd::float8, took_ms, used_at, created_at from reflections where set_id = $1::uuid`
	if unusedOnly {
		query += ` and used_at is null`
	}
	err := tx.QueryRow(ctx, query+` order by created_at desc limit 1`, setID).Scan(&id, &sealed, &cost, &took, &used, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.reflectionOut(id, sealed, cost, took, used, at)
}

// currentSet returns the running set with its latest reflection and what it has played, or null.
func (s *Server) currentSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{"set": nil}
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		current, err := s.loadSet(ctx, tx, `status = 'running' order by started_at desc limit 1`)
		if errors.Is(err, errNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		reflection, err := s.latestReflection(ctx, tx, current.ID, false)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select t.id::text, t.title, p.started_at from plays p join tracks t on t.id = p.track_id
			where p.set_id = $1::uuid order by p.started_at desc limit 20`, current.ID)
		if err != nil {
			return err
		}
		plays, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (map[string]any, error) {
			var id, title string
			var at time.Time
			err := row.Scan(&id, &title, &at)
			return map[string]any{"track_id": id, "title": title, "at": at}, err
		})
		if err != nil {
			return err
		}
		var reflections, generated int
		if err := tx.QueryRow(ctx, `select count(*), count(used_at) from reflections where set_id = $1::uuid`, current.ID).Scan(&reflections, &generated); err != nil {
			return err
		}
		out["set"], out["reflection"], out["plays"] = current, reflection, plays
		out["reflections_used"], out["reflections_limit"] = reflections, s.Cfg.ReflectLimit
		out["generated"], out["generate_limit"] = generated, s.Cfg.GenerateLimit
		return nil
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusOK, out)
}

// startSet stops whatever set the user had running and starts a new one.
func (s *Server) startSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Goal string `json:"goal"`
	}
	if !read(w, r, 4<<10, &body) {
		return
	}
	goal, err := s.Box.SealString("sets.goal", clip(body.Goal, 200))
	if err != nil {
		broken(w, r, err)
		return
	}
	var started set
	err = s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		if err := s.subscribed(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update sets set status = 'stopped', ended_at = now() where status = 'running'`); err != nil {
			return err
		}
		var id string
		if err := tx.QueryRow(ctx, `insert into sets (user_id, goal_enc) values (app_user_id(), $1) returning id::text`, goal).Scan(&id); err != nil {
			return err
		}
		started, err = s.loadSet(ctx, tx, `id = $1::uuid`, id)
		return err
	})
	if errors.Is(err, errNotSubscribed) {
		needsSubscription(w)
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusCreated, started)
}

// updateSet changes the goal or stops the set.
func (s *Server) updateSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Goal   *string `json:"goal"`
		Status *string `json:"status"`
	}
	if !read(w, r, 4<<10, &body) {
		return
	}
	if body.Status != nil && *body.Status != "stopped" {
		fail(w, http.StatusBadRequest, "A set can only be stopped; start a new one to run again.")
		return
	}
	var updated set
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		id := r.PathValue("id")
		if body.Goal != nil {
			goal, err := s.Box.SealString("sets.goal", clip(*body.Goal, 200))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update sets set goal_enc = $2 where id = $1::uuid`, id, goal); err != nil {
				return err
			}
		}
		if body.Status != nil {
			if _, err := tx.Exec(ctx, `update sets set status = 'stopped', ended_at = now() where id = $1::uuid and status = 'running'`, id); err != nil {
				return err
			}
		}
		var err error
		updated, err = s.loadSet(ctx, tx, `id = $1::uuid`, id)
		return err
	})
	if errors.Is(err, errNotFound) {
		fail(w, http.StatusNotFound, "That set does not exist.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusOK, updated)
}

// reflect takes a snapshot from the browser (one frame and the tracker's digest), asks the inference
// engine what it sees and what should play next, and stores the answer.
func (s *Server) reflect(w http.ResponseWriter, r *http.Request) {
	ctx, userID, setID := r.Context(), auth.UserID(r.Context()), r.PathValue("id")
	if s.Engine == nil {
		fail(w, http.StatusServiceUnavailable, "No inference engine is configured.")
		return
	}
	var body struct {
		Frame        string `json:"frame"` // base64 JPEG, or empty with the camera off
		Digest       string `json:"digest"`
		People       string `json:"people"`
		Window       int    `json:"window"`
		Instrumental bool   `json:"instrumental"`
		Nudge        int    `json:"nudge"`
		Genre        string `json:"genre"`
		Personal     bool   `json:"personal"`
	}
	if !read(w, r, 3<<20, &body) {
		return
	}
	frame, err := base64.StdEncoding.DecodeString(body.Frame)
	if err != nil || (len(frame) > 0 && !strings.HasPrefix(http.DetectContentType(frame), "image/jpeg")) {
		fail(w, http.StatusBadRequest, "The frame must be a base64 JPEG.")
		return
	}

	s.mu.Lock()
	busy := s.reflecting[setID]
	s.reflecting[setID] = true
	s.mu.Unlock()
	if busy {
		fail(w, http.StatusConflict, "A reflection is already running for this set.")
		return
	}
	defer func() { s.mu.Lock(); delete(s.reflecting, setID); s.mu.Unlock() }()

	snapshot := reflect.Snapshot{Frame: frame, Digest: clip(body.Digest, 6000), People: clip(body.People, 2000),
		Window: body.Window, Instrumental: body.Instrumental, Nudge: clamp(body.Nudge, -2, 2),
		Genre: clip(body.Genre, 80), Personal: body.Personal}
	err = s.DB.WithUser(ctx, userID, func(tx pgx.Tx) error {
		if err := s.subscribed(ctx, tx); err != nil { // a subscription that lapsed mid-set stops the paid work
			return err
		}
		current, err := s.loadSet(ctx, tx, `id = $1::uuid and status = 'running'`, setID)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from reflections where set_id = $1::uuid`, setID).Scan(&count); err != nil {
			return err
		}
		if count >= s.Cfg.ReflectLimit {
			return errLimit
		}
		snapshot.Goal, snapshot.Story = current.Goal, current.Story
		snapshot.Recent, err = s.recentlyHeard(ctx, tx, setID)
		return err
	})
	switch {
	case errors.Is(err, errNotSubscribed):
		needsSubscription(w)
		return
	case errors.Is(err, errNotFound):
		fail(w, http.StatusNotFound, "That set is not running.")
		return
	case errors.Is(err, errLimit):
		fail(w, http.StatusTooManyRequests, fmt.Sprintf("This set has used its %d reflections. Start a new set to continue.", s.Cfg.ReflectLimit))
		return
	case err != nil:
		broken(w, r, err)
		return
	}

	summary, err := s.Engine.Reflect(ctx, snapshot) // the slow part; no transaction is held open across it
	if err != nil {
		log.Printf("reflection for set %s: %v", setID, err)
		fail(w, http.StatusBadGateway, "The inference engine did not return a usable answer. It will be tried again.")
		return
	}
	summary.Body["goal"] = snapshot.Goal
	summary.Body["personal"] = snapshot.Personal // a track made from this check-in is then private to the listener
	summary.Body["asked_genre"] = snapshot.Genre // so a request written before the listener changed their mind is not used after
	plain, _ := json.Marshal(summary.Body)
	sealed, err := s.Box.Seal("reflections.body", plain)
	if err != nil {
		broken(w, r, err)
		return
	}
	story, _ := summary.Body["story"].(string)
	var out map[string]any
	err = s.DB.WithUser(ctx, userID, func(tx pgx.Tx) error {
		var id string
		var at time.Time
		if err := tx.QueryRow(ctx, `insert into reflections (set_id, user_id, body_enc, cost_usd, took_ms)
			values ($1::uuid, app_user_id(), $2, $3, $4) returning id::text, created_at`,
			setID, sealed, summary.CostUSD, summary.Took.Milliseconds()).Scan(&id, &at); err != nil {
			return err
		}
		if story != "" {
			sealedStory, err := s.Box.SealString("sets.story", story)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update sets set story_enc = $2 where id = $1::uuid`, setID, sealedStory); err != nil {
				return err
			}
		}
		var err error
		out, err = s.reflectionOut(id, sealed, summary.CostUSD, int(summary.Took.Milliseconds()), nil, at)
		return err
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusCreated, out)
}

var errLimit = errors.New("limit reached")

// recentlyHeard lists the last tracks this set played, oldest first, so the next one can differ.
func (s *Server) recentlyHeard(ctx context.Context, tx pgx.Tx, setID string) ([]reflect.Heard, error) {
	rows, err := tx.Query(ctx, `select t.title, coalesce(t.bpm, t.asked_bpm, 0), t.key, t.style from plays p
		join tracks t on t.id = p.track_id where p.set_id = $1::uuid order by p.started_at desc limit 4`, setID)
	if err != nil {
		return nil, err
	}
	heard, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reflect.Heard, error) {
		var h reflect.Heard
		err := row.Scan(&h.Title, &h.BPM, &h.Key, &h.Style)
		return h, err
	})
	for i, j := 0, len(heard)-1; i < j; i, j = i+1, j-1 {
		heard[i], heard[j] = heard[j], heard[i]
	}
	return heard, err
}

// next answers "what should play after this?". It looks in the library first, because that costs
// nothing; only when nothing there fits does it ask the music provider to make the track the latest
// reflection asked for. Making one takes minutes, so the answer is then "generating" and the client
// asks again.
func (s *Server) next(w http.ResponseWriter, r *http.Request) {
	ctx, userID, setID := r.Context(), auth.UserID(r.Context()), r.PathValue("id")
	var body struct {
		PlayingBPM   float64 `json:"playing_bpm"`
		Nudge        int     `json:"nudge"`
		Instrumental bool    `json:"instrumental"`
		Genre        string  `json:"genre"`
		Camelot      string  `json:"playing_camelot"` // the key of what is playing now
		Personal     bool    `json:"personal"`        // the listener asked for a song about this moment
	}
	if !read(w, r, 4<<10, &body) {
		return
	}

	s.mu.Lock()
	pending := s.jobs[setID]
	if pending != nil && (pending.Track != nil || pending.Err != "") {
		delete(s.jobs, setID)
	}
	s.mu.Unlock()
	if pending != nil {
		switch {
		case pending.Track != nil:
			reply(w, http.StatusOK, map[string]any{"track": pending.Track, "from": "generated"})
		case pending.Err != "":
			fail(w, http.StatusBadGateway, pending.Err)
		default:
			reply(w, http.StatusAccepted, map[string]any{"status": "generating", "title": pending.Title,
				"for_s": int(time.Since(pending.Started).Seconds())})
		}
		return
	}

	var picked *library.Track
	var request map[string]any
	var goal string
	need := ""
	err := s.DB.WithUser(ctx, userID, func(tx pgx.Tx) error {
		current, err := s.loadSet(ctx, tx, `id = $1::uuid and status = 'running'`, setID)
		if err != nil {
			return err
		}
		goal = current.Goal
		// The last check-in says what the next track should be like, whether or not it gets generated.
		want := library.Want{Goal: goal, Playing: body.PlayingBPM, Nudge: clamp(body.Nudge, -2, 2), Instrumental: body.Instrumental,
			Genre: clip(body.Genre, 80), Camelot: clip(body.Camelot, 3)}
		asked, err := s.latestReflection(ctx, tx, setID, false)
		if err != nil {
			return err
		}
		if asked != nil {
			want.Energy, want.Mood = character(asked)
		}
		// A song about this moment cannot come from the library: it has to be made now.
		if !body.Personal {
			if picked, err = library.Pick(ctx, tx, setID, want); err != nil || picked != nil {
				return err
			}
		}
		if s.Provider == nil {
			need = "tracks"
			return nil
		}
		var generated int
		if err := tx.QueryRow(ctx, `select count(used_at) from reflections where set_id = $1::uuid`, setID).Scan(&generated); err != nil {
			return err
		}
		if generated >= s.Cfg.GenerateLimit {
			need = "limit"
			return nil
		}
		reflection, err := s.latestReflection(ctx, tx, setID, true)
		if err != nil {
			return err
		}
		if reflection == nil {
			need = "reflection"
			return nil
		}
		request, _ = reflection["track"].(map[string]any)
		// A personal song needs a check-in that was itself asked to write one; an ordinary one will not do.
		if about, _ := reflection["personal"].(bool); request == nil || (body.Personal && !about) {
			need = "reflection"
			return nil
		}
		// A check-in written for an earlier goal or kind of music asks for the wrong track: the
		// listener has changed their mind since. Wait for one written for what they want now.
		writtenFor, _ := reflection["goal"].(string)
		writtenKind, _ := reflection["asked_genre"].(string)
		if writtenFor != goal || writtenKind != want.Genre {
			need = "reflection"
			return nil
		}
		request["personal"] = reflection["personal"]
		request["id"] = reflection["id"]
		request["energy"], request["mood"] = character(reflection)
		// Marked as used before the call, so a failure cannot turn into a loop that keeps paying.
		_, err = tx.Exec(ctx, `update reflections set used_at = now() where id = $1::uuid`, reflection["id"])
		return err
	})
	switch {
	case errors.Is(err, errNotFound):
		fail(w, http.StatusNotFound, "That set is not running.")
		return
	case err != nil:
		broken(w, r, err)
		return
	case picked != nil:
		reply(w, http.StatusOK, map[string]any{"track": picked, "from": "library"})
		return
	case need != "":
		messages := map[string]string{
			"tracks":     "Nothing in the library fits, and no music provider is connected to make a new track.",
			"limit":      fmt.Sprintf("This set has generated its %d tracks. It keeps playing what the library holds.", s.Cfg.GenerateLimit),
			"reflection": "Waiting for a fresh look at the room before making the next track.",
		}
		reply(w, http.StatusConflict, map[string]string{"need": need, "error": messages[need]})
		return
	}

	text := func(key string) string { value, _ := request[key].(string); return value }
	bpm, _ := request["bpm"].(float64)
	instrumental, _ := request["instrumental"].(bool)
	personal, _ := request["personal"].(bool)
	instrumental = (instrumental || body.Instrumental) && !personal // the listener's choice wins, but a personal song has words
	style := text("style")
	if kind := clip(body.Genre, 80); kind != "" && library.OfKind(kind, text("genre")+" "+style) == 0 {
		style = kind + ", " + style // the check-in strayed from the kind of music asked for: put it first for the generator
	}
	order := music.Request{Title: orText(text("title"), "Untitled"), Style: style, Description: text("description"),
		Lyrics: text("lyrics"), BPM: bpm, Key: text("key"), Instrumental: instrumental, Seconds: s.Cfg.TrackSeconds, ID: text("id")}
	working := &job{Title: order.Title, Started: time.Now()}
	s.mu.Lock()
	s.jobs[setID] = working
	s.mu.Unlock()
	go s.generate(userID, setID, goal, library.Draft{Energy: text("energy"), Mood: text("mood"), Genre: clip(text("genre"), 60), Private: personal}, order, working)
	reply(w, http.StatusAccepted, map[string]any{"status": "generating", "title": order.Title, "for_s": 0})
}

// generate has the provider make a track, adds it to the library, and records the outcome on the job.
func (s *Server) generate(userID, setID, goal string, draft library.Draft, order music.Request, working *job) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	finish := func(track *library.Track, err error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			log.Printf("generate for set %s with %s: %v", setID, s.Provider.Name(), err)
			working.Err = "The music provider could not make the track."
			return
		}
		working.Track = track
	}
	made, err := s.Provider.Generate(ctx, order)
	if err != nil {
		finish(nil, err)
		return
	}
	file, measured, err := s.Library.Store(ctx, made.Audio, made.Extension, order.BPM)
	if err != nil {
		finish(nil, err)
		return
	}
	if _, preset := reflect.Goals[goal]; !preset {
		goal = "" // a sentence someone typed is theirs; it does not become a tag on a shared track
	}
	noVocals := order.Instrumental || order.Lyrics == "" // the track was asked for without singing
	draft.Title, draft.Style, draft.Goal, draft.Key = order.Title, order.Style, goal, order.Key
	draft.Source, draft.AskedBPM, draft.Instrumental = s.Provider.Name(), order.BPM, &noVocals
	draft.Lyrics = orText(made.Lyrics, order.Lyrics)
	if draft.Private {
		// The words of a personal song describe a person. They stay in the check-in, which is
		// encrypted, and are not copied into the tracks table, which is not.
		draft.Lyrics = ""
	}
	var track library.Track
	err = s.DB.WithUser(ctx, userID, func(tx pgx.Tx) error {
		track, err = library.Insert(ctx, tx, draft, file, measured)
		return err
	})
	finish(&track, err)
}

// played records that the mixer brought a track in.
func (s *Server) played(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		TrackID string `json:"track_id"`
	}
	if !read(w, r, 4<<10, &body) {
		return
	}
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into plays (set_id, user_id, track_id)
			select s.id, app_user_id(), t.id from sets s, tracks t where s.id = $1::uuid and t.id = $2::uuid`, r.PathValue("id"), body.TrackID)
		if err == nil && tag.RowsAffected() == 0 {
			return errNotFound
		}
		return err
	})
	if errors.Is(err, errNotFound) {
		fail(w, http.StatusNotFound, "That set or track does not exist.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// feedback records what the listener thought of a track this set played: liked, or not for them.
func (s *Server) feedback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		TrackID string `json:"track_id"`
		Liked   bool   `json:"liked"`
	}
	if !read(w, r, 4<<10, &body) {
		return
	}
	value := -1
	if body.Liked {
		value = 1
	}
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update plays set feedback = $3 where id = (
			select id from plays where set_id = $1::uuid and track_id = $2::uuid order by started_at desc limit 1)`, r.PathValue("id"), body.TrackID, value)
		if err == nil && tag.RowsAffected() == 0 {
			return errNotFound
		}
		return err
	})
	if errors.Is(err, errNotFound) {
		fail(w, http.StatusNotFound, "That track has not played in this set.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// character reads what a check-in asked the next track to be like: its energy and its mood. Older
// check-ins described only the room, so the room's own energy and mood stand in when the track's are missing.
func character(reflection map[string]any) (energy, mood string) {
	track, _ := reflection["track"].(map[string]any)
	read := func(key string) string {
		if value, _ := track[key].(string); value != "" {
			return value
		}
		value, _ := reflection[key].(string)
		return value
	}
	return library.Energy(read("energy")), clip(read("mood"), 80)
}

func clamp(value, low, high int) int { return max(low, min(high, value)) }

func clip(text string, most int) string {
	text = strings.TrimSpace(text)
	if len(text) > most {
		text = text[:most]
	}
	return text
}

func orText(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
