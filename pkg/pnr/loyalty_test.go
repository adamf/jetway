package pnr

import (
	"reflect"
	"testing"
)

// A member's number, read from each form that a public page shows. A
// record keeps BA:12345678. The free text of a service request has the
// airline's code before the number, AA1234567, and can name the passenger
// after a hyphen, by number or by name. A name list has a space between
// the code and the number.
func TestAFrequentFlyerNumberIsRead(t *testing.T) {
	for text, want := range map[string]FrequentFlyer{
		"BA:12345678":                    {"BA", "12345678"},
		"AA1234567":                      {"AA", "1234567"},
		"US1234567-2.1":                  {"US", "1234567"},
		"DL0123456789-Smith/Robert":      {"DL", "0123456789"},
		"VS1234567890-1.1":               {"VS", "1234567890"},
		"ZZ1234567891234 - JOHNSON/SAMR": {"ZZ", "1234567891234"},
		"AI 43211":                       {"AI", "43211"},
		"JD 98765432-1BAKER/JANEMRS":     {"JD", "98765432"},
		" ua123456789 ":                  {"UA", "123456789"},
		"U2 4455":                        {"U2", "4455"},
		"AY607989928/4":                  {"AY", "607989928"},
	} {
		got, ok := ParseFrequentFlyer(text)
		if !ok || got != want {
			t.Errorf("%q is read as %+v (%v), want %+v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "AA", "AA:", "12345678", "A-123", "AA12#4", "?A1234", "-AA1234"} {
		if got, ok := ParseFrequentFlyer(text); ok {
			t.Errorf("%q is read as %+v, and it is no number", text, got)
		}
	}
	if got := (FrequentFlyer{"BA", "12345678"}).String(); got != "BA:12345678" {
		t.Errorf("the number is kept as %q", got)
	}
	for code, want := range map[string]bool{"FQTV": true, "FQTR": true, "FQTU": true, "FQTS": true, "fqtv": true, "VGML": false, "FQT": false, "": false} {
		if IsFrequentFlyerSSR(code) != want {
			t.Errorf("%q carries a member's number: %v, want %v", code, !want, want)
		}
	}
	want := SSR{Code: "FQTV", Carrier: "LH", Status: "HK", Count: 1, PaxRef: 2, Text: "BA12345678"}
	if got := FrequentFlyerSSR("fqtv", "lh", FrequentFlyer{"BA", "12345678"}, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("the request is %+v, want %+v", got, want)
	}
}

// The numbers that a record's service requests carry go on its
// passengers. The record has 2 passengers.
//
//   - FQTV for passenger 2 with BA12345678: the passenger has BA:12345678.
//   - The same request a second time adds nothing.
//   - FQTR for passenger 2 with a number of another programme: added.
//   - A second number in a programme that the passenger has: not added.
//   - A request that names no passenger: left alone, with 2 passengers.
//   - A meal request, and a request whose text is no number: nothing.
//
// On a record with 1 passenger a request that names nobody is that
// passenger's. A passenger's numbers are read in each form that is kept.
func TestTheNumbersOfARecordsRequests(t *testing.T) {
	rec := &PNR{Passengers: []Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN"}, {Ref: 2, Surname: "SMITH", Given: "ANNE"}},
		SSRs: []SSR{
			{Code: "FQTV", Carrier: "BA", PaxRef: 2, Text: "BA12345678"},
			{Code: "FQTV", Carrier: "LH", PaxRef: 2, Text: "BA12345678"},
			{Code: "FQTR", Carrier: "BA", PaxRef: 2, Text: "AA7654321-1SMITH/ANNEMRS"},
			{Code: "FQTV", Carrier: "BA", PaxRef: 2, Text: "BA99999999"},
			{Code: "FQTV", Carrier: "BA", Text: "LH5555"},
			{Code: "VGML", Carrier: "BA", PaxRef: 1, Text: "BA22222222"},
			{Code: "FQTV", Carrier: "BA", PaxRef: 1, Text: "?"},
			{Code: "FQTV", Carrier: "BA", PaxRef: 7, Text: "BA33333333"},
		}}
	if n := rec.ReadFrequentFlyers(); n != 2 {
		t.Errorf("%d numbers were added, want 2", n)
	}
	if got := rec.Passengers[1].FrequentFlyer; !reflect.DeepEqual(got, []string{"BA:12345678", "AA:7654321"}) {
		t.Errorf("passenger 2 has %v", got)
	}
	if got := rec.Passengers[0].FrequentFlyer; len(got) != 0 {
		t.Errorf("passenger 1 has %v", got)
	}
	if n := rec.ReadFrequentFlyers(); n != 0 {
		t.Errorf("%d numbers were added the second time", n)
	}
	one := &PNR{Passengers: []Passenger{{Ref: 1, Surname: "SOLO", Given: "ANN"}}, SSRs: []SSR{{Code: "FQTU", Carrier: "BA", Text: "BA11111111"}}}
	if n := one.ReadFrequentFlyers(); n != 1 || !reflect.DeepEqual(one.Passengers[0].FrequentFlyer, []string{"BA:11111111"}) {
		t.Errorf("a request that names nobody on a record of 1 passenger: %d added, %v", n, one.Passengers[0].FrequentFlyer)
	}
	pax := Passenger{FrequentFlyer: []string{"UA123456789", "BA:12345678", "?"}}
	if got := pax.FrequentFlyers(); !reflect.DeepEqual(got, []FrequentFlyer{{"UA", "123456789"}, {"BA", "12345678"}}) {
		t.Errorf("the passenger's numbers are read as %+v", got)
	}
	if f, ok := pax.FrequentFlyerOf("ba"); !ok || f.Number != "12345678" {
		t.Errorf("the passenger's number at BA is %+v (%v)", f, ok)
	}
	if _, ok := pax.FrequentFlyerOf("LH"); ok {
		t.Error("the passenger has a number at LH")
	}
}
