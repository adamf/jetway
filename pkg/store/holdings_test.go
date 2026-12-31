package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// The tests in this file are about the holdings of 1 day, and about the
// lookups of a store that has the book of a large carrier.
//
// HoldingsOnDate gives the records that PNRsOnDate gives, each with its
// segments and with no other part. The lookups by flight, by ticket number
// and by the locator of another system read the rows that they find. They
// do not read the book.

func holdingsReader(t testing.TB, s Store) HoldingsReader {
	t.Helper()
	hr, ok := s.(HoldingsReader)
	if !ok {
		t.Fatalf("%T does not read the holdings of a day", s)
	}
	return hr
}

// readHoldings gives the holdings of a day by the id of their record. A
// record that comes 2 times fails the test.
func readHoldings(t *testing.T, s Store, carrier, date string) map[string]Holding {
	t.Helper()
	got := map[string]Holding{}
	err := holdingsReader(t, s).HoldingsOnDate(context.Background(), carrier, date, func(h *Holding) error {
		if _, twice := got[h.ID]; twice {
			t.Errorf("the holdings of %s on %s give record %s 2 times", carrier, date, h.RecordLocator)
		}
		got[h.ID] = *h
		return nil
	})
	if err != nil {
		t.Fatalf("HoldingsOnDate(%q, %q): %v", carrier, date, err)
	}
	return got
}

// segmentsJSON is the segments of a record as JSON. 2 lists of segments
// are the same when their JSON is the same: a time that went to a database
// and came back is the same moment with another location.
func segmentsJSON(t *testing.T, segs []pnr.Segment) string {
	t.Helper()
	raw, err := json.Marshal(segs)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// holdingsAgree fails the test when the holdings of a day are not the
// records of the day, each with its locator and each of its segments.
func holdingsAgree(t *testing.T, s Store, step, carrier, date string) int {
	t.Helper()
	want := map[string]*pnr.PNR{}
	err := dayReader(t, s).PNRsOnDate(context.Background(), carrier, date, func(p *pnr.PNR) error { want[p.ID] = p; return nil })
	if err != nil {
		t.Fatalf("PNRsOnDate(%q, %q): %v", carrier, date, err)
	}
	got := readHoldings(t, s, carrier, date)
	if len(got) != len(want) {
		t.Fatalf("%s, %s on %s: %d holdings and %d records of the day", step, carrier, date, len(got), len(want))
	}
	for id, p := range want {
		h, ok := got[id]
		if !ok {
			t.Fatalf("%s, %s on %s: record %s (%s) is in the day and has no holding", step, carrier, date, id, p.RecordLocator)
		}
		if h.RecordLocator != p.RecordLocator {
			t.Errorf("%s: the holding of %s has the locator %q, want %q", step, id, h.RecordLocator, p.RecordLocator)
		}
		if a, b := segmentsJSON(t, h.Segments), segmentsJSON(t, p.Segments); a != b {
			t.Errorf("%s: the holding of %s has other segments than the record:\n%s\n%s", step, p.RecordLocator, a, b)
		}
	}
	return len(want)
}

// The holdings of a day are the records of the day on each store, for
// each carrier and date of a random book of 400 records, also after
// records and segments are cancelled. The book has cancelled records,
// cancelled and waitlisted segments, segments that are not air segments
// and segments that another carrier flies.
func TestHoldingsAreTheRecordsOfTheDayWithTheirSegments(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		rng := rand.New(rand.NewSource(31))
		carriers := []string{"UA", "LH", "U2"}
		numbers := []string{"7", "007", "0007", "12", "0012", "300"}
		dates := []string{"24JAN", "25JAN"}
		seg := func() pnr.Segment {
			sg := dayAir(carriers[rng.Intn(3)], numbers[rng.Intn(len(numbers))], dates[rng.Intn(2)], "HK")
			switch rng.Intn(8) {
			case 0, 1:
				sg.Status = "XX"
			case 2:
				sg.Status = "HL"
			case 3:
				sg.Type = pnr.SegmentAux
			case 4:
				sg.OperatingCarrier = carriers[rng.Intn(3)]
			}
			return sg
		}
		now := time.Now().UTC()
		var book []*pnr.PNR
		for i := 0; i < 400; i++ {
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("HLD%03d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now}
			if rng.Intn(6) == 0 {
				p.Status = pnr.StatusCancelled
			}
			for j, n := 0, 1+rng.Intn(3); j < n; j++ {
				sg := seg()
				sg.Ref = j + 1
				p.Segments = append(p.Segments, sg)
			}
			book = append(book, p)
		}
		if err := s.LoadPNRs(ctx, book, "test"); err != nil {
			t.Fatalf("LoadPNRs: %v", err)
		}
		check := func(step string) {
			t.Helper()
			total := 0
			for _, carrier := range carriers {
				for _, date := range []string{"24JAN", "25JAN", "25jan"} {
					total += holdingsAgree(t, s, step, carrier, date)
				}
			}
			if total < 300 {
				t.Fatalf("%s: the days have %d records in all: the book does not test the read", step, total)
			}
		}
		check("the book as loaded")
		// Each 5th record loses its first segment, and each 7th is cancelled.
		for i, p := range book {
			if i%5 != 0 && i%7 != 0 {
				continue
			}
			cur, err := s.GetPNR(ctx, p.RecordLocator)
			if err != nil {
				t.Fatalf("GetPNR %s: %v", p.RecordLocator, err)
			}
			if i%5 == 0 {
				cur.Segments[0].Status = "XX"
			}
			if i%7 == 0 {
				cur.Status = pnr.StatusCancelled
			}
			if err := s.UpdatePNR(ctx, cur, cur.Version, []Event{{Type: "changed"}}); err != nil {
				t.Fatalf("UpdatePNR %s: %v", p.RecordLocator, err)
			}
		}
		check("after the cancellations")
	})
}

