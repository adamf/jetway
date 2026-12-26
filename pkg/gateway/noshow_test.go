package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// The 3 flights of the trip of the no-show tests.
var (
	first117 = dcs.Key{Flight: "BA0117", Date: "16DEC", Board: "LHR"}
	last296  = dcs.Key{Flight: "BA0296", Date: "20DEC", Board: "ORD"}
)

// hostNode is liftNode as the reservation system that also sells BA's own
// seats: it has an inventory, which is told each seat that comes back.
func hostNode(t *testing.T) (*Gateway, *sentTo, *fakeReleaser) {
	t.Helper()
	gw, sent := liftNode(t)
	inv := &fakeReleaser{}
	gw.Responder = inv
	return gw, sent, inv
}

// tripOfThree is a booking of 2 passengers over 3 flights: BA0117 from
// London to New York on 16 December, AA0100 from New York to Chicago on the
// same day, and BA0296 from Chicago to London on 20 December. AA flies the
// second, and BA's link to AA is a teletype link. Each passenger has a BA
// ticket with coupons 1, 2 and 3: 125-1000000001 is ADAM's and
// 125-1000000002 is BETH's. advisedBy, when it is not empty, makes them
// documents that another party issued. tickets false is a booking with no
// ticket.
func tripOfThree(t *testing.T, gw *Gateway, locator, advisedBy string, tickets bool) {
	t.Helper()
	now := time.Now().UTC()
	seg := func(ref int, carrier, number, board, off, date string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: carrier, FlightNum: number, Class: "Y", Board: board, Off: off,
			Status: "HK", Seats: 2, WireDate: date, Depart: now.AddDate(0, 1, ref)}
	}
	rec := &pnr.PNR{
		RecordLocator: locator, Status: pnr.StatusTicketed, CreatedAt: now, UpdatedAt: now,
		Origin:     pnr.Origin{Party: "BA"},
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM"}, {Ref: 2, Surname: "FLETCHER", Given: "BETH"}},
		Segments: []pnr.Segment{
			seg(1, "BA", "0117", "LHR", "JFK", "16DEC"),
			seg(2, "AA", "0100", "JFK", "ORD", "16DEC"),
			seg(3, "BA", "0296", "ORD", "LHR", "20DEC"),
		},
	}
	for i, serial := range []string{"1000000001", "1000000002"} {
		if !tickets {
			break
		}
		rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc(serial), PaxRef: i + 1, IssuedAt: now, IssuedBy: "adam", AdvisedBy: advisedBy,
			Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponOpen}, {Number: 3, SegmentRef: 3, Status: pnr.CouponOpen}}})
	}
	if err := gw.Store.CreatePNR(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}
}

// held is the statuses of a record's segments in their order: "HK XX XX".
func held(t *testing.T, gw *Gateway, locator string) string {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, sg := range rec.Segments {
		out = append(out, sg.Status)
	}
	return strings.Join(out, " ")
}

var bothDocuments = []string{"125-1000000001C1", "1251000000002"}

