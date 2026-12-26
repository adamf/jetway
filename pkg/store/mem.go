package store

import (
	"container/heap"
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/ulid"
)

// Mem is an in-memory Store.
//
// It exists so the gateway runs with no external dependency -- for the demo,
// for tests, and for a carrier evaluating the message flow before provisioning
// a database. It is not a production backend: nothing survives a restart.
type Mem struct {
	leases map[string]memLease

	// MaxMessages and MaxRecords bound what is retained, oldest discarded
	// first. Zero means unbounded, which is right for a test and wrong for
	// anything reachable from the internet: without a bound, a public demo is
	// a memory leak with a submit button.
	MaxMessages int
	MaxRecords  int

	// Now, when set, stamps defaults instead of the wall clock. Set before
	// use; read without a lock.
	Now func() time.Time

	mu sync.RWMutex

	messages   map[string]*Message
	messageIDs []string // ULIDs, kept sorted, which is receive order

	pnrs      map[string]*pnr.PNR // by id
	byLocator map[string]string   // locator -> id
	events    map[string][]memEvent
	// oldest is the records' ids as a heap, least first, for the bound on
	// records. The id of a record that has gone stays in it until it comes
	// to the top. oldestWhole says every live record's id is in it.
	oldest      idHeap
	oldestWhole bool

	// dedup is keyed by direction, peer and application key. Direction is part
	// of the key because an acknowledgement we sent and a request a partner
	// sent can legitimately carry the same reference, and because the Postgres
	// backend has always scoped this lookup by direction.
	dedup   map[string]string // direction|peer|key -> message id
	counter uint64

	// byFlight is, for each flight, the ids of the records that have an
	// air segment on it, cancelled or not. A lookup by flight reads these
	// records and not the store, and asks of each what the reading of
	// every record asked: the index narrows, it does not answer.
	byFlight map[string]map[string]struct{}

	queue map[string]*QueueItem // by id
	// queueIDs is the items' ids in order (ULIDs, kept sorted). The id of
	// an item that has left with its record stays in it until enough have
	// left to be worth the copy: queueGone counts them.
	queueIDs     []string
	queueGone    int
	queueOf      map[string][]string // record id -> its items' ids
	queuePending map[string]string   // queue|pnr|code -> id, pending items only
}

func (s *Mem) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// NewMem returns an empty in-memory store.
func NewMem() *Mem {
	return &Mem{
		messages:  map[string]*Message{},
		pnrs:      map[string]*pnr.PNR{},
		byLocator: map[string]string{},
		events:    map[string][]memEvent{},
		dedup:     map[string]string{},

		byFlight: map[string]map[string]struct{}{},

		queue:        map[string]*QueueItem{},
		queueOf:      map[string][]string{},
		queuePending: map[string]string{},
	}
}

func cloneMessage(m *Message) *Message {
	c := *m
	c.Raw = append([]byte(nil), m.Raw...)
	c.Diagnostics = append([]Diagnostic(nil), m.Diagnostics...)
	return &c
}

