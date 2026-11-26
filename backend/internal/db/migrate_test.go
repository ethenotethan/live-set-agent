package db

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"testing"
)

// Every change has an up file and a down file, numbered in sequence with no gaps or repeats.
func TestMigrationFilesArePairedAndSequential(t *testing.T) {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`^(\d{6})_([a-z0-9_]+)\.(up|down)\.sql$`)
	seen := map[int]map[string]string{}
	for _, entry := range entries {
		parts := name.FindStringSubmatch(entry.Name())
		if parts == nil {
			t.Errorf("%s: want NNNNNN_lower_case_name.up.sql or .down.sql", entry.Name())
			continue
		}
		version, _ := strconv.Atoi(parts[1])
		if seen[version] == nil {
			seen[version] = map[string]string{}
		}
		if other, taken := seen[version][parts[3]]; taken {
			t.Errorf("two %s files for version %d: %s and %s", parts[3], version, other, parts[2])
		}
		seen[version][parts[3]] = parts[2]
	}
	versions := make([]int, 0, len(seen))
	for version, files := range seen {
		versions = append(versions, version)
		if files["up"] == "" || files["down"] == "" || files["up"] != files["down"] {
			t.Errorf("version %d needs an up and a down file with the same name, got %v", version, files)
		}
	}
	sort.Ints(versions)
	for i, version := range versions {
		if version != i+1 {
			t.Fatalf("versions must run 1, 2, 3, ... with no gaps: got %v", versions)
		}
	}
	if latest, err := Latest(); err != nil || int(latest) != len(versions) {
		t.Errorf("Latest() = %d, %v; want %d", latest, err, len(versions))
	}
}

// Every migration applies, undoes cleanly all the way back to an empty database, and applies again.
func TestMigrationsRoundTrip(t *testing.T) {
	url, stop, err := StartEmbedded(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx := context.Background()
	database, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	latest, _ := Latest()
	tables := func() (n int) {
		database.Pool.QueryRow(ctx, `select count(*) from information_schema.tables where table_schema = 'public' and table_name <> 'schema_migrations'`).Scan(&n)
		return n
	}

	if err := Check(url); err == nil {
		t.Fatal("an empty database passed the schema check")
	}
	if err := Up(url); err != nil {
		t.Fatal(err)
	}
	if err := Up(url); err != nil {
		t.Fatalf("a second Up should do nothing: %v", err)
	}
	if version, dirty, err := Version(url); version != latest || dirty || err != nil {
		t.Fatalf("after Up: version %d (want %d), dirty %v, %v", version, latest, dirty, err)
	}
	if err := Check(url); err != nil {
		t.Fatalf("a fully migrated database failed the schema check: %v", err)
	}
	if tables() == 0 {
		t.Fatal("Up created no tables")
	}

	// One step back leaves the database behind this release, which the check must refuse.
	if err := Down(url, 1); err != nil {
		t.Fatal(err)
	}
	if err := Check(url); err == nil {
		t.Fatal("a database one migration behind passed the schema check")
	}
	if latest > 1 {
		if err := Down(url, int(latest)-1); err != nil {
			t.Fatal(err)
		}
	}
	if version, _, _ := Version(url); version != 0 || tables() != 0 {
		t.Fatalf("after undoing everything: version %d, %d tables left", version, tables())
	}
	if err := Up(url); err != nil {
		t.Fatalf("Up after a full Down: %v", err)
	}
	if err := Check(url); err != nil {
		t.Fatal(err)
	}
}
