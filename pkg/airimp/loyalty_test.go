package airimp

import (
	"reflect"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
)

// A frequent flyer request in a reservation message has the number after
// a slash, with the programme's airline before it, and names its
// passenger after a hyphen. Delta's page for agencies gives
// 3SSRFQTVDLHK/DL0123456789-Smith/Robert as the entry, and Travelport's
// format guide gives SI.SSRFQTVZZHK1/ZZ1234567891234 - JOHNSON/SAMR. The
// name association is written here as a contact request's is, with the
// count: -1SMITH/ROBERTMR.
func TestAFrequentFlyerRequestInAMessage(t *testing.T) {
	m := Parse("2SMITH/ANNEMRS/ROBERTMR\nSSR FQTV DL HK1/DL0123456789-1SMITH/ROBERTMR\nSSR FQTR DL HK1/DL555\nSSR VGML DL HK1")
	var got []*SSR
	for _, el := range m.Elements {
		if s, ok := el.(*SSR); ok {
			got = append(got, s)
		}
	}
	if len(got) != 3 {
		t.Fatalf("%d requests were read, want 3", len(got))
	}
	if s := got[0]; s.Code != "FQTV" || s.Carrier != "DL" || s.Action != "HK" || s.Count != 1 || s.FreeText != "DL0123456789" || s.NameRef != "1SMITH/ROBERTMR" {
		t.Errorf("the request is read as %+v", s)
	}
	if s := got[1]; s.Code != "FQTR" || s.FreeText != "DL555" || s.NameRef != "" {
		t.Errorf("the request for an award is read as %+v", s)
	}
	if w := got[0].Wire(); w != "SSR FQTV DL HK1/DL0123456789-1SMITH/ROBERTMR" {
		t.Errorf("the request is written as %q", w)
	}
	// The record: the request is ROBERT's, and ROBERT has the number. The
	// request that names nobody is nobody's on a record of 2 passengers.
	rec := &pnr.PNR{}
	Apply(rec, m, inbound())
	if len(rec.Passengers) != 2 || len(rec.SSRs) != 3 {
		t.Fatalf("the record has %d passengers and %d requests", len(rec.Passengers), len(rec.SSRs))
	}
	if s := rec.SSRs[0]; s.Code != "FQTV" || s.PaxRef != 2 || s.Text != "DL0123456789" {
		t.Errorf("the record's request is %+v, want ROBERT's", s)
	}
	if got := rec.Passengers[1].FrequentFlyer; !reflect.DeepEqual(got, []string{"DL:0123456789"}) {
		t.Errorf("ROBERT has the numbers %v", got)
	}
	if got := rec.Passengers[0].FrequentFlyer; len(got) != 0 {
		t.Errorf("ANNE has the numbers %v", got)
	}
	// The same message a second time adds nothing.
	Apply(rec, m, inbound())
	if got := rec.Passengers[1].FrequentFlyer; len(got) != 1 || len(rec.SSRs) != 3 {
		t.Errorf("after the same message twice ROBERT has %v, and the record %d requests", got, len(rec.SSRs))
	}
}

// A sell passes a member's number on to the carrier that it is for, with
// the passenger's name when the record has more than 1 passenger. The
// record has 2 passengers on BA0175 and LH0401. ANNE's number in BA's
// programme is on a request for BA and on one for LH. With 1 passenger no
// name is written.
func TestASellPassesTheFrequentFlyerNumberOn(t *testing.T) {
	depart, _ := pnr.ResolveDate("15JUN", at())
	seg := func(carrier, number, board, off string, seats int) pnr.Segment {
		return pnr.Segment{Type: pnr.SegmentAir, Carrier: carrier, FlightNum: number, Class: "Y", Depart: depart, WireDate: "15JUN", Board: board, Off: off, Status: "HN", Seats: seats}
	}
	ff := pnr.FrequentFlyer{Carrier: "BA", Number: "12345678"}
	p := &pnr.PNR{RecordLocator: "ABC123", Origin: pnr.Origin{Party: "1A"},
		Passengers: []pnr.Passenger{{Surname: "SMITH", Given: "JOHN", Title: "MR"}, {Surname: "SMITH", Given: "ANNE", Title: "MRS"}},
		Segments:   []pnr.Segment{seg("BA", "0175", "LHR", "JFK", 2), seg("LH", "0401", "JFK", "FRA", 2)},
		SSRs:       []pnr.SSR{pnr.FrequentFlyerSSR(pnr.SSRFrequentFlyer, "BA", ff, 2), pnr.FrequentFlyerSSR(pnr.SSRFrequentFlyer, "LH", ff, 2)}}
	p.Recompute()
	requests := func(text string) string {
		var out []string
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "SSR ") {
				out = append(out, l)
			}
		}
		return strings.Join(out, " | ")
	}
	if got := requests(BuildSell(p, "BA", "NN")); got != "SSR FQTV BA HK1/BA12345678-1SMITH/ANNEMRS" {
		t.Errorf("the sell to BA has %q", got)
	}
	if got := requests(BuildSell(p, "LH", "NN")); got != "SSR FQTV LH HK1/BA12345678-1SMITH/ANNEMRS" {
		t.Errorf("the sell to LH has %q", got)
	}
	// What LH reads from its sell: ANNE has the number.
	theirs := &pnr.PNR{}
	Apply(theirs, Parse(BuildSell(p, "LH", "NN")), inbound())
	if len(theirs.Passengers) != 2 || !reflect.DeepEqual(theirs.Passengers[1].FrequentFlyer, []string{"BA:12345678"}) || len(theirs.Passengers[0].FrequentFlyer) != 0 {
		t.Errorf("LH's record has the passengers %+v", theirs.Passengers)
	}
	one := &pnr.PNR{RecordLocator: "ABC124", Origin: pnr.Origin{Party: "1A"},
		Passengers: []pnr.Passenger{{Surname: "SOLO", Given: "ANN", Title: "MS"}},
		Segments:   []pnr.Segment{seg("BA", "0175", "LHR", "JFK", 1)},
		SSRs:       []pnr.SSR{pnr.FrequentFlyerSSR(pnr.SSRFrequentFlyer, "BA", ff, 1)}}
	one.Recompute()
	if got := requests(BuildSell(one, "BA", "NN")); got != "SSR FQTV BA HK1/BA12345678" {
		t.Errorf("the sell of 1 passenger has %q", got)
	}
	alone := &pnr.PNR{}
	Apply(alone, Parse(BuildSell(one, "BA", "NN")), inbound())
	if len(alone.Passengers) != 1 || !reflect.DeepEqual(alone.Passengers[0].FrequentFlyer, []string{"BA:12345678"}) {
		t.Errorf("BA's record of 1 passenger has %+v", alone.Passengers)
	}
}
