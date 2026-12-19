package store

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// The tests in this file are about the time a caller holds the store's
// lock, which is the time every other caller waits.
//
// A world simulator loaded an in-memory store with 400,000 records and
// asked it for each flight's records as the flight came to its name list.
// Each question read every record under the lock. At 150 flights a minute
// the questions arrived faster than they were answered, 4,000 callers
// stood in line for the lock, and the day's own loop stood behind them
// and never began the next day.

func flightRecord(i, flights int) *pnr.PNR {
	n := i % flights
	return &pnr.PNR{
		RecordLocator: fmt.Sprintf("R%07d", i),
		Status:        pnr.StatusOpen,
		Segments: []pnr.Segment{{Type: pnr.SegmentAir, Carrier: "U2", FlightNum: fmt.Sprintf("%04d", n+1), WireDate: "14MAR",
			Board: "LGW", Off: "EDI", Status: "HK", Class: "Y"}},
	}
}

func loaded(t testing.TB, records, flights int) *Mem {
	t.Helper()
	st := NewMem()
	ctx := context.Background()
	for i := 0; i < records; i++ {
		if err := st.CreatePNR(ctx, flightRecord(i, flights), nil); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// least is the least of 5 timings of f: the one the machine disturbed
// least.
func least(f func()) time.Duration {
	best := time.Duration(1 << 62)
	for range 5 {
		start := time.Now()
		f()
		if d := time.Since(start); d < best {
			best = d
		}
	}
	return best
}

// A flight's records cost what the flight holds, and not what the store
// holds. The same question, a flight of 10 records, is put to a store of
// 2,000 records and to one of 200,000. Reading every record, the second
// took 100 times as long as the first.
func TestAFlightsRecordsCostTheFlightAndNotTheStore(t *testing.T) {
	ctx := context.Background()
	small, large := loaded(t, 2_000, 200), loaded(t, 200_000, 20_000)
	ask := func(st *Mem) func() {
		return func() {
			for i := 0; i < 50; i++ {
				for _, find := range []func(context.Context, string, string, int) ([]*pnr.PNR, error){st.FindPNRsByFlight, st.FindPNRsEverOnFlight} {
					recs, err := find(ctx, "U27", "14MAR", 0)
					if err != nil || len(recs) != 10 {
						t.Fatalf("flight U27 has 10 records; found %d (%v)", len(recs), err)
					}
				}
			}
		}
	}
	a, b := least(ask(small)), least(ask(large))
	a = max(a, 200*time.Microsecond)
	if b > 12*a {
		t.Errorf("100 questions about a flight of 10 records took %s in a store of 2,000 records and %s in one of 200,000: the store reads every record to answer", a, b)
	}
}

// Records leave a store with their queue items. Each record that left
// used to read the whole queue and copy it, so that 20,000 records with
// an item each cost 100 times what 2,000 cost, all of it under the lock.
func TestRecordsLeaveInTimeInProportionToTheirNumber(t *testing.T) {
	ctx := context.Background()
	build := func(n int) *Mem {
		st := loaded(t, n, 100)
		recs, _ := st.ListPNRs(ctx, n)
		for _, r := range recs {
			if err := st.Enqueue(ctx, &QueueItem{Queue: "schedule", PNRID: r.ID, Locator: r.RecordLocator, Code: "time_change", Reason: "a time change"}); err != nil {
				t.Fatal(err)
			}
		}
		return st
	}
	for _, way := range []struct {
		name string
		drop func(*Mem) (Purged, error)
	}{
		{"pruned", func(st *Mem) (Purged, error) { return st.PruneRecords(ctx, func(*pnr.PNR) bool { return false }) }},
		{"purged", func(st *Mem) (Purged, error) { return st.Purge(ctx, time.Now().Add(time.Hour)) }},
	} {
		timed := func(n int) time.Duration {
			best := time.Duration(1 << 62)
			for range 3 {
				st := build(n)
				start := time.Now()
				got, err := way.drop(st)
				d := time.Since(start)
				if err != nil || got.Records != n || got.QueueItems != n {
					t.Fatalf("%s: %d records with an item each: %+v (%v)", way.name, n, got, err)
				}
				if left, _ := st.ListQueue(ctx, QueueFilter{IncludeWorked: true, Limit: 10}); len(left) != 0 {
					t.Fatalf("%s: %d queue items are left with no record", way.name, len(left))
				}
				if d < best {
					best = d
				}
			}
			return best
		}
		a, b := timed(2_000), timed(20_000)
		a = max(a, 500*time.Microsecond)
		if b > 40*a {
			t.Errorf("%s: 2,000 records left in %s and 20,000 in %s: the time grows with the square of the number", way.name, a, b)
		}
	}
	// The queue's order keeps the id of an item that has left until half
	// of it is such ids, and then it is copied without them.
	half := build(2_000)
	if got, err := half.PruneRecords(ctx, func(p *pnr.PNR) bool { return strings.HasSuffix(p.RecordLocator, "0") }); err != nil || got.Records != 1_800 || got.QueueItems != 1_800 {
		t.Fatalf("9 records in 10 pruned: %+v (%v)", got, err)
	}
	if len(half.queue) != 200 || len(half.queueIDs) > 400 || len(half.queueOf) != 200 {
		t.Errorf("200 queue items are left, and the store keeps %d in order and %d records' lists", len(half.queueIDs), len(half.queueOf))
	}
	if left, _ := half.ListQueue(ctx, QueueFilter{Limit: 1000}); len(left) != 200 {
		t.Errorf("the queue lists %d items of the 200 that are left", len(left))
	}
	// An item that left with its record can be placed again for a record
	// of the same id: nothing of it is kept as pending.
	if n := len(half.queuePending); n != 200 {
		t.Errorf("%d items are kept as pending for the 200 that are left", n)
	}
	// The bound on records takes 1 record at each write past it. That
	// record's queue items go with it, and the queue is not read for it.
	st := build(20_000)
	st.MaxRecords = 20_000
	d := least(func() {
		for i := 0; i < 200; i++ {
			if err := st.CreatePNR(ctx, flightRecord(1_000_000+rand.Intn(1<<30), 100), nil); err != nil {
				t.Fatal(err)
			}
		}
	})
	small := build(2_000)
	small.MaxRecords = 2_000
	e := max(least(func() {
		for i := 0; i < 200; i++ {
			if err := small.CreatePNR(ctx, flightRecord(1_000_000+rand.Intn(1<<30), 100), nil); err != nil {
				t.Fatal(err)
			}
		}
	}), 500*time.Microsecond)
	if d > 6*e {
		t.Errorf("200 writes at the bound took %s with 2,000 queue items and %s with 20,000: each write reads the queue", e, d)
	}
}

// The index is not the answer: it narrows, and the question the scan
// asked decides. Whatever is done to a store, each lookup gives what a
// reading of every record gives, and when every record has left the
// index is empty.
func TestTheFlightIndexAgreesWithAReadingOfEveryRecord(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	st := NewMem()
	st.MaxRecords = 300
	flights := []string{"U20007", "U27", "U2008", "BA0007", "BA7", "4U12"}
	dates := []string{"14MAR", "15MAR"}
	var ids []string
	seg := func() pnr.Segment {
		f := flights[rng.Intn(len(flights))]
		s := pnr.Segment{Type: pnr.SegmentAir, Carrier: f[:2], FlightNum: f[2:], WireDate: dates[rng.Intn(2)], Board: "LGW", Off: "EDI", Status: "HK"}
		if rng.Intn(5) == 0 {
			s.Status = "XX"
		}
		if rng.Intn(9) == 0 {
			s.Type = "hotel"
		}
		return s
	}
	check := func(step int) {
		t.Helper()
		var all []*pnr.PNR
		st.ExportPNRs(ctx, func(p *pnr.PNR) error { all = append(all, p); return nil }) //nolint:errcheck
		for _, f := range []string{"U27", "U20007", "U28", "BA7", "4U0012", "ZZ1"} {
			for _, d := range []string{"", "14MAR", "15mar"} {
				for name, c := range map[string]struct {
					find  func(context.Context, string, string, int) ([]*pnr.PNR, error)
					match func(*pnr.PNR, string, string) bool
				}{"live": {st.FindPNRsByFlight, pnrOnFlight}, "ever": {st.FindPNRsEverOnFlight, pnrEverOnFlight}} {
					var want []string
					for _, p := range all {
						if c.match(p, f, d) {
							want = append(want, p.RecordLocator)
						}
					}
					got, err := c.find(ctx, f, d, 0)
					if err != nil {
						t.Fatal(err)
					}
					var have []string
					for _, p := range got {
						have = append(have, p.RecordLocator)
					}
					sort.Strings(want)
					sort.Strings(have)
					if strings.Join(want, ",") != strings.Join(have, ",") {
						t.Fatalf("step %d, %s on %s %q: the index gives %v and the records give %v", step, name, f, d, have, want)
					}
				}
			}
		}
	}
	for step := 0; step < 3000; step++ {
		switch k := rng.Intn(20); {
		case k < 9 || len(ids) == 0:
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("L%06d", step), Status: pnr.StatusOpen}
			for range 1 + rng.Intn(3) {
				p.Segments = append(p.Segments, seg())
			}
			if err := st.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, p.ID)
		case k < 16:
			// A record changes its flights, or is cancelled.
			p, err := st.GetPNRByID(ctx, ids[rng.Intn(len(ids))])
			if err != nil {
				continue // it has left
			}
			switch rng.Intn(4) {
			case 0:
				p.Segments = nil
			case 1:
				p.Status = pnr.StatusCancelled
			case 2:
				p.Segments = append(p.Segments, seg())
			default:
				p.Segments = []pnr.Segment{seg()}
			}
			if err := st.UpdatePNR(ctx, p, p.Version, nil); err != nil {
				t.Fatal(err)
			}
		case k < 18:
			p, err := st.GetPNRByID(ctx, ids[rng.Intn(len(ids))])
			if err != nil {
				continue
			}
			child := &pnr.PNR{RecordLocator: fmt.Sprintf("C%06d", step), Status: pnr.StatusOpen, Segments: append([]pnr.Segment(nil), p.Segments...)}
			p.Segments = []pnr.Segment{seg()}
			if err := st.DividePNR(ctx, p, p.Version, child, nil, nil); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, child.ID)
		case k == 18:
			drop := rng.Intn(4)
			st.PruneRecords(ctx, func(p *pnr.PNR) bool { return len(p.Segments)%4 != drop }) //nolint:errcheck
		default:
			if err := st.LoadPNRs(ctx, []*pnr.PNR{{RecordLocator: fmt.Sprintf("B%06d", step), Status: pnr.StatusOpen, Segments: []pnr.Segment{seg(), seg()}}}, "test"); err != nil {
				t.Fatal(err)
			}
		}
		if step%25 == 0 {
			check(step)
		}
	}
	check(3000)
	if _, err := st.Purge(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(3001)
	if n := len(st.byFlight); n != 0 {
		t.Errorf("every record has left and the index still names %d flights", n)
	}
	if n := len(st.queueOf) + len(st.queueIDs); n != 0 {
		t.Errorf("every record has left and %d queue entries are kept", n)
	}
}

