package irops

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/inventory"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/queue"
	"github.com/adamf/jetway/pkg/store"
)

// airline is an airline's own reservation system: a node with the
// carrier's identity, a seat inventory with the seats given for each
// flight number in 1 cabin, and a queue manager on its own store.
func airline(t *testing.T, code, tty string, seats map[string]int) (*gateway.Gateway, *queue.Manager, *inventory.Inventory) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: code, TTYAddress: tty, Name: code + "-res"}, st, gateway.NewBus(64), log, []byte(code))
	inv := inventory.New(code, func(carrier, flight, date, board string) (map[string]int, bool) {
		n, ok := seats[flight]
		if !ok {
			return nil, false
		}
		return map[string]int{"Y": n}, true
	})
	gw.Responder = inv
	return gw, &queue.Manager{Store: st, Log: log}, inv
}

type leg struct {
	carrier, flight, class, board, off, dep, arr string
}

// book sells a party an itinerary on the airline's own node, on 16DEC.
func book(t *testing.T, gw *gateway.Gateway, surname string, seats int, legs ...leg) string {
	t.Helper()
	req := &gateway.BookingRequest{Agent: "web", Channel: "direct"}
	for i := 0; i < seats; i++ {
		req.Passengers = append(req.Passengers, gateway.BookingPassenger{Surname: surname, Given: string(rune('A' + i)), Title: "MS"})
	}
	for _, l := range legs {
		req.Segments = append(req.Segments, gateway.BookingSegment{Carrier: l.carrier, FlightNum: l.flight, Class: l.class, Date: "16DEC",
			Board: l.board, Off: l.off, Seats: seats, DepartTime: l.dep, ArriveTime: l.arr})
	}
	res, err := gw.Book(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.PNR.Segments {
		if s.Status != "HK" {
			t.Fatalf("%s is not held: %s", surname, s.Describe())
		}
	}
	return res.PNR.RecordLocator
}

// sold is the seats an inventory counts as sold on a flight number.
func sold(inv *inventory.Inventory, flight string) int {
	n := 0
	for _, p := range inv.Snapshot() {
		if strings.HasSuffix(p.Flight, strings.TrimLeft(flight, "0")) {
			n += p.Sold
		}
	}
	return n
}

// live is the flights a record holds, by number, with each one's status.
func live(t *testing.T, st store.Store, locator string) map[string]string {
	t.Helper()
	rec, err := st.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, s := range rec.Segments {
		if s.Status != "XX" {
			out[s.FlightNum] = s.Status
		}
	}
	return out
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// An airline cancels its own flight. Until 23 December 2026 only a
// distribution system that heard the schedule message moved its bookings,
// and the bookings in the airline's own book stayed on the cancelled
// flight.
//
// BA0117 has 3 bookings in the airline's book, of 2, 1 and 2 passengers,
// made in that order. BA0175 has 3 seats and BA0179 has 9. The first 2
// bookings take the 3 seats of BA0175. The third is refused there and
// takes 2 seats of BA0179. BA0117 then counts no seat as sold.
func TestTheAirlineMovesTheBookingsInItsOwnBook(t *testing.T) {
	ctx := context.Background()
	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 3, "0179": 9})
	day := depart(t, "16DEC")
	dead := leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"}
	first := book(t, gw, "FIRST", 2, dead)
	time.Sleep(2 * time.Millisecond)
	second := book(t, gw, "SECOND", 1, dead)
	time.Sleep(2 * time.Millisecond)
	third := book(t, gw, "THIRD", 2, dead)
	if n := sold(inv, "0117"); n != 5 {
		t.Fatalf("BA0117 has %d seats sold before it is cancelled, want 5", n)
	}
	var moved []Outcome
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			if tr.Board != "LHR" || tr.Off != "JFK" || len(tr.Held) != 1 {
				t.Errorf("the trip of a booking with 1 leg is %s-%s with %d held", tr.Board, tr.Off, len(tr.Held))
			}
			return []Routing{
				{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300"}}},
				{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800"}}},
			}, nil
		}),
		OnRebooked: func(ctx context.Context, it *store.QueueItem, o Outcome) { moved = append(moved, o) }}
	out, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day, Board: "LHR"}, "aircraft unserviceable")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || len(moved) != 3 {
		t.Fatalf("%d outcomes and %d moved, want 3 and 3: %+v", len(out), len(moved), out)
	}
	for i, want := range []struct {
		locator, flight string
		seats, tried    int
	}{{first, "BA0175", 2, 1}, {second, "BA0175", 1, 1}, {third, "BA0179", 2, 2}} {
		o := out[i]
		if o.Locator != want.locator || !strings.Contains(o.To, want.flight) || o.Seats != want.seats || o.Tried != want.tried || o.Kind != "own flight" || o.Left != "" {
			t.Errorf("booking %d: %+v, want %s on %s, %d seats, routing %d", i+1, o, want.locator, want.flight, want.seats, want.tried)
		}
	}
	if a, b, c := sold(inv, "0117"), sold(inv, "0175"), sold(inv, "0179"); a != 0 || b != 3 || c != 2 {
		t.Errorf("seats sold: BA0117 %d, BA0175 %d, BA0179 %d, want 0, 3 and 2", a, b, c)
	}
	if got := live(t, gw.Store, third); len(got) != 1 || got["0179"] != "HK" {
		t.Errorf("the third booking holds %v, want BA0179 alone", got)
	}
	items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
	if len(items) != 0 {
		t.Errorf("%d items are still on the queue after every booking was moved", len(items))
	}
}

