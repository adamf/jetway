package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/ulid"
)

// The tests in this file are about the keys of a record (keys.go): the
// keys that Go makes and the keys that the database makes are the same, a
// database of the shape before the keys answers after its migration, and
// the 2 lookups that the keys correct.

func sortedKeys(keys []string) []string {
	set := map[string]bool{}
	for _, k := range keys {
		set[k] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The keys of 1 record, by hand. The record has 4 segments, 2 tickets and
// 2 locators:
//
//   - UA 0007 on 24jan: the number has no leading zero in a key, and the
//     date is in capitals;
//   - UA 000 on 25JAN, cancelled: a number of zeros is 0, and a cancelled
//     segment has its keys;
//   - LH 400 with no date: it has the key of the flight on any date, and
//     no key that needs a date;
//   - a segment with no carrier and no number, on 26JAN: no key;
//   - a ticket 016 0000000123, and a ticket with no number: 1 key;
//   - the locator ABC123 of 1G, and the locator XYZ of no owner: 3 keys.
func TestTheKeysOfARecord(t *testing.T) {
	p := &pnr.PNR{
		Segments: []pnr.Segment{
			{Type: pnr.SegmentAir, Carrier: "UA", FlightNum: "0007", WireDate: "24jan", Status: "HK"},
			{Type: pnr.SegmentAir, Carrier: "UA", FlightNum: "000", WireDate: "25JAN", Status: "XX"},
			{Type: pnr.SegmentAir, Carrier: "LH", FlightNum: "400", Status: "HK"},
			{Type: pnr.SegmentAux, WireDate: "26JAN"},
		},
		Tickets:  []pnr.Ticket{{Number: pnr.TicketNumber{AirlineCode: "016", Serial: "0000000123"}}, {}},
		Locators: []pnr.ExternalLocator{{Owner: "1G", Value: "ABC123"}, {Value: "XYZ"}},
	}
	want := []string{"D|UA|24JAN", "D|UA|25JAN", "F|UA|0|25JAN", "F|UA|7|24JAN", "L|ABC123", "L|XYZ", "N|LH|400", "N|UA|0", "N|UA|7", "O|1G|ABC123", "T|016|0000000123"}
	if got := sortedKeys(recordKeys(p)); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the keys are\n%v\nwant\n%v", got, want)
	}
	if got := recordKeys(&pnr.PNR{}); got == nil || len(got) != 0 {
		t.Errorf("a record that holds nothing has the keys %v, want a list with nothing in it and not no list: the database fills the keys of a row that comes with no list", got)
	}
	// The keys of the lookups.
	for got, want := range map[string]string{
		keyOfFlight("UA", "0007", "24jan"): "F|UA|7|24JAN",
		keyOfFlight("UA", "00007", ""):     "N|UA|7",
		keyOfFlight("UA", "0", "24JAN"):    "F|UA|0|24JAN",
		keyOfDay("UA", "24Jan"):            "D|UA|24JAN",
		keyOfTicket("016", "0000000123"):   "T|016|0000000123",
		keyOfLocator("", "ABC123"):         "L|ABC123",
		keyOfLocator("1G", "ABC123"):       "O|1G|ABC123",
		upperASCII("24jän"):                "24JäN",
	} {
		if got != want {
			t.Errorf("a key is %q, want %q", got, want)
		}
	}
}

// The database makes the keys that Go makes, for 600 random records. The
// parts are from lists with the forms that differ: no carrier, a carrier
// in small letters, a number of zeros, a number with 5 digits, a date in
// small letters, a date with a letter that is not from a to z, a part with
// the character that joins the parts of a key. Each kind of key comes at
// least 100 times.
//
// The test has a schema of its own, which it migrates: the function of the
// database is then the function of the migration as it is in this tree. A
// database that was migrated before keeps the function that it got.
func TestTheKeysOfARecordAreTheSameInGoAndInSQL(t *testing.T) {
	pg := freshSchema(t, "jetway_keys_same_test")
	ctx := context.Background()
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(142))
	pick := func(list ...string) string { return list[rng.Intn(len(list))] }
	kinds := map[byte]int{}
	for i := 0; i < 600; i++ {
		p := &pnr.PNR{RecordLocator: fmt.Sprintf("K%05d", i), Status: pnr.StatusOpen}
		for j, n := 0, rng.Intn(4); j < n; j++ {
			p.Segments = append(p.Segments, pnr.Segment{Ref: j + 1, Type: pnr.SegmentAir,
				Carrier:   pick("UA", "UA", "LH", "U2", "", "ua", "ÜA", "U|A"),
				FlightNum: pick("7", "007", "0007", "00007", "0", "000", "", "12A", "é7", "1|2"),
				WireDate:  pick("24JAN", "24jan", "24Jan", "", "24jän", "25JAN", "2|5"),
				Status:    pick("HK", "XX", "HL")})
		}
		for j, n := 0, rng.Intn(3); j < n; j++ {
			p.Tickets = append(p.Tickets, pnr.Ticket{Number: pnr.TicketNumber{AirlineCode: pick("016", "220", "", "01"), Serial: pick("0000000123", "6000000012", "", "1|2")}})
		}
		for j, n := 0, rng.Intn(3); j < n; j++ {
			p.Locators = append(p.Locators, pnr.ExternalLocator{Owner: pick("1G", "1A", "", "1|G"), Value: pick("ABC123", "abc123", "", "X|Y")})
		}
		state, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var fromSQL []string
		if err := pg.pool.QueryRow(ctx, `SELECT jetway_pnr_keys($1::jsonb)`, string(state)).Scan(&fromSQL); err != nil {
			t.Fatalf("jetway_pnr_keys of %s: %v", state, err)
		}
		fromGo := recordKeys(p)
		if a, b := sortedKeys(fromGo), sortedKeys(fromSQL); strings.Join(a, "\n") != strings.Join(b, "\n") {
			t.Fatalf("the record %s has the keys\n%q in Go and\n%q in the database", state, a, b)
		}
		for _, k := range fromGo {
			kinds[k[0]]++
		}
	}
	for _, kind := range "FNDTLO" {
		if kinds[byte(kind)] < 100 {
			t.Errorf("the records have %d keys of the kind %c, want 100 at the least", kinds[byte(kind)], kind)
		}
	}
	// A state that no record of Go has: the database makes no key from it
	// and gives no error.
	for _, state := range []string{`{}`, `{"segments": 5, "tickets": null, "locators": "x"}`, `{"segments": ["x", 7, null, {"carrier": 5}], "tickets": [{"number": "x"}], "locators": [[]]}`} {
		var keys []string
		if err := pg.pool.QueryRow(ctx, `SELECT jetway_pnr_keys($1::jsonb)`, state).Scan(&keys); err != nil || len(keys) != 0 {
			t.Errorf("the state %s has the keys %v and the error %v, want no key and no error", state, keys, err)
		}
	}
}