// A store at its bound on messages takes each new message in the time a
// message takes, and not the time its whole log takes. It used to copy
// the id of every message it kept at each write past the bound, and to
// sort them all when 2 writers' ids arrived out of order. wholesky's
// carriers each keep 20,000 messages and send some thousands a second:
// 12,000 senders stood in line for one carrier's log, and the day's loop
// stood behind them for 4 minutes at each midnight.
func TestAMessageCostsTheSameAtAnyBound(t *testing.T) {
	ctx := context.Background()
	// The ids are made before the write, as a gateway makes them, and
	// writers race: 1 write in 3 arrives a few places out of order.
	run := func(bound int) (time.Duration, *Mem) {
		best := time.Duration(1 << 62)
		var last *Mem
		for range 3 {
			st := NewMem()
			st.MaxMessages = bound
			rng := rand.New(rand.NewSource(11))
			n := 0
			id := func() string { n++; return fmt.Sprintf("M%09d", n) }
			write := func(count int) {
				var held []string
				for i := 0; i < count; i++ {
					held = append(held, id())
					if len(held) < 4 && i < count-1 && rng.Intn(3) == 0 {
						continue // another writer gets in first
					}
					for len(held) > 0 {
						k := rng.Intn(len(held))
						if err := st.AppendMessage(ctx, &Message{ID: held[k], Direction: Outbound, Peer: "1A", Raw: []byte("x")}); err != nil {
							t.Fatal(err)
						}
						held = append(held[:k], held[k+1:]...)
					}
				}
			}
			write(bound + 100)
			start := time.Now()
			write(20_000)
			if d := time.Since(start); d < best {
				best = d
			}
			last = st
		}
		return best, last
	}
	a, small := run(1_000)
	b, large := run(40_000)
	a = max(a, 2*time.Millisecond)
	if b > 5*a {
		t.Errorf("20,000 messages took %s at a bound of 1,000 and %s at a bound of 40,000: each write pays for the whole log", a, b)
	}
	// What is kept is the newest by id, in order, whatever order they
	// were written in.
	for _, c := range []struct {
		st    *Mem
		bound int
	}{{small, 1_000}, {large, 40_000}} {
		if len(c.st.messageIDs) != c.bound || len(c.st.messages) != c.bound {
			t.Fatalf("a bound of %d keeps %d ids and %d messages", c.bound, len(c.st.messageIDs), len(c.st.messages))
		}
		if !sort.StringsAreSorted(c.st.messageIDs) {
			t.Fatalf("at a bound of %d the log is out of order", c.bound)
		}
		total := c.bound + 100 + 20_000
		if first, want := c.st.messageIDs[0], fmt.Sprintf("M%09d", total-c.bound+1); first != want {
			t.Errorf("at a bound of %d the oldest message kept is %s; it is %s when the newest %d are kept", c.bound, first, want, c.bound)
		}
		if got, err := c.st.ListMessages(ctx, MessageFilter{Limit: 3}); err != nil || len(got) != 3 || got[2].ID != fmt.Sprintf("M%09d", total) || got[0].ID != fmt.Sprintf("M%09d", total-2) {
			t.Errorf("the 3 newest messages listed are not the last 3 written, oldest first: %v", err)
		}
		// The ids that left are not kept behind the log for ever.
		if cap(c.st.messageIDs) > 3*c.bound {
			t.Errorf("a log of %d ids holds room for %d", c.bound, cap(c.st.messageIDs))
		}
	}
}
