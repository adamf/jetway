package store

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migration is one numbered schema change.
type migration struct {
	Version int
	Name    string
	SQL     string
}

// Migrations returns the embedded schema changes in version order.
func Migrations() ([]migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		num, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			return nil, fmt.Errorf("store: migration %q is not named <version>_<name>.sql", e.Name())
		}
		v, err := strconv.Atoi(num)
		if err != nil {
			return nil, fmt.Errorf("store: migration %q has a non-numeric version: %w", e.Name(), err)
		}
		b, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{Version: v, Name: e.Name(), SQL: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i := range out {
		if out[i].Version != i+1 {
			return nil, fmt.Errorf("store: migration versions must be dense from 1; found %d at position %d",
				out[i].Version, i+1)
		}
	}
	return out, nil
}

// MigrateSchema applies any migrations the database has not seen.
//
// Each migration runs inside its own transaction together with the row that
// records it, so a failure part-way leaves the database at a version that
// actually reflects its contents. Applying is idempotent, which is what makes
// running it on every start safe and removes a manual deployment step.
func MigrateSchema(ctx context.Context, s *Postgres) error { return migrateThrough(ctx, s, 0) }

// migrateThrough applies migrations up to and including a version; zero
// means all of them. Tests use it to stand a database at an older schema.
func migrateThrough(ctx context.Context, s *Postgres, through int) error {
	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    int PRIMARY KEY,
			name       text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("store: create migration table: %w", err)
	}

	applied := map[int]bool{}
	rows, err := s.pool.Query(ctx, `SELECT version FROM schema_migration`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		applied[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	ms, err := Migrations()
	if err != nil {
		return err
	}
	for _, m := range ms {
		if applied[m.Version] {
			continue
		}
		if through > 0 && m.Version > through {
			break
		}
		if step := beforeMigration[m.Version]; step != nil {
			if err := step(ctx, s); err != nil {
				return fmt.Errorf("store: the step before migration %s: %w", m.Name, err)
			}
		}
		err := s.tx(ctx, func(tx pgx.Tx) error {
			// Two processes booting against one database take turns: the
			// lock serialises them and the re-check inside it makes the
			// second one find the work done.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('jetway_schema_migration'))`); err != nil {
				return err
			}
			var done bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migration WHERE version=$1)`, m.Version).Scan(&done); err != nil {
				return err
			}
			if done {
				return nil
			}
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO schema_migration (version, name) VALUES ($1,$2)`, m.Version, m.Name)
			return err
		})
		if err != nil {
			return fmt.Errorf("store: apply migration %s: %w", m.Name, err)
		}
	}
	return nil
}

// beforeMigration is the steps of the store that run before the SQL of a
// migration. A migration is 1 transaction. A step is for work that must
// not be 1 transaction: it runs each time until its migration is applied,
// and thus it must do no harm when a part of it is done.
var beforeMigration = map[int]func(context.Context, *Postgres) error{
	11: fillPNRKeys,
}

// fillPNRKeys fills the keys of each record that has none (migration 0010
// has the column, the function and the index). It updates 1 partition in 1
// transaction, and thus the locks of the rows of a partition are free
// before the next partition starts. A reader is not stopped. A writer of a
// row waits until the fill of that row's partition ends.
//
// A fill that stops, or 2 fills at 1 time, do no harm: a row that has its
// keys is not written again. A record that is written while the fill runs
// has its keys from the trigger.
//
// Each row of a partition is written 1 time, and the partition holds the
// old copy of each row until a vacuum. On 438,213 records, nearly all in
// 1 partition, the fill took 2 minutes 43 seconds and the table went from
// 620 MB to 1,286 MB (CHANGELOG.md).
func fillPNRKeys(ctx context.Context, s *Postgres) error {
	rows, err := s.pool.Query(ctx, `
		SELECT c.oid::regclass::text
		FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'pnr'::regclass
		ORDER BY 1`)
	if err != nil {
		return err
	}
	var parts []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		parts = append(parts, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	started := time.Now()
	var filled int64
	for _, part := range parts {
		// The name is from the catalogue, with its quotes.
		tag, err := s.pool.Exec(ctx, `UPDATE ONLY `+part+` SET keys = jetway_pnr_keys(state) WHERE keys IS NULL`)
		if err != nil {
			return fmt.Errorf("fill the keys of %s: %w", part, err)
		}
		filled += tag.RowsAffected()
	}
	if filled > 0 {
		slog.Info("store: the keys of the records are filled", "partitions", len(parts), "records", filled,
			"took", time.Since(started).Round(time.Millisecond).String())
	}
	return nil
}

// SchemaSQL returns every migration concatenated, for inspection and for
// bootstrapping a database by hand.
func SchemaSQL() (string, error) {
	ms, err := Migrations()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range ms {
		fmt.Fprintf(&b, "-- %s\n%s\n", m.Name, m.SQL)
	}
	return b.String(), nil
}
