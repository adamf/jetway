package pnr

import (
	"strings"
)

// The service requests of a frequent flyer programme. Travelport's list
// of codes gives FQTV as "Frequent Traveler", FQTR as "FQTV Redemption",
// FQTS as "FQTV Status" and FQTU as "Frequent traveler with upgrade and
// mileage accrual". A public list of Amadeus's codes gives FQTV as the
// number for mileage accrual and FQTR as the number for a redemption.
const (
	SSRFrequentFlyer = "FQTV"
	SSRRedemption    = "FQTR"
	SSRUpgrade       = "FQTU"
	SSRStatus        = "FQTS"
)

// IsFrequentFlyerSSR reports whether a service request code carries a
// member's number.
func IsFrequentFlyerSSR(code string) bool {
	switch strings.ToUpper(code) {
	case SSRFrequentFlyer, SSRRedemption, SSRUpgrade, SSRStatus:
		return true
	}
	return false
}

// FrequentFlyer is a member's number in an airline's programme.
type FrequentFlyer struct {
	// Carrier is the airline whose programme it is, and Number the
	// member's number in it.
	Carrier string `json:"carrier"`
	Number  string `json:"number"`
}

// String is the number as Passenger.FrequentFlyer keeps it: BA:12345678.
func (f FrequentFlyer) String() string { return f.Carrier + ":" + f.Number }

// ParseFrequentFlyer reads a member's number. It reads the form that a
// record keeps, BA:12345678. It reads the free text of a service request,
// where the airline's code is before the number, AA1234567, and the
// passenger can be named after a hyphen: US1234567-2.1,
// DL0123456789-SMITH/ROBERT. It reads the form of a name list, with a
// space: AI 43211.
func ParseFrequentFlyer(s string) (FrequentFlyer, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if i := strings.Index(s, "-"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) < 2 {
		return FrequentFlyer{}, false
	}
	f := FrequentFlyer{Carrier: s[:2], Number: strings.TrimSpace(strings.TrimPrefix(s[2:], ":"))}
	if i := strings.IndexAny(f.Number, " /"); i >= 0 {
		// A name or a status after the number is not a part of it.
		f.Number = f.Number[:i]
	}
	letter := false
	for _, r := range f.Carrier {
		switch {
		case r >= 'A' && r <= 'Z':
			letter = true
		case r >= '0' && r <= '9':
		default:
			return FrequentFlyer{}, false
		}
	}
	if !letter || f.Number == "" {
		return FrequentFlyer{}, false
	}
	for _, r := range f.Number {
		if !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
			return FrequentFlyer{}, false
		}
	}
	return f, true
}

// FrequentFlyerSSR is the service request that carries a member's number
// to an airline: the code, the airline that the request is for, and the
// passenger. The free text is the programme's airline and the number,
// with nothing between them.
func FrequentFlyerSSR(code, airline string, f FrequentFlyer, paxRef int) SSR {
	return SSR{Code: strings.ToUpper(code), Carrier: strings.ToUpper(airline), Status: "HK", Count: 1, PaxRef: paxRef, Text: f.Carrier + f.Number}
}

// FrequentFlyers is a passenger's numbers, each read.
func (p Passenger) FrequentFlyers() []FrequentFlyer {
	var out []FrequentFlyer
	for _, s := range p.FrequentFlyer {
		if f, ok := ParseFrequentFlyer(s); ok {
			out = append(out, f)
		}
	}
	return out
}

// FrequentFlyerOf is a passenger's number in an airline's programme.
func (p Passenger) FrequentFlyerOf(carrier string) (FrequentFlyer, bool) {
	for _, f := range p.FrequentFlyers() {
		if strings.EqualFold(f.Carrier, carrier) {
			return f, true
		}
	}
	return FrequentFlyer{}, false
}

// ReadFrequentFlyers puts the numbers that the record's service requests
// carry on its passengers. A request names its passenger. A request that
// names none is of the passenger of a record with 1 passenger, and is
// left alone on a record with more. A number that the passenger has
// already is not added again. It reports how many numbers it added.
func (p *PNR) ReadFrequentFlyers() int {
	added := 0
	for _, s := range p.SSRs {
		if !IsFrequentFlyerSSR(s.Code) {
			continue
		}
		f, ok := ParseFrequentFlyer(s.Text)
		if !ok {
			continue
		}
		var pax *Passenger
		for i := range p.Passengers {
			if p.Passengers[i].Ref == s.PaxRef && s.PaxRef != 0 {
				pax = &p.Passengers[i]
			}
		}
		if pax == nil && s.PaxRef == 0 && len(p.Passengers) == 1 {
			pax = &p.Passengers[0]
		}
		if pax == nil {
			continue
		}
		if _, has := pax.FrequentFlyerOf(f.Carrier); has {
			continue
		}
		pax.FrequentFlyer = append(pax.FrequentFlyer, f.String())
		added++
	}
	return added
}
