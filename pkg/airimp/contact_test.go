package airimp

import (
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
)

// The contact requests in the form of the published entries: the text
// after the status and a slash, as in SSRCTCEYYHK1/J.SMITH//YAHOO.COM
// (Delta's agency policy on the SSRCTCE/M/R fields, read 24 December
// 2026). Before this the line matched no recognizer, and the contact was
// an unparsed fragment on the record.
func TestAContactRequestIsParsed(t *testing.T) {
	for _, c := range []struct {
		line, code, carrier, text, name string
	}{
		{"SSR CTCE YY HK1/A.LOPEZ//YAHOO.COM/DE", "CTCE", "YY", "A.LOPEZ//YAHOO.COM/DE", ""},
		{"SSR CTCM LH HK1/12021234567", "CTCM", "LH", "12021234567", ""},
		{"SSR CTCM LH HK1/49 6987654321/DE", "CTCM", "LH", "49 6987654321/DE", ""},
		{"SSR CTCR YY HK1/REFUSED", "CTCR", "YY", "REFUSED", ""},
		{"SSR CTCE BA HK1/J.SMITH//EXAMPLE.COM-1SMITH/JOHNMR", "CTCE", "BA", "J.SMITH//EXAMPLE.COM", "1SMITH/JOHNMR"},
		{"SSR CTCE BA HK1/J.SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR", "CTCE", "BA", "J.SMITH//EXAMPLE.COM/EN", "1SMITH/JOHNMR"},
		{"SSR CTCM BA HK1/447700900123-1O'NEIL/MARY ANNMRS", "CTCM", "BA", "447700900123", "1O'NEIL/MARY ANNMRS"},
		// A dash in the address is no name association, with a language
		// after the address or with none.
		{"SSR CTCE YY HK1/J-A.SMITH//YAHOO.COM", "CTCE", "YY", "J-A.SMITH//YAHOO.COM", ""},
		{"SSR CTCE YY HK1/J-A.SMITH//YAHOO.COM/DE", "CTCE", "YY", "J-A.SMITH//YAHOO.COM/DE", ""},
		// The text after a space, as this package writes the other requests.
		{"SSR CTCE BA HK1 J.SMITH//EXAMPLE.COM", "CTCE", "BA", "J.SMITH//EXAMPLE.COM", ""},
	} {
		m := Parse(c.line)
		if len(m.Unknowns()) != 0 || len(m.SSRs()) != 1 {
			t.Errorf("%q: %d requests and %d lines that nothing read", c.line, len(m.SSRs()), len(m.Unknowns()))
			continue
		}
		s := m.SSRs()[0]
		if s.Code != c.code || s.Carrier != c.carrier || s.Action != "HK" || s.Count != 1 || s.FreeText != c.text || s.NameRef != c.name || s.Itinerary != "" {
			t.Errorf("%q reads as %+v\nwant %s for %s with the text %q and the name %q", c.line, s, c.code, c.carrier, c.text, c.name)
		}
		if s.Sensitive() != (c.code != "CTCR") {
			t.Errorf("%q: personal data %v", c.line, s.Sensitive())
		}
	}
}

// A request of another code with its text after a slash is read too, and
// its text is what it is with a space before the slash. A travel document
// in this form was an unparsed fragment, which nothing marks as personal
// data.
func TestARequestWithItsTextAfterASlashIsRead(t *testing.T) {
	solid := Parse("SSR DOCS BA HK1/P/GBR/123456789/GBR/12JUL64/M/23OCT27/SMITH/JOHN")
	spaced := Parse("SSR DOCS BA HK1 /P/GBR/123456789/GBR/12JUL64/M/23OCT27/SMITH/JOHN")
	if len(solid.SSRs()) != 1 || len(solid.Unknowns()) != 0 {
		t.Fatalf("the request with no space: %d requests, %d lines that nothing read", len(solid.SSRs()), len(solid.Unknowns()))
	}
	a, b := solid.SSRs()[0], spaced.SSRs()[0]
	if a.FreeText != "/P/GBR/123456789/GBR/12JUL64/M/23OCT27/SMITH/JOHN" || a.FreeText != b.FreeText || a.Code != "DOCS" || !a.Sensitive() {
		t.Errorf("the request with no space reads as %+v, and with a space as %+v", a, b)
	}
}

