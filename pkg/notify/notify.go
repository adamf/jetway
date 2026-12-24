// Package notify tells passengers of a change to a flight that they hold.
//
// An airline that cancels a flight, changes its times, moves a passenger
// to another flight or puts a cancelled flight back must tell the
// passenger. The gateway and the reaccommodation engine know of each of
// those events, and until this package nobody was told: a schedule change
// became a task on a queue for a person.
//
// A Notifier takes a record and an event on 1 of its segments. It makes 1
// notice for each contact for operations of the record (pnr.ContactFor:
// the SSR CTCE and SSR CTCM of the record), by the channel of that
// contact. A booking of 4 passengers with 1 address gets 1 notice that
// names the 4, and a passenger with a contact of their own gets their own.
// A notice has the facts of the event as data and as a plain text in
// English. The Notifier hands each notice to a Sink that the embedder
// gives it. It sends no e-mail and no text message itself: LogSink writes
// a line to a log, and HTTPSink posts the notice as JSON to a URL.
//
// A passenger is told a thing once. The Notifier keeps what each
// passenger was last told of each flight, and an event that says nothing
// new to a passenger does not name that passenger: a schedule message that
// arrives twice, a result that the engine reports twice. An event that
// says nothing new to any passenger of a contact makes no notice for it. A
// cancellation of a flight that was put back since is new, and so are new
// times.
//
// A passenger with no contact, and one who refused to give a contact (SSR
// CTCR), cannot be told. The Notifier records each with the reason, for
// the airline's agents: those passengers learn of the change at the
// airport.
//
// # Standing
//
// Practice, not a document. Agents pass the passenger's contact to the
// airline under IATA Resolution 830d, and pkg/pnr has what was read of it.
// No standard sets how an airline's system makes a notice, which channel
// it takes, or what the text says. The choice of channel and the texts
// here are defaults, and each is named as one. Regulation (EC) 261/2004
// puts the burden of proof on the airline that a passenger was told of a
// cancellation and when (Article 5(4)): the notices that a Sink keeps are
// that record.
package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// Kind is what happened to the flight.
type Kind string

// The 4 events that a passenger is told of.
const (
	// Cancelled says the flight does not fly.
	Cancelled Kind = "cancelled"
	// Retimed says the flight leaves or arrives at another time.
	Retimed Kind = "retimed"
	// Moved says the passenger no longer holds the flight and holds
	// others in its place.
	Moved Kind = "moved"
	// Reinstated says a flight that was cancelled flies again.
	Reinstated Kind = "reinstated"
)

// Channel is how a notice reaches the passenger.
type Channel string

// The 2 channels: the e-mail address of an SSR CTCE and the mobile phone
// number of an SSR CTCM.
const (
	Email Channel = "email"
	SMS   Channel = "sms"
)

// The reasons for which a passenger is not reached.
const (
	// NoContact says the record has no contact for the passenger.
	NoContact = "no contact"
	// Refused says the passenger refused to give a contact (SSR CTCR).
	Refused = "refused"
	// NotDelivered says the sink did not take the notice.
	NotDelivered = "not delivered"
)

// Event is a change to the flight of 1 segment of a record.
type Event struct {
	Kind Kind
	// Segment is the segment as the record held it before the event: the
	// flight, the date, the points and the times that the passenger knew.
	Segment pnr.Segment
	// Departs and Arrives are the new times of a retimed flight, as HHMM
	// local to their stations. Either is empty when it did not change.
	Departs, Arrives string
	// To are the segments that the passenger holds in place of Segment,
	// in the order they are flown. It is for Moved.
	To []pnr.Segment
	// Reason is the airline's reason in words, and may be empty.
	Reason string
	// At is when the airline knew of the event. Zero is now.
	At time.Time
}

// Flight is the facts of 1 flight in a notice.
type Flight struct {
	Carrier string `json:"carrier"`
	Number  string `json:"number"`
	// Date is the departure date as the record carries it, DDMMM.
	Date  string `json:"date"`
	Board string `json:"board"`
	Off   string `json:"off"`
	// Departs and Arrives are HHMM local to their stations, or empty.
	Departs string `json:"departs,omitempty"`
	Arrives string `json:"arrives,omitempty"`
}

func flightOf(s pnr.Segment) Flight {
	return Flight{Carrier: s.Carrier, Number: s.FlightNum, Date: s.WireDate, Board: s.Board, Off: s.Off, Departs: s.DepartTime, Arrives: s.ArriveTime}
}

