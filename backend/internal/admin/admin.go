// Package admin is the admin service: who has signed up, how much they use the product, what it
// costs to run, and who may see all that.
//
// It is a separate program from the listener-facing API (cmd/admin), with its own address. It shares
// the database and the sign-in session, so an admin signs in once, in the app. Three things keep it
// in its place:
//
//   - Every request needs a permission, looked up in the roles the signed-in user holds (package
//     access). Someone without it is told there is nothing here.
//   - Its queries run as the database role app_admin, which may read across accounts and change who
//     holds which role, and nothing else.
//   - It reads counts, times and costs. It never opens what a camera saw, a goal, a story or a lyric.
//     The one personal detail it shows is each account's email address.
package admin

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/access"
	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
	"github.com/ethenotethan/live-set-agent/backend/internal/config"
	"github.com/ethenotethan/live-set-agent/backend/internal/db"
	"github.com/ethenotethan/live-set-agent/backend/internal/secret"
)

type Service struct {
	Cfg  config.Config
	DB   *db.DB
	Box  *secret.Box
	Auth *auth.Auth // reads the same session cookie the app sets
}

// Handler serves everything under /admin-api/.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin-api/health", func(w http.ResponseWriter, r *http.Request) {
		if err := s.DB.Pool.Ping(r.Context()); err != nil {
			reply(w, http.StatusServiceUnavailable, map[string]string{"error": "The database is not answering."})
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /admin-api/overview", s.needs(access.ReadOverview, s.overview))
	mux.Handle("GET /admin-api/roles", s.needs(access.ManageRoles, s.roles))
	mux.Handle("PUT /admin-api/users/{id}/roles/{role}", s.needs(access.ManageRoles, s.grant))
	mux.Handle("DELETE /admin-api/users/{id}/roles/{role}", s.needs(access.ManageRoles, s.revoke))
	return s.sameOrigin(mux)
}

// needs lets a request through only when it carries a live session and the signed-in user holds the
// permission. Anyone else gets "not found", not "forbidden": they are not told there is anything here.
func (s *Service) needs(permission string, next http.HandlerFunc) http.Handler {
	return s.Auth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, err := access.Can(r.Context(), s.DB.Pool, auth.UserID(r.Context()), permission)
		if err != nil {
			broken(w, r, err)
			return
		}
		if !allowed {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}))
}

