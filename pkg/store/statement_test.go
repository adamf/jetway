package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// statements counts the statements that a pool sends to the database. A
// statement is 1 round trip.
type statements struct{ n atomic.Int64 }

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.n.Add(1)
	return ctx
}

func (s *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// countedStore is the Postgres backend on a database of its own, with a
// count of its statements.
func countedStore(t *testing.T) (*Postgres, *statements) {
	t.Helper()
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	ctx := context.Background()
	fresh := freshDatabase(t, dsn, "jetway_statement_test")
	if err := MigrateSchema(ctx, fresh); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cfg := fresh.pool.Config()
	tr := &statements{}
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Postgres{pool: pool, parts: fresh.parts}, tr
}

// A write of a record with its events is 1 statement, whatever the number
// of the events. A record is made with 2 events and written with 3 more:
// the 5 have the sequence numbers 1 to 5. An event with no id and no time
// has the store's, and the caller's events do not change. A text that is
// empty is NULL in the table.
//
// A writer that read version 1 comes after the write, with 1 event: it is
// refused with a conflict, in 1 statement, and its event is not written.
// A record that the store does not have is not found, in 1 statement, and
// so is the record of another node.
//
// A record that is made with no event is 4 statements: the transaction's 2,
// the check of the locator, and the record. Its events are 1 more,
// whatever their number.
func TestARecordAndItsEventsAreOneStatement(t *testing.T) {
	pg, tr := countedStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	pg.Now = func() time.Time { return at }
	count := func(fn func() error) (int64, error) {
		before := tr.n.Load()
		err := fn()
		return tr.n.Load() - before, err
	}

	// The first record makes the partition of its day.
	warm := samplePNR("WARM12")
	if err := pg.CreatePNR(ctx, warm, nil); err != nil {
		t.Fatal(err)
	}
	bare := samplePNR("BARE12")
	bare.Segments[0].Depart = warm.Segments[0].Depart
	if n, err := count(func() error { return pg.CreatePNR(ctx, bare, nil) }); err != nil || n != 4 {
		t.Fatalf("a record with no event was made in %d statements (%v), want 4", n, err)
	}
	p := samplePNR("ONE123")
	p.Segments[0].Depart = warm.Segments[0].Depart
	if n, err := count(func() error { return pg.CreatePNR(ctx, p, []Event{{Type: "created"}, {Type: "add_segment"}}) }); err != nil || n != 5 {
		t.Fatalf("a record with 2 events was made in %d statements (%v), want 5", n, err)
	}

	events := []Event{
		{Type: "coupon", Detail: "125 1000000001 coupon 1: O to C", MessageID: "msg-1", Actor: "dcs"},
		{Type: "paid", Payload: json.RawMessage(`{"cents": 15000}`), At: at.Add(time.Hour)},
		{Type: "bare"},
	}
	if n, err := count(func() error { return pg.UpdatePNR(ctx, p, 1, events) }); err != nil || n != 1 {
		t.Fatalf("a record with 3 events was written in %d statements (%v), want 1", n, err)
	}
	if events[0].ID != "" || !events[2].At.IsZero() {
		t.Errorf("the write changed the caller's events: %+v", events)
	}
	got, err := pg.Events(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("the record has %d events, want 5", len(got))
	}
	ids := map[string]bool{}
	for i, e := range got {
		if e.Seq != int64(i+1) || e.ID == "" || ids[e.ID] || e.PNRID != p.ID {
			t.Errorf("event %d has the sequence number %d, the id %q and the record %q", i+1, e.Seq, e.ID, e.PNRID)
		}
		ids[e.ID] = true
	}
	if e := got[2]; e.Type != "coupon" || e.Detail != "125 1000000001 coupon 1: O to C" || e.MessageID != "msg-1" || e.Actor != "dcs" || !e.At.Equal(at) || len(e.Payload) != 0 {
		t.Errorf("event 3 is %+v", e)
	}
	var paid struct{ Cents int }
	if e := got[3]; e.Type != "paid" || json.Unmarshal(e.Payload, &paid) != nil || paid.Cents != 15000 || !e.At.Equal(at.Add(time.Hour)) || e.Detail != "" {
		t.Errorf("event 4 is %+v with the payload %s", e, e.Payload)
	}
	if e := got[4]; e.Type != "bare" || !e.At.Equal(at) {
		t.Errorf("event 5 is %+v", e)
	}
	var empty int
	if err := pg.pool.QueryRow(ctx, `SELECT count(*) FROM pnr_event WHERE pnr_id=$1 AND type='bare'
		AND detail IS NULL AND payload IS NULL AND message_id IS NULL AND actor IS NULL`, p.ID).Scan(&empty); err != nil || empty != 1 {
		t.Errorf("%d events with no text have NULL in each column (%v), want 1", empty, err)
	}

	// A writer that read version 1.
	stale := samplePNR("ONE123")
	stale.ID = p.ID
	if n, err := count(func() error { return pg.UpdatePNR(ctx, stale, 1, []Event{{Type: "late"}}) }); !errors.Is(err, ErrConflict) || n != 1 {
		t.Errorf("a stale write ended with %v in %d statements, want a conflict in 1", err, n)
	}
	// A record that is not there, and the record of another node.
	gone := samplePNR("GONE12")
	gone.ID = "01NOSUCHRECORD"
	if n, err := count(func() error { return pg.UpdatePNR(ctx, gone, 1, []Event{{Type: "late"}}) }); !errors.Is(err, ErrNotFound) || n != 1 {
		t.Errorf("a write of a record that is not there ended with %v in %d statements, want not found in 1", err, n)
	}
	theirs := samplePNR("ONE123")
	theirs.ID = p.ID
	if err := pg.Node("BA").UpdatePNR(ctx, theirs, 2, []Event{{Type: "late"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a write of another node's record ended with %v, want not found", err)
	}
	var late int
	if err := pg.pool.QueryRow(ctx, `SELECT count(*) FROM pnr_event WHERE type='late'`).Scan(&late); err != nil || late != 0 {
		t.Errorf("%d events of refused writes are in the table (%v), want 0", late, err)
	}
	if cur, err := pg.GetPNR(ctx, "ONE123"); err != nil || cur.Version != 2 {
		t.Errorf("after the refused writes the record has version %v (%v), want 2", cur, err)
	}
}
