package store

import (
	"context"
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

// The tests in this file are about the book of 1 day: the records that
// PNRsOnDate gives for a carrier and a wire date.
//
// A caller that needs the day of a carrier had 1 way to get it: a lookup
// by flight for each flight, each with a limit. The day must be the same
// records, in 1 read that has no limit.

// eachDayStore runs fn on a split store, on a memory store and, when
// JETWAY_TEST_DSN is set, on Postgres. Each store starts empty.
func eachDayStore(t *testing.T, fn func(t *testing.T, s Store)) {
	t.Helper()
	t.Run("split", func(t *testing.T) { fn(t, Split{Messages: NewMem(), Records: NewMem()}) })
	eachBackend(t, fn)
}

func dayAir(carrier, num, date, status string) pnr.Segment {
	return pnr.Segment{Type: pnr.SegmentAir, Carrier: carrier, FlightNum: num, WireDate: date,
		Board: "ORD", Off: "DEN", Class: "Y", Status: status, Seats: 1}
}

// dayFlownBy is a segment with an operating carrier: a codeshare segment.
func dayFlownBy(seg pnr.Segment, operating string) pnr.Segment {
	seg.OperatingCarrier = operating
	return seg
}

// dayBook is the book of these tests. The ids are not in the order of the
// rows, and thus a read in the order of the rows fails the tests.
//
// The day of UA on 24JAN, in the order of the ids:
//
//	D02 DAY003  UA200 and UA300 on 24JAN: 2 segments of the day, 1 record
//	D03 DAY012  UA100 on 24JAN is cancelled, UA0100 on 24JAN is live
//	D05 DAY002  UA100 on 24JAN
//	D06 DAY009  UA700 on 24JAN, and LH flies it
//	D08 DAY011  UA900 on 24JAN, on the waitlist (HL)
//	D09 DAY001  UA0100 on 24JAN: the flight of DAY002 with zeros
//	D11 DAY013  LH1 on 24JAN, then UA1000 on 24JAN
//
// Not in that day:
//
//	D01 DAY004  UA400 on 25JAN: a different date
//	D04 DAY005  LH400 on 24JAN: a different carrier
//	D07 DAY006  UA100 on 24JAN at HK, and the record is cancelled
//	D10 DAY007  UA500 on 24JAN is cancelled (XX), UA600 on 25JAN is live
//	D12 DAY008  LH9100 on 24JAN, and UA flies it: LH sells it
//	D13 DAY010  a segment of UA on 24JAN that is not an air segment
//	D14 DAY014  U20001 on 24JAN: a different carrier
//	D15 DAY015  "ua"100 on 24JAN: the carrier is exact
//
// The lookup by flight gives the same answer for each row. A cancelled
// record and a cancelled segment are in no answer. The carrier is the
// marketing carrier.
var dayBook = []struct {
	id, locator string
	status      pnr.Status
	segments    []pnr.Segment
}{
	{"D09", "DAY001", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "0100", "24JAN", "HK")}},
	{"D05", "DAY002", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "100", "24JAN", "HK")}},
	{"D02", "DAY003", pnr.StatusTicketed, []pnr.Segment{dayAir("UA", "200", "24JAN", "HK"), dayAir("UA", "300", "24JAN", "HK")}},
	{"D01", "DAY004", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "400", "25JAN", "HK")}},
	{"D04", "DAY005", pnr.StatusOpen, []pnr.Segment{dayAir("LH", "400", "24JAN", "HK")}},
	{"D07", "DAY006", pnr.StatusCancelled, []pnr.Segment{dayAir("UA", "100", "24JAN", "HK")}},
	{"D10", "DAY007", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "500", "24JAN", "XX"), dayAir("UA", "600", "25JAN", "HK")}},
	{"D12", "DAY008", pnr.StatusOpen, []pnr.Segment{dayFlownBy(dayAir("LH", "9100", "24JAN", "HK"), "UA")}},
	{"D06", "DAY009", pnr.StatusOpen, []pnr.Segment{dayFlownBy(dayAir("UA", "700", "24JAN", "HK"), "LH")}},
	{"D13", "DAY010", pnr.StatusOpen, []pnr.Segment{{Type: pnr.SegmentAux, Carrier: "UA", FlightNum: "800", WireDate: "24JAN", Status: "HK", Seats: 1}}},
	{"D08", "DAY011", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "900", "24JAN", "HL")}},
	{"D03", "DAY012", pnr.StatusOpen, []pnr.Segment{dayAir("UA", "100", "24JAN", "XX"), dayAir("UA", "0100", "24JAN", "HK")}},
	{"D11", "DAY013", pnr.StatusOpen, []pnr.Segment{dayAir("LH", "1", "24JAN", "HK"), dayAir("UA", "1000", "24JAN", "HK")}},
	{"D14", "DAY014", pnr.StatusOpen, []pnr.Segment{dayAir("U2", "0001", "24JAN", "HK")}},
	{"D15", "DAY015", pnr.StatusOpen, []pnr.Segment{dayAir("ua", "100", "24JAN", "HK")}},
}

