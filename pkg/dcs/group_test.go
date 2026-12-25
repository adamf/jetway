package dcs

import (
	"context"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnl"
)

// The airport knows which passengers of a name list travel as a group.
// The group SKI TOUR holds 5 seats on BA0117: 2 passengers named on 1
// item, 1 on another, and 2 seats with no name under the surname ZZ. Each
// item has the group identification A5, and the named items have the
// group's name, with a slash for the space. A passenger of no group has
// none.
//
// The airport lists 6 passengers. The 3 named ones are of the group
// SKI/TOUR. The 2 seats with no name are 2 passengers ZZ of group A: the seat
// is real and the name is not known. Each item is its own party at
// check-in.
func TestTheAirportKnowsAGroup(t *testing.T) {
	ctx := context.Background()
	m, err := pnl.Parse(strings.Join([]string{
		"PNL",
		"BA0117/16DEC LHR PART1",
		"-JFK006Y",
		"2ALPIN/RUIMR/ANAMRS-A5 .L/GRP111 .C/SKI/TOUR",
		"1BERG/MEIMS-A5 .L/GRP111 .C/SKI/TOUR",
		"2ZZ/SKITOUR-A5 .L/GRP111",
		"1SOLO/ADAMR .L/DDD444",
		"ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := station(t, "320").ApplyNameList(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Passengers) != 6 {
		t.Fatalf("%d passengers are listed, want 6", len(f.Passengers))
	}
	groups, parties := map[string]int{}, map[string]bool{}
	for _, p := range f.Passengers {
		groups[p.Surname+"/"+p.Group]++
		parties[p.Party] = true
		if strings.Contains(p.Given, "-A5") || strings.Contains(p.Surname, "-A5") {
			t.Errorf("%s/%s has the identification in the name", p.Surname, p.Given)
		}
	}
	want := map[string]int{"ALPIN/SKI/TOUR": 2, "BERG/SKI/TOUR": 1, "ZZ/A": 2, "SOLO/": 1}
	for k, n := range want {
		if groups[k] != n {
			t.Errorf("%d passengers are %s, want %d: %v", groups[k], k, n, groups)
		}
	}
	if len(groups) != len(want) || len(parties) != 4 {
		t.Errorf("the passengers by surname and group: %v, in %d parties; want 4 parties", groups, len(parties))
	}
}