// A routing is held whole or not at all. The connection over Dublin has a
// seat on its first leg and none on its second. The passenger must not
// keep the seat to Dublin: the engine gives it back and takes the later
// direct flight.
func TestARoutingIsHeldWholeOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0830": 5, "0101": 1, "0179": 9})
	day := depart(t, "16DEC")
	book(t, gw, "EARLIER", 1, leg{"BA", "0101", "Y", "DUB", "JFK", "1500", "1800"})
	loc := book(t, gw, "STRANDED", 1, leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"})
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			return []Routing{
				{Kind: "connection", Legs: []Candidate{
					{Carrier: "BA", FlightNum: "0830", Board: "LHR", Off: "DUB", Depart: day, DepartTime: "1200", ArriveTime: "1320"},
					{Carrier: "BA", FlightNum: "0101", Board: "DUB", Off: "JFK", Depart: day, DepartTime: "1500", ArriveTime: "1800"}}},
				{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800"}}},
			}, nil
		})}
	out, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day}, "")
	if err != nil || len(out) != 1 {
		t.Fatalf("%+v, %v", out, err)
	}
	if o := out[0]; o.Kind != "own flight" || o.Tried != 2 || len(o.Legs) != 1 {
		t.Errorf("the passenger went %+v, want the direct flight as the second routing tried", o)
	}
	if got := live(t, gw.Store, loc); len(got) != 1 || got["0179"] != "HK" {
		t.Errorf("the passenger holds %v, want BA0179 alone", got)
	}
	// Dublin: the seat that was taken and given back. BA0101 keeps its 1
	// earlier passenger, and nobody is on its waitlist.
	if a, b, c := sold(inv, "0830"), sold(inv, "0101"), sold(inv, "0179"); a != 0 || b != 1 || c != 1 {
		t.Errorf("seats sold: BA0830 %d, BA0101 %d, BA0179 %d, want 0, 1 and 1", a, b, c)
	}
	for _, p := range inv.Snapshot() {
		if p.Waitlisted != 0 {
			t.Errorf("%s has %d on its waitlist", p.Flight, p.Waitlisted)
		}
	}
}