// dayOfUA is the day of UA on 24JAN in dayBook, in the order of the ids.
var dayOfUA = []string{"DAY003", "DAY012", "DAY002", "DAY009", "DAY011", "DAY001", "DAY013"}

func seedDayBook(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	for _, row := range dayBook {
		p := &pnr.PNR{ID: row.id, RecordLocator: row.locator, Status: row.status, CreatedAt: now, UpdatedAt: now,
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN", Title: "MR"}},
			Segments:   append([]pnr.Segment(nil), row.segments...)}
		for i := range p.Segments {
			p.Segments[i].Ref = i + 1
		}
		if err := s.CreatePNR(ctx, p, []Event{{Type: "created"}}); err != nil {
			t.Fatalf("CreatePNR %s: %v", row.locator, err)
		}
	}
}

func dayReader(t *testing.T, s Store) DayReader {
	t.Helper()
	dr, ok := s.(DayReader)
	if !ok {
		t.Fatalf("%T does not read a day", s)
	}
	return dr
}

// readDay gives the locators of a day in the order of the read. A record
// that comes 2 times fails the test.
func readDay(t *testing.T, s Store, carrier, date string) []string {
	t.Helper()
	var got []string
	seen := map[string]bool{}
	err := dayReader(t, s).PNRsOnDate(context.Background(), carrier, date, func(p *pnr.PNR) error {
		if seen[p.ID] {
			t.Errorf("the day of %s on %s gives record %s 2 times", carrier, date, p.RecordLocator)
		}
		seen[p.ID] = true
		got = append(got, p.RecordLocator)
		return nil
	})
	if err != nil {
		t.Fatalf("PNRsOnDate(%q, %q): %v", carrier, date, err)
	}
	return got
}

// dayByFlight gives the locators that the lookup by flight gives for a
// date, for each of the flights, as 1 sorted set.
func dayByFlight(t *testing.T, s Store, flights []string, date string) []string {
	t.Helper()
	set := map[string]bool{}
	for _, f := range flights {
		recs, err := s.FindPNRsByFlight(context.Background(), f, date, 0)
		if err != nil {
			t.Fatalf("FindPNRsByFlight(%q, %q): %v", f, date, err)
		}
		for _, p := range recs {
			set[p.RecordLocator] = true
		}
	}
	out := make([]string, 0, len(set))
	for loc := range set {
		out = append(out, loc)
	}
	sort.Strings(out)
	return out
}

func daySorted(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func daySame(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

// The day is the live records of the carrier on the date, each 1 time, in
// the order of the ids. The comments on dayBook give the reason for each
// record.
func TestDayGivesTheLiveRecordsOfACarrierOnADate(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		for _, c := range []struct {
			carrier, date string
			want          []string
		}{
			{"UA", "24JAN", dayOfUA},
			// The date ignores case.
			{"UA", "24jan", dayOfUA},
			{"UA", "25JAN", []string{"DAY004", "DAY007"}},
			{"LH", "24JAN", []string{"DAY005", "DAY013", "DAY008"}},
			{"U2", "24JAN", []string{"DAY014"}},
			// The carrier does not ignore case.
			{"ua", "24JAN", []string{"DAY015"}},
			{"UA", "26JAN", nil},
			{"ZZ", "24JAN", nil},
		} {
			got := readDay(t, s, c.carrier, c.date)
			if !daySame(got, c.want) {
				t.Errorf("the day of %s on %s is %v, want %v", c.carrier, c.date, got, c.want)
			}
			// 2 reads of 1 book give 1 order.
			if again := readDay(t, s, c.carrier, c.date); !daySame(again, got) {
				t.Errorf("the second read of %s on %s gives %v, and the first gave %v", c.carrier, c.date, again, got)
			}
		}
	})
}