// The holdings of the book of dayBook, by hand: the day of UA on 24JAN is
// the 9 records that TestDayGivesTheLiveRecordsOfACarrierOnADate names, and
// the holding of DAY002 has its 2 segments, the one of 24JAN and the one of
// 25JAN.
func TestHoldingsOfTheSeededBook(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		got := readHoldings(t, s, "UA", "24JAN")
		var locators []string
		for _, h := range got {
			locators = append(locators, h.RecordLocator)
		}
		sort.Strings(locators)
		if want := daySorted(readDay(t, s, "UA", "24JAN")); !daySame(locators, want) {
			t.Fatalf("the holdings are of %v, and the day is %v", locators, want)
		}
		if len(got) == 0 {
			t.Fatal("the seeded book has no record of UA on 24JAN")
		}
		for _, h := range got {
			if h.ID == "" || h.RecordLocator == "" || len(h.Segments) == 0 {
				t.Errorf("a holding has no id, no locator or no segment: %+v", h)
			}
		}
	})
}

// A read with no carrier or no date is an error, an error of the caller
// stops the read and comes back unchanged, and a context that is done
// gives its own error.
func TestHoldingsHaveTheContractOfTheDay(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		hr := holdingsReader(t, s)
		ctx := context.Background()
		none := func(*Holding) error { t.Error("a read that is refused gave a holding"); return nil }
		if err := hr.HoldingsOnDate(ctx, "", "24JAN", none); err == nil {
			t.Error("a read with no carrier is no error")
		}
		if err := hr.HoldingsOnDate(ctx, "UA", "", none); err == nil {
			t.Error("a read with no date is no error")
		}
		stop := errors.New("the caller stops")
		calls := 0
		err := hr.HoldingsOnDate(ctx, "UA", "24JAN", func(*Holding) error { calls++; return stop })
		if err != stop || calls != 1 {
			t.Errorf("after the error of the caller: %d calls and %v, want 1 call and the error unchanged", calls, err)
		}
		done, cancel := context.WithCancel(ctx)
		cancel()
		if err := hr.HoldingsOnDate(done, "UA", "24JAN", none); !errors.Is(err, context.Canceled) {
			t.Errorf("a context that is done gives %v, want context.Canceled", err)
		}
	})
}