// A passenger who was to connect is moved for the rest of the trip. The
// record is London to New York at 0900 and New York to Boston at 1300.
// London to New York is cancelled.
//
// In the first case the next flight lands at 2100, after the Boston
// flight has gone. The routing has the 2230 to Boston, and the 1300 is
// cancelled with the dead leg: its seat is sold again. The Router first
// gives a routing that stops in New York. The engine does not take it:
// it would leave the party short of Boston with no flight onward.
//
// In the second case an earlier flight lands at 1200, and the routing
// names the 1300 that the record holds. The passenger keeps that seat as
// it is held, and it is not sold a second time.
func TestTheRestOfTheTripIsRerouted(t *testing.T) {
	ctx := context.Background()
	day := depart(t, "16DEC")
	trip := []leg{{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"}, {"BA", "1501", "Y", "JFK", "BOS", "1300", "1410"}}
	check := func(tr Trip) {
		if tr.Board != "LHR" || tr.Off != "BOS" || len(tr.Held) != 2 || tr.Dead.FlightNum != "0117" || tr.Seats != 2 {
			t.Errorf("the trip is %s-%s with %d held, dead %s, %d seats; want LHR-BOS, 2 held, BA0117, 2 seats", tr.Board, tr.Off, len(tr.Held), tr.Dead.FlightNum, tr.Seats)
		}
	}

	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0179": 9, "1501": 9, "1505": 9})
	loc := book(t, gw, "ONWARD", 2, trip...)
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			check(tr)
			return []Routing{
				{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800", ArriveTime: "2100"}}},
				{Kind: "connection", Legs: []Candidate{
					{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800", ArriveTime: "2100"},
					{Carrier: "BA", FlightNum: "1505", Board: "JFK", Off: "BOS", Depart: day, DepartTime: "2230", ArriveTime: "2340"}}}}, nil
		})}
	out, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day}, "")
	if err != nil || len(out) != 1 || out[0].Kept != 0 || len(out[0].Legs) != 2 || out[0].Tried != 1 || out[0].Kind != "connection" {
		t.Fatalf("%+v, %v", out, err)
	}
	if got := live(t, gw.Store, loc); len(got) != 2 || got["0179"] != "HK" || got["1505"] != "HK" {
		t.Errorf("the party holds %v, want BA0179 and BA1505", got)
	}
	if h, d := out[0].Held, out[0].Dropped; len(h) != 2 || h[0].FlightNum != "0179" || h[1].FlightNum != "1505" || h[1].Status != "HK" || len(d) != 1 || d[0].FlightNum != "1501" {
		t.Errorf("the outcome has held %+v and dropped %+v, want BA0179 and BA1505 held and BA1501 dropped", h, d)
	}
	if a, b, c, d := sold(inv, "0117"), sold(inv, "1501"), sold(inv, "0179"), sold(inv, "1505"); a != 0 || b != 0 || c != 2 || d != 2 {
		t.Errorf("seats sold: BA0117 %d, BA1501 %d, BA0179 %d, BA1505 %d, want 0, 0, 2 and 2", a, b, c, d)
	}

	gw, q, inv = airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0115": 9, "1501": 9})
	loc = book(t, gw, "ONWARD", 2, trip...)
	e = &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			check(tr)
			return []Routing{{Kind: "connection", Legs: []Candidate{
				{Carrier: "BA", FlightNum: "0115", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "0930", ArriveTime: "1200"},
				{Carrier: "BA", FlightNum: "1501", Board: "JFK", Off: "BOS", Depart: day, DepartTime: "1300", ArriveTime: "1410"}}}}, nil
		})}
	before, _ := gw.Store.GetPNR(ctx, loc)
	out, err = e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day}, "")
	if err != nil || len(out) != 1 || out[0].Kept != 1 || len(out[0].Legs) != 2 {
		t.Fatalf("%+v, %v", out, err)
	}
	after, _ := gw.Store.GetPNR(ctx, loc)
	if a, b := before.SegmentByRef(2), after.SegmentByRef(2); a == nil || b == nil || b.FlightNum != "1501" || b.Status != "HK" {
		t.Errorf("the segment to Boston was %+v and is %+v, want the same segment, held", a, b)
	}
	if got := live(t, gw.Store, loc); len(got) != 2 || got["0115"] != "HK" || got["1501"] != "HK" {
		t.Errorf("the party holds %v, want BA0115 and BA1501", got)
	}
	if h, d := out[0].Held, out[0].Dropped; len(h) != 2 || h[0].FlightNum != "0115" || h[1].FlightNum != "1501" || len(d) != 0 {
		t.Errorf("the outcome has held %+v and dropped %+v, want BA0115 and BA1501 held and nothing dropped", h, d)
	}
	if a, b, c := sold(inv, "0117"), sold(inv, "0115"), sold(inv, "1501"); a != 0 || b != 2 || c != 2 {
		t.Errorf("seats sold: BA0117 %d, BA0115 %d, BA1501 %d, want 0, 2 and 2", a, b, c)
	}
}