// clonePNR is a copy of a record that shares no memory with it: a caller
// that changes its copy changes nothing in the store, and a caller that goes
// on with the record it gave changes nothing either.
//
// Until v0.1.122 the copy shared what its parts point to: the coupons of
// each ticket, the pricing, a ticketing deadline. The gateway sets a
// coupon's status on its copy and then writes the record. The status was in
// the stored record before the write, with no new version and no event, and
// it stayed there when the store refused the write for a version conflict.
// TestACopyOfARecordSharesNothingWithTheStore walks the type, so a field
// that is added later and not copied here fails it.
func clonePNR(p *pnr.PNR) *pnr.PNR {
	c := *p
	c.Passengers = cloneSlice(p.Passengers)
	for i := range c.Passengers {
		c.Passengers[i].FrequentFlyer = cloneSlice(c.Passengers[i].FrequentFlyer)
	}
	c.Segments = cloneSlice(p.Segments)
	c.SSRs = cloneSlice(p.SSRs)
	c.OSIs = cloneSlice(p.OSIs)
	c.Contacts = cloneSlice(p.Contacts)
	c.Ticketing = cloneSlice(p.Ticketing)
	for i := range c.Ticketing {
		c.Ticketing[i].Deadline = clonePtr(c.Ticketing[i].Deadline)
	}
	c.Remarks = cloneSlice(p.Remarks)
	c.Locators = cloneSlice(p.Locators)
	if p.Pricing != nil {
		pr := *p.Pricing
		pr.Passengers = cloneSlice(pr.Passengers)
		for i := range pr.Passengers {
			pr.Passengers[i].Bases = cloneSlice(pr.Passengers[i].Bases)
			pr.Passengers[i].Segments = cloneSlice(pr.Passengers[i].Segments)
		}
		pr.Components = cloneSlice(pr.Components)
		c.Pricing = &pr
	}
	c.Tickets = cloneSlice(p.Tickets)
	for i := range c.Tickets {
		t := &c.Tickets[i]
		t.Coupons = cloneSlice(t.Coupons)
		t.Conjunction = cloneSlice(t.Conjunction)
		t.RefundedAt = clonePtr(t.RefundedAt)
		t.ExchangedFrom = clonePtr(t.ExchangedFrom)
	}
	c.Group = clonePtr(p.Group)
	c.SplitTo = cloneSlice(p.SplitTo)
	c.Unparsed = cloneSlice(p.Unparsed)
	return &c
}

// cloneSlice is a slice with its own elements. An empty slice is nil, as
// append to a nil slice gives it.
func cloneSlice[T any](s []T) []T {
	return append([]T(nil), s...)
}

// clonePtr is a pointer to a value of its own.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (s *Mem) AppendMessage(ctx context.Context, m *Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.ID == "" {
		m.ID = ulid.New()
	}
	s.messages[m.ID] = cloneMessage(m)
	// Ids are time-ordered, so appending keeps the slice sorted in the common
	// case. A gateway makes the id before it writes, and 2 writers may
	// arrive out of order: the later id then goes to its place, a few from
	// the end. This used to sort every id for it.
	s.messageIDs = append(s.messageIDs, m.ID)
	for i := len(s.messageIDs) - 1; i > 0 && s.messageIDs[i] < s.messageIDs[i-1]; i-- {
		s.messageIDs[i], s.messageIDs[i-1] = s.messageIDs[i-1], s.messageIDs[i]
	}
	if m.DedupKey != "" {
		k := dedupKey(m.Direction, m.Peer, m.DedupKey)
		if _, exists := s.dedup[k]; !exists {
			s.dedup[k] = m.ID
		}
	}
	s.trimMessagesLocked()
	return nil
}

// Purge implements Store.
func (s *Mem) Purge(ctx context.Context, before time.Time) (Purged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Purged
	keep := s.messageIDs[:0]
	for _, id := range s.messageIDs {
		m := s.messages[id]
		if m != nil && m.At.Before(before) {
			if m.DedupKey != "" {
				k := dedupKey(m.Direction, m.Peer, m.DedupKey)
				if s.dedup[k] == id {
					delete(s.dedup, k)
				}
			}
			delete(s.messages, id)
			out.Messages++
			continue
		}
		keep = append(keep, id)
	}
	s.messageIDs = append([]string(nil), keep...)
	for id, p := range s.pnrs {
		if !p.UpdatedAt.Before(before) {
			continue
		}
		out.QueueItems += s.forgetRecordLocked(id, p)
		out.Records++
	}
	return out, nil
}

