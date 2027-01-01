package inventory

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"weak"

	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/pnr"
)

func TestPublishedGaugesFollowTheSeats(t *testing.T) {
	inv := New("ZZ", func(carrier, flight, date, board string) (map[string]int, bool) {
		return map[string]int{"Y": 2}, true
	})
	reg := metrics.NewRegistry()
	inv.Publish(reg)
	if out := reg.String(); !strings.Contains(out, `jetway_inventory_sold_seats{carrier="ZZ"} 0`) {
		t.Fatalf("an empty inventory publishes zero:\n%s", out)
	}
	p := &pnr.PNR{Segments: []pnr.Segment{
		{Type: pnr.SegmentAir, Carrier: "ZZ", FlightNum: "1", WireDate: "26NOV", Board: "AAA", Off: "BBB", Class: "Y", Seats: 2, Status: "NN"},
		{Type: pnr.SegmentAir, Carrier: "ZZ", FlightNum: "1", WireDate: "26NOV", Board: "AAA", Off: "BBB", Class: "B", Seats: 1, Status: "NN"},
	}}
	if _, err := inv.Decide(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	out := reg.String()
	for _, want := range []string{
		`jetway_inventory_sold_seats{carrier="ZZ"} 2`,
		`jetway_inventory_waitlisted_seats{carrier="ZZ"} 1`,
		`jetway_inventory_full_cabins{carrier="ZZ"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if d := metrics.Default.String(); !strings.Contains(d, `jetway_inventory_decisions_total{carrier="ZZ",status="KK"} 1`) ||
		!strings.Contains(d, `jetway_inventory_decisions_total{carrier="ZZ",status="US"} 1`) {
		t.Errorf("decisions are counted by status:\n%s", d)
	}
}

// publishedInventory is an inventory whose gauges are in a registry, as a
// weak pointer, with the function that takes the gauges' hook out. Nothing
// but the registry holds the inventory.
func publishedInventory(reg *metrics.Registry) (weak.Pointer[Inventory], func()) {
	inv := New("ZZ", func(carrier, flight, date, board string) (map[string]int, bool) {
		return map[string]int{"Y": 2}, true
	})
	return weak.Make(inv), inv.Publish(reg)
}

// A registry lets go of an inventory whose gauges are taken out of it.
// While the gauges are published the registry holds the inventory: a weak
// pointer to it is not nil after 2 collections. After the function that
// Publish gave is called, the registry has the hooks that it had before,
// the pointer is nil after 2 collections, and the last values of the
// gauges are still on the page.
func TestAnInventoryWhoseGaugesAreTakenOutIsLetGo(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.OnCollect(func() {})
	w, unpublish := publishedInventory(reg)
	if reg.Hooks() != 2 {
		t.Fatalf("the registry holds %d hooks, want its own and the inventory's", reg.Hooks())
	}
	_ = reg.String()
	runtime.GC()
	runtime.GC()
	if w.Value() == nil {
		t.Fatal("the registry does not hold an inventory whose gauges it publishes: the test holds the registry to nothing")
	}
	unpublish()
	if reg.Hooks() != 1 {
		t.Errorf("after the gauges are taken out the registry holds %d hooks, want the 1 that it had", reg.Hooks())
	}
	runtime.GC()
	runtime.GC()
	if w.Value() != nil {
		t.Error("the registry still holds the inventory after its gauges are taken out")
	}
	if out := reg.String(); !strings.Contains(out, `jetway_inventory_sold_seats{carrier="ZZ"} 0`) {
		t.Errorf("the last value of a gauge is not on the page:\n%s", out)
	}
}
