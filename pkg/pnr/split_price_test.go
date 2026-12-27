package pnr

import (
	"testing"
	"time"
)

// The price of a party that is divided. The party has 2 adults and a
// child on 2 segments.
//
//   - Each adult: 60.00 and 40.00 for the segments, base 100.00, taxes
//     21.50, total 121.50.
//   - The child: 45.00 and 30.00, base 75.00, taxes 21.50, total 96.50.
//   - The record: base 275.00, taxes 64.50, total 339.50. 9.00 of the
//     taxes are the carriers' own fees.
//
// The child leaves. The child's record has base 75.00, taxes 21.50 and
// total 96.50. The fees are divided as the taxes: 9.00 times 21.50
// divided by 64.50 is 3.00. The parent has what is left: base 200.00,
// taxes 43.00, total 243.00 and fees 6.00.
//
// The first adult leaves. That record has 100.00, 21.50, 121.50 and fees
// 3.00. The parent has 175.00, 43.00, 218.00 and 6.00, and its shares are
// renumbered: the second adult is passenger 1 and the child passenger 2.
//
// A price with no share for each passenger is divided by the count of
// passengers: 200.01 base and 100.00 taxes with 1.00 of fees, and 1 of 3
// passengers leaves. That record has 66.67, 33.33 and 100.00, and fees
// of 1.00 times 33.33 divided by 100.00, which is 0.33. The parent has
// 133.34, 66.67, 200.01 and 0.67.
func TestDivideDividesThePrice(t *testing.T) {
	priced := func() *PNR {
		p := partyOfThree()
		p.Pricing = &Pricing{
			Currency: "USD", Base: 27500, Taxes: 6450, Total: 33950, CarrierFees: 900, PricedAt: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC),
			Calc: "LON BA NYC 60.00 AA LAX 40.00 USD100.00END",
			Components: []FareComponent{
				{Carrier: "BA", Basis: "YOW", From: 0, To: 0, Amount: 6000},
				{Carrier: "AA", Basis: "QOW", From: 1, To: 1, Amount: 4000},
			},
			Passengers: []PassengerPricing{
				{Ref: 1, Type: "ADT", Bases: []string{"YOW", "QOW"}, Segments: []int64{6000, 4000}, Base: 10000, Taxes: 2150, Total: 12150},
				{Ref: 2, Type: "ADT", Bases: []string{"YOW", "QOW"}, Segments: []int64{6000, 4000}, Base: 10000, Taxes: 2150, Total: 12150},
				{Ref: 3, Type: "CHD", Bases: []string{"YOWCH", "QOWCH"}, Segments: []int64{4500, 3000}, Base: 7500, Taxes: 2150, Total: 9650},
			},
		}
		return p
	}
	type money struct{ base, taxes, total, fees int64 }
	of := func(pr *Pricing) money {
		if pr == nil {
			return money{-1, -1, -1, -1}
		}
		return money{pr.Base, pr.Taxes, pr.Total, pr.CarrierFees}
	}
	shares := func(pr *Pricing) []PassengerPricing {
		if pr == nil {
			return nil
		}
		return pr.Passengers
	}

	// The child leaves.
	p := priced()
	child, err := p.Divide([]int{3}, "CHD001")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := of(child.Pricing), (money{7500, 2150, 9650, 300}); got != want {
		t.Errorf("the child's record is priced %+v, want %+v", got, want)
	}
	if got, want := of(p.Pricing), (money{20000, 4300, 24300, 600}); got != want {
		t.Errorf("the parent is priced %+v, want %+v", got, want)
	}
	if s := shares(child.Pricing); len(s) != 1 || s[0].Ref != 1 || s[0].Type != "CHD" || s[0].Total != 9650 || s[0].Segments[0] != 4500 {
		t.Errorf("the shares of the child's record: %+v", s)
	}
	if s := shares(p.Pricing); len(s) != 2 || s[0].Ref != 1 || s[1].Ref != 2 || s[0].Type != "ADT" || s[1].Type != "ADT" {
		t.Errorf("the shares of the parent: %+v", s)
	}
	// Each record keeps the calculation and the components of 1 adult,
	// and its own copy of them.
	if child.Pricing.Calc != p.Pricing.Calc || child.Pricing.Currency != "USD" || len(child.Pricing.Components) != 2 || !child.Pricing.PricedAt.Equal(p.Pricing.PricedAt) {
		t.Errorf("the child's record has the calculation %q and the components %+v", child.Pricing.Calc, child.Pricing.Components)
	}
	child.Pricing.Components[0].Amount = 1
	if p.Pricing.Components[0].Amount != 6000 {
		t.Error("the 2 records have 1 list of components between them")
	}

	// The first adult leaves, and the parent's shares are renumbered.
	p = priced()
	child, err = p.Divide([]int{1}, "ADT001")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := of(child.Pricing), (money{10000, 2150, 12150, 300}); got != want {
		t.Errorf("the adult's record is priced %+v, want %+v", got, want)
	}
	if got, want := of(p.Pricing), (money{17500, 4300, 21800, 600}); got != want {
		t.Errorf("the parent is priced %+v, want %+v", got, want)
	}
	if s := shares(p.Pricing); len(s) != 2 || s[0].Ref != 1 || s[0].Type != "ADT" || s[0].Total != 12150 || s[1].Ref != 2 || s[1].Type != "CHD" || s[1].Total != 9650 {
		t.Errorf("the shares of the parent: %+v", s)
	}
	if s := shares(child.Pricing); len(s) != 1 || s[0].Ref != 1 || s[0].Type != "ADT" {
		t.Errorf("the shares of the adult's record: %+v", s)
	}

	// A price with no share for each passenger.
	p = partyOfThree()
	p.Pricing = &Pricing{Currency: "USD", Base: 20001, Taxes: 10000, Total: 30001, CarrierFees: 100}
	child, err = p.Divide([]int{2}, "EQL001")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := of(child.Pricing), (money{6667, 3333, 10000, 33}); got != want {
		t.Errorf("with no shares, the record of 1 passenger of 3 is priced %+v, want %+v", got, want)
	}
	if got, want := of(p.Pricing), (money{13334, 6667, 20001, 67}); got != want {
		t.Errorf("with no shares, the parent is priced %+v, want %+v", got, want)
	}
	if len(shares(child.Pricing)) != 0 || len(shares(p.Pricing)) != 0 {
		t.Error("a price with no shares has shares after it is divided")
	}

	// A record with no price has none after it is divided.
	p = partyOfThree()
	if child, err = p.Divide([]int{2}, "NIL001"); err != nil || child.Pricing != nil || p.Pricing != nil {
		t.Errorf("a record with no price: %v, child %+v, parent %+v", err, child.Pricing, p.Pricing)
	}
}
