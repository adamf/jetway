package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/airimp"
	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/queue"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/typeb"
)

// liftNode is the reservation system of the carrier BA, with BA's own
// departure control beside it. It has an EDIFACT link to the system 1J, a
// teletype link to AA, and a link to a network that names no carrier.
func liftNode(t *testing.T) (*Gateway, *sentTo) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := New(Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "british"}, st, NewBus(100), log, []byte("secret"))
	gw.Queues = &queue.Manager{Store: st, Log: log}
	gw.AddPeer(&Peer{Name: "1J", Carrier: "1J", Format: store.FormatEDIFACT, TTYAddress: "LONRM1J"})
	gw.AddPeer(&Peer{Name: "AA", Carrier: "AA", Format: store.FormatTypeB, TTYAddress: "DFWRMAA"})
	// The link to the network carries the word of each carrier, and says
	// so (speaks.go).
	gw.AddPeer(&Peer{Name: "net", Format: store.FormatEDIFACT, TTYAddress: "XCHDD1X", SpeaksFor: []string{"*"}})
	sent := newSentTo()
	gw.Sender = sent.sender()
	return gw, sent
}

func doc(serial string) pnr.TicketNumber {
	return pnr.TicketNumber{AirlineCode: "125", Serial: serial}
}

// The 2 flights of the trip as BA's departure control names them.
var (
	out117  = dcs.Key{Flight: "BA0117", Date: "16DEC", Board: "LHR"}
	back178 = dcs.Key{Flight: "BA0178", Date: "20DEC", Board: "JFK"}
)

// ownTrip is a booking of 2 passengers on BA0117 from London to New York
// and on BA0178 back. Each passenger has a BA ticket with coupon 1 for the
// first flight and coupon 2 for the second: 125-1000000001 is ADAM's and
// 125-1000000002 is BETH's. advisedBy, when it is not empty, makes them
// documents that another party issued.
func ownTrip(t *testing.T, gw *Gateway, locator, advisedBy string) {
	t.Helper()
	now := time.Now().UTC()
	rec := &pnr.PNR{
		RecordLocator: locator, Status: pnr.StatusTicketed, CreatedAt: now, UpdatedAt: now,
		Origin:     pnr.Origin{Party: "BA"},
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM"}, {Ref: 2, Surname: "FLETCHER", Given: "BETH"}},
		Segments: []pnr.Segment{
			{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Class: "Y", Board: "LHR", Off: "JFK", Status: "HK", Seats: 2, WireDate: "16DEC", Depart: now.AddDate(0, 1, 0)},
			{Ref: 2, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0178", Class: "Y", Board: "JFK", Off: "LHR", Status: "HK", Seats: 2, WireDate: "20DEC", Depart: now.AddDate(0, 1, 4)},
		},
	}
	for i, serial := range []string{"1000000001", "1000000002"} {
		rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc(serial), PaxRef: i + 1, IssuedAt: now, IssuedBy: "adam", AdvisedBy: advisedBy,
			Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponOpen}}})
	}
	if err := gw.Store.CreatePNR(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}
}

// coupons is the statuses of a record's coupons, document by document:
// "CO OO" is a first document with coupon 1 checked in and coupon 2 open,
// and a second with 2 open coupons.
func coupons(t *testing.T, gw *Gateway, locator string) string {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	var docs []string
	for _, tk := range rec.Tickets {
		s := ""
		for _, c := range tk.Coupons {
			s += string(c.Status)
		}
		docs = append(docs, s)
	}
	return strings.Join(docs, " ")
}

func version(t *testing.T, gw *Gateway, locator string) int64 {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Version
}

// The carrier's own departure control takes the 2 passengers of a booking
// through a flight. Check-in accepts both: each coupon 1 is checked in (C)
// and each coupon 2 stays open, "CO CO". Both board, "LO LO". At the door
// ADAM is on board and BETH was offloaded: his coupon is flown (F) and
// hers is open again, "FO OO".
//
// Each step is 1 write of the record with 1 event, for 2 coupons. The bus
// has 1 coupon event for each write and no pnr event.
func TestDepartureControlChangesTheCouponsOfItsOwnTickets(t *testing.T) {
	gw, sent := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN001", "")
	sub, stop := gw.Bus.Subscribe()
	defer stop()
	rec, _ := gw.Store.GetPNR(ctx, "CPN001")
	events := func() int {
		ev, err := gw.Store.Events(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(ev)
	}
	both := func(s pnr.CouponStatus) []CouponChange {
		// The name list gave ADAM's number with its coupon and a hyphen,
		// and BETH's bare.
		return []CouponChange{{Document: "125-1000000001C1", Status: s}, {Document: "1251000000002", Status: s}}
	}
	steps := []struct {
		what    string
		changes []CouponChange
		want    string
		changed int
	}{
		{"check-in", both(pnr.CouponCheckedIn), "CO CO", 2},
		{"the gate", both(pnr.CouponLifted), "LO LO", 2},
		{"the door", []CouponChange{{Document: "1251000000001", Status: pnr.CouponFlown}, {Document: "1251000000002", Status: pnr.CouponOpen}}, "FO OO", 2},
	}
	for i, st := range steps {
		v, n := version(t, gw, "CPN001"), events()
		res, err := gw.ChangeCoupons(ctx, "CPN001", out117, st.changes, CouponOptions{By: "dcs"})
		if err != nil {
			t.Fatalf("%s: %v", st.what, err)
		}
		if got := coupons(t, gw, "CPN001"); got != st.want {
			t.Errorf("after %s the coupons are %q, want %q", st.what, got, st.want)
		}
		if res.Changed != st.changed || len(res.Outcomes) != 2 || res.Told != 0 {
			t.Errorf("%s changed %d coupons with %d outcomes and told %d issuers, want %d, 2 and 0", st.what, res.Changed, len(res.Outcomes), res.Told, st.changed)
		}
		if got := version(t, gw, "CPN001"); got != v+1 {
			t.Errorf("%s wrote the record %d times, want 1", st.what, got-v)
		}
		if got := events(); got != n+1 {
			t.Errorf("%s put %d events on the record, want 1", st.what, got-n)
		}
		if res.Record.Version != v+1 {
			t.Errorf("%s returned the record at version %d, want %d", st.what, res.Record.Version, v+1)
		}
		if i == 0 {
			o := res.Outcomes[0]
			if o.Document != doc("1000000001") || o.Coupon != 1 || o.From != pnr.CouponOpen || o.To != pnr.CouponCheckedIn || !o.Changed || o.Refusal != "" {
				t.Errorf("the outcome for ADAM at check-in: %+v", o)
			}
		}
	}
	ev, _ := gw.Store.Events(ctx, rec.ID)
	last := ev[len(ev)-1]
	if last.Type != "coupon_status" || last.Actor != "dcs" ||
		last.Detail != "BA0117/16DEC LHR: coupon 1 of 125-1000000001 L -> F (used); coupon 1 of 125-1000000002 L -> O (open for use)" {
		t.Errorf("the event of the door: %+v", last)
	}
	got := map[EventType]int{}
	for len(sub) > 0 {
		e := <-sub
		got[e.Type]++
		if e.Type == EvCoupon {
			d := e.Data.(map[string]any)
			if d["locator"] != "CPN001" || d["flight"] != "BA0117" || d["date"] != "16DEC" || d["board"] != "LHR" || len(d["coupons"].([]CouponOutcome)) != 2 {
				t.Errorf("the coupon event: %+v", d)
			}
		}
	}
	if got[EvCoupon] != 3 || got[EvPNR] != 0 {
		t.Errorf("the bus has %d coupon events and %d pnr events, want 3 and 0", got[EvCoupon], got[EvPNR])
	}
	// The tickets are BA's own: nobody is told, and nobody is missing.
	if n := sent.count("1J") + sent.count("AA") + sent.count("net"); n != 0 {
		t.Errorf("%d messages were sent for the node's own tickets, want none", n)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence}); len(items) != 0 {
		t.Errorf("the node's own tickets made the divergences %+v, want none", items)
	}
}