// dayFlights gives each flight of a carrier that a set of records names,
// as the records spell it.
func dayFlights(recs []*pnr.PNR, carrier string) []string {
	set := map[string]bool{}
	for _, p := range recs {
		for _, sg := range p.Segments {
			if sg.Carrier == carrier {
				set[sg.Carrier+sg.FlightNum] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// The caller relies on this: the day of a carrier is the records that the
// lookup by flight gives for the flights of the carrier, and no others.
func TestDayAgreesWithTheLookupByFlight(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		var book []*pnr.PNR
		for _, row := range dayBook {
			book = append(book, &pnr.PNR{Segments: row.segments})
		}
		// The flights of UA in dayBook, each spelling: UA0100, UA100, UA1000,
		// UA200, UA300, UA400, UA500, UA600, UA700, UA800 and UA900.
		if n := len(dayFlights(book, "UA")); n != 11 {
			t.Fatalf("dayBook names %d flights of UA, want 11", n)
		}
		for _, carrier := range []string{"UA", "LH", "U2", "ua"} {
			for _, date := range []string{"24JAN", "25JAN", "24jan"} {
				day := daySorted(readDay(t, s, carrier, date))
				union := dayByFlight(t, s, dayFlights(book, carrier), date)
				if !daySame(day, union) {
					t.Errorf("%s on %s: the day gives %v and the flights give %v", carrier, date, day, union)
				}
			}
		}
		if day := daySorted(readDay(t, s, "UA", "24JAN")); !daySame(day, daySorted(dayOfUA)) {
			t.Errorf("the day of UA on 24JAN is %v, want %v", day, daySorted(dayOfUA))
		}
	})
}

// The same agreement on a book that is not written by hand: 400 records
// with 1 to 3 segments, and then 150 changes to them.
func TestDayAgreesWithTheLookupByFlightOnARandomBook(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		rng := rand.New(rand.NewSource(24))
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
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("RND%03d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now}
			if rng.Intn(6) == 0 {
				p.Status = pnr.StatusCancelled
			}
			for range 1 + rng.Intn(3) {
				p.Segments = append(p.Segments, seg())
			}
			book = append(book, p)
		}
		if err := s.LoadPNRs(ctx, book, "test"); err != nil {
			t.Fatalf("LoadPNRs: %v", err)
		}
		check := func(step string) {
			t.Helper()
			for _, carrier := range carriers {
				for _, date := range []string{"24JAN", "25JAN", "25jan"} {
					got := readDay(t, s, carrier, date)
					union := dayByFlight(t, s, dayFlights(book, carrier), date)
					if !daySame(daySorted(got), union) {
						t.Fatalf("%s, %s on %s: the day gives %d records and the flights give %d:\n%v\n%v",
							step, carrier, date, len(got), len(union), daySorted(got), union)
					}
					if len(got) == 0 {
						t.Fatalf("%s, %s on %s: the day is empty, and the test proves nothing", step, carrier, date)
					}
				}
			}
		}
		check("after the load")
		for i := 0; i < 150; i++ {
			p, err := s.GetPNR(ctx, book[rng.Intn(len(book))].RecordLocator)
			if err != nil {
				t.Fatal(err)
			}
			switch rng.Intn(4) {
			case 0:
				p.Status = pnr.StatusCancelled
			case 1:
				p.Status = pnr.StatusOpen
			case 2:
				p.Segments = append(p.Segments, seg())
			default:
				p.Segments = []pnr.Segment{seg()}
			}
			if err := s.UpdatePNR(ctx, p, p.Version, nil); err != nil {
				t.Fatal(err)
			}
			// The flights are those that the book names now.
			book = append(book, p)
		}
		check("after the changes")
	})
}