// name is the flight as a passenger reads it: BA117 16DEC LHR-JFK.
func (f Flight) name() string {
	n := strings.TrimLeft(f.Number, "0")
	if n == "" {
		n = f.Number
	}
	return fmt.Sprintf("%s%s %s %s-%s", f.Carrier, n, f.Date, f.Board, f.Off)
}

// key names the flight of a segment for the record of what was told.
func (f Flight) key() string {
	return f.Carrier + strings.TrimLeft(f.Number, "0") + "/" + strings.ToUpper(f.Date) + "/" + f.Board
}

// clock writes HHMM as HH:MM.
func clock(hhmm string) string {
	if len(hhmm) != 4 {
		return hhmm
	}
	return hhmm[:2] + ":" + hhmm[2:]
}

// Addressee is 1 passenger whom a notice is for.
type Addressee struct {
	// PaxRef names the passenger on the record. Name is the name as
	// SURNAME/GIVEN TITLE.
	PaxRef int    `json:"pax_ref"`
	Name   string `json:"name"`
}

// Notice is what 1 contact is told of 1 event.
type Notice struct {
	// ID is the same for the same passengers, flight and facts, so that a
	// sink can tell a notice that it has had.
	ID   string    `json:"id"`
	Kind Kind      `json:"kind"`
	At   time.Time `json:"at"`
	// Locator names the record. Passengers are the passengers of the
	// record whom the notice is for, in the order of the record: each one
	// whom the contact reaches and to whom the event says something new.
	Locator    string      `json:"locator"`
	Passengers []Addressee `json:"passengers"`
	// Channel is how the notice goes, and To the e-mail address, or the
	// phone number with a plus sign and its country code. Language is the
	// ISO 639-1 code that the contact carries, or empty. The text is in
	// English: a sink that translates has the facts as data.
	Channel  Channel `json:"channel"`
	To       string  `json:"to"`
	Language string  `json:"language,omitempty"`
	// Flight is the flight of the event as the passenger held it.
	Flight Flight `json:"flight"`
	// Departs and Arrives are the new times of a retimed flight.
	Departs string `json:"departs,omitempty"`
	Arrives string `json:"arrives,omitempty"`
	// Now are the flights that the passenger holds in place of Flight.
	Now    []Flight `json:"now,omitempty"`
	Reason string   `json:"reason,omitempty"`
	// Text is the notice in words.
	Text string `json:"text"`
}

// Unreached is a passenger whom an event could not be told to.
type Unreached struct {
	Kind      Kind      `json:"kind"`
	At        time.Time `json:"at"`
	Locator   string    `json:"locator"`
	PaxRef    int       `json:"pax_ref"`
	Passenger string    `json:"passenger"`
	Flight    Flight    `json:"flight"`
	// Why is NoContact, Refused or NotDelivered.
	Why string `json:"why"`
}

// Result is what 1 event on 1 record came to.
type Result struct {
	// Notices are the notices that the sink took.
	Notices []Notice `json:"notices,omitempty"`
	// Unreached are the passengers who were not told, with the reason.
	Unreached []Unreached `json:"unreached,omitempty"`
	// Repeated is the passengers to whom the event said nothing new.
	Repeated int `json:"repeated,omitempty"`
}