// BA0117 leaves, and neither of the 2 passengers of a booking came. The
// booking has 2 flights after it: AA0100, which AA flies, and BA0296.
//
// BA's reservation system cancels both: the segments read HK XX XX. The 2
// seats of BA0296 go back to BA's inventory, 1 release of 2 seats. AA is
// sent 1 cancellation for its flight. The 3 coupons of each ticket are
// suspended: 6 coupons, "SSS SSS".
//
// It is 1 write of the record with 3 events: 1 for the 2 passengers, and 1
// for each of the 2 cancelled segments. The bus has 1 pnr event. The
// record is not cancelled: it has the segment of the flight that left.
func TestAPassengerWhoDoesNotComeLosesTheRestOfTheTrip(t *testing.T) {
	gw, sent, inv := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH001", "", true)
	sub, stop := gw.Bus.Subscribe()
	defer stop()
	rec, _ := gw.Store.GetPNR(ctx, "NSH001")
	v := rec.Version
	res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH001", Flight: first117, Documents: bothDocuments}, NoShowOptions{By: "host"})
	if err != nil {
		t.Fatal(err)
	}
	if got := held(t, gw, "NSH001"); got != "HK XX XX" {
		t.Errorf("the segments are %q, want HK XX XX", got)
	}
	if got := coupons(t, gw, "NSH001"); got != "SSS SSS" {
		t.Errorf("the coupons are %q, want SSS SSS", got)
	}
	if !res.Whole || res.Changed != 6 || len(res.Coupons) != 6 || len(res.Cancelled) != 2 {
		t.Errorf("the result: whole %v, %d coupons changed of %d, %d segments cancelled; want true, 6 of 6, and 2", res.Whole, res.Changed, len(res.Coupons), len(res.Cancelled))
	}
	if len(res.Cancelled) == 2 && (res.Cancelled[0].Status != "HK" || res.Cancelled[0].Carrier != "AA" || res.Cancelled[1].FlightNum != "0296") {
		t.Errorf("the cancelled segments as they were held: %+v", res.Cancelled)
	}
	if len(inv.got) != 1 || !strings.Contains(inv.got[0], "0296") || !strings.HasSuffix(inv.got[0], "<-HK") {
		t.Errorf("the inventory was given back %v, want the seats of BA0296 as HK", inv.got)
	}
	if sent.count("AA") != 1 || len(res.Notified) != 1 || res.Notified[0] != "AA" || len(res.Unreachable) != 0 {
		t.Errorf("AA was sent %d messages, notified %v, unreachable %v; want 1 cancellation to AA", sent.count("AA"), res.Notified, res.Unreachable)
	}
	if n := sent.count("1J") + sent.count("net"); n != 0 {
		t.Errorf("%d messages went to a party that flies no segment, want none", n)
	}
	after, _ := gw.Store.GetPNR(ctx, "NSH001")
	if after.Version != v+1 || res.Record.Version != v+1 {
		t.Errorf("the record was written %d times, want 1", after.Version-v)
	}
	if after.Status != pnr.StatusTicketed {
		t.Errorf("the record is %q, want ticketed: the segment of the flight that left stands", after.Status)
	}
	ev, _ := gw.Store.Events(ctx, rec.ID)
	if len(ev) != 3 {
		t.Fatalf("the record has %d events, want 3: %+v", len(ev), ev)
	}
	want := "BA0117/16DEC LHR: 2 of 2 did not come: coupon 1 of 125-1000000001 O -> S (suspended); coupon 2 of 125-1000000001 O -> S (suspended); coupon 3 of 125-1000000001 O -> S (suspended); " +
		"coupon 1 of 125-1000000002 O -> S (suspended); coupon 2 of 125-1000000002 O -> S (suspended); coupon 3 of 125-1000000002 O -> S (suspended)"
	if ev[0].Type != "no_show" || ev[0].Actor != "host" || ev[0].Detail != want {
		t.Errorf("the event of the passengers: %+v\nwant %s", ev[0], want)
	}
	if ev[1].Type != "segment_cancelled" || ev[1].Detail != "AA0100 Y 16DEC JFK-ORD HK2 cancelled: the passenger did not come for BA0117" || ev[2].Type != "segment_cancelled" {
		t.Errorf("the events of the segments: %+v %+v", ev[1], ev[2])
	}
	got := map[EventType]int{}
	for len(sub) > 0 {
		got[(<-sub).Type]++
	}
	if got[EvPNR] != 1 {
		t.Errorf("the bus has %d pnr events, want 1", got[EvPNR])
	}

	// A second word of the same passengers changes nothing and writes
	// nothing.
	res, err = gw.NoShow(ctx, NoShowRequest{Locator: "NSH001", Flight: first117, Documents: bothDocuments}, NoShowOptions{By: "host"})
	if err != nil || res.Changed != 0 || len(res.Cancelled) != 0 {
		t.Errorf("a second call: %v, %d coupons changed and %d segments cancelled; want none", err, res.Changed, len(res.Cancelled))
	}
	if again, _ := gw.Store.GetPNR(ctx, "NSH001"); again.Version != v+1 {
		t.Errorf("a second call wrote the record")
	}
	if len(inv.got) != 1 || sent.count("AA") != 1 {
		t.Errorf("a second call gave %d seats back and sent AA %d messages, want the 1 and the 1 of the first", len(inv.got), sent.count("AA"))
	}
}