// An error from the caller stops the read at that record, and the read
// returns the same error value.
func TestDayStopsAtTheErrorOfTheCaller(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		stop := errors.New("the caller stops")
		calls := 0
		err := dayReader(t, s).PNRsOnDate(context.Background(), "UA", "24JAN", func(*pnr.PNR) error {
			calls++
			return stop
		})
		if err != stop {
			t.Errorf("the read returns %v, want the error of the caller unchanged", err)
		}
		if calls != 1 {
			t.Errorf("the caller got %d records after its error at the first, want 1 call", calls)
		}
	})
}

// A context that is done stops the read, and the read returns the error
// of the context. It does not return nil for a part of the day.
func TestDayStopsWhenTheContextEnds(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		dr := dayReader(t, s)

		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		err := dr.PNRsOnDate(cancelled, "UA", "24JAN", func(*pnr.PNR) error { calls++; return nil })
		if err != context.Canceled || calls != 0 {
			t.Errorf("a cancelled context: error %v and %d calls, want context.Canceled and 0 calls", err, calls)
		}
		// A day with no records is not an answer from a read that did not
		// run.
		if err := dr.PNRsOnDate(cancelled, "UA", "26JAN", func(*pnr.PNR) error { return nil }); err != context.Canceled {
			t.Errorf("a cancelled context and a day with no records: error %v, want context.Canceled", err)
		}

		expired, done := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer done()
		calls = 0
		err = dr.PNRsOnDate(expired, "UA", "24JAN", func(*pnr.PNR) error { calls++; return nil })
		if err != context.DeadlineExceeded || calls != 0 {
			t.Errorf("an expired context: error %v and %d calls, want context.DeadlineExceeded and 0 calls", err, calls)
		}

		// The context ends while the read runs: the day has 7 records and
		// the caller gets 1.
		during, stop := context.WithCancel(context.Background())
		defer stop()
		calls = 0
		err = dr.PNRsOnDate(during, "UA", "24JAN", func(*pnr.PNR) error { calls++; stop(); return nil })
		if err != context.Canceled || calls != 1 {
			t.Errorf("a context cancelled at the first record: error %v and %d calls, want context.Canceled and 1 call", err, calls)
		}
	})
}

// A read with no carrier or no date is an error. It is not the day of
// every carrier or the book of every date.
func TestDayNeedsACarrierAndADate(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		for _, c := range []struct{ carrier, date string }{{"", "24JAN"}, {"UA", ""}, {"", ""}} {
			calls := 0
			err := dayReader(t, s).PNRsOnDate(context.Background(), c.carrier, c.date, func(*pnr.PNR) error { calls++; return nil })
			if err == nil || calls != 0 {
				t.Errorf("carrier %q and date %q: error %v and %d records, want an error and no records", c.carrier, c.date, err, calls)
			}
		}
	})
}

// The caller owns the record that it gets, and it can use the store
// while the read runs. A memory store that holds its lock while the
// caller runs stops here: the write waits for the lock for ever.
func TestDayLetsTheCallerUseTheStore(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		seedDayBook(t, s)
		ctx := context.Background()
		dr := dayReader(t, s)
		var got []string
		done := make(chan error, 1)
		go func() {
			done <- dr.PNRsOnDate(ctx, "UA", "24JAN", func(p *pnr.PNR) error {
				got = append(got, p.RecordLocator)
				// A change to the record is not a change to the store.
				p.Passengers[0].Surname = "JONES"
				kept, err := s.GetPNR(ctx, p.RecordLocator)
				if err != nil {
					return err
				}
				if kept.Passengers[0].Surname != "SMITH" {
					return fmt.Errorf("%s: the store has the change of the caller before a write", p.RecordLocator)
				}
				// The record has the version of the store, and the store
				// takes the write. The write cancels the record.
				p.Status = pnr.StatusCancelled
				if err := s.UpdatePNR(ctx, p, p.Version, []Event{{Type: "cancelled"}}); err != nil {
					return fmt.Errorf("%s: UpdatePNR at version %d: %w", p.RecordLocator, p.Version, err)
				}
				return nil
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the read did not end: the store holds its lock while the caller runs")
		}
		// The read gives the day as it was at its start: each write took a
		// record out of the day, and each record came 1 time.
		if !daySame(got, dayOfUA) {
			t.Errorf("the caller got %v, want %v", got, dayOfUA)
		}
		for _, loc := range dayOfUA {
			kept, err := s.GetPNR(ctx, loc)
			if err != nil {
				t.Fatal(err)
			}
			if kept.Version != 2 || kept.Passengers[0].Surname != "JONES" {
				t.Errorf("%s is at version %d with surname %s, want the write of the caller", loc, kept.Version, kept.Passengers[0].Surname)
			}
		}
		if after := readDay(t, s, "UA", "24JAN"); len(after) != 0 {
			t.Errorf("each record of the day is cancelled, and the day gives %v", after)
		}
	})
}

