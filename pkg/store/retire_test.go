package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// A populated book is converted in place: rows written at the old schema
// come through partitioned, with purge_at read off their last flight, and
// retiring a day drops its partition and everything that hung off it.
func TestRecordsArePartitionedByRetirementDay(t *testing.T) {
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	ctx := context.Background()
	pg := freshDatabase(t, dsn, "jetway_retire_test")
	if err := migrateThrough(ctx, pg, 7); err != nil {
		t.Fatalf("migrate to 7: %v", err)
	}
	// Three records the old way: two flying 26NOV, one 27NOV, one with no
	// flight at all; events and a queue item hanging off the first.
	old := func(id, loc, depart string) {
		state := `{"id":"` + id + `","record_locator":"` + loc + `","status":"open","segments":[{"ref":1,"type":"air","carrier":"WN","flight_num":"2554","depart":"` + depart + `","wire_date":"26NOV","board":"BNA","off":"DCA","class":"Y","status":"HK","seats":1}]}`
		if depart == "" {
			state = `{"id":"` + id + `","record_locator":"` + loc + `","status":"open"}`
		}
		if _, err := pg.pool.Exec(ctx, `INSERT INTO pnr (id, record_locator, version, status, created_at, updated_at, state, node)
			VALUES ($1,$2,1,'open',now(),now(),$3::jsonb,'WN')`, id, loc, state); err != nil {
			t.Fatal(err)
		}
	}
	old("A1", "AAAAA1", "2025-11-26T00:00:00Z")
	old("A2", "AAAAA2", "2025-11-26T00:00:00Z")
	old("B1", "BBBBB1", "2025-11-27T00:00:00Z")
	old("N1", "NNNNN1", "")
	if _, err := pg.pool.Exec(ctx, `INSERT INTO pnr_event (id, pnr_id, seq, type, at, node) VALUES ('E1','A1',1,'created',now(),'WN')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.pool.Exec(ctx, `INSERT INTO queue_item (id, queue, pnr_id, code, reason, placed_at, placed_by, node)
		VALUES ('Q1','schedule_change','A1','schedule_cnl','test',now(),'test','WN')`); err != nil {
		t.Fatal(err)
	}

	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var relkind string
	if err := pg.pool.QueryRow(ctx, `SELECT relkind FROM pg_class WHERE relname = 'pnr'`).Scan(&relkind); err != nil || relkind != "p" {
		t.Fatalf("pnr relkind %q %v; want partitioned", relkind, err)
	}
	var n int
	if err := pg.pool.QueryRow(ctx, `SELECT count(*) FROM pnr`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("rows after conversion: %d %v", n, err)
	}
	var pa time.Time
	if err := pg.pool.QueryRow(ctx, `SELECT purge_at FROM pnr WHERE id='A1'`).Scan(&pa); err != nil || !pa.Equal(time.Date(2025, 11, 26, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("purge_at backfilled from the last flight: %v %v", pa, err)
	}
	wn := pg.Node("WN")
	if rec, err := wn.GetPNR(ctx, "AAAAA1"); err != nil || rec.ID != "A1" {
		t.Fatalf("GetPNR after conversion: %v %v", rec, err)
	}

	// New writes land in daily partitions; a record's day is its flight plus
	// the grace, three days by default.
	day := time.Date(2025, 11, 26, 0, 0, 0, 0, time.UTC)
	rec := &pnr.PNR{RecordLocator: "CCCCC1", Status: pnr.StatusOpen, CreatedAt: day.AddDate(0, -1, 0),
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "NEW", Given: "ONE", Title: "MR"}},
		Segments:   []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "WN", FlightNum: "0100", Depart: day, WireDate: "26NOV", Board: "BNA", Off: "MDW", Class: "Y", Status: "HK", Seats: 1}}}
	if err := wn.CreatePNR(ctx, rec, []Event{{Type: "created"}}); err != nil {
		t.Fatal(err)
	}
	var part string
	if err := pg.pool.QueryRow(ctx, `SELECT tableoid::regclass::text FROM pnr WHERE id=$1`, rec.ID).Scan(&part); err != nil || part != "pnr_p_20251129" {
		t.Errorf("a record flying 26NOV lives in the 29NOV partition: %q %v", part, err)
	}
	// Moving the flight moves the row.
	rec.Segments[0].Depart = day.AddDate(0, 0, 5)
	if err := wn.UpdatePNR(ctx, rec, rec.Version, []Event{{Type: "moved"}}); err != nil {
		t.Fatal(err)
	}
	if err := pg.pool.QueryRow(ctx, `SELECT tableoid::regclass::text FROM pnr WHERE id=$1`, rec.ID).Scan(&part); err != nil || part != "pnr_p_20251204" {
		t.Errorf("after the flight moved the row should too: %q %v", part, err)
	}
	if evs, err := wn.Events(ctx, rec.ID); err != nil || len(evs) != 2 {
		t.Errorf("events across partitions: %d %v", len(evs), err)
	}

	// Retire everything before 27NOV: the converted 26NOV rows (default
	// partition, deleted) go, their events and the queue item go, the 27NOV
	// record and the new one stay.
	got, err := pg.RetireBefore(ctx, time.Date(2025, 11, 27, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got.Records != 2 || got.QueueItems != 1 {
		t.Errorf("retired %+v; want 2 default-partition records and 1 queue item", got)
	}
	if _, err := wn.GetPNR(ctx, "AAAAA1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a retired record should be gone: %v", err)
	}
	if _, err := wn.GetPNR(ctx, "BBBBB1"); err != nil {
		t.Errorf("a record flying later should stay: %v", err)
	}
	if _, err := wn.GetPNR(ctx, "CCCCC1"); err != nil {
		t.Errorf("the new record should stay: %v", err)
	}
	// Then the day the new record retires on: its partition is dropped.
	got, err = pg.RetireBefore(ctx, time.Date(2025, 12, 5, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got.Partitions < 2 {
		t.Errorf("dropping a day should drop its record and event partitions: %+v", got)
	}
	if _, err := wn.GetPNR(ctx, "CCCCC1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record whose day was dropped should be gone: %v", err)
	}
	if evs, _ := wn.Events(ctx, rec.ID); len(evs) != 0 {
		t.Errorf("its events should be gone with it: %d", len(evs))
	}
}

// A daily partition is a day of UTC on a server that keeps another time
// zone. A record flies on 26 November 2025, and the grace is 3 days: its
// retirement day is 29 November, and its row is in the partition of that
// day. A retirement before 29 November 00:00 UTC drops nothing. A
// retirement before 30 November 00:00 UTC drops 2 partitions, of the
// record and of its event, and deletes no row.
//
// Until v0.1.136 a bound of a partition had no zone. In Los Angeles the
// partition of 29 November began at 08:00 UTC: the row did not fit it and
// went to the default partition, and a retirement deleted it row by row.
// In Kolkata the catalogue prints a bound with +05:30, which the
// retirement did not read: the partition was never dropped. In Los
// Angeles the store also looked for the rows of a day in the default
// partition from 08:00 UTC, did not see a row of 00:00 UTC, and made a
// partition that the row's day could not use.
func TestADailyPartitionIsADayOfUTCInAnyTimeZone(t *testing.T) {
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	for _, zone := range []string{"America/Los_Angeles", "Asia/Kolkata", "UTC"} {
		t.Run(zone, func(t *testing.T) {
			ctx := context.Background()
			pg := freshDatabase(t, dsn, "jetway_zone_test")
			if _, err := pg.pool.Exec(ctx, `ALTER DATABASE jetway_zone_test SET timezone TO '`+zone+`'`); err != nil {
				t.Fatal(err)
			}
			// The connections that are open have the zone of the server.
			pg.pool.Reset()
			var now string
			if err := pg.pool.QueryRow(ctx, `SHOW timezone`).Scan(&now); err != nil || now != zone {
				t.Fatalf("the session has the time zone %q, want %q: %v", now, zone, err)
			}
			if err := MigrateSchema(ctx, pg); err != nil {
				t.Fatal(err)
			}
			wn := pg.Node("WN")
			day := time.Date(2025, 11, 26, 0, 0, 0, 0, time.UTC)
			rec := flying("ZONE01", day)
			if err := wn.CreatePNR(ctx, rec, []Event{{Type: "created"}}); err != nil {
				t.Fatal(err)
			}
			var part string
			if err := pg.pool.QueryRow(ctx, `SELECT tableoid::regclass::text FROM pnr WHERE id=$1`, rec.ID).Scan(&part); err != nil || part != "pnr_p_20251129" {
				t.Errorf("the record is in %q, want pnr_p_20251129: %v", part, err)
			}
			got, err := pg.RetireBefore(ctx, day.AddDate(0, 0, 3))
			if err != nil {
				t.Fatal(err)
			}
			if got != (Retired{}) {
				t.Errorf("a retirement before the day of the record retired %+v, want nothing", got)
			}
			if _, err := wn.GetPNR(ctx, "ZONE01"); err != nil {
				t.Fatalf("the record went before its day: %v", err)
			}
			got, err = pg.RetireBefore(ctx, day.AddDate(0, 0, 4))
			if err != nil {
				t.Fatal(err)
			}
			if want := (Retired{Partitions: 2}); got != want {
				t.Errorf("a retirement after the day of the record retired %+v, want %+v", got, want)
			}
			if _, err := wn.GetPNR(ctx, "ZONE01"); !errors.Is(err, ErrNotFound) {
				t.Errorf("the record is still found after its day: %v", err)
			}
			if ev, _ := wn.Events(ctx, rec.ID); len(ev) != 0 {
				t.Errorf("the record left %d events", len(ev))
			}

			// The default partition has a row of 4 December 00:00 UTC. A
			// record that flies on 1 December retires on that day: no
			// partition can be made for it, the store sees that before it
			// asks the catalogue, and the record goes to the default
			// partition.
			if _, err := pg.pool.Exec(ctx, `INSERT INTO pnr_default (id, record_locator, version, status, created_at, updated_at, state, node, purge_at)
				VALUES ('STRAY1', 'STRAY1', 1, 'open', now(), now(), '{}', 'WN', $1)`, day.AddDate(0, 0, 8)); err != nil {
				t.Fatal(err)
			}
			if err := wn.CreatePNR(ctx, flying("ZONE02", day.AddDate(0, 0, 5)), []Event{{Type: "created"}}); err != nil {
				t.Fatal(err)
			}
			var made int
			if err := pg.pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname = 'pnr_p_20251204'`).Scan(&made); err != nil || made != 0 {
				t.Errorf("the store made %d partitions for a day that the default partition has a row of, want 0: %v", made, err)
			}
			// It does not look again for an hour: only a retirement
			// takes the row away.
			pg.parts.mu.Lock()
			again := pg.parts.failed["20251204"].Add(partitionRetry)
			pg.parts.mu.Unlock()
			if wait := time.Until(again); wait < 50*time.Minute || wait > partitionOccupiedRetry {
				t.Errorf("the store tries the partition again in %s, want %s", wait.Round(time.Minute), partitionOccupiedRetry)
			}
		})
	}
}

