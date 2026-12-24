package padis

import (
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/pnr"
)

// A reservation request with each passenger's contact, written by hand.
// The names are DOE/JANE with the traveller reference 1, SMITH/JOHN with
// 2 and DOE/ALAN with 3: the message has the 2 of DOE first, so ALAN is
// the second passenger of the record and JOHN the third.
//
//   - The address names traveller 2: it is JOHN's, the record's third.
//   - The number names traveller 3: it is ALAN's, the record's second.
//   - The refusal names nobody: it is the booking's.
//   - A contact is no flight's, though it comes after the flight.
//   - A request for a meal is the flight's, as it was.
func TestARequestCarriesEachPassengersContact(t *testing.T) {
	in := "UNB+UNOA:3+1A:ZZ+BA:ZZ+260601:1200+1'UNH+1+PAOREQ:96:1:IA'" +
		"MSG+:11'" +
		"TIF+DOE+JANEMS:A:1+ALANMR:A:3'" +
		"TIF+SMITH+JOHNMR:A:2'" +
		"TVL+150626:0800:150626:1100+LHR+JFK+BA+0175:Y'RPI+3+NN'" +
		"SSR+CTCE:HK:1:BA:::JOHN..SMITH//EXAMPLE.COM/EN+::2'" +
		"SSR+CTCM:HK:1:BA:::447700900123+::3'" +
		"SSR+CTCR:HK:1:BA:::REFUSED'" +
		"SSR+VGML:NN:1:BA'" +
		"UNT+11+1'UNZ+1+1'"
	ic, err := edifact.Parse([]byte(in), edifact.ParseOptions{Strict: true})
	if err != nil {
		t.Fatalf("the request does not parse: %v", err)
	}
	p := &pnr.PNR{}
	Apply(p, ic.Messages[0], ApplyOptions{ReceivedAt: ref(), Inbound: true})
	if len(p.Passengers) != 3 || p.Passengers[1].Given != "ALAN" || p.Passengers[2].Given != "JOHN" {
		t.Fatalf("the passengers are %+v, want JANE, ALAN and JOHN", p.Passengers)
	}
	want := []pnr.SSR{
		{Code: "CTCE", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 3, Text: "JOHN..SMITH//EXAMPLE.COM/EN", Sensitive: true},
		{Code: "CTCM", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 2, Text: "447700900123", Sensitive: true},
		{Code: "CTCR", Carrier: "BA", Status: "HK", Count: 1, Text: "REFUSED"},
		{Code: "VGML", Carrier: "BA", Status: "NN", Count: 1, SegmentRef: 1},
	}
	if len(p.SSRs) != len(want) {
		t.Fatalf("the record has %d requests, want %d: %+v", len(p.SSRs), len(want), p.SSRs)
	}
	for i, w := range want {
		if p.SSRs[i] != w {
			t.Errorf("request %d is %+v\nwant %+v", i+1, p.SSRs[i], w)
		}
	}
	if got := p.ContactFor(3); got.Email != "john_smith@example.com" || got.Language != "EN" || got.Shared {
		t.Errorf("JOHN is reached at %+v", got)
	}
	if got := p.ContactFor(2); got.Mobile != "447700900123" || got.Shared {
		t.Errorf("ALAN is reached at %+v", got)
	}
	if got := p.ContactFor(1); !got.Refused || !got.Shared {
		t.Errorf("JANE has the booking's refusal, and the record has %+v", got)
	}
	// The same request a second time adds no second contact. The meal is
	// added again, as before this change.
	Apply(p, ic.Messages[0], ApplyOptions{ReceivedAt: ref(), Inbound: true})
	contacts := 0
	for _, s := range p.SSRs {
		if pnr.IsContactSSR(s.Code) {
			contacts++
		}
	}
	if contacts != 3 {
		t.Errorf("the record has %d contacts after the same request twice, want 3", contacts)
	}
}

// A request that is built carries each contact to the carrier that it is
// for, with its passenger. The record is samplePNR's, with 2 passengers.
// ANNE's address is for any carrier (YY) and goes to BA under BA's code,
// with her reference 2. A number for LH does not go to BA. The booking's
// refusal has no reference. The request for a meal is as it was.
func TestABuiltRequestPassesTheContactsOn(t *testing.T) {
	p := samplePNR()
	p.SSRs = append(p.SSRs,
		pnr.SSR{Code: "CTCE", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 2, Text: "ANNE.SMITH//EXAMPLE.COM", Sensitive: true},
		pnr.SSR{Code: "CTCM", Carrier: "LH", Status: "HK", Count: 1, PaxRef: 1, Text: "491711234567", Sensitive: true},
		pnr.SSR{Code: "CTCR", Carrier: "YY", Status: "HK", Count: 1, Text: "REFUSED"})
	ic, err := BuildPAOREQ(p, "BA", buildOpts())
	if err != nil {
		t.Fatal(err)
	}
	out, err := ic.Encode(edifact.EncodeOptions{Charset: edifact.CharsetUNOA})
	if err != nil {
		t.Fatalf("the request with contacts does not encode: %v", err)
	}
	var ssrs []string
	for _, seg := range strings.Split(string(out), "'") {
		if strings.HasPrefix(seg, "SSR+") {
			ssrs = append(ssrs, seg)
		}
	}
	want := []string{
		"SSR+VGML:NN:1:BA",
		"SSR+CTCE:HK:1:BA:::ANNE.SMITH//EXAMPLE.COM+::2",
		"SSR+CTCR:HK:1:BA:::REFUSED",
	}
	if strings.Join(ssrs, "\n") != strings.Join(want, "\n") {
		t.Errorf("the requests are:\n%s\nwant:\n%s", strings.Join(ssrs, "\n"), strings.Join(want, "\n"))
	}
	// The carrier reads back what the record had.
	back, err := edifact.Parse(out, edifact.ParseOptions{Strict: true})
	if err != nil {
		t.Fatal(err)
	}
	theirs := &pnr.PNR{}
	Apply(theirs, back.Messages[0], ApplyOptions{ReceivedAt: ref(), Inbound: true})
	if a, b := theirs.ContactFor(2), theirs.ContactFor(1); a.Email != "anne.smith@example.com" || a.Shared || !b.Refused {
		t.Errorf("the carrier's record reaches ANNE at %+v and JOHN at %+v", a, b)
	}
}