// Sink takes a notice and gets it to the passenger: an e-mail service, a
// text message service, a queue. An error says the notice was not taken.
// The Notifier then records the passenger as not reached, and the same
// event is tried again when it comes again.
type Sink interface {
	Deliver(ctx context.Context, n Notice) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(ctx context.Context, n Notice) error

// Deliver implements Sink.
func (f SinkFunc) Deliver(ctx context.Context, n Notice) error { return f(ctx, n) }

// State is what a passenger was last told of a flight.
type State struct {
	// Cancelled says the passenger was told that the flight does not fly,
	// or was moved off it.
	Cancelled bool
	// Times are the new times that the passenger was last told, and Moved
	// the flights that the passenger was last told of in its place.
	Times string
	Moved string
}

// Memory keeps what each passenger was told. The key names a passenger of
// a record and a flight. The Notifier calls it under its own lock.
type Memory interface {
	Load(key string) (State, bool)
	Store(key string, s State)
}

// memory is a Memory in this process. It forgets the oldest keys beyond
// its bound, and everything when the process ends.
type memory struct {
	limit int
	state map[string]State
	order []string
}

// NewMemory is a Memory that this process keeps, of the limit of keys
// given, or 200,000 when the limit is 0. Beyond the limit the oldest key
// goes. A node that must not tell a passenger twice across a restart gives
// the Notifier a Memory that a store keeps.
func NewMemory(limit int) Memory {
	if limit <= 0 {
		limit = 200000
	}
	return &memory{limit: limit, state: map[string]State{}}
}

func (m *memory) Load(key string) (State, bool) {
	s, ok := m.state[key]
	return s, ok
}

func (m *memory) Store(key string, s State) {
	if _, ok := m.state[key]; !ok {
		m.order = append(m.order, key)
		for len(m.order) > m.limit {
			delete(m.state, m.order[0])
			m.order = m.order[1:]
		}
	}
	m.state[key] = s
}

// Stats is the Notifier's counts since it began or since Reset.
type Stats struct {
	// Sent is the notices that the sink took, by channel and by kind.
	Sent   map[Channel]int `json:"sent"`
	ByKind map[Kind]int    `json:"by_kind"`
	// Passengers is the passengers whom those notices were for. A notice
	// to the contact of a booking of 4 counts 1 in Sent and 4 here.
	Passengers int `json:"passengers"`
	// Unreached is the passengers who were not told, by the reason.
	Unreached map[string]int `json:"unreached"`
	// Repeated is the passengers to whom an event said nothing new.
	Repeated int `json:"repeated"`
}

// Notifier makes the notices of the events that it is given.
type Notifier struct {
	// Sink takes each notice. A Notifier with no sink makes the notices,
	// counts them and hands them to nobody.
	Sink Sink
	// Told keeps what each passenger was told. Nil is a Memory of this
	// process.
	Told Memory
	// Choose picks the channel for a passenger who has an e-mail address
	// and a phone number. Nil is DefaultChannel.
	Choose func(c pnr.PassengerContact, ev Event, at time.Time) Channel
	// Now is the clock for an event with no time. Nil is the wall clock.
	Now func() time.Time
	Log *slog.Logger
	// Keep bounds the list of the passengers who were not reached. Zero
	// means 2,000, and the oldest goes first.
	Keep int

	mu        sync.Mutex
	stats     Stats
	unreached []Unreached
	// mem is the memory of this process, for a Notifier that was given
	// none.
	mem Memory
}

// DefaultChannel is the channel for a passenger who has both contacts: a
// text message when the flight leaves on the day of the event or the day
// after, and an e-mail when it leaves later. A passenger who travels soon
// reads a text message first. A segment with no date is taken as one that
// leaves soon. It is this package's default and no standard's.
func DefaultChannel(c pnr.PassengerContact, ev Event, at time.Time) Channel {
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	dep := ev.Segment.Depart
	dep = time.Date(dep.Year(), dep.Month(), dep.Day(), 0, 0, 0, 0, time.UTC)
	if dep.Sub(day) <= 24*time.Hour {
		return SMS
	}
	return Email
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now().UTC()
}

func (n *Notifier) log() *slog.Logger {
	if n.Log != nil {
		return n.Log
	}
	return slog.Default()
}

// told is the Notifier's memory. The caller holds the lock.
func (n *Notifier) told() Memory {
	if n.Told != nil {
		return n.Told
	}
	if n.mem == nil {
		n.mem = NewMemory(0)
	}
	return n.mem
}

// next is the state after an event, and whether the event says something
// new to a passenger in the state before it.
func next(was State, ev Event) (State, bool) {
	switch ev.Kind {
	case Cancelled:
		if was.Cancelled {
			return was, false
		}
		was.Cancelled = true
		return was, true
	case Reinstated:
		// A passenger who was not told of the cancellation holds the
		// flight as before, and has nothing to be told.
		if !was.Cancelled {
			return was, false
		}
		return State{}, true
	case Retimed:
		times := ev.Departs + "/" + ev.Arrives
		if times == "/" || was.Times == times {
			return was, false
		}
		was.Times = times
		return was, true
	case Moved:
		keys := make([]string, len(ev.To))
		for i, s := range ev.To {
			keys[i] = flightOf(s).key()
		}
		moved := strings.Join(keys, ",")
		if moved == "" || was.Moved == moved {
			return was, false
		}
		was.Moved, was.Cancelled = moved, true
		return was, true
	}
	return was, false
}

// Notify makes the notices of an event on a segment of a record: 1 for
// each contact, for the passengers whom that contact reaches and to whom
// the event says something new. A booking's contact has 1 notice that
// names each of those passengers, and a passenger with a contact of their
// own has their own. It hands each notice to the sink, and records each
// passenger who was not reached. A nil Notifier does nothing.
func (n *Notifier) Notify(ctx context.Context, rec *pnr.PNR, ev Event) Result {
	var res Result
	if n == nil || rec == nil {
		return res
	}
	at := ev.At
	if at.IsZero() {
		at = n.now()
	}
	flight := flightOf(ev.Segment)
	miss := func(pax pnr.Passenger, why string) {
		u := Unreached{Kind: ev.Kind, At: at, Locator: rec.RecordLocator, PaxRef: pax.Ref, Passenger: pax.Display(), Flight: flight, Why: why}
		res.Unreached = append(res.Unreached, u)
		n.mu.Lock()
		if n.stats.Unreached == nil {
			n.stats.Unreached = map[string]int{}
		}
		n.stats.Unreached[why]++
		keep := n.Keep
		if keep <= 0 {
			keep = 2000
		}
		n.unreached = append(n.unreached, u)
		if len(n.unreached) > keep {
			n.unreached = n.unreached[len(n.unreached)-keep:]
		}
		n.mu.Unlock()
	}
	// told is 1 passenger of a notice: the passenger's place in the
	// record, with the key and the state to put back when the sink does
	// not take the notice.
	type told struct {
		at  int
		key string
		was State
	}
	type batch struct {
		notice Notice
		told   []told
	}
	var order []string
	batches := map[string]*batch{}
	// why is the reason for each passenger who is not reached, by the
	// passenger's place in the record.
	why := map[int]string{}
	for i, pax := range rec.Passengers {
		key := rec.RecordLocator + "|" + fmt.Sprint(pax.Ref) + "|" + flight.key()
		n.mu.Lock()
		was, _ := n.told().Load(key)
		now, news := next(was, ev)
		if !news {
			n.stats.Repeated++
			n.mu.Unlock()
			res.Repeated++
			continue
		}
		// The state goes in before the sink is called, so that the same
		// event on another goroutine makes no second notice.
		n.told().Store(key, now)
		n.mu.Unlock()

		c := rec.ContactFor(pax.Ref)
		if !c.Reachable() {
			why[i] = NoContact
			if c.Refused {
				why[i] = Refused
			}
			continue
		}
		ch := n.channel(c, ev, at)
		to := c.Email
		if ch == SMS {
			to = "+" + c.Mobile
		}
		b := batches[to]
		if b == nil {
			b = &batch{notice: Notice{Kind: ev.Kind, At: at, Locator: rec.RecordLocator, Channel: ch, To: to, Language: c.Language,
				Flight: flight, Departs: ev.Departs, Arrives: ev.Arrives, Reason: ev.Reason}}
			for _, s := range ev.To {
				b.notice.Now = append(b.notice.Now, flightOf(s))
			}
			batches[to] = b
			order = append(order, to)
		}
		b.notice.Passengers = append(b.notice.Passengers, Addressee{PaxRef: pax.Ref, Name: pax.Display()})
		b.told = append(b.told, told{at: i, key: key, was: was})
	}
	for _, k := range order {
		b := batches[k]
		b.notice.Text = Text(b.notice)
		b.notice.ID = noticeID(b.notice)
		if n.Sink != nil {
			if err := n.Sink.Deliver(ctx, b.notice); err != nil {
				n.log().Warn("notify: the sink did not take a notice", "locator", rec.RecordLocator, "passengers", len(b.told), "kind", string(ev.Kind), "err", err)
				// The passengers were not told: the same event is new again.
				n.mu.Lock()
				for _, t := range b.told {
					n.told().Store(t.key, t.was)
					why[t.at] = NotDelivered
				}
				n.mu.Unlock()
				continue
			}
		}
		n.mu.Lock()
		if n.stats.Sent == nil {
			n.stats.Sent, n.stats.ByKind = map[Channel]int{}, map[Kind]int{}
		}
		n.stats.Sent[b.notice.Channel]++
		n.stats.ByKind[b.notice.Kind]++
		n.stats.Passengers += len(b.told)
		n.mu.Unlock()
		res.Notices = append(res.Notices, b.notice)
	}
	// The passengers who were not reached are recorded in the order of
	// the record.
	for i, pax := range rec.Passengers {
		if w, ok := why[i]; ok {
			miss(pax, w)
		}
	}
	return res
}

// channel is the channel of a passenger's contact.
func (n *Notifier) channel(c pnr.PassengerContact, ev Event, at time.Time) Channel {
	switch {
	case c.Email == "":
		return SMS
	case c.Mobile == "":
		return Email
	case n.Choose != nil:
		if ch := n.Choose(c, ev, at); ch == Email || ch == SMS {
			return ch
		}
	}
	return DefaultChannel(c, ev, at)
}

// noticeID is a notice's identity: the passengers, the flight and the
// facts, and not the time.
func noticeID(n Notice) string {
	refs := make([]string, len(n.Passengers))
	for i, p := range n.Passengers {
		refs[i] = fmt.Sprint(p.PaxRef)
	}
	parts := []string{n.Locator, strings.Join(refs, ","), n.Flight.key(), string(n.Kind), n.Departs, n.Arrives}
	for _, f := range n.Now {
		parts = append(parts, f.key())
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:8])
}

