package dcs

import (
	"context"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/baggage"
	"github.com/adamf/jetway/pkg/pnl"
)

// The station holds a list and a bag report that a program made to the
// bounds of the parsers. A party of 5,000 makes 99 passengers, a last
// part of 5,000 looks at the 999 parts that a list can have, and a tag
// count of 5,000 makes 999 tags.
func TestTheStationBoundsTheCountsOfAListThatAProgramMade(t *testing.T) {
	ctx := context.Background()
	s := NewStation("BA")
	m, err := pnl.Parse("PNL\nBA0117/16DEC LHR PART1\n-JFK001Y\n1SMITH/JOHN\nENDPNL")
	if err != nil {
		t.Fatal(err)
	}
	m.Groups[0].Names[0].Party = 5000
	m.Part = 5000
	f, err := s.ApplyNameList(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Passengers) != pnl.MaxParty {
		t.Errorf("a party of 5,000 made %d passengers, want %d", len(f.Passengers), pnl.MaxParty)
	}
	missing := 0
	for _, a := range f.Alerts {
		if strings.HasPrefix(a.Detail, "PNL part ") {
			missing++
		}
	}
	if missing != pnl.MaxParts {
		t.Errorf("a last part of 5,000 made %d alerts of a part that did not come, want %d", missing, pnl.MaxParts)
	}
	b, err := baggage.Parse("BPM\n.V/1LLHR\n.F/BA0117/16DEC/JFK/Y\n.N/0125123456/1\nENDBPM")
	if err != nil {
		t.Fatal(err)
	}
	b.Tags[0].Count = 5000
	_, unknown, err := s.ApplyBagReport(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(unknown) != baggage.MaxTagCount {
		t.Errorf("a tag count of 5,000 made %d tags, want %d", len(unknown), baggage.MaxTagCount)
	}
}