// freshSchema makes a schema with nothing in it in the database of the
// test, and returns a store whose tables are in that schema. The store's
// SQL names no schema, and its migrations ask for the tables of the
// schema that they run in.
func freshSchema(t *testing.T, name string) *Postgres {
	t.Helper()
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		if _, err := admin.pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
			t.Errorf("drop the schema %s: %v", name, err)
		}
	}
	drop()
	if _, err := admin.pool.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	pg, err := OpenPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close(); drop(); admin.Close() })
	return pg
}

// oldBook writes the book of the old-shape tests through 2 nodes: 6
// records of the node UA and 1 of the node LH. The records retire on 4
// days, so they are in 4 partitions.
//
//	OLD001  UA 0007 24JAN, ticket 016 0000000001, locator ABC123 of 1G, 2 seats
//	OLD002  UA 7 24jan: the date in small letters, 2 seats
//	OLD003  UA 00007 24JAN: a number of 5 digits, 2 seats
//	OLD004  UA 0300 25JAN and LH 0400 25JAN, 2 seats
//	OLD005  UA 0007 24JAN, cancelled
//	OLD006  no segment
//	OLD101  UA 0007 24JAN, in the node LH
func oldBook(t *testing.T, pg *Postgres) {
	t.Helper()
	now := time.Now().UTC()
	day := func(d int) time.Time { return time.Date(2027, 1, d, 12, 0, 0, 0, time.UTC) }
	air := func(carrier, number, date string, depart time.Time) pnr.Segment {
		return pnr.Segment{Type: pnr.SegmentAir, Carrier: carrier, FlightNum: number, Class: "Y", Board: "ORD", Off: "DEN", Status: "HK", Seats: 2, WireDate: date, Depart: depart}
	}
	rec := func(locator string, segs ...pnr.Segment) *pnr.PNR {
		for i := range segs {
			segs[i].Ref = i + 1
		}
		return &pnr.PNR{RecordLocator: locator, Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "PAX", Given: "A"}, {Ref: 2, Surname: "PAX", Given: "B"}}, Segments: segs}
	}
	one := rec("OLD001", air("UA", "0007", "24JAN", day(24)))
	one.Tickets = []pnr.Ticket{{Number: pnr.TicketNumber{AirlineCode: "016", Serial: "0000000001"}, PaxRef: 1}}
	one.Locators = []pnr.ExternalLocator{{Owner: "1G", Value: "ABC123"}}
	five := rec("OLD005", air("UA", "0007", "24JAN", day(24)))
	five.Status = pnr.StatusCancelled
	ua, lh := pg.Node("UA"), pg.Node("LH")
	for _, p := range []*pnr.PNR{one, rec("OLD002", air("UA", "7", "24jan", day(24))), rec("OLD003", air("UA", "00007", "24JAN", day(26))),
		rec("OLD004", air("UA", "0300", "25JAN", day(25)), air("LH", "0400", "25JAN", day(25))), five, rec("OLD006")} {
		insertAsV141(t, ua, p)
	}
	insertAsV141(t, lh, rec("OLD101", air("UA", "0007", "24JAN", day(24))))
}