// The carrier's rule and the fare's rule change what the process does.
// Each case is the trip of 3 flights, with BA0117 gone.
//
//   - BETH did not come and ADAM flew: the booking is not divided, and the
//     2 later segments stand for both. BETH's coupon 1 is suspended, and no
//     other coupon changes: "OOO SOO".
//   - The carrier keeps the rest: neither came, and each coupon 1 is
//     suspended. The later segments and their coupons stand: "SOO SOO".
//   - The fare has a refund: each of the 6 coupons is refunded, "RRR RRR",
//     each ticket is dated refunded, and the record has 1 refund event for
//     each ticket.
//   - AA0100 has left: it is not cancelled, AA is told nothing, and coupon
//     2 stays open. BA0296 goes: "SOS SOS".
//   - Another party issued the tickets: the segments are cancelled, and
//     no coupon changes: the 2 outcomes say why.
//   - The booking has no ticket, and departure control counted 2
//     passengers who did not come: the segments are cancelled.
func TestWhatBecomesOfANoShowFollowsTheCarriersRuleAndTheFares(t *testing.T) {
	aaLeft := func(s pnr.Segment) bool { return s.Carrier == "AA" }
	for _, c := range []struct {
		name               string
		advisedBy          string
		tickets            bool
		req                NoShowRequest
		opts               NoShowOptions
		whole              bool
		segments, coupons  string
		changed, cancelled int
		released, toldAA   int
		events             []string
	}{
		{name: "1 of 2 came", tickets: true, req: NoShowRequest{Documents: []string{"1251000000002"}},
			segments: "HK HK HK", coupons: "OOO SOO", changed: 1, events: []string{"no_show"}},
		{name: "the carrier keeps the rest", tickets: true, req: NoShowRequest{Documents: bothDocuments}, opts: NoShowOptions{Keep: true},
			whole: true, segments: "HK HK HK", coupons: "SOO SOO", changed: 2, events: []string{"no_show"}},
		{name: "the fare has a refund", tickets: true, req: NoShowRequest{Documents: bothDocuments}, opts: NoShowOptions{Refund: true},
			whole: true, segments: "HK XX XX", coupons: "RRR RRR", changed: 6, cancelled: 2, released: 1, toldAA: 1,
			events: []string{"no_show", "refund", "refund", "segment_cancelled", "segment_cancelled"}},
		{name: "a later flight has left", tickets: true, req: NoShowRequest{Documents: bothDocuments}, opts: NoShowOptions{Departed: aaLeft},
			whole: true, segments: "HK HK XX", coupons: "SOS SOS", changed: 4, cancelled: 1, released: 1,
			events: []string{"no_show", "segment_cancelled"}},
		{name: "another party issued the tickets", advisedBy: "1J", tickets: true, req: NoShowRequest{Documents: bothDocuments},
			whole: true, segments: "HK XX XX", coupons: "OOO OOO", cancelled: 2, released: 1, toldAA: 1,
			events: []string{"no_show", "segment_cancelled", "segment_cancelled"}},
		{name: "no ticket", req: NoShowRequest{Passengers: 2},
			whole: true, segments: "HK XX XX", coupons: "", cancelled: 2, released: 1, toldAA: 1,
			events: []string{"no_show", "segment_cancelled", "segment_cancelled"}},
		{name: "no ticket, and 1 of 2 came", req: NoShowRequest{Passengers: 1}, segments: "HK HK HK", coupons: ""},
		// Departure control has no ticket number for the 2: each empty
		// number is a passenger who did not come.
		{name: "no ticket number at the airport", req: NoShowRequest{Documents: []string{"", ""}},
			whole: true, segments: "HK XX XX", coupons: "", cancelled: 2, released: 1, toldAA: 1,
			events: []string{"no_show", "segment_cancelled", "segment_cancelled"}},
	} {
		gw, sent, inv := hostNode(t)
		ctx := context.Background()
		tripOfThree(t, gw, "NSH002", c.advisedBy, c.tickets)
		c.req.Locator, c.req.Flight, c.opts.By = "NSH002", first117, "host"
		res, err := gw.NoShow(ctx, c.req, c.opts)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := held(t, gw, "NSH002"); got != c.segments {
			t.Errorf("%s: the segments are %q, want %q", c.name, got, c.segments)
		}
		if got := coupons(t, gw, "NSH002"); got != c.coupons {
			t.Errorf("%s: the coupons are %q, want %q", c.name, got, c.coupons)
		}
		if res.Whole != c.whole || res.Changed != c.changed || len(res.Cancelled) != c.cancelled {
			t.Errorf("%s: whole %v, %d coupons changed, %d segments cancelled; want %v, %d and %d", c.name, res.Whole, res.Changed, len(res.Cancelled), c.whole, c.changed, c.cancelled)
		}
		if len(inv.got) != c.released || sent.count("AA") != c.toldAA {
			t.Errorf("%s: %d releases and %d messages to AA, want %d and %d", c.name, len(inv.got), sent.count("AA"), c.released, c.toldAA)
		}
		rec, _ := gw.Store.GetPNR(ctx, "NSH002")
		ev, _ := gw.Store.Events(ctx, rec.ID)
		var types []string
		for _, e := range ev {
			types = append(types, e.Type)
		}
		if strings.Join(types, " ") != strings.Join(c.events, " ") {
			t.Errorf("%s: the events are %v, want %v", c.name, types, c.events)
		}
		for _, tk := range rec.Tickets {
			if dated := tk.RefundedAt != nil; dated != c.opts.Refund || tk.Refunded() != c.opts.Refund {
				t.Errorf("%s: %s is dated refunded %v and reads refunded %v, want %v", c.name, tk.Number, dated, tk.Refunded(), c.opts.Refund)
			}
		}
		if c.advisedBy != "" {
			for _, o := range res.Coupons {
				if o.Changed || o.Refusal != "1J issued "+o.Document.String()+", and this node does not change its coupons" {
					t.Errorf("%s: the outcome %+v, want a refusal that names 1J", c.name, o)
				}
			}
			if len(res.Coupons) != 6 {
				t.Errorf("%s: %d outcomes, want 6", c.name, len(res.Coupons))
			}
		}
	}
}

