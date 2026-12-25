package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/fare"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// brandedTariff sells class K from London to New York as 2 brands: Basic
// at 300.00 with no bag, and Flex at 520.00 with 1 bag.
func brandedTariff() *fare.Filing {
	usd := func(c int64) fare.Money { return fare.Money{Amount: c, Currency: "USD"} }
	return &fare.Filing{
		Filed: []fare.Fare{
			{Carrier: "BA", Origin: "LHR", Destination: "JFK", Class: "K", Basis: "KBASIC", Brand: "BASIC", OneWay: usd(30000), Rule: fare.Rule{NoChanges: true}},
			{Carrier: "BA", Origin: "LHR", Destination: "JFK", Class: "K", Basis: "KFLEX", Brand: "FLEX", OneWay: usd(52000), Rule: fare.Rule{Refundable: true}},
		},
		Products: []fare.Brand{
			{Carrier: "BA", Code: "BASIC", Cabin: "Y", Tier: 1, Baggage: "0PC"},
			{Carrier: "BA", Code: "FLEX", Cabin: "Y", Tier: 2, Baggage: "1PC"},
		},
	}
}

// A booking in a brand is priced at that brand's fare. The record has
// the brand on its segment and on its fare component, and the ticket's
// coupon has the brand's baggage allowance. Class K in Flex is 520.00,
// and in no brand it is the cheapest fare of the class, Basic at 300.00.
func TestABookingInABrandKeepsTheBrand(t *testing.T) {
	ctx := context.Background()
	gds, _ := wire(t, "BA", store.FormatTypeB)
	gds.gw.Tariff = brandedTariff()
	book := func(brand string) *pnr.PNR {
		t.Helper()
		res, err := gds.gw.Book(ctx, &BookingRequest{
			Passengers: []BookingPassenger{{Surname: "BRAND", Given: "ANN", Title: "MS"}},
			Segments:   []BookingSegment{{Carrier: "BA", FlightNum: "0175", Class: "K", Brand: brand, Date: pnr.FormatDate(dayAhead(40)), Board: "LHR", Off: "JFK", Seats: 1}},
			Agent:      "test", Channel: "test",
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.PNR
	}
	for _, c := range []struct {
		asked, brand, basis, bags string
		cents                     int64
	}{{"flex", "FLEX", "KFLEX", "1PC", 52000}, {"", "BASIC", "KBASIC", "0PC", 30000}} {
		rec := book(c.asked)
		seg := rec.Segments[0]
		if rec.Pricing == nil || rec.Pricing.Base != c.cents || seg.Brand != c.brand || seg.FareBasis != c.basis {
			t.Fatalf("booked in %q: priced %+v, segment brand %q basis %q", c.asked, rec.Pricing, seg.Brand, seg.FareBasis)
		}
		if comp := rec.Pricing.Components; len(comp) != 1 || comp[0].Brand != c.brand {
			t.Errorf("booked in %q: the fare component is %+v", c.asked, comp)
		}
		ticketed, err := gds.gw.IssueTickets(ctx, rec.RecordLocator, IssueOptions{AirlineCode: "125", IssuedBy: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if got := ticketed.Tickets[0].Coupons[0].Baggage; got != c.bags {
			t.Errorf("booked in %q: the coupon's allowance is %q, want %s", c.asked, got, c.bags)
		}
	}
	// A brand that the class has no fare of refuses the booking.
	_, err := gds.gw.Book(ctx, &BookingRequest{
		Passengers: []BookingPassenger{{Surname: "BRAND", Given: "BOB", Title: "MR"}},
		Segments:   []BookingSegment{{Carrier: "BA", FlightNum: "0175", Class: "K", Brand: "PLUS", Date: pnr.FormatDate(dayAhead(40)), Board: "LHR", Off: "JFK", Seats: 1}},
		Agent:      "test", Channel: "test",
	})
	if err == nil {
		t.Fatal("a booking in a brand with no fare was taken")
	}
}

// A seller's quote is stored only for the brand that the booking names.
// A booking in Flex with a quote of the Basic fare is refused.
func TestAQuoteOfAnotherBrandIsRefused(t *testing.T) {
	ctx := context.Background()
	gds, _ := wire(t, "BA", store.FormatTypeB)
	gds.gw.Tariff = brandedTariff()
	gds.gw.AcceptQuotes = true
	dep := dayAhead(40)
	quote := func(brand string) *fare.Quote {
		q, err := fare.Price(gds.gw.Tariff, fare.Request{Passengers: []fare.PaxType{fare.Adult},
			Segments: []fare.Segment{{Carrier: "BA", FlightNum: "0175", Origin: "LHR", Destination: "JFK", Class: "K", Depart: dep, Brand: brand}}})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	req := func(brand string, q *fare.Quote) *BookingRequest {
		return &BookingRequest{
			Passengers: []BookingPassenger{{Surname: "QUOTED", Given: "ANN", Title: "MS"}},
			Segments:   []BookingSegment{{Carrier: "BA", FlightNum: "0175", Class: "K", Brand: brand, Date: pnr.FormatDate(dep), Board: "LHR", Off: "JFK", Seats: 1}},
			Agent:      "test", Channel: "test", Quote: q,
		}
	}
	if _, err := gds.gw.Book(ctx, req("FLEX", quote("BASIC"))); err == nil || !strings.Contains(err.Error(), "brand") {
		t.Fatalf("a Flex booking took a quote of the Basic fare: %v", err)
	}
	res, err := gds.gw.Book(ctx, req("FLEX", quote("FLEX")))
	if err != nil {
		t.Fatal(err)
	}
	if res.PNR.Pricing.Base != 52000 || res.PNR.Segments[0].Brand != "FLEX" {
		t.Errorf("the Flex quote: %+v, brand %q", res.PNR.Pricing, res.PNR.Segments[0].Brand)
	}
	// A booking that names no brand takes the brand of the quote.
	res, err = gds.gw.Book(ctx, req("", quote("FLEX")))
	if err != nil {
		t.Fatal(err)
	}
	if res.PNR.Segments[0].Brand != "FLEX" {
		t.Errorf("a booking with no brand and a Flex quote has the brand %q", res.PNR.Segments[0].Brand)
	}
}
