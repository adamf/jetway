package irops

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// held is the segments of a record that are not cancelled.
func held(t *testing.T, st store.Store, locator string) []pnr.Segment {
	t.Helper()
	rec, err := st.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	var out []pnr.Segment
	for _, s := range rec.Segments {
		if s.Status != "XX" {
			out = append(out, s)
		}
	}
	return out
}

// A passenger whom the airline moves keeps the brand that was sold. BA0117
// is cancelled. The booking is in the brand FLEX, and the airline moves
// it to its own BA0175: the new segment is in FLEX too. A booking with no
// brand has none on its new flight.
func TestAPassengerWhoIsMovedKeepsTheBrand(t *testing.T) {
	ctx := context.Background()
	gw, q, _ := airline(t, "BA", "LHRRMBA", map[string]int{"0117": 9, "0175": 9})
	day := depart(t, "16DEC")
	sell := func(surname, brand string) string {
		res, err := gw.Book(ctx, &gateway.BookingRequest{Agent: "web", Channel: "direct",
			Passengers: []gateway.BookingPassenger{{Surname: surname, Given: "A", Title: "MS"}},
			Segments: []gateway.BookingSegment{{Carrier: "BA", FlightNum: "0117", Class: "Y", Brand: brand, Date: "16DEC",
				Board: "LHR", Off: "JFK", Seats: 1, DepartTime: "0900", ArriveTime: "1200"}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.PNR.RecordLocator
	}
	flex, plain := sell("FLEXIBLE", "FLEX"), sell("PLAIN", "")
	e := &Engine{Gateway: gw, Store: gw.Store, Queues: q, By: "reaccom", ReplyTimeout: time.Second, Log: quiet(),
		Routes: RouterFunc(func(ctx context.Context, tr Trip) ([]Routing, error) {
			return []Routing{{Kind: "own flight", Legs: []Candidate{{Carrier: "BA", FlightNum: "0175", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1300"}}}}, nil
		})}
	out, err := e.Reaccommodate(ctx, FlightRef{Carrier: "BA", FlightNum: "0117", Date: day, Board: "LHR"}, "aircraft unserviceable")
	if err != nil || len(out) != 2 {
		t.Fatalf("%d bookings were moved: %v", len(out), err)
	}
	for locator, want := range map[string]string{flex: "FLEX", plain: ""} {
		got := held(t, gw.Store, locator)
		if len(got) != 1 || got[0].FlightNum != "0175" || got[0].Brand != want {
			t.Errorf("the booking holds %+v; want BA0175 alone in the brand %q", got, want)
		}
	}
}

// The older search, by a list of other flights, keeps the brand too.
func TestARebookedSegmentKeepsTheBrand(t *testing.T) {
	ctx := context.Background()
	gw, _, q := gds(t)
	day := depart(t, "16DEC")
	for _, e := range []avail.Entry{
		{Key: avail.NewKey("BA", "0117", day, "LHR", "JFK", "Y"), Status: avail.Open, Seats: 9, SeatsKnown: true, Source: avail.SourceAVS},
		{Key: avail.NewKey("BA", "0179", day, "LHR", "JFK", "Y"), Status: avail.Open, Seats: 9, SeatsKnown: true, Source: avail.SourceAVS},
	} {
		gw.Avail.Put(e)
	}
	res, err := gw.Book(ctx, &gateway.BookingRequest{
		Passengers: []gateway.BookingPassenger{{Surname: "STRANDED", Given: "ANN", Title: "MS"}},
		Segments:   []gateway.BookingSegment{{Carrier: "BA", FlightNum: "0117", Class: "Y", Brand: "BASIC", Date: "16DEC", Board: "LHR", Off: "JFK", Seats: 1}},
		Agent:      "test", Channel: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	asm := []byte("QU LONRM1G\n.LHRRMBA 161200\nASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK\n")
	if _, err := gw.Ingest(ctx, "BA", asm); err != nil {
		t.Fatal(err)
	}
	e := &Engine{
		Gateway: gw, Store: gw.Store, Queues: q, By: "irops", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Schedule: ScheduleFunc(func(ctx context.Context, dead pnr.Segment) ([]Candidate, error) {
			return []Candidate{{Carrier: "BA", FlightNum: "0179", Board: "LHR", Off: "JFK", Depart: day, DepartTime: "1800"}}, nil
		}),
	}
	if moved, err := e.Work(ctx); err != nil || moved != 1 {
		t.Fatalf("%d bookings were moved: %v", moved, err)
	}
	got := held(t, gw.Store, res.PNR.RecordLocator)
	if len(got) != 1 || got[0].FlightNum != "0179" || got[0].Brand != "BASIC" {
		t.Errorf("the booking holds %+v; want BA0179 alone in the brand BASIC", got)
	}
}

// A brand is a carrier's own product. A passenger whom the airline moves
// to a flight that another carrier sells has no brand there.
func TestABrandDoesNotGoToAnotherCarrier(t *testing.T) {
	dead := &pnr.Segment{Carrier: "BA", FlightNum: "0117", Brand: "FLEX"}
	if got := keptBrand(dead, Candidate{Carrier: "ba", FlightNum: "0175"}); got != "FLEX" {
		t.Errorf("on the carrier's own flight the brand is %q, want FLEX", got)
	}
	if got := keptBrand(dead, Candidate{Carrier: "AA", FlightNum: "0101"}); got != "" {
		t.Errorf("on another carrier's flight the brand is %q, want none", got)
	}
	if got := keptBrand(nil, Candidate{Carrier: "BA"}); got != "" {
		t.Errorf("with no segment the brand is %q", got)
	}
}
