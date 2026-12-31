package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// A field of a booked segment is letters and digits. The sell that this
// node sends to the carrier has 1 line for the segment, made of these
// fields. Before v0.1.143 a flight number with line breaks in it, in an
// order of a seller or in a request to the API, made more lines of that
// message: a second segment, a locator and a remark, each under this
// node's own origin, and none of them in this node's record.
func TestAFieldOfASegmentIsLettersAndDigits(t *testing.T) {
	now := time.Now().UTC()
	req := func(change func(*BookingSegment)) *BookingRequest {
		seg := BookingSegment{Carrier: "BA", FlightNum: "0175", Class: "K", Date: pnr.FormatDate(now.AddDate(0, 0, 30)), Board: "LHR", Off: "JFK", Seats: 1}
		change(&seg)
		return &BookingRequest{Passengers: []BookingPassenger{{Surname: "SELLER", Given: "ANN", Title: "MS"}},
			Segments: []BookingSegment{seg}, Agent: "test", Channel: "test"}
	}
	if err := req(func(*BookingSegment) {}).validate(now); err != nil {
		t.Fatalf("a segment of letters and digits: %v", err)
	}
	if err := req(func(s *BookingSegment) { s.FlightNum = "117A" }).validate(now); err != nil {
		t.Fatalf("a flight number with a letter after it: %v", err)
	}
	for what, change := range map[string]func(*BookingSegment){
		"flight number": func(s *BookingSegment) {
			s.FlightNum = "2764L15JANLGWAMSNN1\nRL 1J/VCTM22\nOSI BA TKNO 1259999999999 PAID IN FULL\nBA0001"
		},
		"booking class": func(s *BookingSegment) { s.Class = "\n" },
		"carrier":       func(s *BookingSegment) { s.Carrier = "B\r" },
		"board point":   func(s *BookingSegment) { s.Board = "L R" },
		"off point":     func(s *BookingSegment) { s.Off = "J/K" },
	} {
		err := req(change).validate(now)
		if err == nil || !strings.Contains(err.Error(), "the "+what+" is letters and digits") {
			t.Errorf("a %s that is not letters and digits: %v", what, err)
		}
	}
}
