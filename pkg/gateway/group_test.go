package gateway_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/fare"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/inventory"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// ownAirline is BA's own reservation node, with an inventory of 20 seats
// on each flight in 1 cabin, and a tariff that sells class Y from London
// to New York at 500.00.
func ownAirline(t *testing.T) (*gateway.Gateway, *inventory.Inventory) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw := gateway.New(gateway.Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "BA-res"}, store.NewMem(), gateway.NewBus(64), log, []byte("BA"))
	inv := inventory.New("BA", func(carrier, flight, date, board string) (map[string]int, bool) {
		return map[string]int{"Y": 20}, true
	})
	gw.Responder = inv
	gw.Tariff = &fare.Filing{Filed: []fare.Fare{{Carrier: "BA", Origin: "LHR", Destination: "JFK", Class: "Y", Basis: "YOW",
		OneWay: fare.Money{Amount: 50000, Currency: "USD"}, Rule: fare.Rule{Refundable: true}}}}
	return gw, inv
}

// soldOf is the seats that the inventory counts as sold.
func soldOf(inv *inventory.Inventory) int {
	n := 0
	for _, p := range inv.Snapshot() {
		n += p.Sold
	}
	return n
}

func groupRequest(size int, carrier string, names ...string) *gateway.BookingRequest {
	req := &gateway.BookingRequest{Agent: "groups", Channel: "direct", Group: &gateway.BookingGroup{Name: "ski tour", Size: size},
		Segments: []gateway.BookingSegment{{Carrier: carrier, FlightNum: "0117", Class: "Y", Date: "16DEC", Board: "LHR", Off: "JFK"}}}
	for _, n := range names {
		req.Passengers = append(req.Passengers, gateway.BookingPassenger{Surname: n, Given: "A", Title: "MS"})
	}
	return req
}