// A sell with 2 passengers and their contacts, written by hand. JOHN has
// an address and a number, ANNE refused, and the booking has an address
// that names nobody. The record has each contact with its passenger, and
// marks the address and the number as personal data.
func TestASellCarriesEachPassengersContact(t *testing.T) {
	text := "SS\n" +
		"BA0175Y15JUNLHRJFKNN2\n" +
		"2SMITH/JOHNMR/ANNEMRS\n" +
		"SSR CTCE BA HK1/JOHN..SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR\n" +
		"SSR CTCM BA HK1/447700900123-1SMITH/JOHNMR\n" +
		"SSR CTCR BA HK1/REFUSED-1SMITH/ANNEMRS\n" +
		"SSR CTCE BA HK1/OFFICE//EXAMPLE.ORG\n" +
		"RL 1A/ABC123"
	m := Parse(text)
	if n := len(m.Unknowns()); n != 0 {
		t.Fatalf("%d lines that nothing read: %+v", n, m.Unknowns())
	}
	p := &pnr.PNR{}
	Apply(p, m, inbound())
	if len(p.SSRs) != 4 || len(p.Unparsed) != 0 {
		t.Fatalf("the record has %d requests and %d fragments, want 4 and 0: %+v", len(p.SSRs), len(p.Unparsed), p.SSRs)
	}
	for i, want := range []pnr.SSR{
		{Code: "CTCE", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 1, Text: "JOHN..SMITH//EXAMPLE.COM/EN", Sensitive: true},
		{Code: "CTCM", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 1, Text: "447700900123", Sensitive: true},
		{Code: "CTCR", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 2, Text: "REFUSED"},
		{Code: "CTCE", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 0, Text: "OFFICE//EXAMPLE.ORG", Sensitive: true},
	} {
		if p.SSRs[i] != want {
			t.Errorf("request %d is %+v\nwant %+v", i+1, p.SSRs[i], want)
		}
	}
	if got := p.ContactFor(1); got != (pnr.PassengerContact{PaxRef: 1, Email: "john_smith@example.com", Mobile: "447700900123", Language: "EN"}) {
		t.Errorf("JOHN is reached at %+v", got)
	}
	if got := p.ContactFor(2); !got.Refused || got.Reachable() {
		t.Errorf("ANNE refused, and the record has %+v", got)
	}
	// The same message a second time adds no second contact.
	Apply(p, Parse(text), inbound())
	if len(p.SSRs) != 4 {
		t.Errorf("the record has %d requests after the same message twice, want 4", len(p.SSRs))
	}
	// 2 passengers with 1 address have a request each.
	both := &pnr.PNR{}
	Apply(both, Parse("2SMITH/JOHNMR/ANNEMRS\n"+
		"SSR CTCE BA HK1/HOME//EXAMPLE.COM-1SMITH/JOHNMR\n"+
		"SSR CTCE BA HK1/HOME//EXAMPLE.COM-1SMITH/ANNEMRS"), inbound())
	if len(both.SSRs) != 2 || both.SSRs[0].PaxRef != 1 || both.SSRs[1].PaxRef != 2 {
		t.Errorf("2 passengers with 1 address: %+v, want a request for each", both.SSRs)
	}
}