// The view of 1 system retires the records of that system. 2 systems
// share a database. Until v0.1.146 the retention of either dropped the
// partitions of both, and the admin token of 1 tenant deleted the
// records of each tenant.
func TestTheRetentionOfANodeKeepsTheRecordsOfTheOthers(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	ours, theirs := pg.Node("RETA"), pg.Node("RETB")
	now := time.Now().UTC()
	book := func(st *Postgres, locator string) {
		rec := &pnr.PNR{RecordLocator: locator, Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "DOE", Given: "JANE"}},
			Segments:   []pnr.Segment{dayAir("UA", "100", "24JAN", "HK")}}
		if err := st.CreatePNR(ctx, rec, nil); err != nil {
			t.Fatal(err)
		}
	}
	book(ours, "OURS01")
	book(ours, "OURS02")
	book(theirs, "THEIRS")
	count := func(st *Postgres) int {
		var n int
		if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM pnr WHERE node = $1`, st.node).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	got, err := ours.RetireBefore(ctx, now.AddDate(100, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got.Records != 2 || got.Partitions != 0 || count(ours) != 0 {
		t.Errorf("the retention of the first system: %+v, %d of its records left; want 2 records, 0 partitions and 0 left", got, count(ours))
	}
	if count(theirs) != 1 {
		t.Fatalf("the second system has %d records after the retention of the first, want 1", count(theirs))
	}
	if _, err := theirs.GetPNR(ctx, "THEIRS"); err != nil {
		t.Errorf("the second system does not read its record: %v", err)
	}
}