// Text is a notice in words, in English. It is this package's default: a
// sink that has its own texts makes them from the notice's data.
func Text(n Notice) string {
	var b strings.Builder
	f := n.Flight.name()
	switch n.Kind {
	case Cancelled:
		b.WriteString(f + " is cancelled.")
		if n.Reason != "" {
			b.WriteString(" Reason: " + n.Reason + ".")
		}
		b.WriteString(" We will tell you when you have another flight.")
	case Retimed:
		b.WriteString(f)
		switch {
		case n.Departs != "" && n.Arrives != "":
			b.WriteString(" now leaves at " + clock(n.Departs) + " and arrives at " + clock(n.Arrives) + ".")
		case n.Departs != "":
			b.WriteString(" now leaves at " + clock(n.Departs) + ".")
		default:
			b.WriteString(" now arrives at " + clock(n.Arrives) + ".")
		}
		if n.Flight.Departs != "" && n.Departs != "" && n.Flight.Departs != n.Departs {
			b.WriteString(" It was to leave at " + clock(n.Flight.Departs) + ".")
		}
	case Moved:
		b.WriteString("You no longer fly on " + f + ".")
		if n.Reason != "" {
			b.WriteString(" Reason: " + n.Reason + ".")
		}
		for i, g := range n.Now {
			if i == 0 {
				b.WriteString(" You now fly on " + g.name())
			} else {
				b.WriteString(", and then on " + g.name())
			}
			if g.Departs != "" {
				b.WriteString(", which leaves at " + clock(g.Departs))
			}
		}
		b.WriteString(".")
	case Reinstated:
		b.WriteString(f + " flies again.")
		if n.Flight.Departs != "" {
			b.WriteString(" It leaves at " + clock(n.Flight.Departs) + ".")
		}
		b.WriteString(" Your seat on it stands.")
	}
	b.WriteString(" Booking " + n.Locator)
	// The text names each passenger whom it is for: a notice to the
	// contact of a booking can be for a part of its passengers.
	if len(n.Passengers) > 0 {
		names := make([]string, len(n.Passengers))
		for i, p := range n.Passengers {
			names[i] = p.Name
		}
		b.WriteString(", for " + strings.Join(names, ", "))
	}
	b.WriteString(".")
	return b.String()
}

// Stats is the counts so far.
func (n *Notifier) Stats() Stats {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := Stats{Sent: map[Channel]int{}, ByKind: map[Kind]int{}, Unreached: map[string]int{}, Passengers: n.stats.Passengers, Repeated: n.stats.Repeated}
	for k, v := range n.stats.Sent {
		out.Sent[k] = v
	}
	for k, v := range n.stats.ByKind {
		out.ByKind[k] = v
	}
	for k, v := range n.stats.Unreached {
		out.Unreached[k] = v
	}
	return out
}

// Unreached is the passengers who were not reached, the oldest first, to
// the bound of Keep.
func (n *Notifier) Unreached() []Unreached {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := append([]Unreached(nil), n.unreached...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// Reset forgets the counts and the list of the passengers who were not
// reached: an airline's day begins. It also forgets what each passenger
// was told, when the Notifier keeps that itself. A Memory that the
// embedder gave is the embedder's to empty.
func (n *Notifier) Reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stats, n.unreached, n.mem = Stats{}, nil, nil
}
