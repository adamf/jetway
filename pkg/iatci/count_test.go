package iatci

import "testing"

// The pieces and the weight of a passenger's bags in a message are
// counts with a bound. A receiver makes 1 bag for each piece: before
// v0.1.143 a through check-in with 300,000 pieces made 300,000 bags
// and allocated 361 MiB. A count that is no number of pieces is read as
// none.
func TestACountOfBagsHasABound(t *testing.T) {
	for text, want := range map[string]int{
		"0": 0, "2": 2, "99": 99, "100": 0, "300000": 0, "-1": 0, "": 0, "x": 0,
		"99999999999999999999": 0,
	} {
		if got := countUpTo(text, MaxPieces); got != want {
			t.Errorf("the pieces %q are read as %d, want %d", text, got, want)
		}
	}
	if got := countUpTo("9999", MaxWeight); got != 9999 {
		t.Errorf("a weight of 9999 is read as %d", got)
	}
	if got := countUpTo("10000", MaxWeight); got != 0 {
		t.Errorf("a weight of 10000 is read as %d, want 0", got)
	}
}
