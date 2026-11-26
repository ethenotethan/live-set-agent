package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
)

// account summarises this calendar month for the signed-in user: how long they listened, over how
// many sessions, and which goal they picked most.
func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var sessions, tracks int
	var seconds float64
	goals := map[string]int{}
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select goal_enc, extract(epoch from coalesce(ended_at, now()) - started_at)
			from sets where started_at >= date_trunc('month', now())`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sealed []byte
			var length float64
			if err := rows.Scan(&sealed, &length); err != nil {
				return err
			}
			goal, err := s.Box.OpenString("sets.goal", sealed) // goals are encrypted, so they are counted here, not in SQL
			if err != nil {
				return err
			}
			sessions++
			seconds += length
			goals[goal]++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select count(*) from plays where started_at >= date_trunc('month', now())`).Scan(&tracks)
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	top, most := "", 0
	for goal, count := range goals {
		if count > most || (count == most && goal < top) {
			top, most = goal, count
		}
	}
	reply(w, http.StatusOK, map[string]any{"sessions": sessions, "seconds": int(seconds), "tracks": tracks, "top_goal": top, "top_goal_sessions": most})
}

// export hands the user everything stored about them, decrypted, as one JSON file.
func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	type session struct {
		set
		EndedAt     *time.Time       `json:"ended_at"`
		Reflections []map[string]any `json:"reflections"`
		Plays       []map[string]any `json:"plays"`
	}
	out := struct {
		ExportedAt time.Time `json:"exported_at"`
		Email      string    `json:"email"`
		Name       string    `json:"name"`
		Sessions   []session `json:"sessions"`
	}{ExportedAt: time.Now().UTC(), Sessions: []session{}}

	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		var emailEnc, nameEnc []byte
		if err := tx.QueryRow(ctx, `select email_enc, name_enc from users where id = app_user_id()`).Scan(&emailEnc, &nameEnc); err != nil {
			return err
		}
		out.Email, _ = s.Box.OpenString("users.email", emailEnc)
		out.Name, _ = s.Box.OpenString("users.name", nameEnc)

		rows, err := tx.Query(ctx, `select id::text, status, goal_enc, story_enc, started_at, ended_at from sets order by started_at`)
		if err != nil {
			return err
		}
		type sealedSet struct {
			session     session
			goal, story []byte
		}
		sealed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sealedSet, error) {
			var one sealedSet
			err := row.Scan(&one.session.ID, &one.session.Status, &one.goal, &one.story, &one.session.StartedAt, &one.session.EndedAt)
			return one, err
		})
		if err != nil {
			return err
		}
		for _, one := range sealed {
			item := one.session
			if item.Goal, err = s.Box.OpenString("sets.goal", one.goal); err != nil {
				return err
			}
			if item.Story, err = s.Box.OpenString("sets.story", one.story); err != nil {
				return err
			}
			item.Reflections, item.Plays = []map[string]any{}, []map[string]any{}

			reflections, err := tx.Query(ctx, `select body_enc, created_at from reflections where set_id = $1::uuid order by created_at`, item.ID)
			if err != nil {
				return err
			}
			bodies, err := pgx.CollectRows(reflections, func(row pgx.CollectableRow) (map[string]any, error) {
				var body []byte
				var at time.Time
				if err := row.Scan(&body, &at); err != nil {
					return nil, err
				}
				plain, err := s.Box.Open("reflections.body", body)
				if err != nil {
					return nil, err
				}
				var reflection map[string]any
				if err := json.Unmarshal(plain, &reflection); err != nil {
					return nil, err
				}
				reflection["at"] = at
				return reflection, nil
			})
			if err != nil {
				return err
			}
			item.Reflections = append(item.Reflections, bodies...)

			plays, err := tx.Query(ctx, `select t.title, p.started_at, p.feedback from plays p join tracks t on t.id = p.track_id
				where p.set_id = $1::uuid order by p.started_at`, item.ID)
			if err != nil {
				return err
			}
			played, err := pgx.CollectRows(plays, func(row pgx.CollectableRow) (map[string]any, error) {
				var title string
				var at time.Time
				var feedback int
				err := row.Scan(&title, &at, &feedback)
				return map[string]any{"title": title, "at": at, "feedback": feedback}, err
			})
			if err != nil {
				return err
			}
			item.Plays = append(item.Plays, played...)
			out.Sessions = append(out.Sessions, item)
		}
		return nil
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="my-data.json"`)
	reply(w, http.StatusOK, out)
}

var errStillSubscribed = errors.New("still subscribed")

// deleteAccount removes the user and, through the database's cascades, every session, reflection,
// play and sign-in session of theirs. Tracks they added stay in the shared library with no owner.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	ctx, userID := r.Context(), auth.UserID(r.Context())
	// Deleting is done as the table owner: signed-in users have no right to delete from users.
	err := pgx.BeginFunc(ctx, s.DB.Pool, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `select subscription_status from users where id = $1::uuid for update`, userID).Scan(&status); err != nil {
			return err
		}
		// A subscription lives at Stripe and would keep charging a card with no account behind it.
		if s.Billing != nil && (status == "active" || status == "trialing" || status == "past_due") {
			return errStillSubscribed
		}
		_, err := tx.Exec(ctx, `delete from users where id = $1::uuid`, userID)
		return err
	})
	if errors.Is(err, errStillSubscribed) {
		fail(w, http.StatusConflict, "Cancel your subscription first, under Manage subscription, then delete the account.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	s.Auth.Logout(w, r)
}
