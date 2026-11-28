package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/library"
	"github.com/ethenotethan/live-set-agent/backend/internal/tempo"
)

// The work of making tracks is kept in the generations table, not in this server's memory, so any
// number of servers can run side by side: a request for a track can land on one, the work be done
// by another, and the answer be given by a third.
//
// A server takes a row by marking it running with a lease, and renews the lease while it works. If
// the server dies, the lease runs out and another takes the row over. A track costs money to make,
// so a row is tried at most maxAttempts times before it is marked failed.
const (
	lease       = 90 * time.Second
	renewEvery  = 30 * time.Second
	maxAttempts = 2
	longest     = 12 * time.Minute // no provider takes this long; one that does has hung
)

// wake tells this server's workers there may be work, so they look now and not at their next poll.
// Workers on other servers find it at theirs.
func (s *Server) wake() {
	select {
	case s.signal() <- struct{}{}:
	default:
	}
}

func (s *Server) signal() chan struct{} {
	s.once.Do(func() { s.nudge = make(chan struct{}, 1) })
	return s.nudge
}

// Work runs this server's share of the generation work until ctx ends, then gives tracks that are
// part-made up to grace to finish before handing them back for another server. It returns when
// nothing is left running here.
func (s *Server) Work(ctx context.Context, workers int, poll, grace time.Duration) {
	if s.Provider == nil || workers < 1 {
		return
	}
	// Work in hand outlives the signal to stop, for a while: abandoning a track that is nearly
	// made would mean paying for it again.
	working, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-time.After(grace):
				stop()
			case <-working.Done():
			}
		case <-working.Done():
		}
	}()

	var running sync.WaitGroup
	for range workers {
		running.Add(1)
		go func() {
			defer running.Done()
			for ctx.Err() == nil {
				if s.workOne(ctx, working) {
					continue // there was work; there may be more
				}
				select {
				case <-ctx.Done():
				case <-s.signal():
				case <-time.After(poll):
				}
			}
		}()
	}
	running.Wait()
}

// claimed is a row of generation work this server holds the lease on.
type claimed struct {
	id, userID, setID string
	sealed            []byte
	attempt           int
}

// workOne takes one piece of waiting work and does it. It reports whether there was any.
func (s *Server) workOne(ctx, working context.Context) bool {
	// "skip locked" lets several servers ask at once and each come away with a different row.
	var job claimed
	err := s.DB.Pool.QueryRow(ctx, `
		update generations set status = 'running', attempts = attempts + 1, leased_until = now() + $1::interval
		where id = (select id from generations
		            where status = 'queued' or (status = 'running' and leased_until < now())
		            order by created_at limit 1 for update skip locked)
		returning id::text, user_id::text, set_id::text, request_enc, attempts`, lease.String()).
		Scan(&job.id, &job.userID, &job.setID, &job.sealed, &job.attempt)
	if errors.Is(err, pgx.ErrNoRows) || ctx.Err() != nil && err != nil {
		return false
	}
	if err != nil {
		log.Printf("generation queue: %v", err)
		return false
	}
	if job.attempt > maxAttempts {
		s.settle(job, nil, errors.New("given up: the servers working on it stopped before it was finished"))
		return true
	}

	work, cancel := context.WithTimeout(working, longest)
	defer cancel()
	// Keep the lease alive while the provider works. If it cannot be renewed (the row was taken
	// over, or the database is out of reach), stop: someone else has it now.
	go func() {
		tick := time.NewTicker(renewEvery)
		defer tick.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-tick.C:
				held, err := s.DB.Pool.Exec(work, `update generations set leased_until = now() + $3::interval
					where id = $1::uuid and status = 'running' and attempts = $2`, job.id, job.attempt, lease.String())
				if err == nil && held.RowsAffected() == 0 {
					cancel()
					return
				}
			}
		}
	}()

	track, err := s.make(work, job)
	if err != nil && working.Err() != nil {
		// This server is stopping and the track was not finished in time: put the work back for
		// another server, without counting this as a failed attempt.
		back, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.DB.Pool.Exec(back, `update generations set status = 'queued', leased_until = null, attempts = attempts - 1
			where id = $1::uuid and status = 'running' and attempts = $2`, job.id, job.attempt)
		return true
	}
	s.settle(job, track, err)
	return true
}

// make asks the provider for the track and stores the audio. Recording it is settle's part.
func (s *Server) make(ctx context.Context, job claimed) (*stored, error) {
	plain, err := s.Box.Open("generations.request", job.sealed)
	if err != nil {
		return nil, err
	}
	var order generation
	if err := json.Unmarshal(plain, &order); err != nil {
		return nil, err
	}
	made, err := s.Provider.Generate(ctx, order.Request)
	if err != nil {
		return nil, err
	}
	file, measured, err := s.Library.Store(ctx, made.Audio, made.Extension, order.Request.BPM)
	if err != nil {
		return nil, err
	}
	draft, asked := order.Draft, order.Request
	noVocals := asked.Instrumental || asked.Lyrics == "" // the track was asked for without singing
	draft.Title, draft.Style, draft.Key = asked.Title, asked.Style, asked.Key
	draft.Source, draft.AskedBPM, draft.Instrumental = s.Provider.Name(), asked.BPM, &noVocals
	draft.Lyrics = orText(made.Lyrics, asked.Lyrics)
	if draft.Private {
		// The words of a personal song describe a person. They stay in the check-in, which is
		// encrypted, and are not copied into the tracks table, which is not.
		draft.Lyrics = ""
	}
	return &stored{draft: draft, file: file, measured: measured}, nil
}

type stored struct {
	draft    library.Draft
	file     string
	measured *tempo.Result
}

// settle records how a piece of work ended. The track row and the mark that the work is done are
// written together, and only if this server still holds the work, so a track is never filed twice.
func (s *Server) settle(job claimed, made *stored, failure error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second) // record the outcome even while stopping
	defer cancel()
	if failure == nil {
		failure = pgx.BeginFunc(ctx, s.DB.Pool, func(tx pgx.Tx) error {
			// The track is filed as the listener who asked for it, which is what makes a personal one theirs alone.
			if _, err := tx.Exec(ctx, `select set_config('app.user_id', $1, true)`, job.userID); err != nil {
				return err
			}
			track, err := library.Insert(ctx, tx, made.draft, made.file, made.measured)
			if err != nil {
				return err
			}
			held, err := tx.Exec(ctx, `update generations set status = 'ready', track_id = $3::uuid, leased_until = null, finished_at = now()
				where id = $1::uuid and status = 'running' and attempts = $2`, job.id, job.attempt, track.ID)
			if err == nil && held.RowsAffected() == 0 {
				return errTakenOver
			}
			return err
		})
		if failure == nil || errors.Is(failure, errTakenOver) {
			return
		}
	}
	log.Printf("generate for set %s with %s: %v", job.setID, s.Provider.Name(), failure)
	// The reason is logged, not stored: a provider's error can quote the request, which can hold lyrics about a person.
	if _, err := s.DB.Pool.Exec(ctx, `update generations set status = 'failed', leased_until = null, finished_at = now(),
		error = 'The music provider could not make the track.' where id = $1::uuid and status = 'running' and attempts = $2`, job.id, job.attempt); err != nil {
		log.Printf("generation queue: %v", err)
	}
}

var errTakenOver = errors.New("another server took this work over")
