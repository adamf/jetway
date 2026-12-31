package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/adamf/jetway/pkg/pnr"
)

// DayReader is a store that gives the book of 1 day in 1 read. The book of
// a day is every live record that holds a segment of a carrier on a wire
// date.
//
// The lookup by flight gives the same records in 1 call for each flight,
// and each call has a limit. A caller that needs the day of a carrier makes
// thousands of calls, and a call that fails loses the passengers of its
// flight. PNRsOnDate has no limit, and it gives the day or an error.
//
// PNRsOnDate calls fn 1 time for each record of the day and for no other
// record. The read is total: when it returns nil, fn got every record. It
// does not skip a record that it cannot decode. That record is an error.
//
// A record is in the day when FindPNRsByFlight gives it for a flight of the
// carrier on the date. The 2 calls decide with the same functions,
// pnrOnFlight and SegmentOnFlight. These are the rules:
//
//   - The record is not cancelled.
//   - The segment is an air segment and its status is not XX. Each other
//     status counts. A waitlisted segment is in the day.
//   - The carrier of the segment is the carrier that the caller gives. The
//     comparison is exact and it does not ignore case. This is the
//     marketing carrier. The operating carrier of a segment does not count.
//   - The wire date of the segment is the date that the caller gives. The
//     comparison ignores case: "24jan" finds "24JAN".
//
// A record with 2 segments of the carrier on the date comes 1 time.
//
// An empty carrier is an error and an empty wire date is an error. An empty
// value does not mean every carrier or every date.
//
// The records come in the order of their ids, as ExportPNRs gives them.
// They are the records that the store held at 1 moment. fn can change the
// record that it gets, because the store keeps no reference to it.
//
// An error from fn stops the read, and PNRsOnDate returns that error
// unchanged. A context that is cancelled or expired stops the read, and
// PNRsOnDate returns the error of the context.
//
// When PNRsOnDate returns an error, fn got a part of the day or no record.
// The caller must discard that part.
type DayReader interface {
	PNRsOnDate(ctx context.Context, carrier, wireDate string, fn func(*pnr.PNR) error) error
}

var (
	_ DayReader = (*Mem)(nil)
	_ DayReader = (*Postgres)(nil)
	_ DayReader = Split{}
)

// Holding is the part of a record that says which flights it holds: the
// names of the record and its segments. It has no passenger, no ticket and
// no price.
type Holding struct {
	// ID is the id of the record, and RecordLocator its locator.
	ID            string
	RecordLocator string
	// Segments is each segment of the record, in the order of the record.
	// The segments of other carriers and of other dates are there too.
	Segments []pnr.Segment
}

// HoldingsReader is a store that gives the holdings of 1 day in 1 read. It
// is DayReader for a caller that needs the flights of each record and not
// the record: a count of the passengers of each flight, or the connections
// of a day.
//
// A record is in the answer of HoldingsOnDate when it is in the answer of
// PNRsOnDate. The 2 calls decide with the same function, pnrOnDay, and the
// rules are those of DayReader. HoldingsOnDate calls fn 1 time for each
// record of the day. The read is total, and it has no limit.
//
// HoldingsOnDate promises no order. A caller that needs an order sorts by
// Holding.ID, which is the order of PNRsOnDate. The order is not promised
// because it has a cost. To give the records in the order of their ids, a
// database sorts each row of the day before it sends the first row.
//
// The read is less work than PNRsOnDate because the segments are a small
// part of a record. In PostgreSQL the book of 245,428 records of 1 carrier
// was 405 MB as records and 76 MB as holdings (CHANGELOG.md).
//
// fn can keep the Holding that it gets, because the store keeps no
// reference to it. The errors are those of PNRsOnDate: an error from fn
// stops the read and comes back unchanged, a context that is cancelled or
// expired gives the error of the context, and after an error the caller
// must discard what fn got.
type HoldingsReader interface {
	HoldingsOnDate(ctx context.Context, carrier, wireDate string, fn func(*Holding) error) error
}

