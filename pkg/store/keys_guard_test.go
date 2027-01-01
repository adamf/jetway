package store

import (
	"context"
	"strings"
	"testing"
)

// The migration that says "the keys are filled" refuses while a record has
// none. A lookup reads the keys only, so a record with no keys is a record
// that no lookup finds, and nothing says so. The fill is a step of the
// store before the migration. A database that is migrated by hand, or a
// step that a later change breaks, must not get the version 11 with a
// record left out.
//
// The schema is at version 10 with the old book: 7 records with no keys.
// The migration runs with a fill that does nothing: it fails, it names the
// 7 records, and the version 11 is not written. With the store's own fill
// the migration ends and no record is without its keys.
func TestTheMigrationDoesNotSayFilledWhileARecordHasNoKeys(t *testing.T) {
	pg := freshSchema(t, "jetway_keys_guard_test")
	ctx := context.Background()
	if err := migrateThrough(ctx, pg, 9); err != nil {
		t.Fatal(err)
	}
	oldBook(t, pg)
	if err := migrateThrough(ctx, pg, 10); err != nil {
		t.Fatal(err)
	}
	fill := beforeMigration[11]
	beforeMigration[11] = func(context.Context, *Postgres) error { return nil }
	err := MigrateSchema(ctx, pg)
	beforeMigration[11] = fill
	if err == nil || !strings.Contains(err.Error(), "7 records of pnr have no keys") {
		t.Fatalf("the migration with no fill answered %v, want a refusal that names the 7 records with no keys", err)
	}
	if _, _, _, noKeys, versions := shape(t, pg); noKeys != 7 || versions != "10" {
		t.Fatalf("after the refusal %d records have no keys and the versions are %q, want 7 and 10", noKeys, versions)
	}
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatalf("the migration with the store's fill: %v", err)
	}
	if _, _, _, noKeys, versions := shape(t, pg); noKeys != 0 || versions != "10 11" {
		t.Fatalf("after the migration %d records have no keys and the versions are %q, want 0 and 10 11", noKeys, versions)
	}
	oldBookAnswers(t, pg, "after the refusal and the fill")
}