// insertAsV141 writes a record as CreatePNR of v0.1.141 wrote it: the
// partition of its retirement day, and an INSERT that names no keys. The
// table of the old shape has no column for them.
func insertAsV141(t *testing.T, node *Postgres, p *pnr.PNR) {
	t.Helper()
	ctx := context.Background()
	p.ID, p.Version = ulid.New(), 1
	state, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	pa := node.purgeAt(p)
	if err := node.ensurePartitions(ctx, pa); err != nil {
		t.Fatal(err)
	}
	if _, err := node.pool.Exec(ctx, `
		INSERT INTO pnr (id, record_locator, version, status, created_at, updated_at, state, next_deadline, node, purge_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		p.ID, p.RecordLocator, p.Version, p.Status, p.CreatedAt, p.UpdatedAt, state, p.NextDeadline(), node.node, pa); err != nil {
		t.Fatalf("the INSERT of v0.1.141 for %s: %v", p.RecordLocator, err)
	}
}

func locatorsOf(recs []*pnr.PNR) string {
	var out []string
	for _, p := range recs {
		out = append(out, p.RecordLocator)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// oldBookAnswers fails the test when the store does not answer for the
// book of oldBook. By hand: flight UA7 on 24JAN has the 3 live records
// OLD001 to OLD003 in the node UA, in each spelling of the number and of
// the date, and OLD005 with the cancelled records. The day of UA on 24JAN
// is those 3 records, with 6 seats sold.
func oldBookAnswers(t *testing.T, pg *Postgres, step string) {
	t.Helper()
	ctx := context.Background()
	ua := pg.Node("UA")
	for _, q := range [][2]string{{"UA7", "24JAN"}, {"UA0007", "24jan"}, {"UA00007", "24Jan"}} {
		recs, err := ua.FindPNRsByFlight(ctx, q[0], q[1], 0)
		if got := locatorsOf(recs); err != nil || got != "OLD001 OLD002 OLD003" {
			t.Errorf("%s: flight %s on %s has %q, %v, want OLD001 OLD002 OLD003", step, q[0], q[1], got, err)
		}
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "UA7", "", 0); err != nil || locatorsOf(recs) != "OLD001 OLD002 OLD003" {
		t.Errorf("%s: flight UA7 on any date has %q, %v", step, locatorsOf(recs), err)
	}
	if recs, err := ua.FindPNRsEverOnFlight(ctx, "UA7", "24JAN", 0); err != nil || locatorsOf(recs) != "OLD001 OLD002 OLD003 OLD005" {
		t.Errorf("%s: flight UA7 on 24JAN with the cancelled records has %q, %v", step, locatorsOf(recs), err)
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "LH400", "25JAN", 0); err != nil || locatorsOf(recs) != "OLD004" {
		t.Errorf("%s: flight LH400 on 25JAN has %q, %v, want OLD004", step, locatorsOf(recs), err)
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "UA70", "24JAN", 0); err != nil || len(recs) != 0 {
		t.Errorf("%s: flight UA70 has %q, %v, want no record", step, locatorsOf(recs), err)
	}
	if p, err := ua.FindPNRByDocument(ctx, "0160000000001"); err != nil || p == nil || p.RecordLocator != "OLD001" {
		t.Errorf("%s: the ticket of OLD001 gives %v, %v", step, p, err)
	}
	if p, err := ua.FindPNRByDocument(ctx, "0169999999999"); err != nil || p != nil {
		t.Errorf("%s: a ticket that no record has gives %v, %v", step, p, err)
	}
	for _, owner := range []string{"1G", ""} {
		if p, err := ua.FindPNRByExternalLocator(ctx, owner, "ABC123"); err != nil || p == nil || p.RecordLocator != "OLD001" {
			t.Errorf("%s: the locator ABC123 of %q gives %v, %v", step, owner, p, err)
		}
	}
	if p, err := ua.FindPNRByExternalLocator(ctx, "1A", "ABC123"); err != nil || p != nil {
		t.Errorf("%s: the locator ABC123 of 1A gives %v, %v, want no record", step, p, err)
	}
	if got := strings.Join(daySorted(readDay(t, ua, "UA", "24JAN")), " "); got != "OLD001 OLD002 OLD003" {
		t.Errorf("%s: the day of UA on 24JAN is %q", step, got)
	}
	if got := len(readHoldings(t, ua, "UA", "24jan")); got != 3 {
		t.Errorf("%s: the day of UA on 24jan has %d holdings, want 3", step, got)
	}
	rows, err := ua.SoldSeats(ctx, "UA", "24JAN")
	seats := 0
	for _, r := range rows {
		seats += r.Seats
	}
	if err != nil || seats != 6 {
		t.Errorf("%s: UA has sold %d seats on 24JAN, %v, want 6", step, seats, err)
	}
	if recs, err := pg.Node("LH").FindPNRsByFlight(ctx, "UA7", "24JAN", 0); err != nil || locatorsOf(recs) != "OLD101" {
		t.Errorf("%s: the node LH has %q on flight UA7, %v, want OLD101", step, locatorsOf(recs), err)
	}
}

// shape reads what a schema has of the keys: the column, the 2 indexes,
// the records with no keys, and the versions of the 2 migrations.
func shape(t *testing.T, pg *Postgres) (column, keysIndex, stateIndex bool, noKeys int, versions string) {
	t.Helper()
	ctx := context.Background()
	q := func(sql string, into any) {
		if err := pg.pool.QueryRow(ctx, sql).Scan(into); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	q(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'pnr' AND column_name = 'keys')`, &column)
	q(`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'pnr_keys_idx')`, &keysIndex)
	q(`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'pnr_state_idx')`, &stateIndex)
	if column {
		q(`SELECT count(*) FROM pnr WHERE keys IS NULL`, &noKeys)
	}
	q(`SELECT coalesce(string_agg(version::text, ' ' ORDER BY version), '') FROM schema_migration WHERE version >= 10`, &versions)
	return
}