// The caller can change the holding that it gets: the store keeps its
// record.
func TestHoldingsInMemoryAreCopies(t *testing.T) {
	s := NewMem()
	seedDayBook(t, s)
	err := s.HoldingsOnDate(context.Background(), "UA", "24JAN", func(h *Holding) error {
		for i := range h.Segments {
			h.Segments[i].Status, h.Segments[i].Carrier = "XX", "ZZ"
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(readHoldings(t, s, "UA", "24JAN")); n != len(readDay(t, s, "UA", "24JAN")) || n == 0 {
		t.Fatalf("after a caller changed its holdings the day has %d holdings: the store gave its own segments", n)
	}
}

// A split store reads the holdings of its records store, and a records
// store with no such read is an error and not an empty day.
func TestHoldingsOfASplitStore(t *testing.T) {
	recs := NewMem()
	seedDayBook(t, recs)
	s := Split{Messages: NewMem(), Records: recs}
	if got, want := len(readHoldings(t, s, "UA", "24JAN")), len(readHoldings(t, recs, "UA", "24JAN")); got != want || got == 0 {
		t.Fatalf("the split store gives %d holdings and its records store %d", got, want)
	}
	bare := Split{Messages: NewMem(), Records: noDay{recs}}
	err := bare.HoldingsOnDate(context.Background(), "UA", "24JAN", func(*Holding) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "cannot read the holdings of a day") {
		t.Fatalf("a records store with no read of the holdings gives %v", err)
	}
}

// The view of a node reads the holdings of that node, and a record whose
// segments it cannot decode is an error that names the record.
func TestHoldingsInPostgresStayInTheirNodeAndRefuseWhatTheyCannotDecode(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	seedDayBook(t, pg.Node("one"))
	other := pg.Node("two")
	now := time.Now().UTC()
	if err := other.CreatePNR(ctx, &pnr.PNR{RecordLocator: "OTHER1", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{dayAir("UA", "0900", "24JAN", "HK")}}, nil); err != nil {
		t.Fatal(err)
	}
	for id, h := range readHoldings(t, pg.Node("one"), "UA", "24JAN") {
		if h.RecordLocator == "OTHER1" {
			t.Fatalf("the holdings of node one have record %s of node two", id)
		}
	}
	if got := readHoldings(t, other, "UA", "24JAN"); len(got) != 1 {
		t.Fatalf("node two has %d holdings, want its 1 record", len(got))
	}
	tag, err := pg.pool.Exec(ctx, `UPDATE pnr SET state = jsonb_set(state, '{segments,0,seats}', '"two"') WHERE record_locator = 'OTHER1'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the change to OTHER1: %d rows, %v", tag.RowsAffected(), err)
	}
	var id string
	if err := pg.pool.QueryRow(ctx, `SELECT id FROM pnr WHERE record_locator = 'OTHER1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	err = other.HoldingsOnDate(ctx, "UA", "24JAN", func(*Holding) error { return nil })
	if err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("the read of a record that cannot be decoded gives %v, want an error that names %s", err, id)
	}
}

// bigNode loads a node with the book of 1 carrier on 1 date: flights of
// 40 bookings, each booking with 1 ticket. It returns the view of the node.
// A second node of the same database has as many records of another
// carrier, as the database of a platform that hosts 2 carriers has.
//
// Each record has a remark of 1,100 characters, and its state is more than
// 1,024 bytes, as the state of a booking with a ticket is. PostgreSQL keeps
// no histogram of a column whose values are wider than that. With no
// histogram it expects 1 record in 100 to match a containment, and that
// figure is what made the lookups read the book.
func bigNode(t testing.TB, pg *Postgres, records int) *Postgres {
	t.Helper()
	ctx := context.Background()
	node := pg.Node("big")
	now := time.Now().UTC()
	day := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	var wide strings.Builder
	for i := 0; wide.Len() < 1100; i++ {
		fmt.Fprintf(&wide, "REMARK %d OF THE BOOKING ", i*7919)
	}
	const batch = 5000
	for _, book := range []struct {
		node           *Postgres
		prefix         string
		carrier, plate string
	}{{node, "BIG", "UA", "016"}, {pg.Node("other"), "OTH", "LH", "220"}} {
		for from := 0; from < records; from += batch {
			var recs []*pnr.PNR
			for i := from; i < min(from+batch, records); i++ {
				recs = append(recs, &pnr.PNR{RecordLocator: fmt.Sprintf("%s%06d", book.prefix, i), Status: pnr.StatusOpen,
					CreatedAt: now.Add(time.Duration(i) * time.Millisecond), UpdatedAt: now.Add(time.Duration(i) * time.Millisecond),
					Passengers: []pnr.Passenger{{Ref: 1, Surname: "PAX", Given: "T"}},
					Remarks:    []pnr.Remark{{Text: wide.String()}},
					Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: book.carrier, FlightNum: fmt.Sprintf("%04d", 1+i/40),
						Class: "Y", Board: "ORD", Off: "DEN", Status: "HK", Seats: 2, WireDate: "24JAN", Depart: day}},
					Tickets: []pnr.Ticket{{Number: pnr.TicketNumber{AirlineCode: book.plate, Serial: fmt.Sprintf("%010d", i)}, PaxRef: 1}}})
			}
			if err := book.node.LoadPNRs(ctx, recs, "test"); err != nil {
				t.Fatalf("LoadPNRs: %v", err)
			}
		}
	}
	// The planner has the statistics of the book, and the GIN index has
	// each record in its tree, as they are after the autovacuum of a
	// database that runs. Before it, the index keeps the new records in a
	// list that each lookup reads to its end.
	if _, err := pg.pool.Exec(ctx, `VACUUM (ANALYZE) pnr`); err != nil {
		t.Fatalf("vacuum: %v", err)
	}
	return node
}

// buffersOf runs a query under EXPLAIN and gives the buffers of the
// database that the query read: the pages of the tables and the indexes.
func buffersOf(t *testing.T, pg *Postgres, sql string, args ...any) int {
	t.Helper()
	var raw []byte
	if err := pg.pool.QueryRow(context.Background(), `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+sql, args...).Scan(&raw); err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plans []struct {
		Plan struct {
			Hit  int `json:"Shared Hit Blocks"`
			Read int `json:"Shared Read Blocks"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("the plan of the query: %v\n%s", err, raw)
	}
	return plans[0].Plan.Hit + plans[0].Plan.Read
}

// A lookup reads the rows that it finds and not the book. The node has
// 20,000 records and a second node has as many: the 2 books are more than
// 1,000 pages. The lookup of a ticket number that no record has, of a
// locator that no record has and of a flight with 40 bookings each read 60
// pages at the most. The same queries run through the store and give the
// right answers.
//
// With the order and the limit beside the containment, the planner took
// the rows in the order of an index and tested each record of the node.
// The lookup of the ticket number then read each page of the node. With
// the node as a test that an index has, the planner read each entry of the
// node in that index, more than 60 pages here.
//
// The store asks for pages of 500 rows of a flight. In a book of this
// size the planner expects 400 matches of 2 spellings, and the order of
// the index is of no use to it for 500 rows. The test asks the same query
// for a page of 5 rows, which is to the 400 as a page of 500 is to the
// matches that the planner expects in a book of 2 million records.
func TestALookupInPostgresDoesNotReadTheBook(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	const records = 20000
	node := bigNode(t, pg, records)
	var pages int
	if err := pg.pool.QueryRow(ctx, `SELECT coalesce(sum(relpages), 0) FROM pg_class WHERE relkind = 'r' AND relname LIKE 'pnr\_%' AND relname NOT LIKE 'pnr\_event%'`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if pages < 1000 {
		t.Fatalf("the book has %d pages: it is too small to tell a lookup from a read of the book", pages)
	}
	const most = 60
	ticket := func(serial string) string {
		return `{"tickets":[{"number":{"airline_code":"016","serial":"` + serial + `"}}]}`
	}
	flight := func(number string) string {
		return `{"segments":[{"carrier":"UA","flight_num":"` + number + `","wire_date":"24JAN"}]}`
	}
	for _, c := range []struct {
		what string
		sql  string
		args []any
	}{
		{"a ticket number that no record has", findOneSQL, []any{ticket("9999999999"), "big"}},
		{"the ticket number of the oldest record", findOneSQL, []any{ticket("0000000000"), "big"}},
		{"a locator of another system that no record has", findOneSQL, []any{`{"locators":[{"value":"NOSUCH"}]}`, "big"}},
		{"a flight with 40 bookings, in 2 spellings", onFlightSQL(2), []any{flight("7"), flight("0007"), string(pnr.StatusCancelled), false, "big", 500, 0}},
		{"a page of 5 of a flight with 40 bookings, in 2 spellings", onFlightSQL(2), []any{flight("7"), flight("0007"), string(pnr.StatusCancelled), false, "big", 5, 0}},
		{"a flight with no booking, in 3 spellings", onFlightSQL(3), []any{flight("9"), flight("009"), flight("9009"), string(pnr.StatusCancelled), false, "big", 500, 0}},
	} {
		if got := buffersOf(t, pg, c.sql, c.args...); got > most {
			t.Errorf("the lookup of %s read %d pages of a book of %d pages, want %d at the most", c.what, got, pages, most)
		}
	}
	// The answers of the store.
	if p, err := node.FindPNRByDocument(ctx, "0169999999999"); err != nil || p != nil {
		t.Errorf("a ticket number that no record has gives %v, %v", p, err)
	}
	if p, err := node.FindPNRByDocument(ctx, "0160000000123"); err != nil || p == nil || p.RecordLocator != "BIG000123" {
		t.Errorf("the ticket of BIG000123 gives %v, %v", p, err)
	}
	if p, err := pg.Node("other").FindPNRByDocument(ctx, "0160000000123"); err != nil || p != nil {
		t.Errorf("another node finds the ticket of BIG000123: %v, %v", p, err)
	}
	recs, err := node.FindPNRsByFlight(ctx, "UA7", "24JAN", 0)
	if err != nil || len(recs) != 40 {
		t.Fatalf("flight UA7 gives %d records and %v, want the 40 of BIG000240 to BIG000279", len(recs), err)
	}
	// The newest record comes first.
	if recs[0].RecordLocator != "BIG000279" || recs[39].RecordLocator != "BIG000240" {
		t.Errorf("flight UA7 gives %s first and %s last, want BIG000279 and BIG000240", recs[0].RecordLocator, recs[39].RecordLocator)
	}
	if recs, err := pg.Node("other").FindPNRsByFlight(ctx, "UA7", "24JAN", 0); err != nil || len(recs) != 0 {
		t.Errorf("another node finds %d records of flight UA7: %v", len(recs), err)
	}
	if got := len(readHoldings(t, node, "UA", "24JAN")); got != records {
		t.Errorf("the holdings of the day are %d, want %d", got, records)
	}
}

// benchDayBook is a book in memory of 1 carrier on 1 date, each record
// with 2 passengers, 1 ticket, 2 contacts and 1 segment.
func benchDayBook(b *testing.B, records int) *Mem {
	b.Helper()
	s := NewMem()
	now := time.Now().UTC()
	day := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	recs := make([]*pnr.PNR, 0, records)
	for i := 0; i < records; i++ {
		recs = append(recs, &pnr.PNR{RecordLocator: fmt.Sprintf("M%06d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "PAX", Given: "A"}, {Ref: 2, Surname: "PAX", Given: "B"}},
			Contacts:   []pnr.Contact{{Type: "phone", Text: "ORD 312-555-0100"}, {Type: "email", Text: "A.PAX//EXAMPLE.NET"}},
			Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "UA", FlightNum: fmt.Sprintf("%04d", 1+i/40),
				Class: "Y", Board: "ORD", Off: "DEN", Status: "HK", Seats: 2, WireDate: "24JAN", Depart: day}},
			Tickets: []pnr.Ticket{{Number: pnr.TicketNumber{AirlineCode: "016", Serial: fmt.Sprintf("%010d", i)}, PaxRef: 1}}})
	}
	if err := s.LoadPNRs(context.Background(), recs, "bench"); err != nil {
		b.Fatal(err)
	}
	return s
}

// The 2 reads of a day of 50,000 records in memory. The read of the
// holdings copies the segments of each record, and the read of the day
// copies each record and sorts them.
func BenchmarkMemDay(b *testing.B) {
	s := benchDayBook(b, 50000)
	ctx := context.Background()
	b.Run("PNRsOnDate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			n := 0
			if err := s.PNRsOnDate(ctx, "UA", "24JAN", func(*pnr.PNR) error { n++; return nil }); err != nil || n != 50000 {
				b.Fatalf("%d records, %v", n, err)
			}
		}
	})
	b.Run("HoldingsOnDate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			n := 0
			if err := s.HoldingsOnDate(ctx, "UA", "24JAN", func(*Holding) error { n++; return nil }); err != nil || n != 50000 {
				b.Fatalf("%d holdings, %v", n, err)
			}
		}
	})
}