// sameOrigin refuses requests that change something unless they come from the app's own page.
func (s *Service) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		local := !s.Cfg.Production && (strings.HasPrefix(origin, "http://127.0.0.1:") || strings.HasPrefix(origin, "http://localhost:"))
		if r.Method != http.MethodGet && r.Method != http.MethodHead && origin != s.Cfg.PublicURL && !local {
			reply(w, http.StatusForbidden, map[string]string{"error": "That request came from another site."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func broken(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	reply(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong on the server."})
}

// spans is each set with how long it really ran. A set someone walked away from is never marked
// as ended, so its length is taken up to its last sign of life (a check-in or a track starting),
// plus a few minutes for the track that was playing.
const spans = `spans as (
	select s.id, s.user_id, s.started_at, greatest(0, extract(epoch from least(coalesce(s.ended_at, now()),
		greatest(s.started_at,
			coalesce((select max(created_at) from reflections r where r.set_id = s.id), s.started_at),
			coalesce((select max(started_at) from plays p where p.set_id = s.id), s.started_at)) + interval '5 minutes') - s.started_at)) as seconds
	from sets s)`

type adminWindow struct {
	Label     string  `json:"label"`
	Inference float64 `json:"inference_usd"`
	Music     float64 `json:"music_usd"`
	Total     float64 `json:"total_usd"`
	CheckIns  int     `json:"check_ins"`
	Generated int     `json:"generated"`
	Hours     float64 `json:"hours"`
}

type adminDay struct {
	Day       string  `json:"day"`
	NewUsers  int     `json:"new_users"`
	Active    int     `json:"active_users"`
	Sets      int     `json:"sets"`
	Hours     float64 `json:"hours"`
	CheckIns  int     `json:"check_ins"`
	Generated int     `json:"generated"`
	Plays     int     `json:"plays"`
	Cost      float64 `json:"cost_usd"`
}

type adminUser struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Joined    time.Time `json:"joined"`
	LastSeen  time.Time `json:"last_seen"`
	Plan      string    `json:"plan"`
	Roles     []string  `json:"roles"`
	Sets      int       `json:"sets"`
	Hours     float64   `json:"hours"`
	CheckIns  int       `json:"check_ins"`
	Generated int       `json:"generated"`
	Plays     int       `json:"plays"`
	Cost      float64   `json:"cost_usd"`
}

func (s *Service) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	price := s.Cfg.MusicPrice
	manages, _ := access.Can(ctx, s.DB.Pool, auth.UserID(ctx), access.ManageRoles)
	out := map[string]any{"music_price_usd": price, "generate_limit": s.Cfg.GenerateLimit, "reflect_limit": s.Cfg.ReflectLimit,
		"can_manage_roles": manages, "you": auth.UserID(ctx)}

	err := s.DB.AsAdmin(ctx, true, func(tx pgx.Tx) error {
		var users, new7, active1, active7, active30, subscribed, sets, live, tracks, generated, uploads, private, plays int
		var seconds float64
		if err := tx.QueryRow(ctx, `with `+spans+` select
			(select count(*) from users),
			(select count(*) from users where created_at > now() - interval '7 days'),
			(select count(distinct user_id) from sets where started_at > now() - interval '1 day'),
			(select count(distinct user_id) from sets where started_at > now() - interval '7 days'),
			(select count(distinct user_id) from sets where started_at > now() - interval '30 days'),
			(select count(*) from users where subscription_status in ('active', 'trialing')),
			(select count(*) from sets),
			(select count(distinct set_id) from reflections where created_at > now() - interval '5 minutes'),
			(select coalesce(sum(seconds), 0) from spans),
			(select count(*) from tracks),
			(select count(*) from tracks where source <> 'upload'),
			(select count(*) from tracks where source = 'upload'),
			(select count(*) from tracks where private_to is not null),
			(select count(*) from plays)`).Scan(&users, &new7, &active1, &active7, &active30, &subscribed, &sets, &live, &seconds,
			&tracks, &generated, &uploads, &private, &plays); err != nil {
			return err
		}
		out["users"] = map[string]int{"total": users, "new_7d": new7, "active_1d": active1, "active_7d": active7, "active_30d": active30, "subscribed": subscribed}
		out["usage"] = map[string]any{"sets": sets, "live_now": live, "hours": seconds / 3600, "plays": plays}
		out["library"] = map[string]int{"tracks": tracks, "generated": generated, "uploads": uploads, "personal": private}

		// What it has cost, over a few lengths of time. Check-ins carry their own cost; a generated
		// track is counted at the set price per track.
		windows := []adminWindow{}
		for _, window := range []struct{ label, since string }{{"Today", "1 day"}, {"7 days", "7 days"}, {"30 days", "30 days"}, {"All time", "100 years"}} {
			one := adminWindow{Label: window.label}
			if err := tx.QueryRow(ctx, `with `+spans+` select
				(select coalesce(sum(cost_usd), 0)::float8 from reflections where created_at > now() - $1::interval),
				(select count(*) from reflections where created_at > now() - $1::interval),
				(select count(*) from tracks where source <> 'upload' and created_at > now() - $1::interval),
				(select coalesce(sum(seconds), 0) / 3600 from spans where started_at > now() - $1::interval)`, window.since).
				Scan(&one.Inference, &one.CheckIns, &one.Generated, &one.Hours); err != nil {
				return err
			}
			one.Music = float64(one.Generated) * price
			one.Total = one.Inference + one.Music
			windows = append(windows, one)
		}
		out["cost"] = windows

		rows, err := tx.Query(ctx, `with `+spans+`, days as (select generate_series(date_trunc('day', now()) - interval '29 days', date_trunc('day', now()), interval '1 day') as day)
			select to_char(d.day, 'YYYY-MM-DD'),
				(select count(*) from users u where date_trunc('day', u.created_at) = d.day),
				(select count(distinct user_id) from sets s where date_trunc('day', s.started_at) = d.day),
				(select count(*) from sets s where date_trunc('day', s.started_at) = d.day),
				(select coalesce(sum(seconds), 0) / 3600 from spans s where date_trunc('day', s.started_at) = d.day),
				(select count(*) from reflections r where date_trunc('day', r.created_at) = d.day),
				(select count(*) from tracks t where t.source <> 'upload' and date_trunc('day', t.created_at) = d.day),
				(select count(*) from plays p where date_trunc('day', p.started_at) = d.day),
				(select coalesce(sum(cost_usd), 0)::float8 from reflections r where date_trunc('day', r.created_at) = d.day)
			from days d order by d.day desc`)
		if err != nil {
			return err
		}
		days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (adminDay, error) {
			var day adminDay
			err := row.Scan(&day.Day, &day.NewUsers, &day.Active, &day.Sets, &day.Hours, &day.CheckIns, &day.Generated, &day.Plays, &day.Cost)
			day.Cost += float64(day.Generated) * price
			return day, err
		})
		if err != nil {
			return err
		}
		out["days"] = days

		rows, err = tx.Query(ctx, `with `+spans+` select u.id::text, u.email_enc, u.created_at, u.last_seen_at, u.subscription_status,
				(select count(*) from sets s where s.user_id = u.id),
				(select coalesce(sum(seconds), 0) / 3600 from spans s where s.user_id = u.id),
				(select count(*) from reflections r where r.user_id = u.id),
				(select coalesce(sum(cost_usd), 0)::float8 from reflections r where r.user_id = u.id),
				(select count(*) from tracks t where t.created_by = u.id and t.source <> 'upload'),
				(select count(*) from plays p where p.user_id = u.id),
				(select coalesce(array_agg(ur.role order by ur.role), '{}') from user_roles ur where ur.user_id = u.id)
			from users u order by u.last_seen_at desc limit 500`)
		if err != nil {
			return err
		}
		people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (adminUser, error) {
			var user adminUser
			var sealed []byte
			var inference float64
			err := row.Scan(&user.ID, &sealed, &user.Joined, &user.LastSeen, &user.Plan, &user.Sets, &user.Hours, &user.CheckIns, &inference, &user.Generated, &user.Plays, &user.Roles)
			user.Email, _ = s.Box.OpenString("users.email", sealed)
			user.Cost = inference + float64(user.Generated)*price
			return user, err
		})
		if err != nil {
			return err
		}
		out["people"] = people

		// The generation queue: what is waiting, being made, and what has failed lately.
		queue := map[string]int{"queued": 0, "running": 0, "ready": 0, "failed": 0, "failed_7d": 0}
		rows, err = tx.Query(ctx, `select status, count(*), count(*) filter (where created_at > now() - interval '7 days') from generations group by status`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var status string
			var count, recent int
			if err := rows.Scan(&status, &count, &recent); err != nil {
				return err
			}
			queue[status] = count
			if status == "failed" {
				queue["failed_7d"] = recent
			}
		}
		out["queue"] = queue
		return rows.Err()
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusOK, out)
}

// roles lists the roles there are and what each allows.
func (s *Service) roles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	type role struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
		Holders     int      `json:"holders"`
	}
	var list []role
	err := s.DB.AsAdmin(ctx, true, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select r.name, r.description,
				(select coalesce(array_agg(rp.permission order by rp.permission), '{}') from role_permissions rp where rp.role = r.name),
				(select count(*) from user_roles ur where ur.role = r.name)
			from roles r order by r.name`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (role, error) {
			var one role
			err := row.Scan(&one.Name, &one.Description, &one.Permissions, &one.Holders)
			return one, err
		})
		return err
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"roles": list})
}

func (s *Service) grant(w http.ResponseWriter, r *http.Request) {
	ctx, userID, role := r.Context(), r.PathValue("id"), r.PathValue("role")
	err := s.DB.AsAdmin(ctx, false, func(tx pgx.Tx) error {
		var known bool
		if err := tx.QueryRow(ctx, `select exists (select from users where id::text = $1)`, userID).Scan(&known); err != nil {
			return err
		}
		if !known {
			return pgx.ErrNoRows
		}
		return access.Grant(ctx, tx, userID, role, auth.UserID(ctx))
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		reply(w, http.StatusNotFound, map[string]string{"error": "There is no such account."})
	case errors.Is(err, access.ErrNoSuchRole):
		reply(w, http.StatusNotFound, map[string]string{"error": "There is no such role."})
	case err != nil:
		broken(w, r, err)
	default:
		log.Printf("role %q granted to %s by %s", role, userID, auth.UserID(ctx))
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Service) revoke(w http.ResponseWriter, r *http.Request) {
	ctx, userID, role := r.Context(), r.PathValue("id"), r.PathValue("role")
	if userID == auth.UserID(ctx) {
		// Nobody removes their own access by accident and locks the dashboard for everyone.
		reply(w, http.StatusConflict, map[string]string{"error": "You cannot take a role away from yourself. Ask another admin, or use the command line."})
		return
	}
	held := false
	err := s.DB.AsAdmin(ctx, false, func(tx pgx.Tx) error {
		var err error
		held, err = access.Revoke(ctx, tx, userID, role)
		return err
	})
	switch {
	case err != nil && strings.Contains(err.Error(), "invalid input syntax for type uuid"):
		reply(w, http.StatusNotFound, map[string]string{"error": "There is no such account."})
	case err != nil:
		broken(w, r, err)
	default:
		if held {
			log.Printf("role %q taken from %s by %s", role, userID, auth.UserID(ctx))
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
