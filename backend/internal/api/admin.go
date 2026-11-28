package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
)

// The admin dashboard: who has signed up, how much they use the service, and what it costs to run.
//
// It reads across every account, so it works as the table owner, outside row-level security. Two
// things keep that safe. Only the people named in ADMIN_EMAILS get an answer; everyone else is told
// the page does not exist. And it reads counts, times and costs only: it never opens what a camera
// saw, a goal, a story or a lyric. The one personal detail it shows is each account's email address.

// isAdmin says whether the signed-in user is one of the people named in ADMIN_EMAILS. The address
// compared is the one Google verified at sign-in.
func (s *Server) isAdmin(ctx context.Context, userID string) bool {
	if s.Cfg.DevLogin && !s.Cfg.Production {
		return true // a server on someone's own machine, with no sign-in: the one person using it runs it
	}
	if len(s.Cfg.AdminEmails) == 0 {
		return false
	}
	var sealed []byte
	if err := s.DB.Pool.QueryRow(ctx, `select email_enc from users where id = $1::uuid`, userID).Scan(&sealed); err != nil {
		return false
	}
	email, err := s.Box.OpenString("users.email", sealed)
	return err == nil && s.Cfg.Admin(email)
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
	Sets      int       `json:"sets"`
	Hours     float64   `json:"hours"`
	CheckIns  int       `json:"check_ins"`
	Generated int       `json:"generated"`
	Plays     int       `json:"plays"`
	Cost      float64   `json:"cost_usd"`
}

func (s *Server) adminOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.isAdmin(ctx, auth.UserID(ctx)) {
		http.NotFound(w, r) // not "forbidden": someone who is not an admin is not told there is anything here
		return
	}
	price := s.Cfg.MusicPrice
	out := map[string]any{"music_price_usd": price, "provider": "", "engine": "", "generate_limit": s.Cfg.GenerateLimit, "reflect_limit": s.Cfg.ReflectLimit}
	if s.Provider != nil {
		out["provider"] = s.Provider.Name()
	}
	if s.Engine != nil {
		out["engine"] = s.Engine.Name()
	}

	// One read-only transaction, so every number on the page is from the same moment.
	err := pgx.BeginTxFunc(ctx, s.DB.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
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
				(select count(*) from plays p where p.user_id = u.id)
			from users u order by u.last_seen_at desc limit 500`)
		if err != nil {
			return err
		}
		people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (adminUser, error) {
			var user adminUser
			var sealed []byte
			var inference float64
			err := row.Scan(&user.ID, &sealed, &user.Joined, &user.LastSeen, &user.Plan, &user.Sets, &user.Hours, &user.CheckIns, &inference, &user.Generated, &user.Plays)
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