// A sell passes each contact on to the carrier that it is for. The record
// has 2 passengers on BA0175 and LH0401.
//
//   - JOHN's address is for any carrier (YY): it goes to BA and to LH,
//     under that carrier's code, with his name.
//   - ANNE's number is for LH: it goes to LH alone.
//   - The booking's refusal names nobody, and has no name.
//   - A request for a meal goes as it did, with a space before its text.
//
// A long address makes a line of more than 63 characters. It is not
// passed on, and the rest of the message is. With 1 passenger no name is
// written: the contact is that passenger's.
func TestASellPassesTheContactsOn(t *testing.T) {
	depart, _ := pnr.ResolveDate("15JUN", at())
	seg := func(carrier, number, board, off string) pnr.Segment {
		return pnr.Segment{Type: pnr.SegmentAir, Carrier: carrier, FlightNum: number, Class: "Y", Depart: depart, WireDate: "15JUN", Board: board, Off: off, Status: "HN", Seats: 2}
	}
	p := &pnr.PNR{RecordLocator: "ABC123", Origin: pnr.Origin{Party: "1A"},
		Passengers: []pnr.Passenger{{Surname: "SMITH", Given: "JOHN", Title: "MR"}, {Surname: "SMITH", Given: "ANNE", Title: "MRS"}},
		Segments:   []pnr.Segment{seg("BA", "0175", "LHR", "JFK"), seg("LH", "0401", "JFK", "FRA")},
		SSRs: []pnr.SSR{
			{Code: "CTCE", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 1, Text: "JOHN.SMITH//EXAMPLE.COM/EN", Sensitive: true},
			{Code: "CTCM", Carrier: "LH", Status: "HK", Count: 1, PaxRef: 2, Text: "491711234567", Sensitive: true},
			{Code: "CTCR", Carrier: "YY", Status: "HK", Count: 1, Text: "REFUSED"},
			{Code: "VGML", Carrier: "BA", Status: "NN", Count: 1, Text: "NO NUTS"},
		}}
	p.Recompute()
	lines := func(text string) []string {
		var out []string
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "SSR ") {
				out = append(out, l)
			}
		}
		return out
	}
	same := func(what string, got, want []string) {
		t.Helper()
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	same("the requests in the sell to BA", lines(BuildSell(p, "BA", "NN")), []string{
		"SSR CTCE BA HK1/JOHN.SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR",
		"SSR CTCR BA HK1/REFUSED",
		"SSR VGML BA NN1 NO NUTS",
	})
	same("the requests in the sell to LH", lines(BuildSell(p, "LH", "NN")), []string{
		"SSR CTCE LH HK1/JOHN.SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR",
		"SSR CTCM LH HK1/491711234567-1SMITH/ANNEMRS",
		"SSR CTCR LH HK1/REFUSED",
	})
	// What LH reads from its sell is what the record had.
	theirs := &pnr.PNR{}
	Apply(theirs, Parse(BuildSell(p, "LH", "NN")), inbound())
	if a, b := theirs.ContactFor(1), theirs.ContactFor(2); a.Email != "john.smith@example.com" || a.Language != "EN" || b.Mobile != "491711234567" || b.Email != "" {
		t.Errorf("LH's record reaches JOHN at %+v and ANNE at %+v", a, b)
	}

	// 16 characters before the text and 14 for the name leave 33 for the
	// address: 1 of 34 characters is 1 too long.
	fits, long := strings.Repeat("A", 20)+"//EXAMPLE.COM", strings.Repeat("A", 21)+"//EXAMPLE.COM"
	p.SSRs = []pnr.SSR{{Code: "CTCE", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 1, Text: fits}}
	if got := lines(BuildSell(p, "BA", "NN")); len(got) != 1 || len(got[0]) != 63 {
		t.Errorf("an element of 63 characters: %q", got)
	}
	p.SSRs[0].Text = long
	sell := BuildSell(p, "BA", "NN")
	if got := lines(sell); len(got) != 0 || !strings.Contains(sell, "BA0175Y15JUNLHRJFKNN2") {
		t.Errorf("an element of 64 characters is in the sell, or the sell is not made: %q", sell)
	}
	// A passenger whom the record does not have is not named, and the
	// contact does not go as the booking's.
	p.SSRs = []pnr.SSR{{Code: "CTCE", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 7, Text: fits}}
	if got := lines(BuildSell(p, "BA", "NN")); len(got) != 0 {
		t.Errorf("the contact of a passenger who is not on the record went as %q", got)
	}
	p.Passengers = p.Passengers[:1]
	p.SSRs = []pnr.SSR{{Code: "CTCE", Carrier: "YY", Count: 0, PaxRef: 1, Text: "/" + long}}
	same("the contact of the only passenger", lines(BuildSell(p, "BA", "NN")), []string{"SSR CTCE BA HK1/" + long})
}