// A coupon that the passenger used is not taken back. ADAM's coupon 1 is
// flown, and a word that he did not come does not suspend it: a final
// coupon has no follow-up. BETH is checked in for BA0117 and did not
// board. Her coupon is suspended from checked in, and a refund does not
// take it: a refund takes an open coupon.
//
// ADAM flew, so the party came in part and no segment is cancelled.
func TestANoShowDoesNotTakeACouponThatWasUsed(t *testing.T) {
	for _, c := range []struct {
		refund         bool
		coupons, beths string
	}{
		{false, "FOO SOO", ""},
		{true, "FOO COO", "coupon 1 is C (checked in), and a refund takes an open coupon"},
	} {
		gw, _, _ := hostNode(t)
		ctx := context.Background()
		tripOfThree(t, gw, "NSH003", "", true)
		if _, err := gw.ChangeCoupons(ctx, "NSH003", first117, []CouponChange{{"1251000000001", pnr.CouponFlown}, {"1251000000002", pnr.CouponCheckedIn}}, CouponOptions{}); err != nil {
			t.Fatal(err)
		}
		res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH003", Flight: first117, Documents: bothDocuments, Passengers: 1}, NoShowOptions{Refund: c.refund})
		if err != nil {
			t.Fatal(err)
		}
		if got := coupons(t, gw, "NSH003"); got != c.coupons {
			t.Errorf("refund %v: the coupons are %q, want %q", c.refund, got, c.coupons)
		}
		if got := held(t, gw, "NSH003"); got != "HK HK HK" || res.Whole {
			t.Errorf("refund %v: the segments are %q and whole is %v, want each held: 1 of the 2 flew", c.refund, got, res.Whole)
		}
		if len(res.Coupons) != 2 || res.Coupons[0].Changed || res.Coupons[0].Refusal != "coupon 1 is F (used) and no follow-up is permitted" {
			t.Fatalf("refund %v: the outcome for ADAM: %+v", c.refund, res.Coupons)
		}
		if res.Coupons[1].Refusal != c.beths || res.Coupons[1].Changed != (c.beths == "") {
			t.Errorf("refund %v: the outcome for BETH: %+v", c.refund, res.Coupons[1])
		}
	}
}