// The day has no limit. The lookups by flight stop at 10,000 records
// when the caller gives no limit, and they read pages of 500. This day
// has 12,000 records on 40 flights, and 3,000 records of the next day
// are in the book with them.
func TestDayHasNoLimit(t *testing.T) {
	eachDayStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		const onDay, offDay, flights = 12000, 3000, 40
		now := time.Now().UTC()
		var book []*pnr.PNR
		for i := 0; i < onDay+offDay; i++ {
			date := "24JAN"
			if i%5 == 4 {
				date = "25JAN"
			}
			book = append(book, &pnr.PNR{RecordLocator: fmt.Sprintf("B%05d", i), Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
				Segments: []pnr.Segment{dayAir("UA", fmt.Sprintf("%d", 1000+i%flights), date, "HK")}})
		}
		for from := 0; from < len(book); from += 5000 {
			if err := s.LoadPNRs(ctx, book[from:min(from+5000, len(book))], "test"); err != nil {
				t.Fatalf("LoadPNRs: %v", err)
			}
		}
		want := map[string]bool{}
		for _, p := range book {
			if p.Segments[0].WireDate == "24JAN" {
				want[p.RecordLocator] = true
			}
		}
		if len(want) != onDay {
			t.Fatalf("the book has %d records on the day, want %d", len(want), onDay)
		}
		var ids []string
		got := map[string]int{}
		err := dayReader(t, s).PNRsOnDate(ctx, "UA", "24JAN", func(p *pnr.PNR) error {
			ids = append(ids, p.ID)
			got[p.RecordLocator]++
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != onDay {
			t.Errorf("the day gives %d records, want %d", len(ids), onDay)
		}
		for loc, n := range got {
			if n != 1 || !want[loc] {
				t.Fatalf("%s comes %d times, and its place in the day is %v", loc, n, want[loc])
			}
		}
		for loc := range want {
			if got[loc] != 1 {
				t.Fatalf("%s is on the day and the read does not give it", loc)
			}
		}
		for i := 1; i < len(ids); i++ {
			if ids[i] <= ids[i-1] {
				t.Fatalf("the records are not in the order of their ids at %d: %s then %s", i, ids[i-1], ids[i])
			}
		}
		// The flights give the same 12,000 records, 300 for each flight.
		var keys []string
		for f := 0; f < flights; f++ {
			keys = append(keys, fmt.Sprintf("UA%d", 1000+f))
		}
		if union := dayByFlight(t, s, keys, "24JAN"); len(union) != onDay {
			t.Errorf("the flights give %d records, want %d", len(union), onDay)
		}
	})
}

// noDay is a records store that cannot read a day.
type noDay struct{ Store }