// A database of the shape before the keys answers after its migration.
// The schema is migrated to version 9, the last before the keys, and the
// book of oldBook is written to it: 7 records in 4 partitions and 2 nodes.
// The migration then gives each record its keys, makes the index of the
// keys and drops the index of the state. The store answers each lookup
// for the book, also for the 2 forms that the old lookups did not find: a
// number of 5 digits and a date in small letters. A second run of the
// migration changes nothing, and the store writes and finds new records.
func TestADatabaseOfTheOldShapeAnswersAfterTheMigration(t *testing.T) {
	pg := freshSchema(t, "jetway_keys_test")
	ctx := context.Background()
	if err := migrateThrough(ctx, pg, 9); err != nil {
		t.Fatalf("migrate to version 9: %v", err)
	}
	oldBook(t, pg)
	if column, keysIndex, stateIndex, _, versions := shape(t, pg); column || keysIndex || !stateIndex || versions != "" {
		t.Fatalf("the schema at version 9 has the column %v, the index of the keys %v, the index of the state %v and the versions %q: it is not the old shape", column, keysIndex, stateIndex, versions)
	}
	var partitions int
	if err := pg.pool.QueryRow(ctx, `SELECT count(DISTINCT tableoid) FROM pnr`).Scan(&partitions); err != nil || partitions != 4 {
		t.Fatalf("the book is in %d partitions, %v, want 4", partitions, err)
	}
	for run := 1; run <= 2; run++ {
		if err := MigrateSchema(ctx, pg); err != nil {
			t.Fatalf("run %d of the migration: %v", run, err)
		}
		if column, keysIndex, stateIndex, noKeys, versions := shape(t, pg); !column || !keysIndex || stateIndex || noKeys != 0 || versions != "10 11" {
			t.Fatalf("after run %d of the migration the schema has the column %v, the index of the keys %v, the index of the state %v, %d records with no keys and the versions %q", run, column, keysIndex, stateIndex, noKeys, versions)
		}
		oldBookAnswers(t, pg, fmt.Sprintf("after run %d of the migration", run))
	}
	// The keys of a record of the old book are the keys that Go makes.
	var keys []string
	if err := pg.pool.QueryRow(ctx, `SELECT keys FROM pnr WHERE record_locator = 'OLD001'`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(sortedKeys(keys), " "), "D|UA|24JAN F|UA|7|24JAN L|ABC123 N|UA|7 O|1G|ABC123 T|016|0000000001"; got != want {
		t.Errorf("OLD001 has the keys %q, want %q", got, want)
	}
	// New records: 1 that is created, 1 that is loaded, and a change of
	// the flight of the first.
	ua := pg.Node("UA")
	now := time.Now().UTC()
	seg := pnr.Segment{Ref: 1, Type: pnr.SegmentAir, Carrier: "UA", FlightNum: "0900", Board: "ORD", Off: "SFO", Status: "HK", Seats: 1, WireDate: "24JAN", Depart: time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)}
	created := &pnr.PNR{RecordLocator: "NEW001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{seg}}
	if err := ua.CreatePNR(ctx, created, nil); err != nil {
		t.Fatal(err)
	}
	if err := ua.LoadPNRs(ctx, []*pnr.PNR{{RecordLocator: "NEW002", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{seg}}}, "test"); err != nil {
		t.Fatal(err)
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "UA900", "24JAN", 0); err != nil || locatorsOf(recs) != "NEW001 NEW002" {
		t.Errorf("flight UA900 has %q, %v, want NEW001 NEW002", locatorsOf(recs), err)
	}
	cur, err := ua.GetPNR(ctx, "NEW001")
	if err != nil {
		t.Fatal(err)
	}
	cur.Segments[0].FlightNum = "0901"
	if err := ua.UpdatePNR(ctx, cur, cur.Version, []Event{{Type: "changed"}}); err != nil {
		t.Fatal(err)
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "UA900", "24JAN", 0); err != nil || locatorsOf(recs) != "NEW002" {
		t.Errorf("after NEW001 changed its flight, flight UA900 has %q, %v, want NEW002", locatorsOf(recs), err)
	}
	if recs, err := ua.FindPNRsByFlight(ctx, "UA901", "24JAN", 0); err != nil || locatorsOf(recs) != "NEW001" {
		t.Errorf("flight UA901 has %q, %v, want NEW001", locatorsOf(recs), err)
	}
	if _, _, _, noKeys, _ := shape(t, pg); noKeys != 0 {
		t.Errorf("%d records have no keys after the new writes", noKeys)
	}
}

// A fill that stopped goes on, and a writer of the version before the
// keys writes records that the lookups find. The schema is at version 10:
// the column, the function, the triggers and the index of the keys are
// there, the keys of the old book are not, and the index of the state is
// gone. 1 of the 4
// partitions is filled by hand, as a fill that stopped left it. Then a
// writer of the old version writes: an INSERT that names no keys, and an
// UPDATE of the state that names no keys. The migration ends, and the
// store answers for the old book and for the 2 writes.
func TestAFillThatStoppedGoesOnAndAnOldWriterHasItsKeys(t *testing.T) {
	pg := freshSchema(t, "jetway_keys_fill_test")
	ctx := context.Background()
	if err := migrateThrough(ctx, pg, 9); err != nil {
		t.Fatal(err)
	}
	oldBook(t, pg)
	if err := migrateThrough(ctx, pg, 10); err != nil {
		t.Fatal(err)
	}
	if column, keysIndex, stateIndex, noKeys, versions := shape(t, pg); !column || !keysIndex || stateIndex || noKeys != 7 || versions != "10" {
		t.Fatalf("the schema at version 10 has the column %v, the index of the keys %v, the index of the state %v, %d records with no keys and the versions %q", column, keysIndex, stateIndex, noKeys, versions)
	}
	var part string
	if err := pg.pool.QueryRow(ctx, `SELECT tableoid::regclass::text FROM pnr WHERE record_locator = 'OLD004'`).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.pool.Exec(ctx, `UPDATE ONLY `+part+` SET keys = jetway_pnr_keys(state) WHERE keys IS NULL`); err != nil {
		t.Fatal(err)
	}
	// The writer of the old version: the INSERT of v0.1.141, with a
	// record of flight UA0950 on 26JAN, and its UPDATE, which puts OLD006
	// on flight UA0951 of that date.
	seg := func(number string) string {
		return `{"segments":[{"ref":1,"type":"air","carrier":"UA","flight_num":"` + number + `","board":"ORD","off":"SFO","status":"HK","seats":1,"wire_date":"26JAN","depart":"2027-01-26T00:00:00Z"}]`
	}
	if _, err := pg.pool.Exec(ctx, `
		INSERT INTO pnr (id, record_locator, version, status, created_at, updated_at, state, next_deadline, node, purge_at)
		VALUES ('01OLDWRITER', 'OLD201', 1, 'open', now(), now(), $1::jsonb, NULL, 'UA', '2027-01-26')`,
		seg("0950")+`,"id":"01OLDWRITER","record_locator":"OLD201","status":"open","version":1}`); err != nil {
		t.Fatalf("the INSERT of the old version: %v", err)
	}
	tag, err := pg.pool.Exec(ctx, `UPDATE pnr SET version = 2, state = $1::jsonb WHERE record_locator = 'OLD006' AND node = 'UA'`,
		seg("0951")+`,"record_locator":"OLD006","status":"open","version":2}`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the UPDATE of the old version: %d rows, %v", tag.RowsAffected(), err)
	}
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatalf("the migration after a fill that stopped: %v", err)
	}
	if column, keysIndex, stateIndex, noKeys, versions := shape(t, pg); !column || !keysIndex || stateIndex || noKeys != 0 || versions != "10 11" {
		t.Fatalf("the schema has the column %v, the index of the keys %v, the index of the state %v, %d records with no keys and the versions %q", column, keysIndex, stateIndex, noKeys, versions)
	}
	oldBookAnswers(t, pg, "after the fill went on")
	ua := pg.Node("UA")
	for flight, want := range map[string]string{"UA950": "OLD201", "UA951": "OLD006"} {
		if recs, err := ua.FindPNRsByFlight(ctx, flight, "26JAN", 0); err != nil || locatorsOf(recs) != want {
			t.Errorf("flight %s has %q, %v, want %s: the record of a writer of the old version", flight, locatorsOf(recs), err, want)
		}
	}
	// A later UPDATE of the old version that takes the flight away takes
	// the key away.
	if _, err := pg.pool.Exec(ctx, `UPDATE pnr SET version = 3, state = '{"record_locator":"OLD006","status":"open","version":3}'::jsonb WHERE record_locator = 'OLD006' AND node = 'UA'`); err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := pg.pool.QueryRow(ctx, `SELECT keys FROM pnr WHERE record_locator = 'OLD006'`).Scan(&keys); err != nil || keys == nil || len(keys) != 0 {
		t.Errorf("OLD006 with no segment has the keys %v, %v, want a list with nothing in it", keys, err)
	}
}

