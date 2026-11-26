package db

import (
	"embed"
	"errors"
	"fmt"
	"strings"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5" // registers the pgx5:// database driver
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// The schema's history: one numbered pair of files per change, NNNNNN_name.up.sql to apply it and
// NNNNNN_name.down.sql to undo it. They are compiled into the binary, so a release always carries
// exactly the migrations it was built with. A file that has run anywhere is never edited; a mistake
// is fixed by a new migration.
//
//go:embed migrations/*.sql
var migrations embed.FS

// migrator opens the migration tool against a database. While it works it holds a Postgres advisory
// lock, so two releases starting at once cannot both run migrations.
func migrator(url string) (*migrate.Migrate, error) {
	source, err := iofs.New(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	for _, scheme := range []string{"postgres://", "postgresql://"} {
		url = strings.TrimPrefix(url, scheme)
	}
	return migrate.NewWithSourceInstance("iofs", source, "pgx5://"+url)
}

// with runs fn with a migrator and closes it afterwards.
func with(url string, fn func(*migrate.Migrate) error) error {
	m, err := migrator(url)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	defer m.Close()
	if err := fn(m); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrations: %w", err)
	}
	return nil
}

// Up applies every migration that has not run yet. Running it again is harmless.
func Up(url string) error {
	return with(url, func(m *migrate.Migrate) error { return m.Up() })
}

// Down undoes the last `steps` migrations.
func Down(url string, steps int) error {
	if steps < 1 {
		return errors.New("migrations: say how many to undo, at least 1")
	}
	return with(url, func(m *migrate.Migrate) error { return m.Steps(-steps) })
}

// Force records the schema as being at `version` without running anything. It is the way out after
// a migration failed half-way and was repaired by hand.
func Force(url string, version int) error {
	return with(url, func(m *migrate.Migrate) error { return m.Force(version) })
}

// Version reports which migration the database is at (0 for none), and whether one failed half-way.
func Version(url string) (version uint, dirty bool, err error) {
	err = with(url, func(m *migrate.Migrate) error {
		var inner error
		version, dirty, inner = m.Version()
		if errors.Is(inner, migrate.ErrNilVersion) {
			return nil
		}
		return inner
	})
	return version, dirty, err
}

// Latest is the newest migration this binary carries.
func Latest() (uint, error) {
	source, err := iofs.New(migrations, "migrations")
	if err != nil {
		return 0, err
	}
	defer source.Close()
	version, err := source.First()
	if err != nil {
		return 0, err
	}
	for {
		next, err := source.Next(version)
		if err != nil {
			return version, nil // no later migration
		}
		version = next
	}
}

// Check confirms the database is exactly at the schema this binary was built for. A hosted server
// runs this at start instead of migrating: migrations are a release step, and a server that finds
// the schema behind or half-migrated must stop rather than serve requests against it.
func Check(url string) error {
	latest, err := Latest()
	if err != nil {
		return err
	}
	version, dirty, err := Version(url)
	switch {
	case err != nil:
		return err
	case dirty:
		return fmt.Errorf("migrations: migration %d failed half-way; repair the schema, then run `migrate force`", version)
	case version < latest:
		return fmt.Errorf("migrations: the database is at %d and this release needs %d; run `migrate up`", version, latest)
	case version > latest:
		return fmt.Errorf("migrations: the database is at %d, ahead of this release (%d); deploy the newer release or run `migrate down`", version, latest)
	}
	return nil
}