// A split store reads the day of its records store, and no record of its
// message store. With a records store that cannot read a day it gives an
// error and no records. It does not give an empty day.
func TestDayOfASplitStoreIsTheDayOfItsRecordsStore(t *testing.T) {
	ctx := context.Background()
	msgs, recs := NewMem(), NewMem()
	var s Store = Split{Messages: msgs, Records: recs}
	seedDayBook(t, s)
	stray := &pnr.PNR{RecordLocator: "MSG001", Status: pnr.StatusOpen, Segments: []pnr.Segment{dayAir("UA", "100", "24JAN", "HK")}}
	if err := msgs.CreatePNR(ctx, stray, nil); err != nil {
		t.Fatal(err)
	}
	if got := readDay(t, s, "UA", "24JAN"); !daySame(got, dayOfUA) {
		t.Errorf("the split store gives %v, want %v", got, dayOfUA)
	}
	if got, direct := readDay(t, s, "UA", "24JAN"), readDay(t, recs, "UA", "24JAN"); !daySame(got, direct) {
		t.Errorf("the split store gives %v and its records store gives %v", got, direct)
	}

	calls := 0
	err := Split{Messages: msgs, Records: noDay{recs}}.PNRsOnDate(ctx, "UA", "24JAN", func(*pnr.PNR) error { calls++; return nil })
	if err == nil || calls != 0 {
		t.Fatalf("a records store that cannot read a day: %d records and error %v, want an error and no records", calls, err)
	}
	if !strings.Contains(err.Error(), "cannot read the records of a day") {
		t.Errorf("the error does not say that the records store cannot read a day: %v", err)
	}
}

