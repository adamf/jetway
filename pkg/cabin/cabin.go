// Package cabin is the cabins of an aircraft and the booking classes that
// each cabin sells.
//
// An aircraft has up to 4 cabins. Each has a 1 letter code on the load
// messages and in the configuration of an aircraft: F for first, C for
// business, W for premium economy and Y for the main cabin. A booking
// class (a reservation booking designator) belongs to 1 cabin. A carrier
// says which in a table that it files, and the letters differ from one
// carrier to the next: T is a discount of the main cabin at most
// carriers and a premium economy class at some. Standard is the table of
// a carrier that files none, and With makes a carrier's own.
//
// docs/protocols.md names the pages that were read, under "Cabins".
package cabin

import "strings"

// The cabins, from the front of the aircraft.
const (
	First          = "F"
	Business       = "C"
	PremiumEconomy = "W"
	Economy        = "Y"
)

var order = []string{First, Business, PremiumEconomy, Economy}

// Order is the cabins from the front of the aircraft to the back. A
// configuration, a load message and a seat map list them in this order.
func Order() []string { return append([]string(nil), order...) }

// Rank is the place of a cabin from the front: 0 for first and 3 for the
// main cabin. A code that is no cabin has -1.
func Rank(code string) int {
	for i, c := range order {
		if c == code {
			return i
		}
	}
	return -1
}

// Higher reports whether cabin a is in front of cabin b. A move from b to
// a is an upgrade, and a move from a to b is a downgrade.
func Higher(a, b string) bool {
	x, y := Rank(a), Rank(b)
	return x >= 0 && y >= 0 && x < y
}

// Table is a carrier's booking classes by cabin: the class letter, and
// the cabin that sells it. A class that the table does not name is of
// the main cabin.
type Table map[string]string

// Standard is the table of a carrier that files none. First has R, P, F
// and A. Business has J, C, D, I and Z. Premium economy has W. Each other
// letter is of the main cabin.
func Standard() Table {
	t := Table{}
	for _, c := range []string{"R", "P", "F", "A"} {
		t[c] = First
	}
	for _, c := range []string{"J", "C", "D", "I", "Z"} {
		t[c] = Business
	}
	t["W"] = PremiumEconomy
	return t
}

var standard = Standard()

// With is the table with some classes in another cabin. The table itself
// is not changed.
func (t Table) With(code string, classes ...string) Table {
	out := make(Table, len(t)+len(classes))
	for k, v := range t {
		out[k] = v
	}
	for _, c := range classes {
		out[strings.ToUpper(c)] = code
	}
	return out
}

// Of is the cabin that sells a booking class. A nil table is Standard.
func (t Table) Of(class string) string {
	if t == nil {
		t = standard
	}
	if c, ok := t[strings.ToUpper(class)]; ok {
		return c
	}
	return Economy
}

// Of is the cabin of a booking class in Standard.
func Of(class string) string { return standard.Of(class) }

// Seats is the cabin that seats a passenger of a booked cabin on an
// aircraft that has not each cabin: the booked cabin when the aircraft
// has it, then the nearest cabin behind it, and then the nearest in
// front. has reports whether the aircraft has a cabin. An aircraft with
// no cabin at all gives the main cabin.
func Seats(booked string, has func(code string) bool) string {
	r := Rank(booked)
	if r < 0 {
		r = len(order) - 1
	}
	for i := r; i < len(order); i++ {
		if has(order[i]) {
			return order[i]
		}
	}
	for i := r - 1; i >= 0; i-- {
		if has(order[i]) {
			return order[i]
		}
	}
	return Economy
}

// Others is the cabins that take a passenger whom the booked cabin
// cannot seat, in the order in which an airport tries them: each cabin
// in front, the nearest first, and then each cabin behind, the nearest
// first. A passenger moves up before any passenger moves down.
func Others(booked string) []string {
	r := Rank(booked)
	if r < 0 {
		return nil
	}
	var out []string
	for i := r - 1; i >= 0; i-- {
		out = append(out, order[i])
	}
	for i := r + 1; i < len(order); i++ {
		out = append(out, order[i])
	}
	return out
}
