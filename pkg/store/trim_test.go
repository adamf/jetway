package store

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// The bound on records keeps the newest: the records whose ids sort
// last. The check here is the rule itself, worked the slow way: sort the
// ids that should be alive and keep the last MaxRecords. Records are
// written, pruned and split in a random order.
func TestTheBoundOnRecordsKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	s := NewMem()
	s.MaxRecords = 40
	alive := map[string]bool{}
	want := func() []string {
		ids := make([]string, 0, len(alive))
		for id := range alive {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		if len(ids) > s.MaxRecords {
			for _, id := range ids[:len(ids)-s.MaxRecords] {
				delete(alive, id)
			}
			ids = ids[len(ids)-s.MaxRecords:]
		}
		return ids
	}
	got := func() []string {
		recs, err := s.ListPNRs(ctx, 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(recs))
		for _, r := range recs {
			ids = append(ids, r.ID)
		}
		sort.Strings(ids)
		return ids
	}
	n := 0
	for step := 0; step < 3000; step++ {
		switch k := rng.Intn(20); {
		case k == 0:
			// A prune drops a random third, as an end-of-day purge does.
			drop := map[string]bool{}
			for id := range alive {
				if rng.Intn(3) == 0 {
					drop[id] = true
				}
			}
			if _, err := s.PruneRecords(ctx, func(p *pnr.PNR) bool { return !drop[p.ID] }); err != nil {
				t.Fatal(err)
			}
			for id := range drop {
				delete(alive, id)
			}
		case k == 1 && step > 500 && step < 520:
			// The bound is lifted for a while and set again: the records
			// written without it are counted when it comes back.
			s.MaxRecords = 0
		case k == 2 && s.MaxRecords == 0:
			// The store trims at its next write, not when the bound is set.
			s.MaxRecords = 40
			continue
		default:
			// Ids are given out of order, as a load of records made elsewhere has them.
			n++
			p := &pnr.PNR{ID: fmt.Sprintf("01%08d%04d", rng.Intn(100_000_000), n), RecordLocator: fmt.Sprintf("L%07d", n), Status: pnr.StatusOpen,
				Passengers: []pnr.Passenger{{Ref: 1, Surname: "TRIM", Given: "T"}}}
			if err := s.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
			alive[p.ID] = true
		}
		if s.MaxRecords == 0 {
			continue
		}
		w, g := want(), got()
		if len(w) != len(g) {
			t.Fatalf("step %d: %d records alive, want %d", step, len(g), len(w))
		}
		for i := range w {
			if w[i] != g[i] {
				t.Fatalf("step %d: the store keeps %s where the rule keeps %s", step, g[i], w[i])
			}
		}
	}
	if n < 2000 {
		t.Fatalf("only %d records were written; the test did not run its course", n)
	}
	// The heap does not keep the ids of records that are gone for ever.
	if len(s.oldest) > 2*len(s.pnrs)+1024 {
		t.Errorf("the heap holds %d ids for %d records", len(s.oldest), len(s.pnrs))
	}
}

// A load far past the bound is quick. It sorted every id in the store at
// each write past the bound: 60,000 writes into a bound of 20,000 took
// over a minute, and now take well under a second.
func TestALoadPastTheBoundIsNotASortPerRecord(t *testing.T) {
	ctx := context.Background()
	s := NewMem()
	s.MaxRecords = 20_000
	recs := make([]*pnr.PNR, 60_000)
	for i := range recs {
		recs[i] = &pnr.PNR{RecordLocator: fmt.Sprintf("B%07d", i), Status: pnr.StatusOpen, CreatedAt: time.Unix(int64(i), 0),
			Passengers: []pnr.Passenger{{Ref: 1, Surname: "LOAD", Given: "L"}}}
	}
	started := time.Now()
	if err := s.LoadPNRs(ctx, recs, "test"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Errorf("60,000 records into a bound of 20,000 took %s", took.Round(time.Millisecond))
	}
	left, _ := s.ListPNRs(ctx, 1_000_000)
	if len(left) != 20_000 {
		t.Errorf("%d records left, want the bound of 20,000", len(left))
	}
}

// A record made by dividing another is under the bound like any record:
// when it is the oldest, it is the one discarded.
func TestTheBoundCountsADividedRecord(t *testing.T) {
	ctx := context.Background()
	s := NewMem()
	s.MaxRecords = 5
	mk := func(id, loc string) *pnr.PNR {
		return &pnr.PNR{ID: id, RecordLocator: loc, Status: pnr.StatusOpen, Passengers: []pnr.Passenger{{Ref: 1, Surname: "DIV", Given: "D"}}}
	}
	// Seven records: the bound is passed, so the heap is in use.
	for i := 0; i < 7; i++ {
		if err := s.CreatePNR(ctx, mk(fmt.Sprintf("0200%d", i), fmt.Sprintf("P%d", i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := s.GetPNR(ctx, "P6")
	if err != nil {
		t.Fatal(err)
	}
	// The child's id sorts before every record alive: it is the oldest.
	if err := s.DividePNR(ctx, parent, parent.Version, mk("01000", "CHILD"), nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 7; i < 10; i++ {
		if err := s.CreatePNR(ctx, mk(fmt.Sprintf("0200%d", i), fmt.Sprintf("P%d", i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	left, _ := s.ListPNRs(ctx, 100)
	if len(left) != 5 {
		t.Errorf("%d records under a bound of 5", len(left))
	}
	if _, err := s.GetPNR(ctx, "CHILD"); err == nil {
		t.Error("the divided record, the oldest in the store, outlived the bound")
	}
}

// The ids of pruned records do not collect in the heap for ever: a store
// that is purged each day and seldom passes its bound would hold every id
// it ever gave out.
func TestTheHeapForgetsPrunedRecords(t *testing.T) {
	ctx := context.Background()
	s := NewMem()
	s.MaxRecords = 40
	n := 0
	write := func(k int) {
		for i := 0; i < k; i++ {
			n++
			p := &pnr.PNR{RecordLocator: fmt.Sprintf("H%07d", n), Status: pnr.StatusOpen, Passengers: []pnr.Passenger{{Ref: 1, Surname: "HEAP", Given: "H"}}}
			if err := s.CreatePNR(ctx, p, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(41) // past the bound once, so the heap is in use
	for day := 0; day < 200; day++ {
		write(30)
		if _, err := s.PruneRecords(ctx, func(*pnr.PNR) bool { return false }); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.oldest) > 2*len(s.pnrs)+1024 {
		t.Errorf("after 200 days of 30 records, each purged, the heap holds %d ids for %d records", len(s.oldest), len(s.pnrs))
	}
}
