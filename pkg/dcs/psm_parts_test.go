package dcs

import (
	"fmt"
	"strings"
	"testing"
)

// A PSM of 30 passengers in the main cabin for 1 destination, each with a
// connection and 1 service, is 3 lines a passenger: 90 lines of names, and
// a part has 50 lines. Each part reads alone: it has the destination and
// the class above its first name, and no part begins with the connection
// of a passenger whose name is in the part before. The 30 passengers come
// back with their cabin and their connection.
//
// Until v0.1.141 the line of the connection was an item of its own for
// the cut of the parts, and the class line was in the body. The second
// part of such a message began with a connection, and the reader refused
// it: "PSM line "BA0178J16BOS" not understood".
func TestAPSMOfManyPartsReadsInEachPart(t *testing.T) {
	f := &Flight{Key: testKey, Dest: "JFK", Version: "C32Y258"}
	f.Cabin = DefaultFleet().Types["789"].Cabin.instance()
	for i := 0; i < 30; i++ {
		f.Passengers = append(f.Passengers, &Passenger{ID: i + 1, Surname: fmt.Sprintf("PAX%c%c", 'A'+i/26, 'A'+i%26), Given: "ANNMS",
			Compartment: "Y", Dest: "JFK", Seat: fmt.Sprintf("%dA", 10+i), Status: StatusBoarded, Class: "Y",
			SSRs:   []SSR{{Code: "WCHR"}},
			Onward: &Connection{Flight: "BA0178", Date: "16DEC", Dest: "BOS", Class: "Y"}})
	}
	parts := BuildPSM(f)
	if len(parts) != 3 {
		t.Fatalf("the message has %d parts, want 3: 96 lines in parts of 50", len(parts))
	}
	got := 0
	for i, part := range parts {
		lines := strings.Split(part, "\n")
		if len(lines) > linesPerPart {
			t.Errorf("part %d has %d lines, want %d at the most", i+1, len(lines), linesPerPart)
		}
		if lines[2] != "-JFK 30PAX/30SSR" {
			t.Errorf("part %d begins with %q under its header, want the destination", i+1, lines[2])
		}
		// The class is above the first name of each part.
		first := -1
		for j, ln := range lines {
			if strings.HasPrefix(ln, "1PAX") {
				first = j
				break
			}
		}
		if first < 1 || lines[first-1] != "Y CLASS 30PAX/30SSR" {
			t.Errorf("part %d has %q above its first name, want the class line", i+1, lines[max(first-1, 0)])
		}
		m, err := ParsePSM(part)
		if err != nil {
			t.Fatalf("part %d does not read: %v", i+1, err)
		}
		for _, g := range m.Groups {
			for _, p := range g.Passengers {
				got++
				if p.Compartment != "Y" || p.Onward != "BA0178Y16BOS" || len(p.Services) != 1 {
					t.Errorf("part %d: %s has the cabin %q, the connection %q and %d services", i+1, p.Surname, p.Compartment, p.Onward, len(p.Services))
				}
			}
		}
	}
	if got != 30 {
		t.Errorf("the parts have %d passengers, want 30", got)
	}
	// The business cabin has nobody with a service. The message says so 1
	// time, in the first part, between the counts and the main cabin.
	first := strings.Split(parts[0], "\n")
	if n := strings.Count(strings.Join(parts, "\n"), "C CLASS NIL"); n != 1 || first[4] != "C CLASS NIL" || first[5] != "Y CLASS 30PAX/30SSR" {
		t.Errorf("the message has %d lines C CLASS NIL, and part 1 has %q and %q under the counts", n, first[4], first[5])
	}
}