var (
	_ HoldingsReader = (*Mem)(nil)
	_ HoldingsReader = (*Postgres)(nil)
	_ HoldingsReader = Split{}
)

// A day has a carrier and a date. PNRsOnDate refuses a read that has no
// carrier or no date.
var (
	errDayNoCarrier = errors.New("store: the records of a day need a carrier")
	errDayNoDate    = errors.New("store: the records of a day need a wire date")
)

func dayArgs(carrier, wireDate string) error {
	if carrier == "" {
		return errDayNoCarrier
	}
	if wireDate == "" {
		return errDayNoDate
	}
	return nil
}

// pnrOnDay reports whether a record is in the day of a carrier.
//
// The test of the carrier is the only test that is new. For each segment
// of the carrier on the date, pnrOnDay asks pnrOnFlight the question of the
// lookup by flight. The question is whether the record is a live holding
// on the flight of that segment. A record is in the day when 1 answer is
// yes.
//
// pnrOnDay compares the date first, as SegmentOnFlight compares it. This
// test does not change the answer. It is there because it makes no string.
// pnrOnFlight makes strings for each segment that it reads, and most
// segments of a book are on a different date. A pass over 400,000 records
// took 255 ms without this test and 69 ms with it.
func pnrOnDay(p *pnr.PNR, carrier, wireDate string) bool {
	for i := range p.Segments {
		seg := &p.Segments[i]
		if seg.Carrier != carrier || !strings.EqualFold(seg.WireDate, wireDate) {
			continue
		}
		if pnrOnFlight(p, seg.Carrier+seg.FlightNum, wireDate) {
			return true
		}
	}
	return false
}