// What a cancellation breaks, worked from the record alone.
func TestTheTripThatACancellationBreaks(t *testing.T) {
	day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	seg := func(ref int, flight, board, off string, date time.Time, dep, arr string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: flight, Class: "Y", Board: board, Off: off,
			Depart: date, WireDate: pnr.FormatDate(date), DepartTime: dep, ArriveTime: arr, Status: "HK", Seats: 1}
	}
	at := func(h, m int) func() time.Time {
		return func() time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	}
	for _, c := range []struct {
		name       string
		segs       []pnr.Segment
		dead       int
		now        func() time.Time
		board, off string
		held       int
	}{
		// Out in the morning and home at night. The flight home boards
		// where the flight out lands, 8 hours later, and it is no
		// connection: it comes back to where the trip began.
		{"a day return", []pnr.Segment{seg(1, "0117", "LHR", "JFK", day, "0900", "1200"), seg(2, "0112", "JFK", "LHR", day, "2000", "0800")}, 1, at(6, 0), "LHR", "JFK", 1},
		// 2 days in New York is a stopover.
		{"a stopover", []pnr.Segment{seg(1, "0117", "LHR", "JFK", day, "0900", "1200"), seg(2, "1501", "JFK", "BOS", day.AddDate(0, 0, 2), "1300", "1410")}, 1, at(6, 0), "LHR", "JFK", 1},
		// 23 hours in New York is a connection, by the default of 24.
		{"a long connection", []pnr.Segment{seg(1, "0117", "LHR", "JFK", day, "0900", "1200"), seg(2, "1501", "JFK", "BOS", day.AddDate(0, 0, 1), "1100", "1210")}, 1, at(6, 0), "LHR", "BOS", 2},
		// The second leg is cancelled at 0700, before the first leaves at
		// 0800: the passenger is still at the start.
		{"the second leg, before the first leaves", []pnr.Segment{seg(1, "0300", "MAN", "LHR", day, "0800", "0900"), seg(2, "0117", "LHR", "JFK", day, "1000", "1300")}, 2, at(7, 0), "MAN", "JFK", 2},
		// The same at 0830: the passenger is in the air to London.
		{"the second leg, after the first has left", []pnr.Segment{seg(1, "0300", "MAN", "LHR", day, "0800", "0900"), seg(2, "0117", "LHR", "JFK", day, "1000", "1300")}, 2, at(8, 30), "LHR", "JFK", 1},
		// The middle of 3, with the first flown: from where the passenger
		// is to the end.
		{"the middle of 3", []pnr.Segment{seg(1, "0300", "MAN", "LHR", day, "0800", "0900"), seg(2, "0117", "LHR", "JFK", day, "1000", "1300"), seg(3, "1501", "JFK", "BOS", day, "1500", "1610")}, 2, at(9, 30), "LHR", "BOS", 2},
		// A leg that an earlier rebooking added is last on the record and
		// first to be flown.
		{"out of order on the record", []pnr.Segment{seg(1, "0117", "LHR", "JFK", day, "1000", "1300"), seg(2, "0300", "MAN", "LHR", day, "0800", "0900")}, 1, at(7, 0), "MAN", "JFK", 2},
	} {
		e := &Engine{Now: c.now}
		rec := &pnr.PNR{Segments: c.segs}
		tr, span := e.trip(rec, rec.SegmentByRef(c.dead))
		if tr.Board != c.board || tr.Off != c.off || len(tr.Held) != c.held || len(span) != c.held {
			t.Errorf("%s: the trip is %s-%s with %d held, want %s-%s with %d", c.name, tr.Board, tr.Off, len(tr.Held), c.board, c.off, c.held)
		}
	}
}