// The process finds the segment of the flight that left, and no other. A
// passenger who did not come for the last flight of the trip has no later
// segment: the coupon 3 of each ticket is suspended, and the 2 flights
// before it stand. A flight that the record does not have is refused, and
// so is a record that the store does not have. A text that is no ticket
// number is refused in its outcome, and the other document is changed.
func TestANoShowIsOfTheFlightThatLeft(t *testing.T) {
	gw, sent, inv := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH004", "", true)
	res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: last296, Documents: bothDocuments}, NoShowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "NSH004") + " / " + held(t, gw, "NSH004"); got != "OOS OOS / HK HK HK" {
		t.Errorf("after the last flight left without them: %q, want OOS OOS / HK HK HK", got)
	}
	if !res.Whole || len(res.Cancelled) != 0 || len(inv.got) != 0 || sent.count("AA") != 0 {
		t.Errorf("the last flight has no later segment: %+v, %d releases, %d messages", res.Cancelled, len(inv.got), sent.count("AA"))
	}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: dcs.Key{Flight: "BA0999", Date: "16DEC"}, Documents: bothDocuments}, NoShowOptions{}); !errors.Is(err, ErrNotOnFlight) {
		t.Errorf("a flight that the record does not have: %v, want ErrNotOnFlight", err)
	}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: dcs.Key{Flight: "BA0117", Date: "17DEC"}, Documents: bothDocuments}, NoShowOptions{}); !errors.Is(err, ErrNotOnFlight) {
		t.Errorf("the flight on another date: %v, want ErrNotOnFlight", err)
	}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: dcs.Key{Flight: "BA0117", Date: "16DEC", Board: "JFK"}, Documents: bothDocuments}, NoShowOptions{}); !errors.Is(err, ErrNotOnFlight) {
		t.Errorf("the flight from another airport: %v, want ErrNotOnFlight", err)
	}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NOSUCH", Flight: first117, Documents: bothDocuments}, NoShowOptions{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a record that the store does not have: %v, want not found", err)
	}
	res, err = gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: first117, Documents: []string{"SEAT 12A", "1251000000002", "1259999999999"}, Passengers: 1}, NoShowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "NSH004"); got != "OOS SOS" {
		t.Errorf("the coupons are %q, want OOS SOS", got)
	}
	if len(res.Coupons) != 3 || res.Coupons[0].Refusal == "" || !res.Coupons[1].Changed || res.Coupons[2].Refusal != "125-9999999999 has no coupon for BA0117/16DEC LHR" {
		t.Errorf("the outcomes: %+v", res.Coupons)
	}
	// The segment of a flight that was cancelled is no segment that a
	// passenger can miss.
	if _, err := gw.Cancel(ctx, "NSH004", CancelOptions{Segments: []int{3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH004", Flight: last296, Documents: bothDocuments}, NoShowOptions{}); !errors.Is(err, ErrNotOnFlight) {
		t.Errorf("a cancelled segment: %v, want ErrNotOnFlight", err)
	}
}

// A ticket that was reissued has the passenger's coupons on the new
// document. The trip of 3 flights is reissued, and departure control has
// the old numbers from its name list. The process suspends the 3 coupons
// of each new document, and the old documents keep their exchanged
// coupons: "EEE EEE SSS SSS".
func TestANoShowFindsTheCouponsOfAReissuedTicket(t *testing.T) {
	gw, _, _ := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH005", "", true)
	if _, err := gw.Exchange(ctx, "NSH005", ExchangeOptions{By: "host", Reason: "a new time"}); err != nil {
		t.Fatal(err)
	}
	// Departure control can name the flight with no boarding point, and
	// with the number as a traveller says it.
	res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH005", Flight: dcs.Key{Flight: "BA117", Date: "16dec"}, Documents: bothDocuments}, NoShowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "NSH005"); got != "EEE EEE SSS SSS" || res.Changed != 6 {
		t.Errorf("the coupons are %q with %d changed, want EEE EEE SSS SSS and 6", got, res.Changed)
	}
}