// PNRsOnDate implements DayReader.
//
// The read is 1 pass over every record, with the read lock held. The index
// byFlight does not make the pass shorter. Its key has no date, and in the
// store of 1 carrier it names each record.
//
// The pass copies only the records of the day. The lock is free before fn
// runs, and thus fn can read and write the store.
func (s *Mem) PNRsOnDate(ctx context.Context, carrier, wireDate string, fn func(*pnr.PNR) error) error {
	if err := dayArgs(carrier, wireDate); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	var day []*pnr.PNR
	for _, p := range s.pnrs {
		if pnrOnDay(p, carrier, wireDate) {
			day = append(day, clonePNR(p))
		}
	}
	s.mu.RUnlock()
	sort.Slice(day, func(i, j int) bool { return day[i].ID < day[j].ID })
	for _, p := range day {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}

// HoldingsOnDate implements HoldingsReader.
//
// The read is 1 pass over every record, with the read lock held, as in
// PNRsOnDate. The pass copies the segments of the records of the day and
// no other part of a record. The holdings come in the order of the map,
// which is a different order in each read.
func (s *Mem) HoldingsOnDate(ctx context.Context, carrier, wireDate string, fn func(*Holding) error) error {
	if err := dayArgs(carrier, wireDate); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	var day []*Holding
	for _, p := range s.pnrs {
		if pnrOnDay(p, carrier, wireDate) {
			day = append(day, &Holding{ID: p.ID, RecordLocator: p.RecordLocator, Segments: cloneSlice(p.Segments)})
		}
	}
	s.mu.RUnlock()
	for _, h := range day {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(h); err != nil {
			return err
		}
	}
	return nil
}

// PNRsOnDate implements DayReader for the view of this node, with 1 query.
// The rows come as a stream in the order of their ids, and the book is
// never in memory.
//
// Containment narrows and pnrOnDay decides, as in findOnFlight. Containment
// finds each record that has a segment with the carrier and with the wire
// date in upper case. It also finds a cancelled segment and a segment that
// is not an air segment, and pnrOnDay refuses those.
//
// Containment is exact, as it is in findOnFlight. A segment that is stored
// with a wire date that is not in upper case is in no answer of this store,
// by day or by flight.
//
// The read holds 1 connection of the pool until it ends. fn can use the
// store, and each call that it makes takes a second connection.
func (s *Postgres) PNRsOnDate(ctx context.Context, carrier, wireDate string, fn func(*pnr.PNR) error) error {
	if err := dayArgs(carrier, wireDate); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q, err := dayContains(carrier, wireDate)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, state, version FROM pnr
		 WHERE node=$1 AND status <> $2 AND state @> $3::jsonb
		 ORDER BY id`,
		s.node, string(pnr.StatusCancelled), q)
	if err != nil {
		return dayErr(ctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var state []byte
		var version int64
		if err := rows.Scan(&id, &state, &version); err != nil {
			return dayErr(ctx, err)
		}
		var p pnr.PNR
		if err := json.Unmarshal(state, &p); err != nil {
			return fmt.Errorf("store: decode the state of record %s: %w", id, err)
		}
		// The column is authoritative for the version, as in scanPNRRow.
		p.Version = version
		if !pnrOnDay(&p, carrier, wireDate) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(&p); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return dayErr(ctx, err)
	}
	return nil
}

// dayContains is the containment that narrows a read to the records with a
// segment of a carrier on a wire date, as JSON. See PNRsOnDate.
func dayContains(carrier, wireDate string) (string, error) {
	q, err := json.Marshal(map[string]any{"segments": []any{map[string]any{
		"carrier": carrier, "wire_date": strings.ToUpper(wireDate),
	}}})
	return string(q), err
}

// HoldingsOnDate implements HoldingsReader for the view of this node, with
// 1 query. The rows come as a stream in the order in which the database
// finds them, and the query has no sort.
//
// The query asks for the segments of each record and not for its state.
// Containment narrows and pnrOnDay decides, as in PNRsOnDate. The query
// leaves out a cancelled record by the column of its status, which the
// store writes with the state. The id is the column, as it is where
// PNRsOnDate names a record that it cannot decode.
//
// The read holds 1 connection of the pool until it ends. fn can use the
// store, and each call that it makes takes a second connection.
func (s *Postgres) HoldingsOnDate(ctx context.Context, carrier, wireDate string, fn func(*Holding) error) error {
	if err := dayArgs(carrier, wireDate); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q, err := dayContains(carrier, wireDate)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, coalesce(state->>'record_locator', ''), state->'segments' FROM pnr
		 WHERE node=$1 AND status <> $2 AND state @> $3::jsonb`,
		s.node, string(pnr.StatusCancelled), q)
	if err != nil {
		return dayErr(ctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, locator string
		var segments []byte
		if err := rows.Scan(&id, &locator, &segments); err != nil {
			return dayErr(ctx, err)
		}
		h := Holding{ID: id, RecordLocator: locator}
		if err := json.Unmarshal(segments, &h.Segments); err != nil {
			return fmt.Errorf("store: decode the segments of record %s: %w", id, err)
		}
		if !pnrOnDay(&pnr.PNR{Segments: h.Segments}, carrier, wireDate) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(&h); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return dayErr(ctx, err)
	}
	return nil
}

// HoldingsOnDate implements HoldingsReader with the read of the records
// store. A records store that cannot read the holdings of a day gives an
// error and no holdings.
func (s Split) HoldingsOnDate(ctx context.Context, carrier, wireDate string, fn func(*Holding) error) error {
	hr, ok := s.Records.(HoldingsReader)
	if !ok {
		return fmt.Errorf("store: records store %T cannot read the holdings of a day", s.Records)
	}
	return hr.HoldingsOnDate(ctx, carrier, wireDate, fn)
}

// dayErr gives the error of the context when the context stopped the read.
// The driver wraps that error, and the caller of PNRsOnDate gets it bare.
func dayErr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	return fmt.Errorf("store: read the records of a day: %w", err)
}

// PNRsOnDate implements DayReader with the read of the records store. A
// records store that cannot read a day gives an error and no records.
func (s Split) PNRsOnDate(ctx context.Context, carrier, wireDate string, fn func(*pnr.PNR) error) error {
	dr, ok := s.Records.(DayReader)
	if !ok {
		return fmt.Errorf("store: records store %T cannot read the records of a day", s.Records)
	}
	return dr.PNRsOnDate(ctx, carrier, wireDate, fn)
}