// The rule is the rule of a ticket control message. ADAM flew BA0117 and
// his coupon 1 is flown; BETH is checked in.
//
//   - A late message that says ADAM's coupon is open is refused: the coupon
//     is final. BETH's change in the same call is made, and the record is
//     written once.
//   - A status that is not in the published list is refused.
//   - A change to the status that the coupon has changes nothing, refuses
//     nothing and writes nothing.
//   - A document that the record does not have, and a number that is not a
//     ticket number, are refused.
//   - A flight that the record has no segment on is an error, and so is a
//     record that the store does not have.
func TestTheRuleForACouponIsTheSameOnBothPaths(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN002", "")
	must := func(changes ...CouponChange) *CouponResult {
		t.Helper()
		res, err := gw.ChangeCoupons(ctx, "CPN002", out117, changes, CouponOptions{By: "dcs"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	must(CouponChange{"1251000000001", pnr.CouponFlown}, CouponChange{"1251000000002", pnr.CouponCheckedIn})
	if got := coupons(t, gw, "CPN002"); got != "FO CO" {
		t.Fatalf("the coupons are %q, want FO CO", got)
	}
	v := version(t, gw, "CPN002")
	sub, stop := gw.Bus.Subscribe()
	defer stop()
	res := must(CouponChange{"1251000000001", pnr.CouponOpen}, CouponChange{"1251000000002", pnr.CouponLifted})
	if e := <-sub; e.Type != EvCoupon || len(e.Data.(map[string]any)["coupons"].([]CouponOutcome)) != 1 {
		t.Errorf("the event of a call with 1 change and 1 refusal: %+v, want the 1 coupon that changed", e)
	}
	if got := coupons(t, gw, "CPN002"); got != "FO LO" {
		t.Errorf("after the late message the coupons are %q, want FO LO: a flown coupon does not go back to open", got)
	}
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "coupon 1 is F (used) and no follow-up is permitted") {
		t.Errorf("the late message for a flown coupon: %+v", o)
	}
	if res.Changed != 1 || version(t, gw, "CPN002") != v+1 {
		t.Errorf("the call changed %d coupons in %d writes, want 1 in 1", res.Changed, version(t, gw, "CPN002")-v)
	}
	v = version(t, gw, "CPN002")
	res = must(CouponChange{"1251000000002", "N"})
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, `coupon status "N" is not in the published list`) {
		t.Errorf("a status that is not published: %+v", o)
	}
	res = must(CouponChange{"1251000000002", pnr.CouponLifted})
	if o := res.Outcomes[0]; o.Changed || o.Refusal != "" || o.From != pnr.CouponLifted || res.Changed != 0 {
		t.Errorf("a change to the status that the coupon has: %+v", o)
	}
	res = must(CouponChange{"1259999999999", pnr.CouponLifted}, CouponChange{"NOTADOCUMENT", pnr.CouponLifted})
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "125-9999999999 has no coupon for BA0117/16DEC LHR") {
		t.Errorf("a document that the record does not have: %+v", o)
	}
	if o := res.Outcomes[1]; o.Changed || o.Refusal == "" {
		t.Errorf("a number that is not a ticket number: %+v", o)
	}
	if got := version(t, gw, "CPN002"); got != v {
		t.Errorf("the refusals and the change of nothing wrote the record %d times, want 0", got-v)
	}
	if got := coupons(t, gw, "CPN002"); got != "FO LO" {
		t.Errorf("the coupons are %q, want FO LO", got)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN002", dcs.Key{Flight: "BA0999", Date: "16DEC", Board: "LHR"}, nil, CouponOptions{}); !errors.Is(err, ErrNotOnFlight) {
		t.Errorf("a flight that the record is not on: %v", err)
	}
	// The flight is the flight of the date and of the airport.
	for _, k := range []dcs.Key{{Flight: "BA0117", Date: "17DEC", Board: "LHR"}, {Flight: "BA0117", Date: "16DEC", Board: "LGW"}} {
		if _, err := gw.ChangeCoupons(ctx, "CPN002", k, nil, CouponOptions{}); !errors.Is(err, ErrNotOnFlight) {
			t.Errorf("%s: %v, want the error for a flight that the record is not on", k, err)
		}
	}
	if _, err := gw.ChangeCoupons(ctx, "NOPE00", out117, nil, CouponOptions{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a record that the store does not have: %v", err)
	}
}

// A carrier changes the coupon of a segment that it flies, and of no
// other. The booking has a segment on AA0050, and this node is BA's: its
// departure control is not AA's.
func TestDepartureControlChangesOnlyACouponOfItsOwnFlight(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	interlineRecord(t, gw, "CPN003")
	rec, _ := gw.Store.GetPNR(ctx, "CPN003")
	rec.Tickets = []pnr.Ticket{{Number: doc("1000000003"), PaxRef: 1, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponOpen}}}}
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err := gw.ChangeCoupons(ctx, "CPN003", dcs.Key{Flight: "AA0050", Date: "15DEC", Board: "DFW"},
		[]CouponChange{{"1251000000003", pnr.CouponFlown}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "BA does not operate the segment coupon 1 covers") {
		t.Errorf("the coupon of AA's flight: %+v", o)
	}
	// Its own flight, as the record numbers it and as a movement message
	// shortens it.
	for _, flight := range []string{"BA0117", "BA117"} {
		if _, err := gw.ChangeCoupons(ctx, "CPN003", dcs.Key{Flight: flight, Date: "16DEC"}, []CouponChange{{"1251000000003", pnr.CouponCheckedIn}}, CouponOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := coupons(t, gw, "CPN003"); got != "OC" {
		t.Errorf("the coupons are %q, want OC", got)
	}
}

// Another writer changes the record between the read and the write. The
// change is made on the newer record: the coupons are checked in, and the
// other writer's locator is there. After 4 conflicts the fifth attempt
// writes. After 5 the call gives up, and no coupon has changed.
func TestDepartureControlsChangeIsMadeAfterAnotherWriter(t *testing.T) {
	both := []CouponChange{{"1251000000001", pnr.CouponCheckedIn}, {"1251000000002", pnr.CouponCheckedIn}}
	for _, c := range []struct {
		conflicts int
		want      string
	}{{1, "CO CO"}, {4, "CO CO"}, {5, "OO OO"}} {
		gw, _ := liftNode(t)
		ctx := context.Background()
		ownTrip(t, gw, "CPN004", "")
		race := &racingStore{Store: gw.Store, left: c.conflicts, other: anotherLocator}
		gw.Store = race
		res, err := gw.ChangeCoupons(ctx, "CPN004", out117, both, CouponOptions{By: "dcs"})
		if gave := err != nil; gave != (c.conflicts == 5) {
			t.Fatalf("with %d conflicts: %v", c.conflicts, err)
		}
		if race.conflicts != c.conflicts {
			t.Errorf("the gateway's writes met %d conflicts, want %d", race.conflicts, c.conflicts)
		}
		if got := coupons(t, gw, "CPN004"); got != c.want {
			t.Errorf("after %d conflicts the coupons are %q, want %q", c.conflicts, got, c.want)
		}
		after, _ := gw.Store.GetPNR(ctx, "CPN004")
		if !holds(after, "1S", "OTHER1") {
			t.Errorf("after %d conflicts the other writer's locator is lost", c.conflicts)
		}
		if err == nil && (res.Changed != 2 || res.Record.Version != after.Version) {
			t.Errorf("after %d conflicts the result has %d changes at version %d, and the store has version %d", c.conflicts, res.Changed, res.Record.Version, after.Version)
		}
	}
}

// A coupon that was exchanged is not the passenger's coupon. ADAM's ticket
// is reissued: 125-1000000001 has 2 exchanged coupons, and 125-1000000009
// was issued in exchange with 2 open coupons for the same flights.
// Departure control read its name list before the reissue, and has the
// old number. The coupon that it checks in is the new document's.
//
// A second reissue gives 125-1000000010 a coupon for the second flight
// only. The old number still finds the first flight's coupon on the
// document between, and the second flight's on the last.
func TestTheCouponOfAReissuedDocumentIsTheNewDocuments(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN005", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN005")
	old := rec.Tickets[0].Number
	rec.Tickets[0].Coupons[0].Status, rec.Tickets[0].Coupons[1].Status = pnr.CouponExchanged, pnr.CouponExchanged
	rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc("1000000009"), PaxRef: 1, ExchangedFrom: &old,
		Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponOpen}}})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err := gw.ChangeCoupons(ctx, "CPN005", out117, []CouponChange{{"1251000000001C1", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN005"); got != "EE OO CO" {
		t.Errorf("the coupons are %q, want EE OO CO: the old document's stay exchanged", got)
	}
	if o := res.Outcomes[0]; o.Document != doc("1000000009") || o.Coupon != 1 || !o.Changed {
		t.Errorf("the outcome names %s coupon %d, want 125-1000000009 coupon 1: %+v", o.Document, o.Coupon, o)
	}
	rec, _ = gw.Store.GetPNR(ctx, "CPN005")
	mid := rec.Tickets[2].Number
	rec.Tickets[2].Coupons[1].Status = pnr.CouponExchanged
	rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc("1000000010"), PaxRef: 1, ExchangedFrom: &mid,
		Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 2, Status: pnr.CouponOpen}}})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN005", out117, []CouponChange{{"1251000000001", pnr.CouponLifted}}, CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err = gw.ChangeCoupons(ctx, "CPN005", back178, []CouponChange{{"1251000000001", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN005"); got != "EE OO LE C" {
		t.Errorf("the coupons are %q, want EE OO LE C", got)
	}
	if o := res.Outcomes[0]; o.Document != doc("1000000010") || o.Coupon != 1 {
		t.Errorf("the second flight's coupon is on %s coupon %d, want 125-1000000010 coupon 1", o.Document, o.Coupon)
	}
	// A document whose coupon was exchanged for no other is refused: the
	// coupon is final.
	rec, _ = gw.Store.GetPNR(ctx, "CPN005")
	rec.Tickets[1].Coupons[0].Status = pnr.CouponExchanged
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err = gw.ChangeCoupons(ctx, "CPN005", out117, []CouponChange{{"1251000000002", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "coupon 1 is E (exchanged or reissued) and no follow-up is permitted") {
		t.Errorf("a coupon that was exchanged for no other: %+v", o)
	}
}

// The coupon of a passenger who was checked in goes back to open when the
// flight is cancelled, and the segment can be cancelled by then. A record
// that has the flight twice, cancelled and then booked again, has the
// coupon of the live segment changed.
func TestACouponOfACancelledSegmentGoesBackToOpen(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN006", "")
	both := func(s pnr.CouponStatus) []CouponChange {
		return []CouponChange{{"1251000000001", s}, {"1251000000002", s}}
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN006", out117, both(pnr.CouponCheckedIn), CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	rec, _ := gw.Store.GetPNR(ctx, "CPN006")
	rec.Segments[0].Status = "XX"
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN006", out117, both(pnr.CouponOpen), CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN006"); got != "OO OO" {
		t.Errorf("after the cancellation the coupons are %q, want OO OO", got)
	}
	// The flight is put back, and ADAM is booked on it again as segment 3
	// with a new coupon 3. BETH is not.
	rec, _ = gw.Store.GetPNR(ctx, "CPN006")
	again := rec.Segments[0]
	again.Ref, again.Status = 3, "HK"
	rec.Segments = append(rec.Segments, again)
	rec.Tickets[0].Coupons = append(rec.Tickets[0].Coupons, pnr.Coupon{Number: 3, SegmentRef: 3, Status: pnr.CouponOpen})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN006", out117, both(pnr.CouponCheckedIn), CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN006"); got != "OOC CO" {
		t.Errorf("the coupons are %q, want OOC CO: ADAM's coupon of the live segment, and BETH's of the only one", got)
	}
}

