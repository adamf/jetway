package store

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// fill gives each part of a value something that is not its zero value: 2
// elements in each slice, a value behind each pointer. n counts, so no 2
// values are the same.
func fill(v reflect.Value, n *int) {
	*n++
	if v.Type() == reflect.TypeOf(time.Time{}) {
		v.Set(reflect.ValueOf(time.Date(2026, 12, 24, 0, 0, *n, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanSet() {
				fill(f, n)
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := 0; i < 2; i++ {
			fill(s.Index(i), n)
		}
		v.Set(s)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem(), n)
		v.Set(p)
	case reflect.Map:
		panic("a record has a map: fill and shared do not know maps yet")
	case reflect.String:
		v.SetString(fmt.Sprintf("X%d", *n))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(*n))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(*n))
	case reflect.Bool:
		v.SetBool(true)
	}
}

// shared is the parts of a and b that are the same memory: a slice with the
// same first element, a pointer to the same value. A time is left out: the
// pointer in it is to its zone, which nothing changes.
func shared(a, b reflect.Value, path string) []string {
	if a.Type() == reflect.TypeOf(time.Time{}) {
		return nil
	}
	var out []string
	switch a.Kind() {
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			out = append(out, shared(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name)...)
		}
	case reflect.Slice:
		if a.Len() > 0 && b.Len() > 0 && a.Pointer() == b.Pointer() {
			out = append(out, path)
		}
		for i := 0; i < a.Len() && i < b.Len(); i++ {
			out = append(out, shared(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", path, i))...)
		}
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
		}
		out = append(out, shared(a.Elem(), b.Elem(), path)...)
	}
	return out
}

// A copy of a record shares nothing with the store. The record has
// something in each of its parts, so the test covers a part that is added
// later. 3 copies are held against the record in the store: the one that
// the caller gave to CreatePNR, one that GetPNRByID gives, and one that
// UpdatePNR was given. Each is equal to the stored record, part for part,
// and none has a slice or a pointer that is the store's.
//
// Then a caller changes its copy as the gateway does when a carrier reports
// a coupon flown, and does not write it. Until v0.1.122 the stored record
// had the change: a copy shared the coupons of each ticket with the store.
func TestACopyOfARecordSharesNothingWithTheStore(t *testing.T) {
	ctx := context.Background()
	s := NewMem()
	given := &pnr.PNR{}
	n := 0
	fill(reflect.ValueOf(given).Elem(), &n)
	if len(given.Tickets) != 2 || len(given.Tickets[0].Coupons) != 2 || given.Pricing == nil || len(given.Pricing.Passengers) != 2 {
		t.Fatalf("the record was not filled: %+v", given)
	}
	if err := s.CreatePNR(ctx, given, nil); err != nil {
		t.Fatal(err)
	}
	stored := func() reflect.Value { return reflect.ValueOf(s.pnrs[given.ID]).Elem() }
	check := func(what string, rec *pnr.PNR) {
		t.Helper()
		if !reflect.DeepEqual(rec, s.pnrs[given.ID]) {
			t.Errorf("%s is not equal to the stored record:\n%+v\n%+v", what, rec, s.pnrs[given.ID])
		}
		if both := shared(reflect.ValueOf(rec).Elem(), stored(), "PNR"); len(both) != 0 {
			t.Errorf("%s shares memory with the stored record: %v", what, both)
		}
	}
	check("the record that CreatePNR was given", given)
	got, err := s.GetPNRByID(ctx, given.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("the record that GetPNRByID gives", got)
	if err := s.UpdatePNR(ctx, got, got.Version, nil); err != nil {
		t.Fatal(err)
	}
	check("the record that UpdatePNR was given", got)

	// A change that is not written is not in the store.
	work, err := s.GetPNRByID(ctx, given.ID)
	if err != nil {
		t.Fatal(err)
	}
	was := s.pnrs[given.ID].Tickets[0].Coupons[0].Status
	work.Tickets[0].Coupons[0].Status = pnr.CouponFlown
	*work.Ticketing[0].Deadline = time.Time{}
	work.Pricing.Total = -1
	work.Pricing.Passengers[0].Bases[0] = "CHANGED"
	again, err := s.GetPNRByID(ctx, given.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Tickets[0].Coupons[0].Status != was || again.Ticketing[0].Deadline.IsZero() || again.Pricing.Total == -1 || again.Pricing.Passengers[0].Bases[0] == "CHANGED" {
		t.Errorf("a change that was not written is in the store: coupon %q (was %q), deadline %v, total %d, basis %q",
			again.Tickets[0].Coupons[0].Status, was, again.Ticketing[0].Deadline, again.Pricing.Total, again.Pricing.Passengers[0].Bases[0])
	}
}
