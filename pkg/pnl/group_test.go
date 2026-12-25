package pnl

import (
	"reflect"
	"strings"
	"testing"
)

// The party or group identification ends a name: a hyphen, 1 or 2 letters
// and the seats of the whole party. The examples are those of the data
// element directory for passenger messages, as a public reproduction of
// it gives them: 2 of the 3 passengers of party C on 1 item, the third on
// its own item with a seat request, a group with 2 letters, and the seats
// that a group holds with no name under the surname ZZ. A surname with a
// hyphen is no identification.
func TestTheGroupIdentificationOfAName(t *testing.T) {
	for line, want := range map[string]Name{
		"2DOE/JACKMR/JANEMS-C3 .L/ABC123":          {Party: 2, Surname: "DOE", Givens: []string{"JACKMR", "JANEMS"}, Group: "C", GroupSeats: 3, Elements: []string{".L/ABC123"}},
		"1JONES/PETER-C2 .R/EXST HK1 23A":          {Party: 1, Surname: "JONES", Givens: []string{"PETER"}, Group: "C", GroupSeats: 2, Elements: []string{".R/EXST HK1 23A"}},
		"1DOE/JOHNMR-AJ9":                          {Party: 1, Surname: "DOE", Givens: []string{"JOHNMR"}, Group: "AJ", GroupSeats: 9},
		"7ZZ/STCR-A8":                              {Party: 7, Surname: "ZZ", Givens: []string{"STCR"}, Group: "A", GroupSeats: 8},
		"25ZZ-B25":                                 {Party: 25, Surname: "ZZ", Group: "B", GroupSeats: 25},
		"1SMITH-JONES/ANNMRS":                      {Party: 1, Surname: "SMITH-JONES", Givens: []string{"ANNMRS"}},
		"1LE-BON/SIMONMR-D12 .C/CARNAVAL/TOUR/ONE": {Party: 1, Surname: "LE-BON", Givens: []string{"SIMONMR"}, Group: "D", GroupSeats: 12, Elements: []string{".C/CARNAVAL/TOUR/ONE"}},
		"1DOE/JOHNMR-ABC3":                         {Party: 1, Surname: "DOE", Givens: []string{"JOHNMR-ABC3"}},
		"1DOE/JOHNMR-A0":                           {Party: 1, Surname: "DOE", Givens: []string{"JOHNMR-A0"}},
		"1DOE/JOHNMR-7":                            {Party: 1, Surname: "DOE", Givens: []string{"JOHNMR-7"}},
	} {
		got, err := ParseName(line)
		if err != nil {
			t.Errorf("%s: %v", line, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", line, got, want)
		}
		if back := strings.Join(NameLines(got), "\n"); back != line {
			t.Errorf("%s is written back as %s", line, back)
		}
	}
	// The name of the group is the item's group name element.
	n, _ := ParseName("1LE-BON/SIMONMR-D12 .L/ABC123 .C/CARNAVAL/TOUR/ONE")
	if n.GroupName() != "CARNAVAL/TOUR/ONE" {
		t.Errorf("the group's name is %q", n.GroupName())
	}
	if plain, _ := ParseName("1DOE/JOHNMR .L/ABC123"); plain.GroupName() != "" || plain.Group != "" {
		t.Errorf("a name of no group has the group %q %q", plain.GroupName(), plain.Group)
	}
	// The identification can end a name that is folded onto a second line.
	first, _ := ParseName("3DOE/JACKMR/JANEMS")
	Continue(&first, " /JOHNNYMSTR-C3 .L/ABC123")
	if first.Group != "C" || first.GroupSeats != 3 || !reflect.DeepEqual(first.Givens, []string{"JACKMR", "JANEMS", "JOHNNYMSTR"}) {
		t.Errorf("a folded name: %+v", first)
	}
}
