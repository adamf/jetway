package inventory

import (
	"math"
	"testing"
)

// yq is a record of 1 frame and 2 classes that are sold apart: Y at 300
// and Q at 100, each on sale for half the frame. With Q the lowest on
// sale the frame books 6 in Q and 2 in Y, and with Y alone it books 2
// in Y. So a whole frame draws 4 at 300 and, with Q on sale, 12 more at
// 100: the strategies' points are (4, 1200) and (16, 2400), both on the
// hull, and opening Q adds 12 at 100.
func yq() *History {
	h := NewHistory([]string{"Y", "Q"}, 1)
	l := h.Begin()
	l.Expose(0, "Q", 30)
	l.Sale(0, "Q", "Q", 6, 600)
	l.Sale(0, "Q", "Y", 2, 600)
	l.Expose(0, "Y", 30)
	l.Sale(0, "Y", "Y", 2, 600)
	h.Record(l)
	return h
}

var yqFare = func(c string) float64 { return map[string]float64{"Y": 300, "Q": 100}[c] }

// An analyst's influence changes the forecast for one question and
// leaves the record as it was.
func TestAnInfluenceChangesTheForecastAndNotTheRecord(t *testing.T) {
	h := yq()
	plain := h.ToCome(0, 1, yqFare)
	if plain[0].Mean != 4 || plain[1].Mean != 12 || plain[0].Fare != 300 || plain[1].Fare != 100 {
		t.Fatalf("the record forecasts %+v, want 4 at 300 and 12 at 100", plain)
	}
	// Half as many again in Y, and Q as it is.
	more := Influence{Demand: func(frame int, class string) float64 {
		if class == "Y" {
			return 1.5
		}
		return 1
	}}
	got := h.ToComeUnder(more, 0, 1, yqFare)
	if got[0].Mean != 6 || got[1].Mean != 12 {
		t.Errorf("with Y multiplied by 1.5 the forecast is %+v, want 6 and 12", got)
	}
	// EMSRb holds back for Q the Y demand that is worth more: its mean
	// plus its deviation times the normal quantile of 1 - 100/300. The
	// mean is 4 by the record and 6 under the influence.
	z := normalQuantile(1 - 100.0/300)
	for _, c := range []struct {
		in   Influence
		mean float64
	}{{Influence{}, 4}, {more, 6}} {
		want := c.mean + math.Sqrt(c.mean)*z
		if p := h.ControlsUnder(c.in, 0, 1, yqFare)[1].Protect; math.Abs(p-want) > 1e-9 {
			t.Errorf("with %.0f of Y to come, %.4f seats are held back from Q, want %.4f", c.mean, p, want)
		}
	}
	// An answer that is not a multiplier changes nothing.
	odd := Influence{Demand: func(int, string) float64 { return math.NaN() }}
	if d := h.ToComeUnder(odd, 0, 1, yqFare); d[0].Mean != 4 {
		t.Errorf("a multiplier that is not a number gave %v of Y, want 4", d[0].Mean)
	}
	none := Influence{Demand: func(int, string) float64 { return 0 }}
	if d := h.ToComeUnder(none, 0, 1, yqFare); d[0].Mean != 0 || d[1].Mean != 0 {
		t.Errorf("a multiplier of 0 left %+v to come", d)
	}
	// Another reading of the record, for one question: class by class,
	// Q's 6 bookings in half a frame are 12, and Y's 4 in a whole frame
	// are 4. The record's own method is as it was.
	un := Unconstrained
	d := h.ToComeUnder(Influence{Method: &un}, 0, 1, yqFare)
	if d[0].Mean != 4 || d[1].Mean != 12 {
		t.Errorf("read unconstrained for one question: %+v, want 4 and 12", d)
	}
	sales := SalesAsDemand
	if d := h.ToComeUnder(Influence{Method: &sales}, 0, 1, yqFare); d[0].Mean != 4 || d[1].Mean != 6 {
		t.Errorf("read as sales for one question: %+v, want 4 and 6", d)
	}
	if h.Method != FareAdjusted {
		t.Errorf("the record's method changed to %v", h.Method)
	}
	if again := h.ToCome(0, 1, yqFare); again[0].Mean != 4 || again[1].Mean != 12 {
		t.Errorf("after the influences the record forecasts %+v, want 4 and 12 as before", again)
	}
}

