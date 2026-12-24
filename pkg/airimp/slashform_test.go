package airimp

import (
	"strings"
	"testing"
)

// requestOf is the 1 service request of a line, or a failure.
func requestOf(t *testing.T, line string) *SSR {
	t.Helper()
	m := Parse(line)
	if len(m.SSRs()) != 1 || len(m.Unknowns()) != 0 {
		t.Fatalf("%q: %d requests and %d lines that nothing read, want 1 and 0", line, len(m.SSRs()), len(m.Unknowns()))
	}
	return m.SSRs()[0]
}

// A request whose text follows the status after a slash reads as its
// parts. The 3 lines are a travel document, a form of identification and
// an e-mail address with a language, each for 1 passenger of the booking.
//
// The text of a request that is no contact keeps the slash as its first
// character: it is then the same text as when a space is before the
// slash, which is the form that the parser read before.
func TestARequestAfterASlashReadsAsItsParts(t *testing.T) {
	for _, c := range []struct {
		line, code, carrier string
		action              ActionCode
		count               int
		text, name          string
		fields              []string
	}{
		{"SSR DOCS BA HK1/P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN/-1SMITH/JOHNMR", "DOCS", "BA", "HK", 1,
			"/P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN", "1SMITH/JOHNMR",
			[]string{"", "P", "GBR", "012345678", "GBR", "12JUL64", "M", "23OCT27", "SMITH", "JOHN"}},
		{"SSR FOID BA HK1/PP012345678/-1SMITH/JOHNMR", "FOID", "BA", "HK", 1, "/PP012345678", "1SMITH/JOHNMR", []string{"", "PP012345678"}},
		{"SSR FOID AA HK2/NI98765", "FOID", "AA", "HK", 2, "/NI98765", "", []string{"", "NI98765"}},
		{"SSR CTCE BA HK1/JOHN.SMITH//EXAMPLE.COM/FR-1SMITH/JOHNMR", "CTCE", "BA", "HK", 1, "JOHN.SMITH//EXAMPLE.COM/FR", "1SMITH/JOHNMR",
			[]string{"JOHN.SMITH", "", "EXAMPLE.COM", "FR"}},
	} {
		s := requestOf(t, c.line)
		if s.Code != c.code || s.Carrier != c.carrier || s.Action != c.action || s.Count != c.count || s.FreeText != c.text || s.NameRef != c.name || s.Itinerary != "" {
			t.Errorf("%q reads as %+v\nwant %s for %s, %s%d, the text %q and the name %q", c.line, s, c.code, c.carrier, c.action, c.count, c.text, c.name)
		}
		if got := strings.Split(s.FreeText, "/"); strings.Join(got, "|") != strings.Join(c.fields, "|") {
			t.Errorf("%q: the fields of the text are %q, want %q", c.line, got, c.fields)
		}
		if !s.Sensitive() {
			t.Errorf("%q is not marked as personal data", c.line)
		}
	}
}

// A request whose text follows a space is as it was before the parser read
// the slash after the status, also when the text has a slash in it. Each
// expected value is what the parser of v0.1.122 gave for the line.
func TestARequestWithASlashInItsTextIsAsItWas(t *testing.T) {
	for _, c := range []struct {
		line, code string
		count      int
		itinerary  string
		text, name string
	}{
		// A travel document, with the slash as the first character of its text.
		{"SSR DOCS BA HK1 /P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN", "DOCS", 1, "", "/P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN", ""},
		// The same with no slash first, and with a passenger.
		{"SSR DOCS BA HK1 P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN/-1SMITH/JOHNMR", "DOCS", 1, "", "P/GBR/012345678/GBR/12JUL64/M/23OCT27/SMITH/JOHN", "1SMITH/JOHNMR"},
		// Words with a slash between 2 of them.
		{"SSR OTHS BA HK1 PAX REQUESTS AISLE/WINDOW SEAT", "OTHS", 1, "", "PAX REQUESTS AISLE/WINDOW SEAT", ""},
		// A flight, and then a text with a slash.
		{"SSR WCHR BA NN1 LHRJFK0175Y15JUN CANNOT CLIMB STAIRS/OWN CHAIR", "WCHR", 1, "LHRJFK0175Y15JUN", "CANNOT CLIMB STAIRS/OWN CHAIR", ""},
		// A count of 2 digits, and a slash at the end of the text.
		{"SSR GRPF BA HK12 GV10/", "GRPF", 12, "", "GV10/", ""},
		// A slash directly after the space.
		{"SSR SEAT BA HK2 /12A12B", "SEAT", 2, "", "/12A12B", ""},
		// No text.
		{"SSR VGML BA HK1", "VGML", 1, "", "", ""},
	} {
		s := requestOf(t, c.line)
		if s.Code != c.code || s.Carrier != "BA" || s.Count != c.count || s.Itinerary != c.itinerary || s.FreeText != c.text || s.NameRef != c.name {
			t.Errorf("%q reads as %+v\nwant %s, a count of %d, the flight %q, the text %q and the name %q", c.line, s, c.code, c.count, c.itinerary, c.text, c.name)
		}
	}
	// A line with a slash where the status must be is no request, as before.
	for _, line := range []string{"SSR DOCS BA/HK1 P/GBR/012345678", "SSR DOCS/BA HK1 P/GBR/012345678"} {
		if m := Parse(line); len(m.SSRs()) != 0 || len(m.Unknowns()) != 1 {
			t.Errorf("%q: %d requests and %d lines that nothing read, want 0 and 1", line, len(m.SSRs()), len(m.Unknowns()))
		}
	}
}
