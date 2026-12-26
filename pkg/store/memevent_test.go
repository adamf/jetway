package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"unsafe"

	"github.com/adamf/jetway/pkg/ulid"
)

// The memory store keeps an event in 96 bytes, and gives back each field
// that an audit reads.
//
// A record is made with 2 events and written with 3 more. The first has no
// id: the store gives it a ULID, and each read gives the same one. The
// second has a ULID that the caller gave, and the third an id that is no
// ULID: each is read as it was given. The fourth has a payload and the
// fifth the id of a message. Each event has the record's id, and its place
// from 1 to 5.
//
// The kept form of the first 2 events has no second part. The record's
// slice has room for its 5 events and for no more. A write with no event
// leaves the slice as it is, and a record with no event has none.
func TestTheMemoryStoreKeepsAnEventSmallAndWhole(t *testing.T) {
	if got := unsafe.Sizeof(memEvent{}); got != 96 {
		t.Errorf("the store keeps an event in %d bytes, want 96", got)
	}
	ctx := context.Background()
	s := NewMem()
	p := samplePNR("EVT001")
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	const given, detail = "01ARZ3NDEKTSV4RRFFQ69G5FAV", "BA0175/15JUN/LHR: coupon 1 of 125-1000000001 O -> C (checked in)"
	first := []Event{
		{Type: "created", Actor: "agent", At: at},
		{ID: given, Type: "coupon_status", Detail: detail, Actor: "dcs", At: at.Add(time.Minute)},
	}
	if err := s.CreatePNR(ctx, p, first); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdatePNR(ctx, p, 1, []Event{
		{ID: "evt-3", Type: "note", At: at.Add(2 * time.Minute)},
		{Type: "paid", Payload: json.RawMessage(`{"cents":15000}`), At: at.Add(3 * time.Minute)},
		{Type: "confirmed", MessageID: "msg-1", At: at.Add(4 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	if first[0].ID != "" {
		t.Errorf("the write gave the caller's event the id %q", first[0].ID)
	}
	got, err := s.Events(ctx, p.ID)
	if err != nil || len(got) != 5 {
		t.Fatalf("the record has %d events (%v), want 5", len(got), err)
	}
	want := []Event{
		{Type: "created", Actor: "agent"},
		{ID: given, Type: "coupon_status", Detail: detail, Actor: "dcs"},
		{ID: "evt-3", Type: "note"},
		{Type: "paid", Payload: json.RawMessage(`{"cents":15000}`)},
		{Type: "confirmed", MessageID: "msg-1"},
	}
	ids := map[string]bool{}
	for i, e := range got {
		w := want[i]
		if e.PNRID != p.ID || e.Seq != int64(i+1) || e.At != at.Add(time.Duration(i)*time.Minute) {
			t.Errorf("event %d has the record %q, the place %d and the time %s", i+1, e.PNRID, e.Seq, e.At)
		}
		if e.Type != w.Type || e.Detail != w.Detail || e.Actor != w.Actor || e.MessageID != w.MessageID || string(e.Payload) != string(w.Payload) {
			t.Errorf("event %d is %+v, want %+v", i+1, e, w)
		}
		if w.ID != "" && e.ID != w.ID {
			t.Errorf("event %d has the id %q, want the id that the caller gave, %q", i+1, e.ID, w.ID)
		}
		if w.ID == "" && !ulid.Valid(e.ID) || ids[e.ID] {
			t.Errorf("event %d has the id %q, want a ULID of its own", i+1, e.ID)
		}
		ids[e.ID] = true
	}
	again, _ := s.Events(ctx, p.ID)
	for i := range got {
		if again[i].ID != got[i].ID {
			t.Errorf("event %d has the id %q in 1 read and %q in the next", i+1, got[i].ID, again[i].ID)
		}
	}

	kept := s.events[p.ID]
	if len(kept) != 5 || cap(kept) != 5 {
		t.Fatalf("the record's slice has %d events and room for %d, want 5 and 5", len(kept), cap(kept))
	}
	for i, second := range []bool{false, false, true, true, true} {
		if (kept[i].more != nil) != second {
			t.Errorf("the kept form of event %d has a second part: %v, want %v", i+1, kept[i].more != nil, second)
		}
	}
	was := &kept[0]
	if err := s.UpdatePNR(ctx, p, 2, nil); err != nil {
		t.Fatal(err)
	}
	if now := s.events[p.ID]; len(now) != 5 || &now[0] != was {
		t.Errorf("a write with no event made the record's slice again")
	}
	q := samplePNR("EVT002")
	if err := s.CreatePNR(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if ev, err := s.Events(ctx, q.ID); err != nil || ev != nil {
		t.Errorf("a record with no event has the events %v (%v), want none", ev, err)
	}
	if _, has := s.events[q.ID]; has {
		t.Errorf("the store keeps a slice for a record with no event")
	}
}