// The reads and the lookups of a node of 30,000 records in PostgreSQL
// (JETWAY_TEST_DSN), beside a second node of 30,000. JETWAY_BENCH_RECORDS
// sets another count: the lookups of v0.1.140 read the book from about
// 250,000 records.
func BenchmarkPostgresBigNode(b *testing.B) {
	pg := benchStore(b)
	ctx := context.Background()
	if _, err := pg.pool.Exec(ctx, `TRUNCATE queue_item, pnr_event, pnr, message`); err != nil {
		b.Fatalf("truncate: %v", err)
	}
	records := 30000
	if v := os.Getenv("JETWAY_BENCH_RECORDS"); v != "" {
		if _, err := fmt.Sscan(v, &records); err != nil {
			b.Fatal(err)
		}
	}
	node := bigNode(b, pg, records)
	b.Run("PNRsOnDate", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			n := 0
			if err := node.PNRsOnDate(ctx, "UA", "24JAN", func(*pnr.PNR) error { n++; return nil }); err != nil || n != records {
				b.Fatalf("%d records, %v", n, err)
			}
		}
	})
	b.Run("HoldingsOnDate", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			n := 0
			if err := node.HoldingsOnDate(ctx, "UA", "24JAN", func(*Holding) error { n++; return nil }); err != nil || n != records {
				b.Fatalf("%d holdings, %v", n, err)
			}
		}
	})
	b.Run("FindPNRsByFlight", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			// A number below 1000 has 2 spellings or 3.
			recs, err := node.FindPNRsByFlight(ctx, fmt.Sprintf("UA%d", 1+i%500), "24JAN", 0)
			if err != nil || len(recs) != 40 {
				b.Fatalf("%d records, %v", len(recs), err)
			}
		}
	})
	b.Run("FindPNRByDocumentThatIsNotThere", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if p, err := node.FindPNRByDocument(ctx, "0169999999999"); err != nil || p != nil {
				b.Fatalf("%v, %v", p, err)
			}
		}
	})
}
