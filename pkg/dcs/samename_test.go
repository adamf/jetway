package dcs

import (
	"context"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnl"
)

// itemList is a station that has the name list of WN2554 with 1 name item.
func itemList(t *testing.T, item pnl.Name) (*Station, Key, *Flight) {
	t.Helper()
	st := NewStation("WN")
	st.Fleet = DefaultFleet()
	st.Equipment = func(k Key) (Equipment, bool) { return Equipment{Type: "320", Dest: "DCA"}, true }
	m := &pnl.Message{Kind: pnl.KindPNL, Flight: "WN2554", Date: "26NOV", Board: "BNA", Part: 1, Final: true,
		Groups: []pnl.Group{{Dest: "DCA", Class: "Y", Count: item.Party, Names: []pnl.Name{item}}}}
	fl, err := st.ApplyNameList(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	return st, Key{Flight: "WN2554", Date: "26NOV", Board: "BNA"}, fl
}

// tickets is the ticket numbers of a flight's passengers in the order of
// the list, with a hyphen for a passenger who has none.
func tickets(fl *Flight) string {
	var out []string
	for _, p := range fl.Passengers {
		n := strings.TrimPrefix(p.Ticket, "526-200000000")
		if n == "" {
			n = "-"
		}
		out = append(out, p.Given+" "+n)
	}
	return strings.Join(out, ", ")
}

func tkne(serial, name string) string {
	return ".R/TKNE HK1 526-200000000" + serial + " SMITH/" + name
}

// 2 passengers of a booking have 1 name, and each has a ticket. The name
// list gives each ticket with the name of its passenger, and the 2 lines
// name the same name. The first is the first passenger's and the second is
// the second's. Until v0.1.NEXT both were the first passenger's: that
// passenger had the second number, and the second passenger had none.
//
// It holds for 3 passengers of 1 name, and for 2 of 1 name beside a third
// of another name whose line is between theirs.
func TestEachOfThePassengersWithOneNameHasATicket(t *testing.T) {
	for _, c := range []struct {
		givens   []string
		elements []string
		want     string
	}{
		{[]string{"JOHNMR", "JOHNMR"}, []string{tkne("1C1", "JOHNMR"), tkne("2C1", "JOHNMR")}, "JOHNMR 1C1, JOHNMR 2C1"},
		{[]string{"JOHNMR", "JOHNMR", "JOHNMR"}, []string{tkne("1C1", "JOHNMR"), tkne("2C1", "JOHNMR"), tkne("3C2", "JOHNMR")}, "JOHNMR 1C1, JOHNMR 2C1, JOHNMR 3C2"},
		{[]string{"JOHNMR", "ANNMRS", "JOHNMR"}, []string{tkne("1C1", "JOHNMR"), tkne("2C1", "ANNMRS"), tkne("3C1", "johnmr")}, "JOHNMR 1C1, ANNMRS 2C1, JOHNMR 3C1"},
		// A line past the last passenger of the name is the last one's, as
		// a second line for 1 passenger was before.
		{[]string{"JOHNMR", "JOHNMR"}, []string{tkne("1C1", "JOHNMR"), tkne("2C1", "JOHNMR"), tkne("3C1", "JOHNMR")}, "JOHNMR 1C1, JOHNMR 3C1"},
		{[]string{"JOHNMR", "ANNMRS"}, []string{tkne("1C1", "JOHNMR"), tkne("2C1", "JOHNMR")}, "JOHNMR 2C1, ANNMRS -"},
	} {
		_, _, fl := itemList(t, pnl.Name{Party: len(c.givens), Surname: "SMITH", Givens: c.givens, Elements: append([]string{".L/ABC123"}, c.elements...)})
		if got := tickets(fl); got != c.want {
			t.Errorf("the passengers %v have the tickets %q, want %q", c.givens, got, c.want)
		}
	}
}

// The count is by the kind of the element. 2 children of 1 name each have
// a CHLD line and a ticket line: the first line of each kind is the first
// child's. A frequent flyer number with the name is counted apart too, by
// its own code: the first FQTR line is the first child's, after 2 FQTV
// lines. A line that names a name of the surname that the item does not
// have is the party's, with its whole text.
func TestTheElementsOfPassengersWithOneNameAreCountedByTheirKind(t *testing.T) {
	_, _, fl := itemList(t, pnl.Name{Party: 3, Surname: "SMITH", Givens: []string{"ANNMRS", "TIMMSTR", "TIMMSTR"}, Elements: []string{".L/ABC123",
		".R/CHLD HK1 SMITH/TIMMSTR", ".R/CHLD HK1 SMITH/TIMMSTR",
		tkne("1C1", "ANNMRS"), tkne("2C1", "TIMMSTR"), tkne("3C1", "TIMMSTR"),
		".R/WCHR HK1 SMITH/TIMMSTR",
		pnl.FrequentFlyerElement("FQTV", "WN", "1111", "SMITH/TIMMSTR"), pnl.FrequentFlyerElement("FQTV", "WN", "2222", "SMITH/TIMMSTR"),
		pnl.FrequentFlyerElement("FQTR", "WN", "3333", "SMITH/TIMMSTR"), ".R/MEDA HK1 SMITH/NOBODY"}})
	if got := tickets(fl); got != "ANNMRS 1C1, TIMMSTR 2C1, TIMMSTR 3C1" {
		t.Errorf("the tickets are %q", got)
	}
	var got []string
	for _, p := range fl.Passengers {
		var codes []string
		for _, s := range p.SSRs {
			codes = append(codes, strings.Join(strings.Fields(s.Code+" "+strings.TrimPrefix(s.Text, "HK1")), " "))
		}
		got = append(got, p.Given+" "+string(p.Type)+" "+strings.Join(codes, "+"))
	}
	want := "ANNMRS " + string(PaxAdult) + " MEDA SMITH/NOBODY; TIMMSTR " + string(PaxChild) + " MEDA SMITH/NOBODY+CHLD+WCHR+FQTV WN 1111+FQTR WN 3333; TIMMSTR " + string(PaxChild) + " MEDA SMITH/NOBODY+CHLD+FQTV WN 2222"
	if strings.Join(got, "; ") != want {
		t.Errorf("the passengers are %q\nwant %q", strings.Join(got, "; "), want)
	}
}

// A changed item is read by the same rule: the airport has 2 passengers
// of 1 name with the tickets 1 and 2, and a change gives them 4 and 5.
func TestAChangedItemGivesEachPassengerWithOneNameItsTicket(t *testing.T) {
	st, key, fl := itemList(t, pnl.Name{Party: 2, Surname: "SMITH", Givens: []string{"JOHNMR", "JOHNMR"},
		Elements: []string{".L/ABC123", tkne("1C1", "JOHNMR"), tkne("2C1", "JOHNMR")}})
	if got := tickets(fl); got != "JOHNMR 1C1, JOHNMR 2C1" {
		t.Fatalf("the tickets are %q", got)
	}
	m := &pnl.Message{Kind: pnl.KindADL, Flight: "WN2554", Date: "26NOV", Board: "BNA", Part: 1, Final: true,
		Groups: []pnl.Group{{Dest: "DCA", Class: "Y", Count: 2, Sections: []pnl.Section{{Change: pnl.ChangeCHG, Names: []pnl.Name{{
			Party: 2, Surname: "SMITH", Givens: []string{"JOHNMR", "JOHNMR"}, Elements: []string{".L/ABC123", tkne("4C1", "JOHNMR"), tkne("5C1", "JOHNMR")}}}}}}}}
	if _, err := st.ApplyNameList(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	fl, _ = st.Flight(key)
	if got := tickets(fl); got != "JOHNMR 4C1, JOHNMR 5C1" {
		t.Errorf("after the change the tickets are %q, want JOHNMR 4C1, JOHNMR 5C1", got)
	}
}
