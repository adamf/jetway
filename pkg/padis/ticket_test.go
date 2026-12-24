package padis

import (
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/pnr"
)

// A ticket control request names the traveller of its document when it
// names 1 traveller. A request with the names of a party of 2, with 2
// surnames, or with no record does not say whose document it is.
func TestTicketControlNamesTheTravellerOfItsDocument(t *testing.T) {
	number := pnr.TicketNumber{AirlineCode: "125", Serial: "1234567890"}
	adam := pnr.Passenger{Ref: 1, Surname: "FLETCHER", Given: "ADAM", Title: "MR"}
	beth := pnr.Passenger{Ref: 2, Surname: "FLETCHER", Given: "BETH", Title: "MRS"}
	carl := pnr.Passenger{Ref: 3, Surname: "JONES", Given: "CARL"}
	for _, c := range []struct {
		what           string
		rec            *pnr.PNR
		surname, given string
	}{
		{"1 traveller", &pnr.PNR{RecordLocator: "ABC123", Passengers: []pnr.Passenger{beth}}, "FLETCHER", "BETHMRS"},
		{"2 of 1 surname", &pnr.PNR{RecordLocator: "ABC123", Passengers: []pnr.Passenger{adam, beth}}, "", ""},
		{"2 surnames", &pnr.PNR{RecordLocator: "ABC123", Passengers: []pnr.Passenger{adam, carl}}, "", ""},
		{"no record", nil, "", ""},
	} {
		ic, err := BuildTKCREQ(c.rec, number, 2, []CouponRef{{Number: 1, Status: pnr.CouponOpen}}, BuildOptions{
			Sender: edifact.Party{ID: "1J", Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"}, ControlRef: "1", MessageRef: "1"})
		if err != nil {
			t.Fatal(err)
		}
		tc, err := ParseTicketControl(ic.Messages[0])
		if err != nil {
			t.Fatal(err)
		}
		if tc.Surname != c.surname || tc.Given != c.given {
			t.Errorf("%s: the traveller is %q/%q, want %q/%q", c.what, tc.Surname, tc.Given, c.surname, c.given)
		}
		if tc.Party != "1J" || tc.Number != number {
			t.Errorf("%s: the message is from %q about %s", c.what, tc.Party, tc.Number)
		}
	}
}
