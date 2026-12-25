package gateway

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// A booking request with a member's number. The booking has 2 passengers
// on BA0175 and on AA0101. ANN gives BA12345678, and BOB gives nothing.
// The record has ANN's number, and a request FQTV for each carrier that
// sells a segment, each for passenger 1. A number that is no airline's
// code and a number is refused.
func TestABookingWithAFrequentFlyerNumber(t *testing.T) {
	ctx := context.Background()
	gds, _ := wire(t, "BA", store.FormatTypeB)
	request := func(number string) *BookingRequest {
		return &BookingRequest{
			Passengers: []BookingPassenger{{Surname: "MEMBER", Given: "ANN", Title: "MS", FrequentFlyer: number}, {Surname: "MEMBER", Given: "BOB", Title: "MR"}},
			Segments: []BookingSegment{
				{Carrier: "BA", FlightNum: "0175", Class: "Y", Date: pnr.FormatDate(dayAhead(40)), Board: "LHR", Off: "JFK", Seats: 2},
				{Carrier: "AA", FlightNum: "0101", Class: "Y", Date: pnr.FormatDate(dayAhead(41)), Board: "JFK", Off: "LAX", Seats: 2},
				{Carrier: "BA", FlightNum: "0282", Class: "Y", Date: pnr.FormatDate(dayAhead(50)), Board: "LAX", Off: "LHR", Seats: 2},
			},
			Agent: "test", Channel: "test",
		}
	}
	res, err := gds.gw.Book(ctx, request("ba12345678"))
	if err != nil {
		t.Fatal(err)
	}
	rec := res.PNR
	if got := rec.Passengers[0].FrequentFlyer; !reflect.DeepEqual(got, []string{"BA:12345678"}) {
		t.Errorf("ANN has the numbers %v", got)
	}
	if got := rec.Passengers[1].FrequentFlyer; len(got) != 0 {
		t.Errorf("BOB has the numbers %v", got)
	}
	var for1 []string
	for _, s := range rec.SSRs {
		if s.Code == pnr.SSRFrequentFlyer {
			if s.PaxRef != 1 || s.Text != "BA12345678" || s.Count != 1 {
				t.Errorf("the request is %+v", s)
			}
			for1 = append(for1, s.Carrier)
		}
	}
	if !reflect.DeepEqual(for1, []string{"BA", "AA"}) {
		t.Errorf("the record has a request FQTV for %v, want 1 for BA and 1 for AA", for1)
	}
	if _, err := gds.gw.Book(ctx, request("12345678")); err == nil || !strings.Contains(err.Error(), "passenger 1") || !strings.Contains(err.Error(), "frequent flyer number") {
		t.Errorf("a number with no airline's code: %v", err)
	}
	plain, err := gds.gw.Book(ctx, request(" "))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plain.PNR.SSRs {
		if pnr.IsFrequentFlyerSSR(s.Code) {
			t.Errorf("a booking with no number has the request %+v", s)
		}
	}
	if len(plain.PNR.Passengers[0].FrequentFlyer) != 0 {
		t.Errorf("a booking with no number has %v", plain.PNR.Passengers[0].FrequentFlyer)
	}
}