// Which passenger gets the last seat is the airline's rule, and a booking
// that nothing can carry stays for a person. BA0175 has 1 seat. The
// airline moves its business class passenger first, though the economy
// passenger booked earlier. The economy passenger stays on the cancelled
// flight with an item on the queue, and BA0117 counts that 1 seat. When
// the airline asks again with a partner allowed, the passenger goes on
// the partner's flight: the partner is asked over the link and answers
// from its own seats.
func TestTheLastSeatAndThePassengerLeftBehind(t *testing.T) {
	ctx := context.Background()
	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 1})
	aa, _, aaInv := airline(t, "AA", "JFKRMAA", map[string]int{"0101": 9})
	gw.AddPeer(&gateway.Peer{Name: "AA", Carrier: "AA", Format: store.FormatTypeB, TTYAddress: "JFKRMAA"})
	aa.AddPeer(&gateway.Peer{Name: "BA", Carrier: "BA", Format: store.FormatTypeB, TTYAddress: "LHRRMBA"})
	gw.Sender = gateway.SenderFunc(func(ctx context.Context, peer string, raw []byte) error {
		_, err := aa.Ingest(ctx, "BA", raw)
		return err
	})
	aa.Sender = gateway.SenderFunc(func(ctx context.Context, peer string, raw []byte) error {
		_, err := gw.Ingest(ctx, "AA", raw)
		return err
	})
	day := depart(t, "16DEC")
	economy := book(t, gw, "ECONOMY", 1, leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"})
	time.Sleep(2 * time.Millisecond)
	business := book(t, gw, "BUSINESS", 1, leg{"BA", "0117", "J", "LHR", "JFK", "0900", "1200"})
	partners := false
	var asked []string
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: 2 * time.Second, Log: quiet(),
		OnAsked: func(c Candidate, class, status string) {
			asked = append(asked, c.Carrier+c.FlightNum+" "+class+" "+status)
		},
		Before: func(a, b *pnr.PNR) bool { return a.Segments[0].Class == "J" && b.Segments[0].Class != "J" },
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			out := []Routing{{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300", Class: "Y"}}}}
			if partners {
				out = append(out, Routing{Kind: "partner", Legs: []Candidate{{Carrier: "AA", FlightNum: "0101", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1400"}}})
			}
			return out, nil
		})}
	f := FlightRef{Carrier: "BA", FlightNum: "0117", Date: day}
	out, err := e.Reaccommodate(ctx, f, "")
	if err != nil || len(out) != 2 {
		t.Fatalf("%+v, %v", out, err)
	}
	if out[0].Locator != business || out[0].Left != "" || out[0].Class != "Y" {
		t.Errorf("the first booking worked is %+v, want the business class passenger, moved in Y as the routing says", out[0])
	}
	if out[1].Locator != economy || out[1].Left == "" || out[1].Seats != 1 {
		t.Errorf("the second booking is %+v, want the economy passenger left behind", out[1])
	}
	if got := live(t, gw.Store, economy); len(got) != 1 || got["0117"] != "HK" {
		t.Errorf("the passenger left behind holds %v, want the cancelled flight still", got)
	}
	if a, b := sold(inv, "0117"), sold(inv, "0175"); a != 1 || b != 1 {
		t.Errorf("seats sold: BA0117 %d, BA0175 %d, want 1 and 1", a, b)
	}
	items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
	if len(items) != 1 || items[0].Locator != economy || !items[0].Pending() {
		t.Fatalf("the queue has %+v, want the 1 passenger left behind", items)
	}

	partners = true
	out, err = e.Reaccommodate(ctx, f, "")
	if err != nil || len(out) != 1 || out[0].Locator != economy || out[0].Kind != "partner" || out[0].Left != "" {
		t.Fatalf("asked again with a partner allowed: %+v, %v", out, err)
	}
	if got := live(t, gw.Store, economy); len(got) != 1 || got["0101"] != "HK" {
		t.Errorf("the passenger holds %v, want AA0101", got)
	}
	if a, b := sold(inv, "0117"), sold(aaInv, "0101"); a != 0 || b != 1 {
		t.Errorf("seats sold: BA0117 %d, AA0101 %d, want 0 and 1", a, b)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange}); len(items) != 0 {
		t.Errorf("%d items are still on the queue", len(items))
	}
	// Each leg asked for, with its answer: the seat, the full flight twice
	// (the cabin's 2 places on the waitlist go to the 2 requests), and
	// the partner.
	want := []string{"BA0175 Y HK", "BA0175 Y HL", "BA0175 Y HL", "AA0101 Y HK"}
	if strings.Join(asked, ", ") != strings.Join(want, ", ") {
		t.Errorf("the engine was told %v, want %v", asked, want)
	}
}

// A booking that another system holds is that system's to move. The
// record came from a distribution system over the link, which will hear
// the schedule message and work its own queue.
func TestTheAirlineLeavesAnotherSystemsBooking(t *testing.T) {
	ctx := context.Background()
	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 9})
	day := depart(t, "16DEC")
	own := book(t, gw, "OWN", 1, leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"})
	theirs := book(t, gw, "THEIRS", 1, leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"})
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Moves: func(rec *pnr.PNR) bool { return rec.RecordLocator != theirs },
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			return []Routing{{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300"}}}}, nil
		})}
	out, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day}, "")
	if err != nil || len(out) != 1 || out[0].Locator != own {
		t.Fatalf("%+v, %v", out, err)
	}
	if got := live(t, gw.Store, theirs); len(got) != 1 || got["0117"] != "HK" {
		t.Errorf("the other system's booking holds %v, want the cancelled flight", got)
	}
	if a, b := sold(inv, "0117"), sold(inv, "0175"); a != 1 || b != 1 {
		t.Errorf("seats sold: BA0117 %d, BA0175 %d, want 1 and 1", a, b)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange}); len(items) != 0 {
		t.Errorf("the airline queued %d items for a booking that is not its to move", len(items))
	}
}