// A flight number is 1 flight with any count of leading zeros, on each
// store. Before the keys, the lookup of the PostgreSQL store asked for 3
// spellings of the number: bare, with 3 digits and with 4. A record with
// the number 00007 was in the day of its carrier and not on its flight.
func TestAFlightNumberIsOneFlightWithAnyLeadingZeros(t *testing.T) {
	eachBackend(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC()
		for i, number := range []string{"7", "007", "0007", "00007", "000007", "70"} {
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("ZERO%02d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{dayAir("UA", number, "24JAN", "HK")}}
			if err := s.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, flight := range []string{"UA7", "UA007", "UA0007", "UA00007"} {
			recs, err := s.FindPNRsByFlight(ctx, flight, "24JAN", 0)
			if got := locatorsOf(recs); err != nil || got != "ZERO00 ZERO01 ZERO02 ZERO03 ZERO04" {
				t.Errorf("flight %s has %q, %v, want the 5 records of flight 7 and not the record of flight 70", flight, got, err)
			}
		}
		if recs, err := s.FindPNRsByFlight(ctx, "UA70", "24JAN", 0); err != nil || locatorsOf(recs) != "ZERO05" {
			t.Errorf("flight UA70 has %q, %v, want ZERO05", locatorsOf(recs), err)
		}
	})
}

// A wire date is 1 date in capitals and in small letters, on each store.
// Before the keys, a segment that the PostgreSQL store held with a wire
// date that was not in capitals was in no answer by day or by flight.
func TestAWireDateInSmallLettersIsFound(t *testing.T) {
	eachBackend(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		now := time.Now().UTC()
		for i, date := range []string{"24JAN", "24jan", "24Jan", "25jan"} {
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("DATE%02d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{dayAir("UA", "0007", date, "HK")}}
			if err := s.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, date := range []string{"24JAN", "24jan"} {
			recs, err := s.FindPNRsByFlight(ctx, "UA7", date, 0)
			if got := locatorsOf(recs); err != nil || got != "DATE00 DATE01 DATE02" {
				t.Errorf("flight UA7 on %s has %q, %v, want the 3 records of 24 January", date, got, err)
			}
			if got := strings.Join(daySorted(readDay(t, s, "UA", date)), " "); got != "DATE00 DATE01 DATE02" {
				t.Errorf("the day of UA on %s is %q, want the 3 records of 24 January", date, got)
			}
			if got := len(readHoldings(t, s, "UA", date)); got != 3 {
				t.Errorf("the day of UA on %s has %d holdings, want 3", date, got)
			}
		}
	})
}

// The load of 5,000 records in batches of 2,000, each record of the size
// of a booking with a ticket. With the index of the whole state a load
// took longer: that index was the largest part of a write (CHANGELOG.md).
func BenchmarkPostgresLoad(b *testing.B) {
	pg := benchStore(b)
	ctx := context.Background()
	if _, err := pg.pool.Exec(ctx, `TRUNCATE queue_item, pnr_event, pnr, message`); err != nil {
		b.Fatalf("truncate: %v", err)
	}
	node := pg.Node("load")
	now := time.Now().UTC()
	day := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	var wide strings.Builder
	for i := 0; wide.Len() < 1100; i++ {
		fmt.Fprintf(&wide, "REMARK %d OF THE BOOKING ", i*7919)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for from := 0; from < 5000; from += 2000 {
			var recs []*pnr.PNR
			for j := from; j < min(from+2000, 5000); j++ {
				n := benchSeq.Add(1)
				recs = append(recs, &pnr.PNR{RecordLocator: fmt.Sprintf("L%d-%d", benchRun, n), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
					Passengers: []pnr.Passenger{{Ref: 1, Surname: "PAX", Given: "T"}},
					Remarks:    []pnr.Remark{{Text: wide.String()}},
					Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "UA", FlightNum: fmt.Sprintf("%04d", 1+j/40),
						Class: "Y", Board: "ORD", Off: "DEN", Status: "HK", Seats: 2, WireDate: "24JAN", Depart: day}},
					Tickets: []pnr.Ticket{{Number: pnr.TicketNumber{AirlineCode: "016", Serial: fmt.Sprintf("%010d", n)}, PaxRef: 1}}})
			}
			if err := node.LoadPNRs(ctx, recs, "bench"); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// A key narrows and the record decides. The parts of a key are joined
// with a character that a part can hold: the locator C of the owner A|B
// and the locator B|C of the owner A have 1 key. The lookup of each gives
// its own record, on each store, also when the other record is the newer.
func TestTheLocatorOfARecordIsNotTheLocatorOfAnotherWithItsKey(t *testing.T) {
	eachBackend(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		at := time.Now().UTC().Add(-time.Hour)
		for i, l := range []pnr.ExternalLocator{{Owner: "A|B", Value: "C"}, {Owner: "A", Value: "B|C"}} {
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("SAME%02d", i), Status: pnr.StatusOpen, CreatedAt: at, UpdatedAt: at.Add(time.Duration(i) * time.Minute), Locators: []pnr.ExternalLocator{l}}
			if err := s.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
		}
		if keyOfLocator("A|B", "C") != keyOfLocator("A", "B|C") {
			t.Fatal("the 2 locators have 2 keys: the test holds the lookup to nothing")
		}
		for want, q := range map[string][2]string{"SAME00": {"A|B", "C"}, "SAME01": {"A", "B|C"}} {
			p, err := s.FindPNRByExternalLocator(ctx, q[0], q[1])
			if err != nil || p == nil || p.RecordLocator != want {
				t.Errorf("the locator %q of %q gives %v, %v, want %s", q[1], q[0], p, err, want)
			}
		}
		if p, err := s.FindPNRByExternalLocator(ctx, "A|B|C", "X"); err != nil || p != nil {
			t.Errorf("a locator that no record has gives %v, %v", p, err)
		}
		// A record with 2 locators: Q|R of the owner P, and R of the owner
		// Z. It has the key of the locator R of the owner P|Q, and it has
		// a locator R. It does not have the locator R of the owner P|Q.
		two := &pnr.PNR{RecordLocator: "TWO00", Status: pnr.StatusOpen, CreatedAt: at, UpdatedAt: at,
			Locators: []pnr.ExternalLocator{{Owner: "P", Value: "Q|R"}, {Owner: "Z", Value: "R"}}}
		if err := s.CreatePNR(ctx, two, nil); err != nil {
			t.Fatal(err)
		}
		if p, err := s.FindPNRByExternalLocator(ctx, "P|Q", "R"); err != nil || p != nil {
			t.Errorf("the locator R of the owner P|Q gives %v, %v, want no record", p, err)
		}
		if p, err := s.FindPNRByExternalLocator(ctx, "Z", "R"); err != nil || p == nil || p.RecordLocator != "TWO00" {
			t.Errorf("the locator R of the owner Z gives %v, %v, want TWO00", p, err)
		}
	})
}

// The keys of a record are compared byte by byte: the column has the
// collation "C", in the table and in each partition. With the collation of
// a language the index of the keys cost more at a load than the index of
// the whole state, which it takes the place of (migration 0010 has the
// figures). A schema with 1 record has the table and 1 partition or more.
func TestTheKeysOfARecordAreComparedByteByByte(t *testing.T) {
	pg := freshSchema(t, "jetway_keys_collation_test")
	ctx := context.Background()
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := &pnr.PNR{RecordLocator: "CLLTN1", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "UA", FlightNum: "0182", WireDate: "24JAN", Board: "ORD", Off: "DEN", Class: "Y", Status: "HK", Seats: 1,
			Depart: time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)}}}
	if err := pg.Node("UA").CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := pg.pool.Query(ctx, `SELECT a.attrelid::regclass::text, c.collname
		FROM pg_attribute a
		JOIN pg_collation c ON c.oid = a.attcollation
		JOIN pg_class t ON t.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema() AND a.attname = 'keys' AND t.relkind IN ('r', 'p')
		  AND (t.relname = 'pnr' OR t.oid IN (SELECT inhrelid FROM pg_inherits WHERE inhparent = 'pnr'::regclass))`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables := 0
	for rows.Next() {
		var table, collation string
		if err := rows.Scan(&table, &collation); err != nil {
			t.Fatal(err)
		}
		tables++
		if collation != "C" {
			t.Errorf("the keys of %s have the collation %q, want C", table, collation)
		}
	}
	if tables < 2 {
		t.Errorf("%d tables have the column of the keys, want the record table and 1 partition or more", tables)
	}
}
