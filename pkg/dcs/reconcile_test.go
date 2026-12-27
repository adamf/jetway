package dcs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Bag reconciliation at the door: a bag the hold reports loaded whose
// passenger did not board holds the flight until it is pulled; a boarded
// passenger's bag the hold never reported is short-shipped and named.
func TestCloseReconcilesLoadedBagsAgainstBoardedPassengers(t *testing.T) {
	ctx := context.Background()
	s := station(t, "789")
	if _, err := s.ApplyNameList(ctx, listOf(t)); err != nil {
		t.Fatal(err)
	}
	costa, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "AAA111", Bags: []int{20, 18}})
	if err != nil {
		t.Fatal(err)
	}
	smith, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "BBB222", Bags: []int{15}})
	if err != nil {
		t.Fatal(err)
	}
	// COSTA boards; SMITH does not. The hold reports SMITH's bag and one of
	// COSTA's two loaded.
	if _, err := s.Board(ctx, testKey, costa.Passengers[0].ID); err != nil {
		t.Fatal(err)
	}
	bpm := s.BSMFor(mustFlight(t, s), smith.Passengers[0], "")
	bpm.Kind = "BPM"
	bpm.Tags = append(bpm.Tags, struct {
		Number string
		Count  int
	}{costa.Passengers[0].Bags[0].Tag, 1})
	if _, _, err := s.ApplyBagReport(ctx, bpm); err != nil {
		t.Fatal(err)
	}

	// With reconciliation required the door stays open and names the bag.
	_, err = s.CloseFlight(ctx, testKey, CloseOptions{Force: true, RequireReconciled: true})
	var ue *UnreconciledError
	if !errors.As(err, &ue) || !errors.Is(err, ErrUnreconciledBags) {
		t.Fatalf("a loaded bag without its passenger must hold the door: %v", err)
	}
	if len(ue.Bags) != 1 || ue.Bags[0].Tag != smith.Passengers[0].Bags[0].Tag || ue.Bags[0].Surname != "SMITH" {
		t.Fatalf("the unaccompanied bag is SMITH's: %+v", ue.Bags)
	}

	// Without it the flight closes, the report says what happened, and the
	// unaccompanied bag has come off the load. The station says that the
	// report of the hold is complete.
	cl, err := s.CloseFlight(ctx, testKey, CloseOptions{Force: true, HoldReported: true})
	if err != nil {
		t.Fatal(err)
	}
	r := cl.Reconciliation
	if r.Loaded != 2 || r.Boarded != 1 || len(r.Unaccompanied) != 1 || r.Unaccompanied[0].Surname != "SMITH" {
		t.Fatalf("two loaded, one boarded, SMITH's unaccompanied: %+v", r)
	}
	if len(r.NotLoaded) != 1 || r.NotLoaded[0].Tag != costa.Passengers[0].Bags[1].Tag {
		t.Fatalf("COSTA's second bag was never loaded: %+v", r.NotLoaded)
	}
	if r.Clear() {
		t.Fatal("a flight with an unaccompanied bag is not clear")
	}
	for _, p := range cl.Flight.Passengers {
		if p.Surname == "SMITH" {
			for _, b := range p.Bags {
				if b.Loaded || !b.Offloaded || b.Short {
					t.Fatalf("SMITH's bag must be off the aircraft: %+v", b)
				}
			}
		}
	}
	// The hold has 1 bag of a passenger who boarded: COSTA's first, of
	// 20 kg. COSTA's second, of 18 kg, is short-shipped, and SMITH's 15 kg
	// came off. So the load, the load message, the loadsheet and the
	// counts have 1 bag of 20 kg, and not 2 of 38.
	if cl.Load.Bags != 1 || cl.Load.BagKilos != 20 || cl.Load.TrafficLoad != cl.Load.PaxWeight+20 {
		t.Errorf("the load has %d bags of %d kg in a traffic load of %d with %d kg of passengers, want 1 bag of 20 kg",
			cl.Load.Bags, cl.Load.BagKilos, cl.Load.TrafficLoad, cl.Load.PaxWeight)
	}
	if !strings.Contains(cl.LDM, "SI BAG 1/20 CGO 0") {
		t.Errorf("the load message does not have 1 bag of 20 kg:\n%s", cl.LDM)
	}
	if !strings.Contains(cl.Loadsheet, "BAG 1/20\n") {
		t.Errorf("the loadsheet does not have 1 bag of 20 kg:\n%s", cl.Loadsheet)
	}
	if cl.Counts.Bags != 1 || cl.Counts.BagKilos != 20 {
		t.Errorf("the counts have %d bags of %d kg, want 1 of 20", cl.Counts.Bags, cl.Counts.BagKilos)
	}
	bags := cl.Flight.Passengers[0].Bags
	if cl.Flight.Passengers[0].ID != costa.Passengers[0].ID || len(bags) != 2 {
		t.Fatalf("the first passenger is not COSTA with 2 bags: %+v", cl.Flight.Passengers[0])
	}
	if !bags[0].Loaded || bags[0].Short || bags[0].Offloaded {
		t.Errorf("COSTA's first bag is in the hold: %+v", bags[0])
	}
	if bags[1].Loaded || !bags[1].Short || bags[1].Offloaded {
		t.Errorf("COSTA's second bag is short-shipped: %+v", bags[1])
	}
}