// The new flights of an agent's booking are the agent's to accept. BA0117
// has 2 bookings of 1 passenger, and BA0175 has room for both. The engine
// is told that the first booking is an agent's. It moves both. The agent's
// booking holds BA0175 as TK, and has 1 task on the schedule-change queue
// for the agent. The other booking holds BA0175 as HK and has no task. The
// agent accepts: the segment is HK, and the task is worked.
func TestTheNewFlightsOfAnAgentsBookingAreTheAgentsToAccept(t *testing.T) {
	ctx := context.Background()
	gw, q, inv := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 9})
	gw.Queues = q
	day := depart(t, "16DEC")
	dead := leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"}
	agents := book(t, gw, "AGENTS", 1, dead)
	time.Sleep(2 * time.Millisecond)
	own := book(t, gw, "OWN", 1, dead)
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			return []Routing{{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300"}}}}, nil
		}),
		Advise: func(rec *pnr.PNR) bool { return rec.RecordLocator == agents }}
	if _, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day, Board: "LHR"}, "aircraft unserviceable"); err != nil {
		t.Fatal(err)
	}
	if got := live(t, gw.Store, agents); len(got) != 1 || got["0175"] != "TK" {
		t.Errorf("the agent's booking holds %v, want BA0175 as TK", got)
	}
	if got := live(t, gw.Store, own); len(got) != 1 || got["0175"] != "HK" {
		t.Errorf("the other booking holds %v, want BA0175 as HK", got)
	}
	if n := sold(inv, "0175"); n != 2 {
		t.Errorf("BA0175 has %d seats sold, want 2: TK is a seat that is held", n)
	}
	items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
	if len(items) != 1 || items[0].Locator != agents || items[0].Code != gateway.CodeScheduleMoved {
		t.Fatalf("the pending tasks are %+v, want 1 for the agent's booking with the code %s", items, gateway.CodeScheduleMoved)
	}
	if _, err := gw.AcceptSchedule(ctx, agents, gateway.AcceptOptions{By: "agent"}); err != nil {
		t.Fatal(err)
	}
	items, _ = gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
	if got := live(t, gw.Store, agents); got["0175"] != "HK" || len(items) != 0 {
		t.Errorf("after the acceptance the booking holds %v with %d tasks pending, want BA0175 as HK and none", got, len(items))
	}
}

// The first engine of this package, which reads flights over 1 city pair
// from a Schedule, leaves an agent's new flight for the agent too. The
// agent's booking is on the queue with the task of a cancellation. The
// engine moves it to BA0175, and the booking holds that flight as TK.
func TestTheFirstEngineLeavesAnAgentsNewFlightForTheAgent(t *testing.T) {
	ctx := context.Background()
	gw, q, _ := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 9})
	gw.Queues = q
	day := depart(t, "16DEC")
	agents := book(t, gw, "AGENTS", 1, leg{"BA", "0117", "Y", "LHR", "JFK", "0900", "1200"})
	rec, err := gw.Store.GetPNR(ctx, agents)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.PlaceForSegment(ctx, rec, &rec.Segments[0], store.QueueScheduleChange, "schedule_cnl", "BA0117 is cancelled", ""); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "irops", ReplyTimeout: time.Second, Log: quiet(), AskCarriers: true,
		Schedule: ScheduleFunc(func(ctx context.Context, dead pnr.Segment) ([]Candidate, error) {
			return []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300"}}, nil
		}),
		Advise: func(rec *pnr.PNR) bool { return true }}
	if n, err := e.Work(ctx); err != nil || n != 1 {
		t.Fatalf("the engine moved %d bookings (%v), want 1", n, err)
	}
	if got := live(t, gw.Store, agents); len(got) != 1 || got["0175"] != "TK" {
		t.Errorf("the agent's booking holds %v, want BA0175 as TK", got)
	}
}
