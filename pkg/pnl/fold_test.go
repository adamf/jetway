package pnl

import (
	"strings"
	"testing"
)

// A family of six with a ticket each does not fit on one line. The list
// folds the item -- given names, then elements -- onto continuation lines
// inside the Type B limit, and reads it back as one name item.
func TestLongNameItemsFoldAndRoundTrip(t *testing.T) {
	n := Name{Party: 4, Surname: "HUDSON", Givens: []string{"CHRISTOPHERMR", "ELIZABETHMRS", "ALEXANDERMSTR", "CHARLOTTEMISS"},
		Elements: []string{".L/QXVMKU", ".R/TKNE HK1 974-2000024435C1", ".R/TKNE HK1 974-2000024436C1", ".R/CHLD HK1", ".R/WCHR HK1"}}
	parts, err := BuildParts(KindPNL, "WN0100", "26NOV", "BNA", []Group{{Dest: "MDW", Class: "Y", Names: []Name{n, {Party: 1, Surname: "LEE", Givens: []string{"MEIMS"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 {
		t.Fatalf("one part expected, got %d", len(parts))
	}
	for _, ln := range strings.Split(parts[0], "\n") {
		if len(ln) > maxNameLine {
			t.Errorf("line over %d: %q", maxNameLine, ln)
		}
	}
	if !strings.Contains(parts[0], "\n .R/") {
		t.Errorf("elements should continue on an indented line:\n%s", parts[0])
	}
	m, err := Parse(parts[0])
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, parts[0])
	}
	got := m.Groups[0].Names[0]
	if got.Party != 4 || len(got.Givens) != 4 || len(got.Elements) != 5 || got.Elements[4] != ".R/WCHR HK1" {
		t.Errorf("folded item did not round-trip: %+v", got)
	}
	if m.Groups[0].Names[1].Surname != "LEE" {
		t.Errorf("the name after the folded one was lost: %+v", m.Groups[0].Names)
	}
}

// A long item at the end of a part begins the next part. A part has 50
// lines at the most: 2 for its identifier and its header, 1 for the
// heading of a group, and its names. 44 names of 1 line make 47 lines,
// and the room that is left is 2 lines. The next item is a family of 9
// with 9 ticket numbers, which is more than 10 lines. Before, the part
// took it, because it was the first item that the part looked at: the
// part then had more than 60 lines, the network refused the message, and
// the airport had no name list for the flight. The item is now the first
// of part 2, and each part is inside the 60 lines.
func TestALongItemBeginsTheNextPart(t *testing.T) {
	var names []Name
	for i := 0; i < 44; i++ {
		names = append(names, Name{Party: 1, Surname: "SOLO" + string(rune('A'+i%26)) + string(rune('A'+i/26)), Givens: []string{"ANNMS"}})
	}
	family := Name{Party: 9, Surname: "NINE", Elements: []string{".L/FAM999"}}
	for i := 0; i < 9; i++ {
		family.Givens = append(family.Givens, "CHRISTOPHER"+string(rune('A'+i))+"MR")
		family.Elements = append(family.Elements, ".R/TKNE HK1 974-200002443"+string(rune('0'+i))+"C1", ".R/FQTV WN HK1 WN12345678"+string(rune('0'+i)))
	}
	long := len(NameLines(family))
	if long <= 10 {
		t.Fatalf("the family is %d lines, and the test needs more than 10", long)
	}
	names = append(names, family, Name{Party: 1, Surname: "LAST", Givens: []string{"LEOMR"}})
	parts, err := BuildParts(KindPNL, "WN0100", "26NOV", "BNA", []Group{{Dest: "MDW", Class: "Y", Names: names}})
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("the list is in %d parts, want 2", len(parts))
	}
	var where []int
	for i, p := range parts {
		if n := len(strings.Split(strings.TrimRight(p, "\n"), "\n")); n > 50+2 {
			t.Errorf("part %d has %d lines", i+1, n)
		}
		m, err := Parse(p)
		if err != nil {
			t.Fatalf("part %d: %v", i+1, err)
		}
		for _, g := range m.Groups {
			for _, n := range g.Names {
				if n.Surname == "NINE" || n.Surname == "LAST" {
					where = append(where, i+1)
				}
			}
		}
	}
	if len(where) != 2 || where[0] != 2 || where[1] != 2 {
		t.Errorf("the family and the name after it are in the parts %v, want part 2 for both", where)
	}

	// An item that is longer than the room of a whole part cannot be
	// cut. It is the only item of its part, and the list is still made.
	huge := Name{Party: 1, Surname: "HUGE", Givens: []string{"ANNMS"}}
	for i := 0; i < 120; i++ {
		huge.Elements = append(huge.Elements, ".R/TKNE HK1 974-20000244"+string(rune('0'+i/100))+string(rune('0'+i/10%10))+string(rune('0'+i%10))+"C1")
	}
	if n := len(NameLines(huge)); n <= 47 {
		t.Fatalf("the long item is %d lines, and the test needs more than the 47 of a part", n)
	}
	parts, err = BuildParts(KindPNL, "WN0100", "26NOV", "BNA", []Group{{Dest: "MDW", Class: "Y", Names: []Name{
		{Party: 1, Surname: "FIRST", Givens: []string{"ANNMS"}}, huge, {Party: 1, Surname: "LAST", Givens: []string{"LEOMR"}}}}})
	if err != nil || len(parts) != 3 {
		t.Fatalf("a list with an item longer than a part: %d parts, %v; want 3 parts", len(parts), err)
	}
	if m, err := Parse(parts[1]); err != nil || len(m.Groups) != 1 || len(m.Groups[0].Names) != 1 || m.Groups[0].Names[0].Surname != "HUGE" {
		t.Errorf("the second part should have the long item alone: %v", err)
	}
}

// Pagination counts the lines a folded item takes, not the item: a cabin of
// families with tickets still fits every part inside the Type B envelope.
func TestPartsCountFoldedLines(t *testing.T) {
	var names []Name
	for i := 0; i < 120; i++ {
		names = append(names, Name{Party: 3, Surname: "FAMILY" + string(rune('A'+i%26)),
			Givens:   []string{"CHRISTOPHERMR", "ELIZABETHMRS", "ALEXANDERMSTR"},
			Elements: []string{".L/ABC123", ".R/TKNE HK1 974-2000024435C1", ".R/TKNE HK1 974-2000024436C1", ".R/TKNE HK1 974-2000024437C1"}})
	}
	parts, err := BuildParts(KindPNL, "WN0100", "26NOV", "BNA", []Group{{Dest: "MDW", Class: "Y", Names: names}})
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for i, p := range parts {
		ls := strings.Split(strings.TrimRight(p, "\n"), "\n")
		if len(ls) > 60 {
			t.Errorf("part %d has %d lines", i+1, len(ls))
		}
		m, err := Parse(p)
		if err != nil {
			t.Fatalf("part %d: %v", i+1, err)
		}
		for _, g := range m.Groups {
			total += len(g.Names)
		}
	}
	if total != 120 || len(parts) < 7 {
		t.Errorf("%d names across %d parts", total, len(parts))
	}
}
