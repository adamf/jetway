package fare

import (
	"fmt"
	"sort"
	"strings"
)

// A carrier sells 1 cabin as several products. Each product is a brand:
// a name, a place on the carrier's ladder, and what the price includes.
// The fares of a market are filed for a booking class as before, and each
// fare names the brand that it is a fare of. 2 fares of 1 class and 2
// brands differ in their amount and in their rules.
//
// The structure is the one that the public pages of the industry show
// for ATPCO's Branded Fares data. An airline files a brand with a code
// and a name. Each brand is a tier in relation to the other brands of the
// airline's programme. What a brand includes is filed as optional
// services of the type for branded fares, each with a sub code and a
// commercial name, and each is included, chargeable or not offered. A
// carrier's own data says which fares are fares of a brand: Delta's page
// for agents names a character of the fare basis code, the fare type
// code and the booking code. ATPCO's record layouts are licensed, were
// not read, and are not reproduced here. docs/protocols.md has each page
// that was read. This package has the structure, and the caller supplies
// the brands and the fares.

// Application says how a brand has a service. The 3 values are those of
// the inclusion of a brand attribute in Travelport's pricing API. ATPCO's
// own letters for them were not read on any page.
type Application string

const (
	// Included is a service that the brand has at no additional charge.
	Included Application = "included"
	// Chargeable is a service that the brand has at a cost.
	Chargeable Application = "chargeable"
	// NotOffered is a service that the brand does not have.
	NotOffered Application = "not offered"
)

// Known reports whether the application is 1 of the 3.
func (a Application) Known() bool {
	return a == Included || a == Chargeable || a == NotOffered
}

// Feature is 1 service of a brand: its code in the carrier's price list
// (pkg/ancillary), and whether the brand includes it.
type Feature struct {
	Service     string      `json:"service"`
	Application Application `json:"application"`
	// Text is the feature as a seller shows it.
	Text string `json:"text,omitempty"`
}

// Brand is 1 product of a carrier's ladder.
type Brand struct {
	Carrier string `json:"carrier,omitempty"`
	// Code is the brand's code, and Name its name as a seller shows it.
	Code string `json:"code"`
	Name string `json:"name,omitempty"`
	// Program is the code of the carrier's programme that the brand is a
	// tier of, where the carrier has more than 1.
	Program string `json:"program,omitempty"`
	// Cabin is the compartment that the brand is sold in: F, C or Y.
	Cabin string `json:"cabin,omitempty"`
	// Tier is the brand's place on the ladder of its cabin. 1 is the
	// lowest.
	Tier int `json:"tier"`
	// Baggage is the free baggage allowance of the brand, as a ticket
	// prints it: 0PC, 1PC, 23K. Empty is not stated.
	Baggage string `json:"baggage,omitempty"`
	// Features is what the brand gives, service by service.
	Features []Feature `json:"features,omitempty"`
}

// Has is how the brand has a service. ok is false when the brand does
// not say.
func (b Brand) Has(service string) (Application, bool) {
	for _, f := range b.Features {
		if strings.EqualFold(f.Service, service) {
			return f.Application, true
		}
	}
	return "", false
}

// Validate reports the first thing wrong with a brand: no code, a tier
// under 1, a feature with no service, or an application that is not one
// of the 3.
func (b Brand) Validate() error {
	switch {
	case strings.TrimSpace(b.Code) == "":
		return fmt.Errorf("fare: a brand has no code")
	case b.Tier < 1:
		return fmt.Errorf("fare: brand %s has tier %d, and the lowest tier is 1", b.Code, b.Tier)
	}
	for _, f := range b.Features {
		if f.Service == "" {
			return fmt.Errorf("fare: brand %s has a feature with no service", b.Code)
		}
		if !f.Application.Known() {
			return fmt.Errorf("fare: brand %s has %s as %q, which is not included, chargeable or not offered", b.Code, f.Service, f.Application)
		}
	}
	return nil
}

// Brander is a Tariff that sells by brand: it knows the brands of a
// carrier. A tariff with no brands does not implement it.
type Brander interface {
	Brands(carrier string) []Brand
}

// BrandOf is a carrier's brand by its code, from a tariff that has
// brands.
func BrandOf(t Tariff, carrier, code string) (Brand, bool) {
	br, ok := t.(Brander)
	if !ok {
		return Brand{}, false
	}
	for _, b := range br.Brands(carrier) {
		if strings.EqualFold(b.Code, code) {
			return b, true
		}
	}
	return Brand{}, false
}

// Ladder is the brands of 1 cabin in the order of their tiers, the
// lowest first. 2 brands of 1 tier keep the order in which they were
// given.
func Ladder(brands []Brand, cabin string) []Brand {
	var out []Brand
	for _, b := range brands {
		if strings.EqualFold(b.Cabin, cabin) {
			out = append(out, b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tier < out[j].Tier })
	return out
}