// PruneRecords implements Pruner: every record the keep function rejects
// leaves with its events and queue items. The function sees the stored
// copy and must not retain or modify it.
func (s *Mem) PruneRecords(ctx context.Context, keep func(*pnr.PNR) bool) (Purged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Purged
	for id, p := range s.pnrs {
		if keep(p) {
			continue
		}
		out.QueueItems += s.forgetRecordLocked(id, p)
		out.Records++
	}
	return out, nil
}

// trimMessagesLocked discards the oldest messages once the bound is exceeded.
func (s *Mem) trimMessagesLocked() {
	if s.MaxMessages <= 0 || len(s.messageIDs) <= s.MaxMessages {
		return
	}
	// The log moves along its array, and the array is made again when the
	// log reaches its end: once for each quarter of the bound, and not at
	// each write. Copying every id that was kept at each write past the
	// bound took 0.4 ms a message at a bound of 40,000, with the lock
	// held.
	drop := s.messageIDs[:len(s.messageIDs)-s.MaxMessages]
	s.messageIDs = s.messageIDs[len(drop):]
	for _, id := range drop {
		if m, ok := s.messages[id]; ok {
			if m.DedupKey != "" {
				k := dedupKey(m.Direction, m.Peer, m.DedupKey)
				if s.dedup[k] == id {
					delete(s.dedup, k)
				}
			}
			delete(s.messages, id)
		}
	}
}

// trimRecordsLocked discards the oldest records once the bound is exceeded.
// Ids are time-ordered, so the oldest sort first.
//
// The oldest comes off a heap. This used to sort every id in the store at
// each write past the bound, to drop 1 record: a store at a bound of
// 20,000 that was loaded with 300,000 records sorted 20,001 ids 280,000
// times.
func (s *Mem) trimRecordsLocked() {
	if s.MaxRecords <= 0 || len(s.pnrs) <= s.MaxRecords {
		return
	}
	if !s.oldestWhole {
		s.rebuildOldestLocked()
	}
	for len(s.pnrs) > s.MaxRecords && len(s.oldest) > 0 {
		id := heap.Pop(&s.oldest).(string)
		p := s.pnrs[id]
		if p == nil {
			continue // pruned or purged before it came to the top
		}
		s.forgetRecordLocked(id, p)
	}
}

// noteRecordLocked puts a new record's id on the heap. A store with no
// bound keeps no heap, and the heap is then built when a bound first
// needs it.
func (s *Mem) noteRecordLocked(id string) {
	if s.MaxRecords <= 0 {
		s.oldestWhole = false
		return
	}
	if !s.oldestWhole {
		return
	}
	heap.Push(&s.oldest, id)
	// Ids of records that were pruned collect under the top. When they
	// are most of the heap it is built again from the records.
	if len(s.oldest) > 2*len(s.pnrs)+1024 {
		s.rebuildOldestLocked()
	}
}

func (s *Mem) rebuildOldestLocked() {
	s.oldest = s.oldest[:0]
	for id := range s.pnrs {
		s.oldest = append(s.oldest, id)
	}
	heap.Init(&s.oldest)
	s.oldestWhole = true
}

// idHeap is a heap of ids with the least on top.
type idHeap []string

