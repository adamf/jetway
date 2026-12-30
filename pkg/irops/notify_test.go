package irops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/pnr"
)

type told struct{ notices []notify.Notice }

func (k *told) Deliver(_ context.Context, n notify.Notice) error {
	k.notices = append(k.notices, n)
	return nil
}

// namesOf is the passengers of a notice, with a plus sign between them.
func namesOf(n notify.Notice) string {
	var names []string
	for _, p := range n.Passengers {
		names = append(names, p.Name)
	}
	return strings.Join(names, "+")
}

func (k *told) lines() string {
	var out []string
	for _, n := range k.notices {
		out = append(out, string(n.Kind)+" "+namesOf(n)+" "+string(n.Channel)+" "+n.To)
	}
	return strings.Join(out, "\n")
}

// An airline cancels its own flight and tells its passengers what became
// of them. BA0117 has 2 bookings in the airline's book. The first is of
// ADA and BEA: ADA gave an e-mail address, and BEA gave nothing. The
// second is of CY, who gave a phone number. BA0175 at 13:00 has 2 seats,
// and there is no other flight.
//
//   - The first booking takes the 2 seats. ADA is told of the new flight,
//     and BEA is recorded as not reached, with no contact.
//   - CY has no seat. CY is told of the cancellation, with the airline's
//     reason.
//
// A second pass finds no seat for CY again. CY was told, and is not told
// a second time.
func TestTheAirlineTellsThePassengersWhatBecameOfThem(t *testing.T) {
	ctx := context.Background()
	gw, q, _ := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 2})
	day := depart(t, soon)
	seg := gateway.BookingSegment{Carrier: "BA", FlightNum: "0117", Class: "Y", Date: soon, Board: "LHR", Off: "JFK", DepartTime: "0900", ArriveTime: "1200"}
	first, err := gw.Book(ctx, &gateway.BookingRequest{Agent: "web", Channel: "direct", Segments: []gateway.BookingSegment{seg},
		Passengers: []gateway.BookingPassenger{{Surname: "FIRST", Given: "ADA", Title: "MS", Email: "ada@example.com"}, {Surname: "FIRST", Given: "BEA", Title: "MS"}}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	second, err := gw.Book(ctx, &gateway.BookingRequest{Agent: "web", Channel: "direct", Segments: []gateway.BookingSegment{seg},
		Passengers: []gateway.BookingPassenger{{Surname: "SECOND", Given: "CY", Title: "MR", Mobile: "+1 202 555 0143"}}})
	if err != nil {
		t.Fatal(err)
	}
	sink := &told{}
	n := &notify.Notifier{Sink: sink}
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(), Notify: n,
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			return []Routing{{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300", ArriveTime: "1600"}}}}, nil
		})}
	flight := FlightRef{Carrier: "BA", FlightNum: "0117", Date: day, Board: "LHR"}
	out, err := e.Reaccommodate(ctx, flight, "aircraft unserviceable")
	if err != nil || len(out) != 2 || out[0].Left != "" || out[1].Left == "" {
		t.Fatalf("the pass: %+v (%v)\nwant the first booking moved and the second left", out, err)
	}
	if got, want := sink.lines(), "moved FIRST/ADA MS email ada@example.com\ncancelled SECOND/CY MR sms +12025550143"; got != want {
		t.Fatalf("the passengers were told:\n%s\nwant:\n%s", got, want)
	}
	loc1, loc2 := first.PNR.RecordLocator, second.PNR.RecordLocator
	moved, cancelled := sink.notices[0], sink.notices[1]
	if moved.Locator != loc1 || moved.Text != "You no longer fly on BA117 "+soon+" LHR-JFK. You now fly on BA175 "+soon+" LHR-JFK, which leaves at 13:00. Booking "+loc1+", for FIRST/ADA MS." ||
		len(moved.Now) != 1 || moved.Now[0].Number != "0175" || moved.Now[0].Departs != "1300" || moved.Flight.Departs != "0900" {
		t.Errorf("ADA's notice: %+v", moved)
	}
	if cancelled.Locator != loc2 || cancelled.Text != "BA117 "+soon+" LHR-JFK is cancelled. Reason: aircraft unserviceable. We will tell you when you have another flight. Booking "+loc2+", for SECOND/CY MR." {
		t.Errorf("CY's notice: %+v", cancelled)
	}
	if list := n.Unreached(); len(list) != 1 || list[0].Passenger != "FIRST/BEA MS" || list[0].Why != notify.NoContact || list[0].Kind != notify.Moved {
		t.Errorf("not reached: %+v\nwant BEA, with no contact, for the move", list)
	}
	sink.notices = nil
	if out, err = e.Reaccommodate(ctx, flight, "aircraft unserviceable"); err != nil || len(out) != 1 || out[0].Left == "" {
		t.Fatalf("the second pass: %+v (%v)", out, err)
	}
	if len(sink.notices) != 0 {
		t.Errorf("CY was told a second time: %s", sink.lines())
	}
	// With no reason from the caller the passenger is told none: the
	// engine's own words for its queue are not the passenger's.
	sink.notices = nil
	n.Reset()
	if _, err = e.Reaccommodate(ctx, flight, ""); err != nil {
		t.Fatal(err)
	}
	if len(sink.notices) != 1 || sink.notices[0].Reason != "" || strings.Contains(sink.notices[0].Text, "Reason") {
		t.Errorf("with no reason given: %+v", sink.notices)
	}
	// An engine with no notifier moves the passengers and tells nobody.
	e.Notify = nil
	if _, err = e.Reaccommodate(ctx, flight, ""); err != nil {
		t.Fatal(err)
	}
}