// A memory store copies the records of the day and no others. The book
// has 4,000 records of UA and 4,000 of LH, and no record is on the date
// that the read asks for. The read copies no record, and thus it makes
// few allocations: the test permits 1 for each 8 records.
func TestDayInMemoryCopiesOnlyItsRecords(t *testing.T) {
	ctx := context.Background()
	st := NewMem()
	const records = 8000
	for i := 0; i < records; i++ {
		carrier := "UA"
		if i%2 == 1 {
			carrier = "LH"
		}
		p := &pnr.PNR{RecordLocator: fmt.Sprintf("C%05d", i), Status: pnr.StatusOpen,
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN"}},
			Segments:   []pnr.Segment{dayAir(carrier, "0100", "24JAN", "HK"), dayAir(carrier, "200", "25JAN", "HK")}}
		if err := st.CreatePNR(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	allocs := testing.AllocsPerRun(5, func() {
		if err := st.PNRsOnDate(ctx, "UA", "26JAN", func(*pnr.PNR) error { calls++; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	if calls != 0 {
		t.Fatalf("the read gives %d records of a date that the book does not have", calls)
	}
	if allocs > records/8 {
		t.Errorf("a read that gives no record makes %.0f allocations in a book of %d records: it copies records that are not in the day", allocs, records)
	}
}

// dayPostgres opens the Postgres store of the tests with an empty book.
// It skips the test when JETWAY_TEST_DSN is not set.
func dayPostgres(t *testing.T) *Postgres {
	t.Helper()
	dsn := os.Getenv("JETWAY_TEST_DSN")
	if dsn == "" {
		t.Skip("JETWAY_TEST_DSN not set")
	}
	ctx := context.Background()
	pg, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := MigrateSchema(ctx, pg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pg.pool.Exec(ctx, `TRUNCATE queue_item, pnr_event, pnr, message`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return pg
}

// The view of a node reads the day of that node. A second system in the
// same database has UA on 24JAN in its own book.
func TestDayInPostgresStaysInItsNode(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	ours, theirs := pg.Node("DAYA"), pg.Node("DAYB")
	seedDayBook(t, ours)
	now := time.Now().UTC()
	other := &pnr.PNR{RecordLocator: "OTHER1", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{dayAir("UA", "100", "24JAN", "HK")}}
	if err := theirs.CreatePNR(ctx, other, nil); err != nil {
		t.Fatal(err)
	}
	if got := readDay(t, ours, "UA", "24JAN"); !daySame(got, dayOfUA) {
		t.Errorf("the node gives %v, want %v", got, dayOfUA)
	}
	if got := readDay(t, theirs, "UA", "24JAN"); !daySame(got, []string{"OTHER1"}) {
		t.Errorf("the second node gives %v, want OTHER1", got)
	}
	if got := readDay(t, pg, "UA", "24JAN"); len(got) != 0 {
		t.Errorf("the view of no node gives %v, want no records", got)
	}
}

// A record of the day that the store cannot decode is an error, and the
// error names the record. The read does not pass over it: a day that has
// 1 record less looks complete to the caller.
func TestDayInPostgresRefusesARecordItCannotDecode(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	seedDayBook(t, pg)
	// DAY002 has the id D05. Its seat count becomes a text, and a record
	// has no place for a text there.
	tag, err := pg.pool.Exec(ctx, `UPDATE pnr SET state = jsonb_set(state, '{segments,0,seats}', '"two"') WHERE record_locator = 'DAY002'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the change to DAY002: %d rows, %v", tag.RowsAffected(), err)
	}
	var got []string
	err = pg.PNRsOnDate(ctx, "UA", "24JAN", func(p *pnr.PNR) error { got = append(got, p.RecordLocator); return nil })
	if err == nil {
		t.Fatalf("the read gives %v and no error: it passed over a record that it cannot decode", got)
	}
	if !strings.Contains(err.Error(), "D05") {
		t.Errorf("the error does not name the record D05: %v", err)
	}
	// The records before D05 in the order of the ids came, and no more.
	if !daySame(got, []string{"DAY003", "DAY012"}) {
		t.Errorf("the caller got %v before the error, want DAY003 and DAY012", got)
	}
}

// A query that stops before its end is an error, and a context that
// stopped it gives its own error. A second connection holds a lock on the
// records, and thus the query of the read cannot start. The read must not
// return nil: nil says that the day is empty.
func TestDayInPostgresIsAnErrorWhenTheQueryStops(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	seedDayBook(t, pg)

	// The connection for the lock leaves the pool first. The read before
	// the lock then uses a different connection and prepares its statement
	// there, and the read under the lock stops while it reads the rows.
	holder, err := pg.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if got := readDay(t, pg, "UA", "24JAN"); !daySame(got, dayOfUA) {
		t.Fatalf("before the lock the day is %v, want %v", got, dayOfUA)
	}
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after the rollback below
	if _, err := tx.Exec(ctx, `LOCK TABLE pnr IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	calls := 0
	err = pg.PNRsOnDate(short, "UA", "24JAN", func(*pnr.PNR) error { calls++; return nil })
	if err != context.DeadlineExceeded || calls != 0 {
		t.Errorf("a read that the lock stops: error %v and %d records, want context.DeadlineExceeded and no records", err, calls)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readDay(t, pg, "UA", "24JAN"); !daySame(got, dayOfUA) {
		t.Errorf("after the lock the day is %v, want %v", got, dayOfUA)
	}
}

// The error of a read that the context stopped is the error of the
// context and not the error of the driver around it. The error of a read
// that failed with a live context keeps its cause.
func TestDayErrorOfADoneContextIsTheErrorOfTheContext(t *testing.T) {
	cause := errors.New("the connection is gone")
	if err := dayErr(context.Background(), cause); !errors.Is(err, cause) {
		t.Errorf("with a live context the error is %v, want an error that wraps the cause", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := dayErr(cancelled, fmt.Errorf("timeout: %w", context.Canceled)); err != context.Canceled {
		t.Errorf("with a cancelled context the error is %v, want context.Canceled", err)
	}
}

// The record that the caller gets has the version of the column, as each
// other read of this store has it. The test of a write reads the column.
func TestDayInPostgresGivesTheVersionOfTheColumn(t *testing.T) {
	pg := dayPostgres(t)
	ctx := context.Background()
	seedDayBook(t, pg)
	tag, err := pg.pool.Exec(ctx, `UPDATE pnr SET version = 7 WHERE record_locator = 'DAY003'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the change to DAY003: %d rows, %v", tag.RowsAffected(), err)
	}
	versions := map[string]int64{}
	if err := pg.PNRsOnDate(ctx, "UA", "24JAN", func(p *pnr.PNR) error { versions[p.RecordLocator] = p.Version; return nil }); err != nil {
		t.Fatal(err)
	}
	if versions["DAY003"] != 7 || versions["DAY002"] != 1 {
		t.Errorf("DAY003 comes at version %d and DAY002 at version %d, want 7 and 1", versions["DAY003"], versions["DAY002"])
	}
}