// The forecast frame by frame adds up to what is still to come, and the
// protection for a request of a class's own value is the class's.
func TestTheForecastByFrameAndTheProtectionForAValue(t *testing.T) {
	h := NewHistory([]string{"Y", "M", "Q"}, 3)
	h.Spread = 1.5
	fare := func(c string) float64 { return map[string]float64{"Y": 400, "M": 250, "Q": 120}[c] }
	// 6 departures. Q is the lowest on sale early, M in the middle, and Y
	// alone at the end, with some of each strategy in every frame.
	for dep := 0; dep < 6; dep++ {
		l := h.Begin()
		for f := 0; f < 3; f++ {
			l.Expose(f, "Q", float64(3-f))
			l.Sale(f, "Q", "Q", 9-3*f, float64(9-3*f)*120)
			l.Sale(f, "Q", "M", 2, 500)
			l.Sale(f, "Q", "Y", 1, 400)
			l.Expose(f, "M", 1)
			l.Sale(f, "M", "M", 2, 500)
			l.Sale(f, "M", "Y", 1, 400)
			l.Expose(f, "Y", float64(1+f))
			l.Sale(f, "Y", "Y", 1+f, float64(1+f)*400)
		}
		h.Record(l)
	}
	demand, value := h.ByFrame(Influence{}, fare)
	for from := 0; from < 3; from++ {
		for c, d := range h.ToCome(from, 1, fare) {
			var mean, revenue float64
			for f := from; f < 3; f++ {
				mean += demand[f][c]
				revenue += demand[f][c] * value[f][c]
			}
			if math.Abs(mean-d.Mean) > 1e-9 || (mean > 0 && math.Abs(revenue/mean-d.Fare) > 1e-9) {
				t.Errorf("from frame %d, %s by frame is %.4f at %.2f and to come is %.4f at %.2f", from, d.Class, mean, revenue/mean, d.Mean, d.Fare)
			}
		}
	}
	// A request worth exactly what a class is worth is held back from as
	// the class is. A request worth more than every class is held back
	// from by nothing, and one worth nothing is never sold.
	for from := 0; from < 3; from++ {
		p := h.ProtectionUnder(Influence{}, from, 1, fare)
		for _, c := range h.Controls(from, 1, fare) {
			if c.Closed {
				continue
			}
			if got := p.For(c.Value); math.Abs(got-c.Protect) > 1e-9 {
				t.Errorf("from frame %d, a request worth %s's %.2f is held back from by %.4f seats and the class by %.4f", from, c.Class, c.Value, got, c.Protect)
			}
		}
		if got := p.For(1e9); got != 0 {
			t.Errorf("a request worth more than every class is held back from by %.2f seats", got)
		}
		if got := p.For(0); !math.IsInf(got, 1) {
			t.Errorf("a request worth nothing is held back from by %.2f seats, want every seat", got)
		}
	}
	// A request between 2 classes is held back from by more than the
	// class above it and by less than the class below.
	p := h.ProtectionUnder(Influence{}, 0, 1, fare)
	c := h.Controls(0, 1, fare)
	if mid := p.For((c[0].Value + c[1].Value) / 2); !(mid >= c[0].Protect && mid <= c[1].Protect) {
		t.Errorf("a request between Y and M is held back from by %.3f, and Y by %.3f and M by %.3f", mid, c[0].Protect, c[1].Protect)
	}
}

// A product that few shoppers look at has time frames in which nobody
// looks. A caller that counts exposure in shoppers says that its logs
// are complete, and such a frame is then a frame with no demand.
//
// 4 departures of 1 frame. In 1 of them a shopper looks and books 2
// seats in Y, and in 3 nobody looks. The record remembers a long time,
// so the 4 weigh the same to 1 part in a million. The product draws 2
// seats in 4 departures: 0.5 a departure. Read as not observed, the 3
// empty frames are left out, and the forecast is 2.
func TestAFrameThatNobodyLookedAtHasNoDemand(t *testing.T) {
	build := func(complete bool) *History {
		h := NewHistory([]string{"Y"}, 1)
		h.Memory, h.Complete = 1e7, complete
		for dep := 0; dep < 4; dep++ {
			l := h.Begin()
			if dep == 1 {
				l.Expose(0, "Y", 1)
				l.Sale(0, "Y", "Y", 2, 600)
			}
			h.Record(l)
		}
		return h
	}
	fare := func(string) float64 { return 300 }
	if got := build(true).ToCome(0, 1, fare)[0].Mean; math.Abs(got-0.5) > 1e-5 {
		t.Errorf("with complete logs the product is forecast %.4f a departure, want 0.5", got)
	}
	if got := build(false).ToCome(0, 1, fare)[0].Mean; math.Abs(got-2) > 1e-5 {
		t.Errorf("with frames that may be unobserved the product is forecast %.4f, want 2", got)
	}
	// Read class by class, the same.
	h := build(true)
	h.SetMethod(Unconstrained)
	if got := h.ToCome(0, 1, fare)[0].Mean; math.Abs(got-0.5) > 1e-5 {
		t.Errorf("unconstrained, with complete logs: %.4f a departure, want 0.5", got)
	}
	// A product that somebody looks at in every departure is forecast
	// the same either way.
	every := func(complete bool) float64 {
		h := NewHistory([]string{"Y"}, 1)
		h.Complete = complete
		for dep := 0; dep < 4; dep++ {
			l := h.Begin()
			l.Expose(0, "Y", 5)
			l.Sale(0, "Y", "Y", 3, 900)
			h.Record(l)
		}
		return h.ToCome(0, 1, fare)[0].Mean
	}
	if a, b := every(true), every(false); math.Abs(a-b) > 1e-5 || math.Abs(b-3) > 1e-5 {
		t.Errorf("a product looked at in every departure is forecast %.4f and %.4f, want 3 both ways", a, b)
	}
}
