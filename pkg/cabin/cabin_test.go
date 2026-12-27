package cabin

import (
	"reflect"
	"testing"
)

func TestACabinHasItsClasses(t *testing.T) {
	for class, want := range map[string]string{"F": "F", "A": "F", "P": "F", "R": "F", "J": "C", "C": "C", "D": "C", "I": "C", "Z": "C",
		"W": "W", "Y": "Y", "B": "Y", "T": "Y", "E": "Y", "N": "Y", "w": "W", "": "Y"} {
		if got := Of(class); got != want {
			t.Errorf("class %q is of cabin %q, want %q", class, got, want)
		}
	}
	// A carrier's own table: T and E are premium economy at British
	// Airways. The standard table is not changed.
	own := Standard().With(PremiumEconomy, "T", "e")
	if own.Of("T") != "W" || own.Of("E") != "W" || own.Of("Y") != "Y" || own.Of("J") != "C" {
		t.Errorf("the carrier's own table has T in %q, E in %q, Y in %q, J in %q", own.Of("T"), own.Of("E"), own.Of("Y"), own.Of("J"))
	}
	if Of("T") != "Y" {
		t.Errorf("the standard table has T in %q after a carrier's own table was made", Of("T"))
	}
	var none Table
	if none.Of("W") != "W" {
		t.Errorf("a nil table has W in %q, want the standard's W", none.Of("W"))
	}
}

func TestTheCabinsAreInOrderFromTheFront(t *testing.T) {
	if got := Order(); !reflect.DeepEqual(got, []string{"F", "C", "W", "Y"}) {
		t.Fatalf("the cabins are %v", got)
	}
	if !Higher("W", "Y") || !Higher("F", "C") || Higher("Y", "W") || Higher("C", "C") || Higher("X", "Y") || Higher("C", "Q") {
		t.Errorf("Higher: W over Y %v, F over C %v, Y over W %v, C over C %v, X over Y %v, C over Q %v",
			Higher("W", "Y"), Higher("F", "C"), Higher("Y", "W"), Higher("C", "C"), Higher("X", "Y"), Higher("C", "Q"))
	}
	if Rank("W") != 2 || Rank("Q") != -1 {
		t.Errorf("premium economy has rank %d and Q has %d", Rank("W"), Rank("Q"))
	}
}

// An aircraft of 2 cabins, C and Y. A first class passenger sits in
// business, which is the nearest cabin behind first. A premium economy
// passenger sits in the main cabin and not in business: a booking is not
// seated in front of its cabin when a cabin behind it exists.
func TestAnAircraftSeatsACabinThatItHasNot(t *testing.T) {
	two := func(c string) bool { return c == "C" || c == "Y" }
	for booked, want := range map[string]string{"F": "C", "C": "C", "W": "Y", "Y": "Y", "?": "Y"} {
		if got := Seats(booked, two); got != want {
			t.Errorf("a passenger of %q sits in %q on an aircraft of C and Y, want %q", booked, got, want)
		}
	}
	// An aircraft with first and business alone: the main cabin's
	// passenger sits in business, the nearest in front.
	front := func(c string) bool { return c == "F" || c == "C" }
	if got := Seats("Y", front); got != "C" {
		t.Errorf("a passenger of Y sits in %q on an aircraft of F and C, want C", got)
	}
	if got := Seats("W", func(string) bool { return false }); got != "Y" {
		t.Errorf("an aircraft with no cabin seats in %q", got)
	}
}

// A main cabin passenger with no seat is tried in premium economy, then
// business, then first. A business passenger is tried in first, and then
// behind: premium economy before the main cabin.
func TestAPassengerMovesUpBeforeDown(t *testing.T) {
	for booked, want := range map[string][]string{
		"Y": {"W", "C", "F"}, "W": {"C", "F", "Y"}, "C": {"F", "W", "Y"}, "F": {"C", "W", "Y"}, "Q": nil} {
		if got := Others(booked); !reflect.DeepEqual(got, want) {
			t.Errorf("a passenger of %q is tried in %v, want %v", booked, got, want)
		}
	}
}