// tkcStatuses is the ticket control requests that were sent down a link,
// each as "document:coupon:status" with the party that it is addressed to.
func tkcStatuses(t *testing.T, sent *sentTo, peer string) []string {
	t.Helper()
	sent.mu.Lock()
	defer sent.mu.Unlock()
	var out []string
	for _, raw := range sent.msgs[peer] {
		ic, err := edifact.Parse(raw, edifact.ParseOptions{})
		if err != nil || len(ic.Messages) == 0 || ic.Messages[0].ID().Type != padis.MsgTKCREQ {
			continue
		}
		tc, err := padis.ParseTicketControl(ic.Messages[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range tc.Coupons {
			out = append(out, tc.Number.String()+":"+string(rune('0'+c.Number))+":"+string(c.Status)+" to "+ic.Recipient().ID+" from "+tc.Party)
		}
		if tc.Locator != "" || tc.Surname != "" {
			t.Errorf("the status of a coupon names the record %q and the traveller %q, want neither", tc.Locator, tc.Surname)
		}
	}
	return out
}

// The tickets are the system 1J's: it issued them and advised this node,
// and it holds their record. 1J is told what became of each coupon, 1
// message for each document.
//
//   - Check-in: A (airport control) for both. 2 messages.
//   - The gate: nothing. 1J has A already.
//   - The door: ADAM flew, F. BETH was offloaded, O. 2 messages.
//
// The second flight is flown with 1 write at the door, from open to
// flown: 1J hears F with no A before it. 2 messages.
func TestTheIssuerOfADocumentIsToldWhatBecameOfItsCoupon(t *testing.T) {
	gw, sent := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN007", "1J")
	both := func(s pnr.CouponStatus) []CouponChange {
		return []CouponChange{{"1251000000001", s}, {"1251000000002", s}}
	}
	tell := func(flight dcs.Key, want int, changes []CouponChange) {
		t.Helper()
		res, err := gw.ChangeCoupons(ctx, "CPN007", flight, changes, CouponOptions{By: "dcs"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Told != want {
			t.Errorf("the change to %v told the issuer %d times, want %d", changes, res.Told, want)
		}
	}
	tell(out117, 2, both(pnr.CouponCheckedIn))
	tell(out117, 0, both(pnr.CouponLifted))
	tell(out117, 2, []CouponChange{{"1251000000001", pnr.CouponFlown}, {"1251000000002", pnr.CouponOpen}})
	tell(back178, 2, both(pnr.CouponFlown))
	// A late message says that ADAM's flown coupon is open, and that BETH
	// is checked in again. ADAM's change is refused, and 1J is not told
	// that his coupon is open. It is told of BETH's. 1 message.
	tell(out117, 1, []CouponChange{{"1251000000001", pnr.CouponOpen}, {"1251000000002", pnr.CouponCheckedIn}})
	want := []string{
		"125-1000000001:1:A to 1J from BA", "125-1000000002:1:A to 1J from BA",
		"125-1000000001:1:F to 1J from BA", "125-1000000002:1:O to 1J from BA",
		"125-1000000001:2:F to 1J from BA", "125-1000000002:2:F to 1J from BA",
		"125-1000000002:1:A to 1J from BA",
	}
	if got := tkcStatuses(t, sent, "1J"); strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("1J was told\n%v\nwant\n%v", got, want)
	}
	if got := coupons(t, gw, "CPN007"); got != "FF CF" {
		t.Errorf("this node's coupons are %q, want FF CF", got)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence}); len(items) != 0 {
		t.Errorf("an issuer that was told is not a divergence: %+v", items)
	}
}

// What the issuer hears for each status at the airport.
func TestWhatTheIssuerHears(t *testing.T) {
	for s, want := range map[pnr.CouponStatus]pnr.CouponStatus{
		pnr.CouponOpen: pnr.CouponOpen, pnr.CouponCheckedIn: pnr.CouponAirport, pnr.CouponLifted: pnr.CouponAirport,
		pnr.CouponAirport: pnr.CouponAirport, pnr.CouponIrregular: pnr.CouponAirport,
		pnr.CouponFlown: pnr.CouponFlown, pnr.CouponRefunded: pnr.CouponRefunded,
	} {
		if got := issuerHears(s); got != want {
			t.Errorf("for %s the issuer hears %s, want %s", s, got, want)
		}
	}
}

// An issuer that cannot be told is a divergence: its document says open,
// and this node says checked in. AA issued the tickets and its link is a
// teletype link, which has no message for the status of a coupon. A party
// with no link is the same. The coupons are changed all the same.
//
// The embedder can give the link itself: a node behind a switch reaches
// each party down the switch's link. A document that this node's own
// carrier is named as the adviser of is the node's own, and nobody is
// told.
func TestAnIssuerThatCannotBeToldIsADivergence(t *testing.T) {
	both := []CouponChange{{"1251000000001", pnr.CouponCheckedIn}, {"1251000000002", pnr.CouponCheckedIn}}
	for _, issuer := range []string{"AA", "ZZ"} {
		gw, sent := liftNode(t)
		ctx := context.Background()
		ownTrip(t, gw, "CPN008", issuer)
		res, err := gw.ChangeCoupons(ctx, "CPN008", out117, both, CouponOptions{By: "dcs"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Told != 0 || res.Changed != 2 || coupons(t, gw, "CPN008") != "CO CO" {
			t.Errorf("issuer %s: told %d, changed %d, coupons %q; want 0, 2 and CO CO", issuer, res.Told, res.Changed, coupons(t, gw, "CPN008"))
		}
		if n := sent.count(issuer); n != 0 {
			t.Errorf("%d messages went to %s, want none", n, issuer)
		}
		items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence})
		if len(items) != 1 || items[0].Code != "coupon_not_told_"+issuer || items[0].Locator != "CPN008" ||
			!strings.Contains(items[0].Reason, issuer+" was not told that coupon 1 of 125-1000000001 is A (airport control)") {
			t.Errorf("issuer %s: the divergence queue has %+v, want 1 item for the record", issuer, items)
		}
	}
	gw, sent := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN009", "ZZ")
	asked := ""
	res, err := gw.ChangeCoupons(ctx, "CPN009", out117, both, CouponOptions{Peer: func(party string) *Peer {
		asked = party
		return gw.Peer("net")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Told != 2 || asked != "ZZ" {
		t.Errorf("with the embedder's link: told %d by the link for %q, want 2 for ZZ", res.Told, asked)
	}
	if got := tkcStatuses(t, sent, "net"); len(got) != 2 || got[0] != "125-1000000001:1:A to ZZ from BA" {
		t.Errorf("down the network's link went %v", got)
	}
	ownTrip(t, gw, "CPN010", "ba")
	if res, err = gw.ChangeCoupons(ctx, "CPN010", out117, both, CouponOptions{}); err != nil || res.Told != 0 || res.Changed != 2 {
		t.Errorf("documents that name this node's own carrier: %+v %v, want 2 changed and nobody told", res, err)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence}); len(items) != 0 {
		t.Errorf("the divergences are %+v, want none", items)
	}
	// A node with no queues tells nobody of the divergence, and changes
	// the coupons.
	gw.Queues = nil
	ownTrip(t, gw, "CPN015", "AA")
	if res, err = gw.ChangeCoupons(ctx, "CPN015", out117, both, CouponOptions{}); err != nil || res.Told != 0 || res.Changed != 2 {
		t.Errorf("with no queues: %+v %v, want 2 changed and nobody told", res, err)
	}
}

// The 2 ends of an interline ticket. The system 1J holds a booking of 2
// passengers on 2 BA flights and issues their tickets. It advises BA with
// 1 ticket control request for each document, and BA's node records each
// against its own copy of the booking: with the party that advised it, with
// the passenger whom the message names, and with each coupon against the
// segment that it is of.
//
// BA's departure control then checks ADAM in, and flies him. 1J's record
// has his coupon at A and then at F, by the rule of the same function.
// 1J's link to BA is a network's link here, which names no carrier: the
// change is taken from the sender of the interchange, and the answer is
// addressed to BA.
func TestTheIssuerAndTheCarrierAgreeOnACoupon(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The issuer, behind a switch.
	ist := store.NewMem()
	issuer := New(Identity{Designator: "1J", TTYAddress: "LONRM1J", Name: "jetway"}, ist, NewBus(100), log, []byte("secret"))
	issuer.Queues = &queue.Manager{Store: ist, Log: log}
	issuer.AddPeer(&Peer{Name: "BA", Carrier: "BA", Format: store.FormatEDIFACT, TTYAddress: "LHRRMBA"})
	issuer.AddPeer(&Peer{Name: "net", Format: store.FormatEDIFACT, TTYAddress: "XCHDD1X", SpeaksFor: []string{"*"}})
	fromIssuer := newSentTo()
	issuer.Sender = fromIssuer.sender()
	now := time.Now().UTC()
	rec := &pnr.PNR{
		RecordLocator: "ISS001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Origin: pnr.Origin{Party: "1J"},
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM", Title: "MR"}, {Ref: 2, Surname: "FLETCHER", Given: "BETH", Title: "MRS"}},
		Segments: []pnr.Segment{
			{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Class: "Y", Board: "LHR", Off: "JFK", Status: "HK", Seats: 2, WireDate: "16DEC", Depart: now.AddDate(0, 1, 0)},
			{Ref: 2, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0178", Class: "Y", Board: "JFK", Off: "LHR", Status: "HK", Seats: 2, WireDate: "20DEC", Depart: now.AddDate(0, 1, 4)},
		},
	}
	if err := ist.CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	issued, err := issuer.IssueTickets(ctx, "ISS001", IssueOptions{AirlineCode: "125", IssuedBy: "adam"})
	if err != nil {
		t.Fatal(err)
	}
	adam, beth := issued.Tickets[0].Number, issued.Tickets[1].Number

	// The carrier, with its copy of the booking under 1J's locator. Its
	// copy has a segment that BA does not fly, and a BA flight that was
	// cancelled: no coupon is of those.
	carrier, fromCarrier := liftNode(t)
	baCopy := &pnr.PNR{
		RecordLocator: "BAC001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Origin: pnr.Origin{Party: "1J", Channel: "edifact"},
		Passengers: rec.Passengers,
		Segments: append([]pnr.Segment{
			{Ref: 7, Type: pnr.SegmentAir, Carrier: "AA", FlightNum: "0050", Class: "Y", Board: "DFW", Off: "LHR", Status: "HK", Seats: 2, WireDate: "15DEC"},
			{Ref: 8, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0115", Class: "Y", Board: "LHR", Off: "JFK", Status: "XX", Seats: 2, WireDate: "16DEC"}},
			rec.Segments...),
		Locators: []pnr.ExternalLocator{{Owner: "1J", Value: "ISS001"}},
	}
	if err := carrier.Store.CreatePNR(ctx, baCopy, nil); err != nil {
		t.Fatal(err)
	}
	if n := fromIssuer.count("BA"); n != 2 {
		t.Fatalf("the issuer sent BA %d messages, want 1 advice for each of 2 documents", n)
	}
	for _, raw := range fromIssuer.msgs["BA"] {
		if _, err := carrier.Ingest(ctx, "1J", raw); err != nil {
			t.Fatal(err)
		}
	}
	held, _ := carrier.Store.GetPNR(ctx, "BAC001")
	if len(held.Tickets) != 2 {
		t.Fatalf("BA holds %d documents, want 2", len(held.Tickets))
	}
	for i, want := range []struct {
		number pnr.TicketNumber
		pax    int
	}{{adam, 1}, {beth, 2}} {
		tk := held.Tickets[i]
		if tk.Number != want.number || tk.PaxRef != want.pax || tk.AdvisedBy != "1J" {
			t.Errorf("BA's document %d is %s of passenger %d advised by %q, want %s of passenger %d advised by 1J", i+1, tk.Number, tk.PaxRef, tk.AdvisedBy, want.number, want.pax)
		}
		if len(tk.Coupons) != 2 || tk.Coupons[0].SegmentRef != 1 || tk.Coupons[1].SegmentRef != 2 {
			t.Errorf("BA's document %d has the coupons %+v, want coupon 1 of segment 1 and coupon 2 of segment 2", i+1, tk.Coupons)
		}
	}

	// ADAM is checked in, and then flown. Each message of BA reaches the
	// issuer down its network link.
	carry := func(s pnr.CouponStatus, want string) {
		t.Helper()
		before := fromCarrier.count("1J")
		res, err := carrier.ChangeCoupons(ctx, "BAC001", out117, []CouponChange{{adam.Compact(), s}}, CouponOptions{By: "dcs"})
		if err != nil || res.Told != 1 {
			t.Fatalf("BA's change to %s: %+v %v, want the issuer told once", s, res, err)
		}
		msgs := fromCarrier.msgs["1J"][before:]
		if len(msgs) != 1 {
			t.Fatalf("BA sent 1J %d messages, want 1", len(msgs))
		}
		if _, err := issuer.Ingest(ctx, "net", msgs[0]); err != nil {
			t.Fatal(err)
		}
		if got := coupons(t, issuer, "ISS001"); got != want {
			t.Errorf("after BA's %s the issuer's coupons are %q, want %q", s, got, want)
		}
		res2 := lastTKCRES(t, fromIssuer, "net")
		if res2 == nil || res2.Refusal != "" || len(res2.Coupons) != 1 {
			t.Fatalf("the issuer's answer: %+v, want an acceptance of 1 coupon", res2)
		}
		raw := fromIssuer.msgs["net"][len(fromIssuer.msgs["net"])-1]
		if ic, _ := edifact.Parse(raw, edifact.ParseOptions{}); ic.Recipient().ID != "BA" {
			t.Errorf("the issuer's answer is addressed to %q, want BA", ic.Recipient().ID)
		}
		// The answer reaches BA, and is no divergence.
		if _, err := carrier.Ingest(ctx, "1J", raw); err != nil {
			t.Fatal(err)
		}
	}
	carry(pnr.CouponCheckedIn, "AO OO")
	carry(pnr.CouponFlown, "FO OO")
	if got := coupons(t, carrier, "BAC001"); got != "FO OO" {
		t.Errorf("BA's coupons are %q, want FO OO", got)
	}
	if items, _ := carrier.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence}); len(items) != 0 {
		t.Errorf("BA has the divergences %+v, want none", items)
	}
	// A network's link does not let a carrier move another's coupon: a
	// message from AA for BA's segment is refused.
	if _, err := issuer.Ingest(ctx, "net", tkcreq(t, beth, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	if res := lastTKCRES(t, fromIssuer, "net"); res == nil || !containsFold(res.Refusal, "AA does not operate") {
		t.Errorf("AA's change to BA's coupon: %+v, want a refusal", res)
	}
	if got := coupons(t, issuer, "ISS001"); got != "FO OO" {
		t.Errorf("the issuer's coupons are %q, want FO OO", got)
	}
}

// A teletype advice of a document, an SSR TKNE, leaves the party that
// advised it on the document: the carrier of the link, and on a network's
// link the carrier of the address that the message is from. A document
// that this node issued has no adviser.
func TestATeletypeAdviceRecordsWhoAdvised(t *testing.T) {
	for _, c := range []struct{ link, origin, want string }{
		{"AA", "DFWRMAA", "AA"}, {"typeb-net", "DFWRMAA", "AA"},
		// The carrier of a link is the party, whatever address the
		// message is from.
		{"AA", "DFWRMZZ", "AA"},
		// A message from this node's own carrier advises nothing.
		{"typeb-net", "LHRKKBA", ""},
	} {
		link := c.link
		gw, _ := liftNode(t)
		gw.AddPeer(&Peer{Name: "typeb-net", Format: store.FormatTypeB, TTYAddress: "XCHDD1X"})
		ctx := context.Background()
		ownTrip(t, gw, "TKN001", "")
		rec, _ := gw.Store.GetPNR(ctx, "TKN001")
		// BETH has this node's own document, and ADAM has none yet.
		rec.Tickets = rec.Tickets[1:]
		rec.Locators = []pnr.ExternalLocator{{Owner: "AA", Value: "AAREC1"}}
		if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
			t.Fatal(err)
		}
		theirs := *rec
		theirs.RecordLocator, theirs.Origin.Party = "AAREC1", "AA"
		theirs.Locators = []pnr.ExternalLocator{{Owner: "BA", Value: "TKN001"}}
		theirs.Passengers = theirs.Passengers[:1]
		tk := pnr.Ticket{Number: pnr.TicketNumber{AirlineCode: "001", Serial: "2000000001"}, PaxRef: 1,
			Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponOpen}}}
		text := airimp.BuildTicketAdvice(&theirs, "BA", tk)
		msg := &typeb.Message{Priority: "QU", Destinations: []typeb.Address{mustAddress("LHRRMBA")}, Origin: mustAddress(c.origin),
			OriginTime: typeb.OriginTime{Present: true, Day: 1, Hour: 12}, Text: text}
		raw, err := msg.Encode(typeb.EncodeOptions{Charset: typeb.CharsetITA2, CRLF: true})
		if err != nil {
			t.Fatal(err)
		}
		res, err := gw.Ingest(ctx, link, raw)
		if err != nil || res.Status != store.StatusApplied {
			t.Fatalf("over %s: %+v %v\n%s", link, res, err, text)
		}
		after, _ := gw.Store.GetPNR(ctx, "TKN001")
		if len(after.Tickets) != 2 || after.Tickets[1].AdvisedBy != c.want || after.Tickets[1].Number.Compact() != "0012000000001" || after.Tickets[1].PaxRef != 1 {
			t.Fatalf("over %s from %s the record has %+v, want 001-2000000001 of ADAM advised by %q", link, c.origin, after.Tickets, c.want)
		}
		if after.Tickets[0].AdvisedBy != "" {
			t.Errorf("over %s the node's own document has the adviser %q, want none", link, after.Tickets[0].AdvisedBy)
		}
	}
	// Issued here: no adviser.
	gw, _ := cancelNode(t)
	interlineRecord(t, gw, "TKN002")
	issued, err := gw.IssueTickets(context.Background(), "TKN002", IssueOptions{AirlineCode: "125", IssuedBy: "adam"})
	if err != nil || issued.Tickets[0].AdvisedBy != "" {
		t.Errorf("a document that this node issued has the adviser %q: %v", issued.Tickets[0].AdvisedBy, err)
	}
}

// The status that each place in a departure gives the coupon.
func TestTheStatusThatAPlaceInADepartureGivesTheCoupon(t *testing.T) {
	for _, c := range []struct {
		s        dcs.Status
		departed bool
		want     pnr.CouponStatus
	}{
		{dcs.StatusListed, false, pnr.CouponOpen},
		{dcs.StatusAccepted, false, pnr.CouponCheckedIn},
		{dcs.StatusBoarded, false, pnr.CouponLifted},
		{dcs.StatusBoarded, true, pnr.CouponFlown},
		{dcs.StatusAccepted, true, pnr.CouponCheckedIn},
		{dcs.StatusStandby, false, pnr.CouponOpen},
		{dcs.StatusNoShow, true, pnr.CouponOpen},
		{dcs.StatusOffloaded, true, pnr.CouponOpen},
		{dcs.StatusDenied, true, pnr.CouponOpen},
		{dcs.StatusDeleted, false, pnr.CouponOpen},
	} {
		if got := CouponStatusFor(c.s, c.departed); got != c.want {
			t.Errorf("a passenger who is %s, departed %v: %s, want %s", c.s, c.departed, got, c.want)
		}
	}
}

// Departure control's passengers of a flight, as its operations return
// them. 2 bookings are on BA0117: CPN011 with ADAM and BETH, and CPN012
// with the same 2 names and the tickets 125-1000000003 and 125-1000000004.
// A go-show has no booking, and a passenger of a booking that is gone has
// one that the store does not have.
//
// At the door ADAM of CPN011 is on board and BETH was offloaded after the
// gate. Both of CPN012 are on board. 2 records are read and written, 1
// write each, and 4 coupons change. 4 passengers are counted as
// unticketed: the go-show, a passenger with no place in the list, a
// no-show with no ticket number, and a passenger with a ticket and no
// booking. 2 are counted as gone: the booking that the store does not
// have, and a booking of another flight.
func TestTheCouponsOfADeparturesPassengers(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN011", "")
	ownTrip(t, gw, "CPN012", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN012")
	rec.Tickets[0].Number, rec.Tickets[1].Number = doc("1000000003"), doc("1000000004")
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	// CPN020 is a booking of AA0050 and BA0117 on the day after.
	other := interlineRecord(t, gw, "CPN020")
	other.Segments[1].WireDate = "17DEC"
	if err := gw.Store.UpdatePNR(ctx, other, other.Version, nil); err != nil {
		t.Fatal(err)
	}
	pax := func(locator, ticket string, s dcs.Status) *dcs.Passenger {
		return &dcs.Passenger{Surname: "FLETCHER", Locator: locator, Ticket: ticket, Status: s}
	}
	gate := []*dcs.Passenger{
		pax("CPN011", "125-1000000001C1", dcs.StatusBoarded), pax("CPN011", "125-1000000002C1", dcs.StatusBoarded),
		pax("CPN012", "125-1000000003C1", dcs.StatusBoarded), pax("CPN012", "125-1000000004C1", dcs.StatusAccepted),
	}
	sum, err := gw.AirportCoupons(ctx, out117, false, gate, CouponOptions{By: "dcs"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (CouponSummary{Records: 2, Written: 2, Changed: 4}); sum != want {
		t.Errorf("at the gate: %+v, want %+v", sum, want)
	}
	if a, b := coupons(t, gw, "CPN011"), coupons(t, gw, "CPN012"); a != "LO LO" || b != "LO CO" {
		t.Errorf("at the gate the coupons are %q and %q, want LO LO and LO CO", a, b)
	}
	v1, v2 := version(t, gw, "CPN011"), version(t, gw, "CPN012")
	door := []*dcs.Passenger{
		pax("CPN011", "125-1000000001C1", dcs.StatusBoarded), pax("CPN012", "125-1000000003C1", dcs.StatusBoarded),
		pax("CPN011", "125-1000000002C1", dcs.StatusOffloaded), pax("CPN012", "125-1000000004C1", dcs.StatusBoarded),
		pax("", "", dcs.StatusBoarded), pax("GONE01", "125-1000000007C1", dcs.StatusBoarded), nil,
		pax("CPN011", "", dcs.StatusNoShow), pax("", "125-1000000008C1", dcs.StatusBoarded),
		pax("CPN020", "125-1000000003C1", dcs.StatusBoarded),
	}
	sum, err = gw.AirportCoupons(ctx, out117, true, door, CouponOptions{By: "dcs"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (CouponSummary{Records: 2, Written: 2, Changed: 4, Unticketed: 4, Gone: 2}); sum != want {
		t.Errorf("at the door: %+v, want %+v", sum, want)
	}
	if a, b := coupons(t, gw, "CPN011"), coupons(t, gw, "CPN012"); a != "FO OO" || b != "FO FO" {
		t.Errorf("at the door the coupons are %q and %q, want FO OO and FO FO", a, b)
	}
	if a, b := version(t, gw, "CPN011"), version(t, gw, "CPN012"); a != v1+1 || b != v2+1 {
		t.Errorf("the door wrote the records %d and %d times, want 1 each", a-v1, b-v2)
	}
	// The same passengers again: each record is read, nothing is written,
	// and the offloaded passenger's open coupon is no refusal. A late
	// list that has ADAM as offloaded is refused, and counted.
	sum, err = gw.AirportCoupons(ctx, out117, true, door[:4], CouponOptions{By: "dcs"})
	if want := (CouponSummary{Records: 2}); err != nil || sum != want {
		t.Errorf("the door again: %+v %v, want %+v", sum, err, want)
	}
	sum, err = gw.AirportCoupons(ctx, out117, true, []*dcs.Passenger{pax("CPN011", "125-1000000001C1", dcs.StatusOffloaded)}, CouponOptions{})
	if want := (CouponSummary{Records: 1, Refused: 1}); err != nil || sum != want {
		t.Errorf("a late list: %+v %v, want %+v", sum, err, want)
	}
	// A store that fails is an error, and the other records are done.
	gw.Store = &failingStore{Store: gw.Store, fail: "CPN011"}
	ownTrip(t, gw, "CPN013", "")
	sum, err = gw.AirportCoupons(ctx, out117, false, []*dcs.Passenger{
		pax("CPN011", "125-1000000002C1", dcs.StatusAccepted), pax("CPN013", "125-1000000001C1", dcs.StatusAccepted)}, CouponOptions{})
	if err == nil || sum.Records != 1 || sum.Changed != 1 || coupons(t, gw, "CPN013") != "CO OO" {
		t.Errorf("with a store that fails for 1 record: %+v %v, want the error and the other record done", sum, err)
	}
}

// failingStore refuses each write of 1 record.
type failingStore struct {
	store.Store
	fail string
}

func (s *failingStore) UpdatePNR(ctx context.Context, p *pnr.PNR, expected int64, events []store.Event) error {
	if p.RecordLocator == s.fail {
		return errors.New("the disk is full")
	}
	return s.Store.UpdatePNR(ctx, p, expected, events)
}

// A refund and an exchange leave a coupon that is not open. ADAM flew
// BA0117 and his coupon 1 is flown. BETH is checked in for it.
//
// A refund that names no segment takes the 2 open coupons of the second
// flight, and no other: "FR CR". The settlement then has a refund of 2
// coupons of 4.
func TestARefundLeavesACouponThatIsNotOpen(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN014", "")
	if _, err := gw.ChangeCoupons(ctx, "CPN014", out117, []CouponChange{{"1251000000001", pnr.CouponFlown}, {"1251000000002", pnr.CouponCheckedIn}}, CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Refund(ctx, "CPN014", RefundOptions{By: "adam", Reason: "plans changed"}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN014"); got != "FR CR" {
		t.Errorf("after the refund the coupons are %q, want FR CR", got)
	}
	// BETH is offloaded: her coupon is open again, and a second refund
	// takes it. ADAM's flown coupon stays.
	if _, err := gw.ChangeCoupons(ctx, "CPN014", out117, []CouponChange{{"1251000000002", pnr.CouponOpen}}, CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Refund(ctx, "CPN014", RefundOptions{By: "adam"}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN014"); got != "FR RR" {
		t.Errorf("after the second refund the coupons are %q, want FR RR", got)
	}
	if _, err := gw.Refund(ctx, "CPN014", RefundOptions{By: "adam"}); !errors.Is(err, ErrNothingToRefund) {
		t.Errorf("a third refund: %v", err)
	}
}

// A value coupon that is associated with a flight coupon is lifted with
// it on this path, as on the other. ADAM has an EMD-A for a bag, with its
// coupon associated with coupon 1 of his ticket. When coupon 1 is flown,
// the value coupon is flown: "FO OO F". Checked in, it was not: an
// association is lifted at a final status.
//
// An EMD is not the document that the passenger flies on: departure
// control that names the EMD's number changes nothing.
func TestAValueCouponIsLiftedWithItsFlightCouponAtTheAirport(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN016", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN016")
	rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc("8000000001"), Type: pnr.DocEMDA, RFIC: "C", PaxRef: 1,
		Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen, RFISC: "0CC",
			Association: pnr.Association{Document: doc("1000000001"), Coupon: 1}}}})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err := gw.ChangeCoupons(ctx, "CPN016", out117, []CouponChange{{"1258000000001", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "125-8000000001 has no coupon for") {
		t.Errorf("departure control named the EMD: %+v, want a refusal", o)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN016", out117, []CouponChange{{"1251000000001", pnr.CouponCheckedIn}}, CouponOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN016"); got != "CO OO O" {
		t.Errorf("checked in, the coupons are %q, want CO OO O", got)
	}
	if _, err := gw.ChangeCoupons(ctx, "CPN016", out117, []CouponChange{{"1251000000001", pnr.CouponFlown}}, CouponOptions{By: "dcs"}); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN016"); got != "FO OO F" {
		t.Errorf("flown, the coupons are %q, want FO OO F: the bag's coupon is lifted with the flight's", got)
	}
}

// A passenger who was moved 2 times has the coupon 2 reissues on. ADAM's
// ticket 125-1000000001 is for BA0117 and BA0178. BA0178 is replaced by a
// flight that is replaced in its turn by BA0180 on 21 December, segment 4.
// The first reissue, 125-1000000021, has no coupon for BA0180. The second,
// 125-1000000022, has. Departure control has the first number of all, and
// the coupon that it checks in is the last document's.
func TestTheCouponIsFoundTwoReissuesOn(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN017", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN017")
	first := rec.Tickets[0].Number
	second := doc("1000000021")
	rec.Tickets[0].Coupons[1].Status = pnr.CouponExchanged
	rec.Segments[1].Status = "XX"
	rec.Segments = append(rec.Segments,
		pnr.Segment{Ref: 3, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0176", Board: "JFK", Off: "LHR", Status: "XX", Seats: 2, WireDate: "20DEC"},
		pnr.Segment{Ref: 4, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0180", Board: "JFK", Off: "LHR", Status: "HK", Seats: 2, WireDate: "21DEC"})
	rec.Tickets = append(rec.Tickets,
		pnr.Ticket{Number: second, PaxRef: 1, ExchangedFrom: &first, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 3, Status: pnr.CouponExchanged}}},
		pnr.Ticket{Number: doc("1000000022"), PaxRef: 1, ExchangedFrom: &second, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 4, Status: pnr.CouponOpen}}})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err := gw.ChangeCoupons(ctx, "CPN017", dcs.Key{Flight: "BA0180", Date: "21DEC", Board: "JFK"},
		[]CouponChange{{"125-1000000001C2", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; !o.Changed || o.Document != doc("1000000022") {
		t.Errorf("the coupon for BA0180: %+v, want the coupon of 125-1000000022", o)
	}
	if got := coupons(t, gw, "CPN017"); got != "OE OO E C" {
		t.Errorf("the coupons are %q, want OE OO E C", got)
	}
}

// The carrier that flies a segment is the operating carrier when the
// segment names one. BA sells BA5117 and AA flies it. BA's departure
// control does not change its coupon. On the other path AA does, and a
// message down AA's own link that claims to be from BA is AA's: it does
// not change the coupon of BA's own flight.
func TestTheCarrierOfASegmentIsItsOperatingCarrier(t *testing.T) {
	gw, _ := liftNode(t)
	gw.AddPeer(&Peer{Name: "AAE", Carrier: "AA", Format: store.FormatEDIFACT, TTYAddress: "DFWRMAA"})
	ctx := context.Background()
	ownTrip(t, gw, "CPN018", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN018")
	rec.Segments[0].FlightNum, rec.Segments[0].OperatingCarrier = "5117", "AA"
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	res, err := gw.ChangeCoupons(ctx, "CPN018", dcs.Key{Flight: "BA5117", Date: "16DEC", Board: "LHR"}, []CouponChange{{"1251000000001", pnr.CouponCheckedIn}}, CouponOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; o.Changed || !strings.Contains(o.Refusal, "BA does not operate the segment coupon 1 covers") {
		t.Errorf("BA's departure control and the coupon of a flight that AA flies: %+v", o)
	}
	if _, err := gw.Ingest(ctx, "AAE", tkcreq(t, doc("1000000001"), "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Ingest(ctx, "AAE", tkcreq(t, doc("1000000002"), "BA", 2, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "CPN018"); got != "FO OO" {
		t.Errorf("the coupons are %q, want FO OO: AA flew ADAM on its flight, and did not fly BETH on BA's", got)
	}
}

// The traveller of an advised document is found by the surname and by the
// given name with its title.
func TestTheTravellerOfAnAdvisedDocument(t *testing.T) {
	rec := &pnr.PNR{Passengers: []pnr.Passenger{
		{Ref: 1, Surname: "SMITH", Given: "ADAM", Title: "MR"}, {Ref: 2, Surname: "JONES", Given: "ADAM", Title: "MR"}, {Ref: 3, Surname: "JONES", Given: "BETH"}}}
	for _, c := range []struct {
		surname, given string
		ref            int
		ok             bool
	}{{"JONES", "ADAMMR", 2, true}, {"jones", "beth", 3, true}, {"SMITH", "BETH", 0, false}, {"", "", 0, false}} {
		if ref, ok := travellerOf(rec, &padis.TicketControl{Surname: c.surname, Given: c.given}); ref != c.ref || ok != c.ok {
			t.Errorf("%s/%s is passenger %d (%v), want %d (%v)", c.surname, c.given, ref, ok, c.ref, c.ok)
		}
	}
}

// An exchange of a long trip makes 2 documents in exchange for 1. ADAM's
// 125-1000000001 was exchanged for 125-1000000031, with the coupon for
// BA0117, and 125-1000000032, with the coupon for BA0178. Departure
// control has the old number for both flights, and each flight's coupon
// is on its own document.
func TestTheCouponIsOnTheReissueThatHasIt(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN019", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN019")
	old := rec.Tickets[0].Number
	rec.Tickets[0].Coupons[0].Status, rec.Tickets[0].Coupons[1].Status = pnr.CouponExchanged, pnr.CouponExchanged
	rec.Tickets = append(rec.Tickets,
		pnr.Ticket{Number: doc("1000000031"), PaxRef: 1, ExchangedFrom: &old, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}}},
		pnr.Ticket{Number: doc("1000000032"), PaxRef: 1, ExchangedFrom: &old, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 2, Status: pnr.CouponOpen}}})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	for _, flight := range []dcs.Key{out117, back178} {
		if _, err := gw.ChangeCoupons(ctx, "CPN019", flight, []CouponChange{{"1251000000001", pnr.CouponCheckedIn}}, CouponOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := coupons(t, gw, "CPN019"); got != "EE OO C C" {
		t.Errorf("the coupons are %q, want EE OO C C", got)
	}
}

// A display reads the coupon that a document has for a flight. ADAM's
// ticket was reissued for the second flight: his coupon for BA0117 is
// coupon 1 of the old document, checked in, and his coupon for BA0178 is
// coupon 1 of 125-1000000041, open. A number that is no ticket number, a
// document that the record does not have and a flight that the record is
// not on have no coupon.
func TestTheCouponThatADocumentHasForAFlight(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	ownTrip(t, gw, "CPN021", "")
	rec, _ := gw.Store.GetPNR(ctx, "CPN021")
	old := rec.Tickets[0].Number
	rec.Tickets[0].Coupons[0].Status, rec.Tickets[0].Coupons[1].Status = pnr.CouponCheckedIn, pnr.CouponExchanged
	rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: doc("1000000041"), PaxRef: 1, ExchangedFrom: &old,
		Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 2, Status: pnr.CouponOpen}}})
	for _, c := range []struct {
		flight   dcs.Key
		document string
		number   pnr.TicketNumber
		coupon   int
		status   pnr.CouponStatus
		ok       bool
	}{
		{out117, "125-1000000001C1", doc("1000000001"), 1, pnr.CouponCheckedIn, true},
		{back178, "125-1000000001C1", doc("1000000041"), 1, pnr.CouponOpen, true},
		{out117, "NOTADOCUMENT", pnr.TicketNumber{}, 0, "", false},
		{out117, "1259999999999", pnr.TicketNumber{}, 0, "", false},
		{dcs.Key{Flight: "BA0999", Date: "16DEC"}, "1251000000001", pnr.TicketNumber{}, 0, "", false},
	} {
		number, coupon, ok := CouponOf(rec, c.flight, c.document)
		if number != c.number || coupon.Number != c.coupon || coupon.Status != c.status || ok != c.ok {
			t.Errorf("the coupon of %s for %s is coupon %d of %s at %q (%v), want coupon %d of %s at %q (%v)",
				c.document, c.flight, coupon.Number, number, coupon.Status, ok, c.coupon, c.number, c.status, c.ok)
		}
	}
	// The coupon is a copy: a display that changes it changes no record.
	_, coupon, _ := CouponOf(rec, out117, "1251000000001")
	coupon.Status = pnr.CouponFlown
	if rec.Tickets[0].Coupons[0].Status != pnr.CouponCheckedIn {
		t.Error("a change to the coupon that CouponOf gave changed the record")
	}
}
