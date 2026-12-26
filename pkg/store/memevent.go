package store

import (
	"encoding/json"
	"time"

	"github.com/adamf/jetway/pkg/ulid"
)

// memEvent is an event as the memory store keeps it: 96 bytes and the
// text of its detail.
//
// The form is small because the events are most of what a busy day adds
// to a book in memory. A carrier whose departure control writes each step
// of a coupon leaves 3 events for each passenger of a flight, and a day of
// 2 million passengers has 6 million of them. Until v0.1.NEXT the store
// kept the Event itself in a slice that append had grown. A heap profile
// of a day of 190,000 passengers had 342 bytes for an event of a coupon:
// 210 in the slice, 97 of the text of its detail and 36 of its id.
//
// Nothing that an audit reads is left out. The record's key and the
// event's place in the record's slice give PNRID and Seq. The id is the 16
// bytes of the ULID, and not its 26 characters. Few events have a payload,
// the id of a message, or an id that the caller gave and that is no ULID:
// those are in more, and an event with none of them has no more.
type memEvent struct {
	id     [16]byte
	typ    string
	detail string
	actor  string
	at     time.Time
	more   *memEventMore
}

// memEventMore is what few events have.
type memEventMore struct {
	// id is an id that the caller gave and that is no ULID.
	id        string
	payload   json.RawMessage
	messageID string
}

// packEvent gives an event the form that the store keeps. An event with no
// id has a new one, as in each store.
func packEvent(e Event) memEvent {
	m := memEvent{typ: e.Type, detail: e.Detail, actor: e.Actor, at: e.At}
	given := ""
	if e.ID == "" {
		m.id = ulid.NewBytes()
	} else if b, err := ulid.Parse(e.ID); err == nil {
		m.id = b
	} else {
		given = e.ID
	}
	if given != "" || len(e.Payload) > 0 || e.MessageID != "" {
		m.more = &memEventMore{id: given, payload: e.Payload, messageID: e.MessageID}
	}
	return m
}

// event is the event of a record as a caller reads it. seq is its place in
// the record's events, from 1.
func (m memEvent) event(pnrID string, seq int64) Event {
	e := Event{PNRID: pnrID, Seq: seq, Type: m.typ, Detail: m.detail, Actor: m.actor, At: m.at}
	if m.more != nil {
		e.ID, e.Payload, e.MessageID = m.more.id, m.more.payload, m.more.messageID
	}
	if e.ID == "" {
		e.ID = ulid.Encode(m.id)
	}
	return e
}