// The load weighs the bags that the hold has, when the caller says that
// the report of the hold is complete. COSTA checks 2 bags, of 20 and 18
// kg, and boards. With no word from the hold the load has both: 38 kg.
// With a report of 1 bag that the caller does not call complete, the load
// has both: a part of a report must not make the aircraft lighter on
// paper. With a complete report of both, the load has both. With a
// complete report of no bag the load has none: the aircraft is 38 kg
// lighter, and both bags are short-shipped.
func TestTheLoadWeighsTheBagsThatTheHoldHas(t *testing.T) {
	ctx := context.Background()
	closed := func(reported int, opts CloseOptions) *Closure {
		t.Helper()
		s := station(t, "789")
		if _, err := s.ApplyNameList(ctx, listOf(t)); err != nil {
			t.Fatal(err)
		}
		costa, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "AAA111", Bags: []int{20, 18}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Board(ctx, testKey, costa.Passengers[0].ID); err != nil {
			t.Fatal(err)
		}
		if reported > 0 {
			bpm := s.BSMFor(mustFlight(t, s), costa.Passengers[0], "")
			bpm.Kind = "BPM"
			bpm.Tags = bpm.Tags[:reported]
			if _, unknown, err := s.ApplyBagReport(ctx, bpm); err != nil || len(unknown) != 0 {
				t.Fatalf("the report of the hold: %v, unknown %v", err, unknown)
			}
		}
		opts.Force = true
		cl, err := s.CloseFlight(ctx, testKey, opts)
		if err != nil {
			t.Fatal(err)
		}
		return cl
	}
	short := func(cl *Closure) (n int) {
		for _, p := range cl.Flight.Passengers {
			for _, b := range p.Bags {
				if b.Short {
					n++
				}
			}
		}
		return n
	}
	silent := closed(0, CloseOptions{})
	if silent.Load.Bags != 2 || silent.Load.BagKilos != 38 || short(silent) != 0 || len(silent.Reconciliation.NotLoaded) != 2 {
		t.Errorf("with no word from the hold the load has %d bags of %d kg, %d are short-shipped and %d were not reported; want 2 of 38 kg, 0 and 2",
			silent.Load.Bags, silent.Load.BagKilos, short(silent), len(silent.Reconciliation.NotLoaded))
	}
	if silent.Counts.Bags != 2 || silent.Counts.BagKilos != 38 {
		t.Errorf("with no word from the hold the counts have %d bags of %d kg, want 2 of 38", silent.Counts.Bags, silent.Counts.BagKilos)
	}
	part := closed(1, CloseOptions{})
	if part.Load.Bags != 2 || part.Load.BagKilos != 38 || short(part) != 0 || len(part.Reconciliation.NotLoaded) != 1 || part.Load.TOW != silent.Load.TOW {
		t.Errorf("with a part of the report the load has %d bags of %d kg at %d kg, %d are short-shipped and %d were not reported; want 2 of 38 kg at %d kg, 0 and 1",
			part.Load.Bags, part.Load.BagKilos, part.Load.TOW, short(part), len(part.Reconciliation.NotLoaded), silent.Load.TOW)
	}
	both := closed(2, CloseOptions{HoldReported: true})
	if both.Load.Bags != 2 || both.Load.BagKilos != 38 || short(both) != 0 || len(both.Reconciliation.NotLoaded) != 0 {
		t.Errorf("with both bags reported the load has %d bags of %d kg, %d are short-shipped and %d were not reported; want 2 of 38 kg, 0 and 0",
			both.Load.Bags, both.Load.BagKilos, short(both), len(both.Reconciliation.NotLoaded))
	}
	if both.Load.TOW != silent.Load.TOW {
		t.Errorf("the take-off weight is %d with both bags reported and %d with no word from the hold: the 2 have the same bags", both.Load.TOW, silent.Load.TOW)
	}
	none := closed(0, CloseOptions{HoldReported: true})
	if none.Load.Bags != 0 || none.Load.BagKilos != 0 || short(none) != 2 || len(none.Reconciliation.NotLoaded) != 2 {
		t.Errorf("when the hold reported no bag the load has %d bags of %d kg, %d are short-shipped and %d were not reported; want 0, 0, 2 and 2",
			none.Load.Bags, none.Load.BagKilos, short(none), len(none.Reconciliation.NotLoaded))
	}
	if none.Counts.Bags != 0 || none.Counts.BagKilos != 0 {
		t.Errorf("when the hold reported no bag the counts have %d bags of %d kg", none.Counts.Bags, none.Counts.BagKilos)
	}
	if silent.Load.TOW-none.Load.TOW != 38 || silent.Load.ZFW-none.Load.ZFW != 38 || silent.Load.TrafficLoad-none.Load.TrafficLoad != 38 {
		t.Errorf("the aircraft without its 2 bags is %d kg lighter at take-off, %d with no fuel and %d in traffic load; want 38 each",
			silent.Load.TOW-none.Load.TOW, silent.Load.ZFW-none.Load.ZFW, silent.Load.TrafficLoad-none.Load.TrafficLoad)
	}
	if !strings.Contains(none.LDM, "SI BAG 0/0 CGO 0") {
		t.Errorf("the load message of a flight with no bag in the hold:\n%s", none.LDM)
	}
}
