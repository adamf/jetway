package store

import (
	"strings"

	"github.com/adamf/jetway/pkg/pnr"
)

// The keys of a record.
//
// The PostgreSQL store finds records by what they hold: a flight, a
// ticket, the locator of another system. It keeps those as short strings
// in the column pnr.keys, an array with a GIN index, and each lookup asks
// for the records whose array has 1 key. A key narrows. The function that
// decided before decides still: SegmentOnFlight for a flight, pnrOnDay
// for a day.
//
// The forms of a key. Each part is the text of the record as it is, but
// where this list says otherwise:
//
//	F|carrier|number|DATE   a segment, by flight and wire date
//	N|carrier|number        a segment, by flight on any date
//	D|carrier|DATE          a segment, by carrier and wire date
//	T|code|serial           a ticket: the airline code and the serial number
//	L|value                 the locator of another system, from any owner
//	O|owner|value           the locator of another system, from 1 owner
//
// number is the flight number with no leading zero, and 0 for a number
// that is only zeros: UA7, UA007 and UA0007 are 1 flight. DATE is the wire
// date with its letters from a to z in capitals: 24jan and 24JAN are 1
// date. A segment has its keys whatever its type and its status, and a
// cancelled record keeps its keys: the lookup of each record that was ever
// on a flight reads the same keys. A segment with no carrier, no number or
// no date has no key that needs the part that is absent.
//
// 2 functions make the keys, and they make the same keys:
// TestTheKeysOfARecordAreTheSameInGoAndInSQL holds them to it. recordKeys
// makes them here for each row that the store inserts: a record that is
// created, a record that is divided off, and each record of a load.
// jetway_pnr_keys makes them in the database (migration 0010): a trigger
// makes the keys again when the state of a row changes, and a second
// trigger fills the keys of a row that comes with none. A process of an
// older version that writes to a migrated database thus writes records
// that the lookups find.
//
// Before the keys, the lookups asked for the records whose whole state
// contains a part (state @> ...), with a GIN index of each path of the
// state. That index was the largest part of the cost of a write. The
// flight number of such a lookup matched in 3 spellings and no other, and
// the wire date matched in capitals only.

// recordKeys is the keys of a record. A key can come 2 times.
func recordKeys(p *pnr.PNR) []string {
	keys := make([]string, 0, 3*len(p.Segments)+len(p.Tickets)+2*len(p.Locators))
	for i := range p.Segments {
		sg := &p.Segments[i]
		date := upperASCII(sg.WireDate)
		if sg.Carrier != "" && sg.FlightNum != "" {
			number := flightNumberKey(sg.FlightNum)
			if date != "" {
				keys = append(keys, "F|"+sg.Carrier+"|"+number+"|"+date)
			}
			keys = append(keys, "N|"+sg.Carrier+"|"+number)
		}
		if sg.Carrier != "" && date != "" {
			keys = append(keys, "D|"+sg.Carrier+"|"+date)
		}
	}
	for i := range p.Tickets {
		n := p.Tickets[i].Number
		if n.AirlineCode != "" || n.Serial != "" {
			keys = append(keys, keyOfTicket(n.AirlineCode, n.Serial))
		}
	}
	for _, l := range p.Locators {
		if l.Value == "" {
			continue
		}
		keys = append(keys, keyOfLocator("", l.Value))
		if l.Owner != "" {
			keys = append(keys, keyOfLocator(l.Owner, l.Value))
		}
	}
	return keys
}

// flightNumberKey is a flight number as a key has it.
func flightNumberKey(number string) string {
	if n := strings.TrimLeft(number, "0"); n != "" {
		return n
	}
	return "0"
}

// keyOfFlight is the key of a flight on a wire date, and of a flight on any
// date when the date is empty.
func keyOfFlight(carrier, number, wireDate string) string {
	if wireDate == "" {
		return "N|" + carrier + "|" + flightNumberKey(number)
	}
	return "F|" + carrier + "|" + flightNumberKey(number) + "|" + upperASCII(wireDate)
}

// keyOfDay is the key of a carrier's segments on a wire date.
func keyOfDay(carrier, wireDate string) string {
	return "D|" + carrier + "|" + upperASCII(wireDate)
}

// keyOfTicket is the key of a ticket number.
func keyOfTicket(airlineCode, serial string) string {
	return "T|" + airlineCode + "|" + serial
}

// keyOfLocator is the key of the locator of another system: from 1 owner,
// or from any owner when the owner is empty.
func keyOfLocator(owner, value string) string {
	if owner == "" {
		return "L|" + value
	}
	return "O|" + owner + "|" + value
}

// upperASCII is s with its letters from a to z in capitals. No other
// character changes: the database makes the same key with upper() in the
// collation "C", which changes those letters and no other.
func upperASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'a' && c <= 'z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'a' && c <= 'z' {
					b[j] = c - 'a' + 'A'
				}
			}
			return string(b)
		}
	}
	return s
}