// rewrite writes a change of a stored record, as another system makes it.
func rewrite(t *testing.T, gw *Gateway, locator string, by func(rec *pnr.PNR)) {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	by(rec)
	if err := gw.Store.UpdatePNR(context.Background(), rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
}

// The later segments that the process cancels are the air segments that
// are held. The trip has a part by land after BA0117, and AA0100 was
// cancelled before: neither is cancelled now, and AA is told nothing.
// BA0296 goes. ADAM's ticket has a coupon for BA0117 and no other, and
// that is no refusal: his coupon is suspended. BETH's ticket is of BA's
// own issue under BA's own name, and its 2 open coupons of the segments
// that are concerned are suspended. Her coupon 2 was open when AA0100 was
// cancelled, and stays open. That is 3 coupons, with 3 outcomes.
//
// The reason that the caller gives is in the event of the segment.
func TestANoShowCancelsTheSegmentsThatAreHeld(t *testing.T) {
	gw, sent, inv := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH008", "", true)
	rewrite(t, gw, "NSH008", func(rec *pnr.PNR) {
		rec.Segments[1].Status = "XX"
		land := pnr.Segment{Ref: 4, Type: pnr.SegmentSurface, Board: "JFK", Off: "ORD"}
		rec.Segments = []pnr.Segment{rec.Segments[0], land, rec.Segments[1], rec.Segments[2]}
		rec.Tickets[0].Coupons = rec.Tickets[0].Coupons[:1]
		rec.Tickets[1].AdvisedBy = "ba"
	})
	res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH008", Flight: first117, Documents: bothDocuments}, NoShowOptions{By: "host", Reason: "no-show at London"})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "NSH008") + " / " + held(t, gw, "NSH008"); got != "S SOS / HK  XX XX" {
		t.Errorf("the record is %q, want S SOS / HK  XX XX", got)
	}
	if len(res.Cancelled) != 1 || res.Cancelled[0].FlightNum != "0296" || len(inv.got) != 1 || sent.count("AA") != 0 {
		t.Errorf("cancelled %+v, with %d releases and %d messages to AA; want BA0296 alone, 1 release and no message", res.Cancelled, len(inv.got), sent.count("AA"))
	}
	if res.Changed != 3 || len(res.Coupons) != 3 {
		t.Errorf("%d coupons changed with %d outcomes, want 3 and 3", res.Changed, len(res.Coupons))
	}
	rec, _ := gw.Store.GetPNR(ctx, "NSH008")
	ev, _ := gw.Store.Events(ctx, rec.ID)
	if len(ev) != 2 || ev[1].Detail != "BA0296 Y 20DEC ORD-LHR HK2 cancelled: no-show at London" || !strings.HasPrefix(ev[0].Detail, "BA0117/16DEC LHR: 2 of 2 did not come: coupon 1 of 125-1000000001 O -> S") {
		t.Errorf("the events: %+v", ev)
	}
}

// A call that names nobody changes nothing: each passenger came. That
// holds for a booking that has no name and no seat on the flight too. A
// booking with no name yet holds the seats of its segment: with 1 of its 2
// seats not taken, the party came in part, and with 2 it did not come. The
// event of a booking with no ticket has the count and no coupon.
func TestANoShowCountsThePassengersWhoDidNotCome(t *testing.T) {
	gw, _, _ := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH009", "", false)
	rewrite(t, gw, "NSH009", func(rec *pnr.PNR) { rec.Passengers = nil })
	tripOfThree(t, gw, "NSH011", "", false)
	rewrite(t, gw, "NSH011", func(rec *pnr.PNR) { rec.Passengers, rec.Segments[0].Seats = nil, 0 })
	if res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH011", Flight: first117}, NoShowOptions{}); err != nil || res.Whole || held(t, gw, "NSH011") != "HK HK HK" {
		t.Errorf("nobody is named on a booking with no seat: %v, whole %v, segments %q; want nothing done", err, res.Whole, held(t, gw, "NSH011"))
	}
	for _, c := range []struct {
		absent int
		whole  bool
		want   string
	}{{0, false, "HK HK HK"}, {1, false, "HK HK HK"}, {2, true, "HK XX XX"}} {
		res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH009", Flight: first117, Passengers: c.absent}, NoShowOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := held(t, gw, "NSH009"); got != c.want || res.Whole != c.whole {
			t.Errorf("with %d of the 2 seats not taken the segments are %q and whole is %v, want %q and %v", c.absent, got, res.Whole, c.want, c.whole)
		}
	}
	rec, _ := gw.Store.GetPNR(ctx, "NSH009")
	if ev, _ := gw.Store.Events(ctx, rec.ID); len(ev) != 3 || ev[0].Detail != "BA0117/16DEC LHR: 2 of 2 did not come" {
		t.Errorf("the events of the booking with no ticket: %+v", ev)
	}
}