func (h idHeap) Len() int           { return len(h) }
func (h idHeap) Less(i, j int) bool { return h[i] < h[j] }
func (h idHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *idHeap) Push(x any)        { *h = append(*h, x.(string)) }
func (h *idHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// forgetRecordLocked takes a record out of the store with its events, its
// place in the indexes and its queue items, and reports how many items
// went with it.
func (s *Mem) forgetRecordLocked(id string, p *pnr.PNR) int {
	delete(s.byLocator, p.RecordLocator)
	s.unindexLocked(p)
	delete(s.pnrs, id)
	delete(s.events, id)
	return s.dropQueueForRecordLocked(id)
}

// indexLocked and unindexLocked keep byFlight in step with a record as it
// is stored. The key is the flight alone: the date and whether the
// segment is live are the lookup's to ask of the record.
func (s *Mem) indexLocked(p *pnr.PNR) {
	for i := range p.Segments {
		sg := &p.Segments[i]
		if sg.Type != pnr.SegmentAir {
			continue
		}
		key := NormaliseFlightKey(sg.Carrier + sg.FlightNum)
		on := s.byFlight[key]
		if on == nil {
			on = map[string]struct{}{}
			s.byFlight[key] = on
		}
		on[p.ID] = struct{}{}
	}
}

func (s *Mem) unindexLocked(p *pnr.PNR) {
	for i := range p.Segments {
		sg := &p.Segments[i]
		if sg.Type != pnr.SegmentAir {
			continue
		}
		key := NormaliseFlightKey(sg.Carrier + sg.FlightNum)
		if on := s.byFlight[key]; on != nil {
			delete(on, p.ID)
			if len(on) == 0 {
				delete(s.byFlight, key)
			}
		}
	}
}

// putRecordLocked stores a copy of a record under its id and brings the
// indexes in line with it.
func (s *Mem) putRecordLocked(p *pnr.PNR) {
	if old := s.pnrs[p.ID]; old != nil {
		s.unindexLocked(old)
	}
	c := clonePNR(p)
	s.pnrs[p.ID] = c
	s.byLocator[p.RecordLocator] = p.ID
	s.indexLocked(c)
}

// dropQueueForRecordLocked removes the queue items of a record that has
// left, and reports how many there were.
//
// It reads the record's own items and not the queue. It used to read the
// whole queue and copy it for each record that left: 20,000 records with
// an item each took 3 seconds to leave, under the store's lock, and a
// store of a million would have taken hours. The ids stay in queueIDs,
// which every reader already passes over, until half of it is such ids.
func (s *Mem) dropQueueForRecordLocked(pnrID string) int {
	ids := s.queueOf[pnrID]
	if len(ids) == 0 {
		return 0
	}
	delete(s.queueOf, pnrID)
	n := 0
	for _, id := range ids {
		it := s.queue[id]
		if it == nil {
			continue
		}
		if it.Pending() {
			delete(s.queuePending, pendingKey(it.Queue, it.PNRID, it.Code, it.SegmentRef))
		}
		delete(s.queue, id)
		n++
	}
	s.queueGone += n
	if s.queueGone > 64 && 2*s.queueGone > len(s.queueIDs) {
		keep := make([]string, 0, len(s.queue))
		for _, id := range s.queueIDs {
			if _, ok := s.queue[id]; ok {
				keep = append(keep, id)
			}
		}
		s.queueIDs, s.queueGone = keep, 0
	}
	if len(s.queue) == 0 {
		s.queueIDs, s.queueGone = nil, 0
	}
	return n
}

func (s *Mem) UpdateMessage(ctx context.Context, m *Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.messages[m.ID]; !ok {
		return ErrNotFound
	}
	s.messages[m.ID] = cloneMessage(m)
	// Capture happens before decode, so a message's application-level dedup key
	// is only known by the time of this update. Index it here or a
	// retransmission will never be recognised.
	if m.DedupKey != "" {
		k := dedupKey(m.Direction, m.Peer, m.DedupKey)
		if _, exists := s.dedup[k]; !exists {
			s.dedup[k] = m.ID
		}
	}
	return nil
}

func (s *Mem) GetMessage(ctx context.Context, id string) (*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.messages[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneMessage(m), nil
}

func (s *Mem) ListMessages(ctx context.Context, f MessageFilter) ([]*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	var out []*Message
	// Walk newest first so a limit keeps the most recent traffic, then reverse
	// so callers receive chronological order.
	for i := len(s.messageIDs) - 1; i >= 0 && len(out) < limit; i-- {
		id := s.messageIDs[i]
		if f.SinceID != "" && id <= f.SinceID {
			break
		}
		m := s.messages[id]
		if f.Peer != "" && m.Peer != f.Peer {
			continue
		}
		if f.PNRID != "" && m.PNRID != f.PNRID {
			continue
		}
		if f.Status != "" && m.Status != f.Status {
			continue
		}
		out = append(out, cloneMessage(m))
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func dedupKey(dir Direction, peer, key string) string {
	return string(dir) + "|" + peer + "|" + key
}

func (s *Mem) FindByDedupKey(ctx context.Context, peer, key string) (string, bool, error) {
	return s.findKey(Inbound, peer, key)
}

func (s *Mem) FindOutboundByKey(ctx context.Context, peer, key string) (string, bool, error) {
	return s.findKey(Outbound, peer, key)
}

func (s *Mem) findKey(dir Direction, peer, key string) (string, bool, error) {
	if key == "" {
		return "", false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.dedup[dedupKey(dir, peer, key)]
	return id, ok, nil
}

func (s *Mem) CreatePNR(ctx context.Context, p *pnr.PNR, events []Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.ID == "" {
		p.ID = ulid.New()
	}
	if _, taken := s.byLocator[p.RecordLocator]; taken {
		return ErrDuplicate
	}
	p.Version = 1
	s.putRecordLocked(p)
	s.noteRecordLocked(p.ID)
	s.appendEventsLocked(p.ID, events)
	s.trimRecordsLocked()
	return nil
}

func (s *Mem) UpdatePNR(ctx context.Context, p *pnr.PNR, expected int64, events []Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.pnrs[p.ID]
	if !ok {
		return ErrNotFound
	}
	if cur.Version != expected {
		return ErrConflict
	}
	p.Version = expected + 1
	s.putRecordLocked(p)
	s.appendEventsLocked(p.ID, events)
	return nil
}

func (s *Mem) DividePNR(ctx context.Context, parent *pnr.PNR, expected int64,
	child *pnr.PNR, parentEvents, childEvents []Event) error {

	s.mu.Lock()
	defer s.mu.Unlock()

	// Everything is checked before anything is written, so a rejected division
	// leaves the store exactly as it found it. Holding the lock across both is
	// what makes this the same promise the Postgres transaction makes.
	cur, ok := s.pnrs[parent.ID]
	if !ok {
		return ErrNotFound
	}
	if cur.Version != expected {
		return ErrConflict
	}
	if child.ID == "" {
		child.ID = ulid.New()
	}
	if _, taken := s.byLocator[child.RecordLocator]; taken {
		return ErrDuplicate
	}
	if _, taken := s.pnrs[child.ID]; taken {
		return ErrDuplicate
	}

	parent.Version = expected + 1
	s.putRecordLocked(parent)
	s.appendEventsLocked(parent.ID, parentEvents)

	child.Version = 1
	s.putRecordLocked(child)
	s.noteRecordLocked(child.ID)
	s.appendEventsLocked(child.ID, childEvents)
	s.trimRecordsLocked()
	return nil
}

// appendEventsLocked keeps the events of a write after those that the
// record has. The record's slice is as long as its events and no longer:
// append doubles a slice, and a record with 5 events then held the room
// of 8.
func (s *Mem) appendEventsLocked(pnrID string, events []Event) {
	if len(events) == 0 {
		return
	}
	has := s.events[pnrID]
	all := make([]memEvent, len(has), len(has)+len(events))
	copy(all, has)
	for _, e := range events {
		all = append(all, packEvent(e))
	}
	s.events[pnrID] = all
}

func (s *Mem) GetPNR(ctx context.Context, locator string) (*pnr.PNR, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.byLocator[locator]
	if !ok {
		return nil, ErrNotFound
	}
	return clonePNR(s.pnrs[id]), nil
}

func (s *Mem) GetPNRByID(ctx context.Context, id string) (*pnr.PNR, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.pnrs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return clonePNR(p), nil
}

func (s *Mem) ListPNRs(ctx context.Context, limit int) ([]*pnr.PNR, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := make([]*pnr.PNR, 0, len(s.pnrs))
	for _, p := range s.pnrs {
		out = append(out, clonePNR(p))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Mem) Events(ctx context.Context, pnrID string) ([]Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	kept := s.events[pnrID]
	if len(kept) == 0 {
		return nil, nil
	}
	out := make([]Event, len(kept))
	for i, m := range kept {
		out[i] = m.event(pnrID, int64(i+1))
	}
	return out, nil
}

func (s *Mem) NextLocatorCounter(ctx context.Context) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter++
	return s.counter, nil
}

func (s *Mem) Close() error { return nil }

func pendingKey(queue, pnrID, code string, segRef int) string {
	return queue + "|" + pnrID + "|" + code + "|" + strconv.Itoa(segRef)
}

func cloneQueueItem(q *QueueItem) *QueueItem {
	c := *q
	if q.WorkedAt != nil {
		t := *q.WorkedAt
		c.WorkedAt = &t
	}
	return &c
}

func (s *Mem) Enqueue(ctx context.Context, item *QueueItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if item.ID == "" {
		item.ID = ulid.New()
	}
	if item.PlacedAt.IsZero() {
		item.PlacedAt = s.now()
	}
	k := pendingKey(item.Queue, item.PNRID, item.Code, item.SegmentRef)
	if _, dup := s.queuePending[k]; dup {
		return ErrDuplicate
	}
	s.queue[item.ID] = cloneQueueItem(item)
	s.queueOf[item.PNRID] = append(s.queueOf[item.PNRID], item.ID)
	s.queueIDs = append(s.queueIDs, item.ID)
	if n := len(s.queueIDs); n > 1 && s.queueIDs[n-1] < s.queueIDs[n-2] {
		sort.Strings(s.queueIDs)
	}
	s.queuePending[k] = item.ID
	return nil
}

func (s *Mem) WorkQueueItem(ctx context.Context, id, by, note string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.queue[id]
	if !ok {
		return ErrNotFound
	}
	if !it.Pending() {
		return ErrConflict
	}
	now := s.now()
	it.WorkedAt = &now
	it.WorkedBy = by
	it.Note = note
	delete(s.queuePending, pendingKey(it.Queue, it.PNRID, it.Code, it.SegmentRef))
	return nil
}

func (s *Mem) ListQueue(ctx context.Context, f QueueFilter) ([]*QueueItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	out := make([]*QueueItem, 0, min(limit, len(s.queueIDs)))
	for i := len(s.queueIDs) - 1; i >= 0 && len(out) < limit; i-- {
		it := s.queue[s.queueIDs[i]]
		if it == nil {
			continue
		}
		if f.Queue != "" && it.Queue != f.Queue {
			continue
		}
		if f.PNRID != "" && it.PNRID != f.PNRID {
			continue
		}
		if !f.IncludeWorked && !it.Pending() {
			continue
		}
		out = append(out, cloneQueueItem(it))
	}
	return out, nil
}

func (s *Mem) QueueCounts(ctx context.Context) (map[string]int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]int{}
	for _, it := range s.queue {
		if it.Pending() {
			out[it.Queue]++
		}
	}
	return out, nil
}

func (s *Mem) FindPNRByDocument(ctx context.Context, compactNumber string) (*pnr.PNR, error) {
	if compactNumber == "" {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	// Every record, not a recent prefix: a document issued months ago is still
	// a document, and answering "not found" for it would be a lie.
	//
	// The 2 parts of each number are compared with the 2 parts of the number
	// that is asked for. The number of each ticket was made into a string to
	// compare: a store of 100,000 records made 200,000 strings for each
	// lookup, with the lock held, and each ticket control message is 1
	// lookup.
	for _, p := range s.pnrs {
		for i := range p.Tickets {
			n := &p.Tickets[i].Number
			if k := len(n.AirlineCode); k+len(n.Serial) == len(compactNumber) &&
				compactNumber[k:] == n.Serial && compactNumber[:k] == n.AirlineCode {
				return clonePNR(p), nil
			}
		}
	}
	return nil, nil
}

func (s *Mem) FindPNRByExternalLocator(ctx context.Context, owner, value string) (*pnr.PNR, error) {
	if value == "" {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.pnrs {
		for _, l := range p.Locators {
			if l.Value == value && (owner == "" || l.Owner == owner) {
				return clonePNR(p), nil
			}
		}
	}
	return nil, nil
}

// RevenueByLeg implements Store.
func (s *Mem) RevenueByLeg(ctx context.Context, wireDate string) ([]LegRevenue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc := map[LegRevenue]int64{}
	for _, p := range s.pnrs {
		if p.Status == pnr.StatusCancelled || p.Pricing == nil || p.Pricing.Total == 0 {
			continue
		}
		var air []pnr.Segment
		for _, sg := range p.Segments {
			if sg.Type == pnr.SegmentAir && sg.Status != "XX" {
				air = append(air, sg)
			}
		}
		if len(air) == 0 {
			continue
		}
		share := p.Pricing.Total / int64(len(air))
		for _, sg := range air {
			if wireDate != "" && !strings.EqualFold(sg.WireDate, wireDate) {
				continue
			}
			carrier := sg.Carrier
			if sg.OperatingCarrier != "" {
				carrier = sg.OperatingCarrier
			}
			k := LegRevenue{Carrier: strings.ToUpper(carrier), FlightNum: strings.TrimLeft(sg.FlightNum, "0"), WireDate: strings.ToUpper(sg.WireDate), Board: strings.ToUpper(sg.Board)}
			acc[k] += share
		}
	}
	out := make([]LegRevenue, 0, len(acc))
	for k, c := range acc {
		k.Cents = c
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Carrier != b.Carrier {
			return a.Carrier < b.Carrier
		}
		if a.FlightNum != b.FlightNum {
			return a.FlightNum < b.FlightNum
		}
		return a.Board < b.Board
	})
	return out, nil
}

type memLease struct {
	holder  string
	expires time.Time
}

// Acquire implements Leaser. A memory store's leases only order the
// processes sharing that store, which is the test harness's case.
func (s *Mem) Acquire(ctx context.Context, system, holder string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases == nil {
		s.leases = map[string]memLease{}
	}
	now := s.now()
	if l, ok := s.leases[system]; ok && l.holder != holder && l.expires.After(now) {
		return false, nil
	}
	s.leases[system] = memLease{holder: holder, expires: now.Add(ttl)}
	return true, nil
}

// Renew implements Leaser.
func (s *Mem) Renew(ctx context.Context, system, holder string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.leases[system]
	if !ok || l.holder != holder || !l.expires.After(s.now()) {
		return false, nil
	}
	s.leases[system] = memLease{holder: holder, expires: s.now().Add(ttl)}
	return true, nil
}

// Release implements Leaser.
func (s *Mem) Release(ctx context.Context, system, holder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.leases[system]; ok && l.holder == holder {
		delete(s.leases, system)
	}
	return nil
}

// Ping implements Pinger: memory is always here.
func (s *Mem) Ping(ctx context.Context) error { return nil }

// SoldSeats implements Store.
func (s *Mem) SoldSeats(ctx context.Context, carrier, wireDate string) ([]SoldSeats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc := map[SoldSeats]int{}
	for _, p := range s.pnrs {
		if p.Status == pnr.StatusCancelled {
			continue
		}
		for _, sg := range p.Segments {
			if sg.Type != pnr.SegmentAir || sg.Carrier != carrier || sg.Status == "XX" {
				continue
			}
			if wireDate != "" && !strings.EqualFold(sg.WireDate, wireDate) {
				continue
			}
			k := SoldSeats{Carrier: sg.Carrier, FlightNum: strings.TrimLeft(sg.FlightNum, "0"), WireDate: strings.ToUpper(sg.WireDate), Board: sg.Board, Class: sg.Class, Status: sg.Status}
			acc[k] += sg.Seats
		}
	}
	out := make([]SoldSeats, 0, len(acc))
	for k, n := range acc {
		k.Seats = n
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.FlightNum != b.FlightNum {
			return a.FlightNum < b.FlightNum
		}
		if a.WireDate != b.WireDate {
			return a.WireDate < b.WireDate
		}
		if a.Board != b.Board {
			return a.Board < b.Board
		}
		if a.Class != b.Class {
			return a.Class < b.Class
		}
		return a.Status < b.Status
	})
	return out, nil
}

// LoadPNRs implements Store.
func (s *Mem) LoadPNRs(ctx context.Context, recs []*pnr.PNR, actor string) error {
	for _, p := range recs {
		if p.RecordLocator != "" {
			if _, err := s.GetPNR(ctx, p.RecordLocator); err == nil {
				return ErrDuplicate
			}
		}
	}
	for _, p := range recs {
		if err := s.CreatePNR(ctx, p, []Event{{Type: "loaded", Actor: actor, At: p.CreatedAt}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Mem) FindPNRsByFlight(ctx context.Context, flightKey, wireDate string, limit int) ([]*pnr.PNR, error) {
	return s.findOnFlight(flightKey, wireDate, limit, pnrOnFlight)
}

// FindPNRsEverOnFlight implements Store.
func (s *Mem) FindPNRsEverOnFlight(ctx context.Context, flightKey, wireDate string, limit int) ([]*pnr.PNR, error) {
	return s.findOnFlight(flightKey, wireDate, limit, pnrEverOnFlight)
}

func (s *Mem) findOnFlight(flightKey, wireDate string, limit int, match func(*pnr.PNR, string, string) bool) ([]*pnr.PNR, error) {
	if flightKey == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10000
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	// The flight's records, and not the store's: a store of 200,000
	// records took 45 ms to read for each flight, under the lock, and a
	// simulator that asked for 150 flights a minute never caught up.
	var out []*pnr.PNR
	for id := range s.byFlight[NormaliseFlightKey(flightKey)] {
		p := s.pnrs[id]
		if p == nil || !match(p, flightKey, wireDate) {
			continue
		}
		out = append(out, clonePNR(p))
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Mem) FindPNRsStale(ctx context.Context, before time.Time, limit int) ([]*pnr.PNR, error) {
	if limit <= 0 {
		limit = 10000
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*pnr.PNR
	for _, p := range s.pnrs {
		if p.Status == pnr.StatusCancelled || !p.UpdatedAt.Before(before) {
			continue
		}
		out = append(out, clonePNR(p))
	}
	// Most overdue first, so a limit drops the least urgent work.
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.Before(out[j].UpdatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Mem) FindPNRsDueBy(ctx context.Context, deadline time.Time, limit int) ([]*pnr.PNR, error) {
	if limit <= 0 {
		limit = 10000
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	type due struct {
		p  *pnr.PNR
		at time.Time
	}
	var found []due
	for _, p := range s.pnrs {
		d := p.NextDeadline()
		if d == nil || !d.Before(deadline) {
			continue
		}
		found = append(found, due{clonePNR(p), *d})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].at.Before(found[j].at) })
	out := make([]*pnr.PNR, 0, len(found))
	for _, f := range found {
		out = append(out, f.p)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ExportPNRs implements Exporter: every record, by id.
func (s *Mem) ExportPNRs(ctx context.Context, fn func(*pnr.PNR) error) error {
	s.mu.RLock()
	all := make([]*pnr.PNR, 0, len(s.pnrs))
	for _, p := range s.pnrs {
		all = append(all, clonePNR(p))
	}
	s.mu.RUnlock()
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	for _, p := range all {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}
