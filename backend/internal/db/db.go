// Package db opens Postgres, migrates its schema, and runs each request's queries under row-level security.
package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DB struct{ Pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

func (d *DB) Close() { d.Pool.Close() }

// WithUser runs fn in a transaction that can only see and change the given user's rows: it switches to
// the role the row-level security policies apply to and tells them who is asking. Both settings end
// with the transaction, so a pooled connection never carries one user's identity to the next request.
func (d *DB) WithUser(ctx context.Context, userID string, fn func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role app_rls`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config('app.user_id', $1, true)`, userID); err != nil {
			return err
		}
		return fn(tx)
	})
}

// AsAdmin runs fn in a transaction as the role the admin service works as: it can read across
// accounts and change who holds which role, and nothing else. The setting ends with the transaction.
func (d *DB) AsAdmin(ctx context.Context, readOnly bool, fn func(tx pgx.Tx) error) error {
	options := pgx.TxOptions{}
	if readOnly {
		options = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly} // every number from the same moment
	}
	return pgx.BeginTxFunc(ctx, d.Pool, options, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role app_admin`); err != nil {
			return err
		}
		return fn(tx)
	})
}