// A distribution system hears of a cancellation and its engine moves the
// passenger over the same city pair. The passenger is told twice: of the
// cancellation when the schedule message comes, and of the new flight when
// the engine has it.
func TestADistributionSystemTellsThePassengerOfTheNewFlight(t *testing.T) {
	ctx := context.Background()
	gw, _, q := gds(t)
	day := depart(t, soon)
	for _, e := range []avail.Entry{
		{Key: avail.NewKey("BA", "0117", day, "LHR", "JFK", "Y"), Status: avail.Open, Seats: 9, SeatsKnown: true, Source: avail.SourceAVS},
		{Key: avail.NewKey("BA", "0179", day, "LHR", "JFK", "Y"), Status: avail.Open, Seats: 9, SeatsKnown: true, Source: avail.SourceAVS},
	} {
		gw.Avail.Put(e)
	}
	res, err := gw.Book(ctx, &gateway.BookingRequest{
		Passengers: []gateway.BookingPassenger{{Surname: "STRANDED", Given: "ANN", Title: "MS", Email: "ann@example.org"}},
		Segments:   []gateway.BookingSegment{{Carrier: "BA", FlightNum: "0117", Class: "Y", Date: soon, Board: "LHR", Off: "JFK", Seats: 1, DepartTime: "0900"}},
		Agent:      "test", Channel: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	sink := &told{}
	n := &notify.Notifier{Sink: sink}
	gw.Notify = n
	if _, err := gw.Ingest(ctx, "BA", []byte("QU LONRM1G\n.LHRRMBA 161200\nASM\nUTC\nCNL\nBA0117/"+soon+"\nLHR JFK\n")); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "irops", Log: quiet(), Notify: n,
		Schedule: ScheduleFunc(func(ctx context.Context, dead pnr.Segment) ([]Candidate, error) {
			return []Candidate{{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800"}}, nil
		})}
	if moved, err := e.Work(ctx); err != nil || moved != 1 {
		t.Fatalf("the engine moved %d bookings (%v), want 1", moved, err)
	}
	if got, want := sink.lines(), "cancelled STRANDED/ANN MS email ann@example.org\nmoved STRANDED/ANN MS email ann@example.org"; got != want {
		t.Fatalf("the passenger was told:\n%s\nwant:\n%s", got, want)
	}
	if got, want := sink.notices[1].Text, "You no longer fly on BA117 "+soon+" LHR-JFK. You now fly on BA179 "+soon+" LHR-JFK, which leaves at 18:00. Booking "+res.PNR.RecordLocator+", for STRANDED/ANN MS."; got != want {
		t.Errorf("the notice of the new flight: %q\nwant %q", got, want)
	}
}