// A group record is made with a name and a count of seats, and with no
// passenger. The group SKI TOUR asks for 12 seats on BA0117, which has
// 20. The record holds 12 seats on the flight with no name, the service
// request GRPS has the 12 seats and the group's name, and the inventory
// counts 12 seats sold.
//
// The group then names 3 passengers: 9 seats have no name. 10 more names
// are refused, because 9 seats are left. The group gives 2 seats back:
// it holds 10, the flight's segment has 10 seats, GRPS has 10, and the
// inventory counts 10 sold. 7 seats have no name now. 8 are not given
// back, because 7 have no name. 1 more is not given back, because a
// group of 9 is no group.
func TestAGroupRecordItsNamesAndTheSeatsGivenBack(t *testing.T) {
	ctx := context.Background()
	gw, inv := ownAirline(t)
	res, err := gw.Book(ctx, groupRequest(12, "BA"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := gw.Store.GetPNR(ctx, res.PNR.RecordLocator)
	if err != nil {
		t.Fatal(err)
	}
	loc := rec.RecordLocator
	if rec.Group == nil || rec.Group.Name != "SKI TOUR" || rec.Group.Size != 12 || len(rec.Passengers) != 0 || rec.Unnamed() != 12 {
		t.Fatalf("the group record: %+v with %d passengers and %d seats with no name", rec.Group, len(rec.Passengers), rec.Unnamed())
	}
	// A group with no names has no passenger to price.
	if rec.Pricing != nil {
		t.Errorf("a group with no names is priced: %+v", rec.Pricing)
	}
	if sg := rec.Segments[0]; sg.Seats != 12 || sg.Status != "HK" {
		t.Errorf("the segment holds %d seats with status %s, want 12 HK", sg.Seats, sg.Status)
	}
	grps := func(r *pnr.PNR) (n int, s pnr.SSR) {
		for _, x := range r.SSRs {
			if x.Code == pnr.SSRGroup {
				n, s = n+1, x
			}
		}
		return n, s
	}
	if n, s := grps(rec); n != 1 || s.Count != 12 || s.Text != "SKI TOUR" || s.Carrier != "BA" {
		t.Errorf("the record has %d GRPS: %+v", n, s)
	}
	if got := soldOf(inv); got != 12 {
		t.Errorf("the inventory counts %d seats sold, want 12", got)
	}

	names := func(n int) []gateway.BookingPassenger {
		var out []gateway.BookingPassenger
		for i := 0; i < n; i++ {
			out = append(out, gateway.BookingPassenger{Surname: "SKIER", Given: string(rune('A' + i)), Title: "MR"})
		}
		return out
	}
	rec, err = gw.NameGroup(ctx, loc, names(3), "groups")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Passengers) != 3 || rec.Unnamed() != 9 || rec.Passengers[2].Ref != 3 || rec.Passengers[0].Surname != "SKIER" {
		t.Errorf("after 3 names: %d passengers, %d seats with no name: %+v", len(rec.Passengers), rec.Unnamed(), rec.Passengers)
	}
	if _, err := gw.NameGroup(ctx, loc, names(10), "groups"); err == nil || !strings.Contains(err.Error(), "9 seats with no name") {
		t.Errorf("10 names for 9 seats: %v", err)
	}
	// An infant on a lap takes no seat of the group.
	rec, err = gw.NameGroup(ctx, loc, []gateway.BookingPassenger{{Surname: "SKIER", Given: "BABY", Infant: true}}, "groups")
	if err != nil || rec.Unnamed() != 9 || len(rec.Passengers) != 4 {
		t.Errorf("an infant: %v, %d seats with no name", err, rec.Unnamed())
	}
	if _, err := gw.NameGroup(ctx, loc, nil, "groups"); err == nil {
		t.Error("no names were added, with no error")
	}
	if _, err := gw.NameGroup(ctx, loc, []gateway.BookingPassenger{{Surname: "SKIER"}}, "groups"); err == nil {
		t.Error("a name with no given name was added")
	}

	rec, err = gw.ReduceGroup(ctx, loc, 2, "groups", "not coming")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Group.Size != 10 || rec.Segments[0].Seats != 10 || rec.Unnamed() != 7 {
		t.Errorf("after 2 seats given back: the group holds %d, the segment %d, and %d have no name", rec.Group.Size, rec.Segments[0].Seats, rec.Unnamed())
	}
	if n, s := grps(rec); n != 1 || s.Count != 10 {
		t.Errorf("after 2 seats given back the record has %d GRPS with %d seats", n, s.Count)
	}
	if got := soldOf(inv); got != 10 {
		t.Errorf("the inventory counts %d seats sold after 2 were given back, want 10", got)
	}
	stored, _ := gw.Store.GetPNR(ctx, loc)
	if stored.Group.Size != 10 || stored.Segments[0].Seats != 10 {
		t.Errorf("the stored record holds %d seats in a group of %d", stored.Segments[0].Seats, stored.Group.Size)
	}
	for seats, want := range map[int]string{8: "7 seats with no name", 1: "fewer than 10", 0: "1 seat or more", -1: "1 seat or more"} {
		if _, err := gw.ReduceGroup(ctx, loc, seats, "groups", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("giving back %d seats: %v, want a refusal with %q", seats, err, want)
		}
	}
	if got := soldOf(inv); got != 10 {
		t.Errorf("a refused reduction changed the inventory to %d seats sold", got)
	}
	// A group that is cancelled gives each seat back, and takes no name.
	if _, err := gw.Cancel(ctx, loc, gateway.CancelOptions{By: "groups"}); err != nil {
		t.Fatal(err)
	}
	if got := soldOf(inv); got != 0 {
		t.Errorf("the inventory counts %d seats sold after the group was cancelled", got)
	}
	if _, err := gw.NameGroup(ctx, loc, names(1), "groups"); err == nil || !strings.Contains(err.Error(), "is cancelled") {
		t.Errorf("a name for a cancelled group: %v", err)
	}
}

// What is no group booking. A group has 10 passengers or more, a name,
// and no more names than seats, and it is booked on the node's own
// flights. A record of no group takes no names and gives no seats back.
func TestWhatIsNoGroup(t *testing.T) {
	ctx := context.Background()
	gw, inv := ownAirline(t)
	for want, req := range map[string]*gateway.BookingRequest{
		"10 passengers or more":  groupRequest(9, "BA"),
		"another carrier's":      groupRequest(12, "AA"),
		"names 11 passengers":    groupRequest(10, "BA", "A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K"),
		"a group needs a name":   {Group: &gateway.BookingGroup{Name: " ", Size: 12}, Segments: groupRequest(12, "BA").Segments},
		"no interline wire":      {Group: &gateway.BookingGroup{Name: "SKI_TOUR", Size: 12}, Segments: groupRequest(12, "BA").Segments},
		"at least one passenger": {Segments: groupRequest(12, "BA").Segments},
	} {
		if _, err := gw.Book(ctx, req); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want a refusal with %q, got %v", want, err)
		}
	}
	if got := soldOf(inv); got != 0 {
		t.Errorf("the refused bookings sold %d seats", got)
	}
	// A group with its names in the request: 10 seats and 10 names, and an
	// infant on a lap, who takes no seat. It is priced as any booking: 10
	// fares of 500.00, and the infant's.
	full := groupRequest(10, "BA", "A", "B", "C", "D", "E", "F", "G", "H", "I", "J")
	full.Passengers = append(full.Passengers, gateway.BookingPassenger{Surname: "A", Given: "BABY", Infant: true})
	res, err := gw.Book(ctx, full)
	if err != nil || res.PNR.Unnamed() != 0 || res.PNR.Segments[0].Seats != 10 || res.PNR.Pricing == nil || res.PNR.Pricing.Base < 500000 {
		t.Fatalf("a group with 10 names and an infant: %v, %+v", err, res)
	}
	// A group of 10 names its 10 passengers and an infant afterwards.
	later, err := gw.Book(ctx, groupRequest(10, "BA"))
	if err != nil {
		t.Fatal(err)
	}
	var all []gateway.BookingPassenger
	for i := 0; i < 10; i++ {
		all = append(all, gateway.BookingPassenger{Surname: "LATER", Given: string(rune('A' + i))})
	}
	all = append(all, gateway.BookingPassenger{Surname: "LATER", Given: "BABY", Infant: true})
	if rec, err := gw.NameGroup(ctx, later.PNR.RecordLocator, all, "groups"); err != nil || rec.Unnamed() != 0 || len(rec.Passengers) != 11 {
		t.Errorf("10 names and an infant for 10 seats: %v", err)
	}
	// A group record that holds a seat on another carrier's flight gives
	// no seat back here.
	other := &pnr.PNR{RecordLocator: "OTHER1", Status: pnr.StatusOpen, Group: &pnr.Group{Name: "CHOIR", Size: 15},
		Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "AA", FlightNum: "0101", Class: "Y", WireDate: "16DEC", Board: "JFK", Off: "LAX", Status: "HK", Seats: 15}}}
	if err := gw.Store.CreatePNR(ctx, other, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.ReduceGroup(ctx, "OTHER1", 2, "x", ""); err == nil || !strings.Contains(err.Error(), "another carrier's flight") {
		t.Errorf("seats given back on another carrier's flight: %v", err)
	}
	one, err := gw.Book(ctx, &gateway.BookingRequest{Agent: "web", Channel: "direct",
		Passengers: []gateway.BookingPassenger{{Surname: "ALONE", Given: "A"}}, Segments: groupRequest(12, "BA").Segments})
	if err != nil {
		t.Fatal(err)
	}
	if one.PNR.Group != nil || one.PNR.Unnamed() != 0 {
		t.Errorf("a booking of 1 passenger is a group: %+v", one.PNR.Group)
	}
	if _, err := gw.NameGroup(ctx, one.PNR.RecordLocator, []gateway.BookingPassenger{{Surname: "MORE", Given: "B"}}, "x"); err == nil || !strings.Contains(err.Error(), "not a group record") {
		t.Errorf("a name for a record of no group: %v", err)
	}
	if _, err := gw.ReduceGroup(ctx, one.PNR.RecordLocator, 1, "x", ""); err == nil || !strings.Contains(err.Error(), "not a group record") {
		t.Errorf("a seat given back by a record of no group: %v", err)
	}
}
