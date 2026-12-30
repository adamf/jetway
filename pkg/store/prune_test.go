package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// A host's retention policy decides which records leave; the store does
// not guess. The rejected record goes with its events and queue items and
// cannot be found by locator afterwards; the kept one is untouched.
func TestPruneRecordsFollowsTheCallersPolicy(t *testing.T) {
	ctx := context.Background()
	s := NewMem()
	flown := recordOn("FLOWN1", "BA", "0117", "16DEC")
	if err := s.CreatePNR(ctx, flown, []Event{{Type: "create"}, {Type: "ticket"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(ctx, &QueueItem{Queue: "confirmation", PNRID: flown.ID, Code: "KK", Reason: "t", PlacedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	live := recordOn("LIVE22", "BA", "0117", "17DEC")
	if err := s.CreatePNR(ctx, live, []Event{{Type: "create"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.PruneRecords(ctx, func(p *pnr.PNR) bool { return p.RecordLocator != "FLOWN1" })
	if err != nil {
		t.Fatal(err)
	}
	if got.Records != 1 || got.QueueItems != 1 || got.Messages != 0 {
		t.Fatalf("pruned %+v, want one record and its queue item", got)
	}
	if _, err := s.GetPNR(ctx, "FLOWN1"); err != ErrNotFound {
		t.Fatalf("pruned record still found: %v", err)
	}
	if ev, _ := s.Events(ctx, flown.ID); len(ev) != 0 {
		t.Fatalf("pruned record kept %d events", len(ev))
	}
	if _, err := s.GetPNR(ctx, "LIVE22"); err != nil {
		t.Fatalf("kept record lost: %v", err)
	}
	if ev, _ := s.Events(ctx, live.ID); len(ev) != 1 {
		t.Fatalf("kept record's events changed: %d", len(ev))
	}
	// Split forwards to the book of record.
	sp := Split{Messages: NewMem(), Records: s}
	if _, err := sp.PruneRecords(ctx, func(*pnr.PNR) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.ListPNRs(ctx, 10); len(n) != 0 {
		t.Fatalf("split prune left %d records", len(n))
	}
}

// flying is a record of 1 passenger on WN0100 with the departure on day.
// The zero day gives a record with no flight.
func flying(locator string, day time.Time) *pnr.PNR {
	p := recordOn(locator, "WN", "0100", "")
	if day.IsZero() {
		p.Segments = nil
		return p
	}
	p.Segments[0].Depart, p.Segments[0].WireDate = day, strings.ToUpper(day.Format("02Jan"))
	return p
}

// The Postgres store prunes by the caller's policy, as the memory store
// does. 2 systems share 1 database: WN and BA.
//
// WN holds 4 records. FLOWN1 flies on 26 November 2025 and has 2 events
// and 1 queue item. LATER2 flies on 27 November and has 1 event and 1
// queue item. NOFLT3 has no flight and 1 event. LIVE22 flies on 26
// November and has 1 event and 1 queue item. BA holds its own FLOWN1 with
// 1 event and 1 queue item.
//
// WN keeps LIVE22 only: 3 records leave with 2 queue items, in 2
// statements of 2 records at the most. WN then has 1 record, 1 event and
// 1 queue item, and its message. BA has all that it had.
//
// A record that changes while the store asks about it stays: the policy
// saw the record as it was before the change.
//
// A policy that keeps nothing empties the book of WN, and the locators
// can be loaded again. Each call goes through Split, as a host with its
// messages in memory makes it.
func TestPostgresPrunesRecordsByTheCallersPolicy(t *testing.T) {
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	ctx := context.Background()
	pg := freshDatabase(t, dsn, "jetway_prune_test")
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatal(err)
	}
	was := pruneBatch
	pruneBatch = 2
	t.Cleanup(func() { pruneBatch = was })
	wn, ba := pg.Node("WN"), pg.Node("BA")
	day := time.Date(2025, 11, 26, 0, 0, 0, 0, time.UTC)
	put := func(s *Postgres, p *pnr.PNR, events, items int) *pnr.PNR {
		t.Helper()
		evs := make([]Event, events)
		for i := range evs {
			evs[i] = Event{Type: "created"}
		}
		if err := s.CreatePNR(ctx, p, evs); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < items; i++ {
			if err := s.Enqueue(ctx, &QueueItem{Queue: "confirmation", PNRID: p.ID, Code: "KK", Reason: "t", PlacedBy: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	flown := put(wn, flying("FLOWN1", day), 2, 1)
	later := put(wn, flying("LATER2", day.AddDate(0, 0, 1)), 1, 1)
	none := put(wn, flying("NOFLT3", time.Time{}), 1, 0)
	live := put(wn, flying("LIVE22", day), 1, 1)
	theirs := flying("FLOWN1", day)
	theirs.Passengers[0].Surname = "THEIRS"
	put(ba, theirs, 1, 1)
	if err := wn.AppendMessage(ctx, newMsg("BA", []byte("QU LHRRMBA"))); err != nil {
		t.Fatal(err)
	}
	count := func(table, node string) (n int) {
		t.Helper()
		if err := pg.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE node=$1`, node).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// WN's store as a host has it: the messages in memory, and the book in
	// the database.
	sp := Split{Messages: NewMem(), Records: wn}
	got, err := sp.PruneRecords(ctx, func(p *pnr.PNR) bool {
		if p.Passengers[0].Surname == "THEIRS" {
			t.Error("WN's policy was asked about a record of BA")
		}
		return p.RecordLocator == "LIVE22"
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Purged{Records: 3, QueueItems: 2}); got != want {
		t.Fatalf("pruned %+v, want %+v", got, want)
	}
	for _, p := range []*pnr.PNR{flown, later, none} {
		if _, err := wn.GetPNR(ctx, p.RecordLocator); !errors.Is(err, ErrNotFound) {
			t.Errorf("WN still finds %s: %v", p.RecordLocator, err)
		}
		if ev, _ := wn.Events(ctx, p.ID); len(ev) != 0 {
			t.Errorf("%s left %d events", p.RecordLocator, len(ev))
		}
	}
	if r, e, q, m := count("pnr", "WN"), count("pnr_event", "WN"), count("queue_item", "WN"), count("message", "WN"); r != 1 || e != 1 || q != 1 || m != 1 {
		t.Errorf("WN has %d records, %d events, %d queue items and %d messages, want 1 of each", r, e, q, m)
	}
	if rec, err := wn.GetPNR(ctx, "LIVE22"); err != nil || rec.ID != live.ID {
		t.Errorf("WN lost the record that it kept: %v", err)
	}
	if rec, err := ba.GetPNR(ctx, "FLOWN1"); err != nil || rec.ID != theirs.ID {
		t.Errorf("BA lost its record to WN's policy: %v", err)
	}
	if r, e, q := count("pnr", "BA"), count("pnr_event", "BA"), count("queue_item", "BA"); r != 1 || e != 1 || q != 1 {
		t.Errorf("BA has %d records, %d events and %d queue items, want 1 of each", r, e, q)
	}

	// LIVE22 changes while the policy looks at it.
	got, err = sp.PruneRecords(ctx, func(p *pnr.PNR) bool {
		now, err := wn.GetPNR(ctx, p.RecordLocator)
		if err != nil {
			t.Error(err)
			return true
		}
		now.Remarks = append(now.Remarks, pnr.Remark{Text: "CHANGED"})
		if err := wn.UpdatePNR(ctx, now, now.Version, []Event{{Type: "remark"}}); err != nil {
			t.Error(err)
		}
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Purged{}) {
		t.Errorf("pruned %+v, want nothing: the record changed after the policy saw it", got)
	}
	if rec, err := wn.GetPNR(ctx, "LIVE22"); err != nil || len(rec.Remarks) != 1 {
		t.Errorf("WN lost the record that changed: %v", err)
	}

	// A policy that keeps nothing empties the book.
	got, err = sp.PruneRecords(ctx, func(*pnr.PNR) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if want := (Purged{Records: 1, QueueItems: 1}); got != want {
		t.Errorf("pruned %+v, want %+v", got, want)
	}
	if r, e, q := count("pnr", "WN"), count("pnr_event", "WN"), count("queue_item", "WN"); r != 0 || e != 0 || q != 0 {
		t.Errorf("WN has %d records, %d events and %d queue items, want none", r, e, q)
	}
	again := []*pnr.PNR{flying("FLOWN1", day), flying("LATER2", day.AddDate(0, 0, 1)), flying("LIVE22", day)}
	if err := wn.LoadPNRs(ctx, again, "load"); err != nil {
		t.Errorf("the locators of the pruned records cannot be loaded again: %v", err)
	}
	if r := count("pnr", "BA"); r != 1 {
		t.Errorf("BA has %d records, want 1", r)
	}
}