// A store that refuses the write refuses the process: the caller has the
// error, no seat is given back and AA is told nothing.
func TestANoShowThatIsNotWrittenDoesNothing(t *testing.T) {
	gw, sent, inv := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH010", "", true)
	gw.Store = &failingStore{Store: gw.Store, fail: "NSH010"}
	if _, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH010", Flight: first117, Documents: bothDocuments}, NoShowOptions{}); err == nil || !strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("a store that refuses the write: %v, want its error", err)
	}
	if len(inv.got) != 0 || sent.count("AA") != 0 {
		t.Errorf("%d releases and %d messages to AA after a write that failed, want none", len(inv.got), sent.count("AA"))
	}
	if got := coupons(t, gw, "NSH010") + " / " + held(t, gw, "NSH010"); got != "OOO OOO / HK HK HK" {
		t.Errorf("the record is %q, want it as it was", got)
	}
}

// Another writer changes the record between the read and the write. The
// process is done on the newer record, and the other writer's locator is
// there. After 5 conflicts the call gives up, and nothing has changed: no
// seat is given back and AA is told nothing.
func TestANoShowIsRecordedAfterAnotherWriter(t *testing.T) {
	for _, c := range []struct {
		conflicts int
		want      string
	}{{1, "SSS SSS / HK XX XX"}, {4, "SSS SSS / HK XX XX"}, {5, "OOO OOO / HK HK HK"}} {
		gw, sent, inv := hostNode(t)
		ctx := context.Background()
		tripOfThree(t, gw, "NSH006", "", true)
		race := &racingStore{Store: gw.Store, left: c.conflicts, other: anotherLocator}
		gw.Store = race
		res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH006", Flight: first117, Documents: bothDocuments}, NoShowOptions{})
		if gave := err != nil; gave != (c.conflicts == 5) {
			t.Fatalf("with %d conflicts: %v", c.conflicts, err)
		}
		if got := coupons(t, gw, "NSH006") + " / " + held(t, gw, "NSH006"); got != c.want {
			t.Errorf("after %d conflicts the record is %q, want %q", c.conflicts, got, c.want)
		}
		after, _ := gw.Store.GetPNR(ctx, "NSH006")
		if !holds(after, "1S", "OTHER1") {
			t.Errorf("after %d conflicts the other writer's locator is lost", c.conflicts)
		}
		wantTold := 1
		if err != nil {
			wantTold = 0
		} else if res.Record.Version != after.Version {
			t.Errorf("after %d conflicts the result is at version %d and the store at %d", c.conflicts, res.Record.Version, after.Version)
		}
		if len(inv.got) != wantTold || sent.count("AA") != wantTold {
			t.Errorf("after %d conflicts: %d releases and %d messages to AA, want %d of each", c.conflicts, len(inv.got), sent.count("AA"), wantTold)
		}
	}
}

// A carrier that cannot be told of the cancelled segment is a divergence:
// the node's record says that the segment is cancelled, and the carrier
// holds the seats. The link to AA is gone. The process is done, AA is in
// the result as unreachable, and the queue has 1 item for it.
func TestACarrierThatCannotBeToldOfANoShowIsADivergence(t *testing.T) {
	gw, _, _ := hostNode(t)
	ctx := context.Background()
	tripOfThree(t, gw, "NSH007", "", true)
	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return errors.New("the link is down") })
	res, err := gw.NoShow(ctx, NoShowRequest{Locator: "NSH007", Flight: first117, Documents: bothDocuments}, NoShowOptions{By: "host"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Unreachable) != 1 || res.Unreachable[0] != "AA" || len(res.Notified) != 0 {
		t.Errorf("notified %v and unreachable %v, want AA unreachable", res.Notified, res.Unreachable)
	}
	if got := held(t, gw, "NSH007"); got != "HK XX XX" {
		t.Errorf("the segments are %q, want HK XX XX", got)
	}
	items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence})
	if len(items) != 1 || items[0].Code != "cancel_not_sent_AA" {
		t.Errorf("the divergences are %+v, want 1 for AA", items)
	}
}
