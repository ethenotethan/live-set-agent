// Package access answers "may this user do this?" from the roles a user holds and the permissions
// those roles carry. Code checks for a permission, never for a role, so what a role allows can
// change without touching the code that asks.
package access

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The permissions the code checks for. Each is a row in the permissions table, added by a migration.
const (
	ReadOverview = "admin.overview.read"
	ManageRoles  = "admin.roles.manage"
)

// Queryer is a pool or a transaction.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Can reports whether a user holds a role that carries the permission.
func Can(ctx context.Context, q Queryer, userID, permission string) (bool, error) {
	var allowed bool
	err := q.QueryRow(ctx, `select exists (select from user_roles ur join role_permissions rp on rp.role = ur.role
		where ur.user_id = $1::uuid and rp.permission = $2)`, userID, permission).Scan(&allowed)
	return allowed, err
}

// Permissions lists everything a user's roles allow. Under row-level security a user can ask this
// only about themselves.
func Permissions(ctx context.Context, q Queryer, userID string) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct rp.permission from user_roles ur join role_permissions rp on rp.role = ur.role
		where ur.user_id = $1::uuid order by 1`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var ErrNoSuchRole = errors.New("there is no such role")

// Grant gives a user a role. grantedBy is the user who did it, or "" from the command line.
// Granting a role someone already holds changes nothing.
func Grant(ctx context.Context, q Queryer, userID, role, grantedBy string) error {
	var known bool
	if err := q.QueryRow(ctx, `select exists (select from roles where name = $1)`, role).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrNoSuchRole
	}
	_, err := q.Exec(ctx, `insert into user_roles (user_id, role, granted_by) values ($1::uuid, $2, nullif($3, '')::uuid)
		on conflict (user_id, role) do nothing`, userID, role, grantedBy)
	return err
}

// Revoke takes a role away. It reports whether the user held it.
func Revoke(ctx context.Context, q Queryer, userID, role string) (bool, error) {
	done, err := q.Exec(ctx, `delete from user_roles where user_id = $1::uuid and role = $2`, userID, role)
	return done.RowsAffected() > 0, err
}
