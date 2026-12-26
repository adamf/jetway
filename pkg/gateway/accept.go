package gateway

// A schedule change in the booking of a distribution system, and the
// agent's acceptance of it.
//
// An airline that cancels or retimes a flight changes the status of the
// segment in each booking that a distribution system holds. The system puts
// the booking on a queue of the agency that made it. The agent tells the
// customer, and then accepts the change or asks for another flight. The
// acceptance changes the status codes of the record: a segment that the
// airline confirmed with a schedule change becomes a holding again, and a
// segment that does not operate comes off.
//
// What this file follows was read on public pages of Travelport's help.
//
//   - "PNR Status Codes" gives the meanings: TK is "Schedule Change. Advise
//     passenger of new scheduled times", TL is the same for a waitlisted
//     segment, UN is "Unable - no flight", HX is "Cancel confirm hold", and
//     WK, WL and WN are the schedule change of a confirmed, a waitlisted
//     and a needed segment.
//   - "Accepting Schedule Changes" says that the acceptance "modifies either
//     the status code of the segment or cancels unnecessary segments", and
//     gives the codes by system (rescode.Accepted).
//   - "Flight disruption - NDC schedule changes" says that the original
//     flight that does not operate shows UN, that the new flight on which
//     the customer is re-accommodated shows TK, that the booking goes to a
//     queue of the agency, and that the agent must accept, modify or
//     cancel.
//   - "Work booking files in queue" says "you should advise your customer
//     of the change", and that the agent then changes the advice code.
//
// None of those pages describes a message to the airline when an agent
// accepts. AcceptSchedule sends none: the airline has the segment as it
// confirmed it. An airline can ask for more, as Delta asks its agencies
// for an OSI element with the customer's acceptance (pro.delta.com,
// "Schedule Change and Ticket Revalidation"). That is each airline's own
// rule and is not built.
//
// The gateway puts the statuses on a record itself when ScheduleStatus is
// set. A node that is a distribution system hears of a cancellation in a
// schedule message, and that message names a flight and no booking. The
// practice is that the airline's own system sends each booking its new
// status. That message is a teletype message of AIRIMP, whose text is paid
// and was not read. So the status here comes from the schedule message,
// and the option says so.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/rescode"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/telemetry"
)

// The codes of the tasks that this file puts on the schedule-change queue
// and works.
const (
	// CodeScheduleMoved is the task of a booking whose passenger has other
	// flights in place of one that does not operate: the agent tells the
	// customer and accepts.
	CodeScheduleMoved = "schedule_moved"
)

// AdviseOptions say which segments a schedule change put on a record.
type AdviseOptions struct {
	// Segments are the references of the segments that the passenger holds
	// in place of a flight that does not operate.
	Segments []int
	By       string
	// Reason is the task's text for the agent.
	Reason string
}

// AdviseSchedule marks segments that a passenger holds in place of a flight
// that does not operate: a confirmed holding (HK) becomes TK, "schedule
// change, advise the passenger of the new scheduled times". It puts the
// record on the schedule-change queue with the task CodeScheduleMoved, for
// the agent who tells the customer. The seat is held all the time: TK is a
// confirmed status.
//
// It returns the record, and ErrNothingToAccept when no segment that is
// named is a confirmed holding.
func (g *Gateway) AdviseSchedule(ctx context.Context, locator string, opts AdviseOptions) (*pnr.PNR, error) {
	ctx, span := telemetry.Start(ctx, "jetway.schedule.advise", telemetry.AttrLocator.String(locator))
	defer span.End()
	want := map[int]bool{}
	for _, ref := range opts.Segments {
		want[ref] = true
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			return nil, err
		}
		expected := rec.Version
		now := g.now()
		var first *pnr.Segment
		var names []string
		for i := range rec.Segments {
			s := &rec.Segments[i]
			if s.Type != pnr.SegmentAir || !want[s.Ref] || s.Status != "HK" {
				continue
			}
			s.Status = "TK"
			names = append(names, s.Describe())
			if first == nil {
				first = s
			}
		}
		if first == nil {
			return rec, ErrNothingToAccept
		}
		rec.UpdatedAt = now
		ev := store.Event{Type: "schedule_advised", At: now, Actor: opts.By,
			Detail: strings.Join(names, ", ") + " TK: advise the passenger" + reasonSuffix(opts.Reason)}
		switch err := g.Store.UpdatePNR(ctx, rec, expected, []store.Event{ev}); {
		case err == nil:
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			return nil, fmt.Errorf("gateway: persist a schedule change: %w", err)
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		if g.Queues != nil {
			reason := opts.Reason
			if reason == "" {
				reason = strings.Join(names, ", ") + ": tell the passenger and accept"
			}
			if _, err := g.Queues.PlaceForSegment(ctx, rec, first, store.QueueScheduleChange, CodeScheduleMoved, reason, ""); err != nil {
				g.Log.Error("could not queue a schedule change for its agent", "locator", locator, "err", err)
			}
		}
		return rec, nil
	}
	return nil, fmt.Errorf("gateway: gave up advising a schedule change after %d attempts: %w", maxAttempts, lastErr)
}

// AcceptOptions say what an agent accepts.
type AcceptOptions struct {
	// Segments are the references of the segments to accept. Nil is each
	// segment of the record that has the status of a schedule change.
	Segments []int
	// By names the agent, and Note is what the agent says: that the
	// customer was told, and by whom.
	By   string
	Note string
}

// AcceptedSegment is 1 segment that an acceptance changed.
type AcceptedSegment struct {
	Ref    int    `json:"ref"`
	Flight string `json:"flight"`
	// From is the status that the segment had, and To the one that it has.
	// Removed says the segment came off the record: To is then XX.
	From    string `json:"from"`
	To      string `json:"to"`
	Removed bool   `json:"removed,omitempty"`
}

// AcceptResult is the record after an acceptance, and what changed.
type AcceptResult struct {
	PNR      *pnr.PNR
	Segments []AcceptedSegment
	// Worked is the tasks of the schedule-change queue that the acceptance
	// cleared.
	Worked int
}

// ErrNothingToAccept is returned when no segment that is named has the
// status of a schedule change.
var ErrNothingToAccept = errors.New("gateway: record has no schedule change to accept")

// AcceptSchedule is an agent's acceptance of the schedule changes of a
// record. Each segment that has the status of a schedule change takes the
// status that rescode.Accepted gives: TK becomes HK and TL becomes HL, and
// a segment that does not operate (UN, UC, NO, HX, WK, WL, WN) comes off
// the record. The record is written once, with 1 event. The pending tasks
// of the schedule-change queue for the segments that changed are worked,
// and so are those of the record that name no segment.
//
// No message goes to a carrier: the carrier has each segment as it
// confirmed it, and it took a segment that does not operate off its own
// record when it cancelled the flight. A segment that comes off here gives
// no seat back to the node's own inventory either. A caller that wants the
// carrier told cancels the segment (Cancel).
func (g *Gateway) AcceptSchedule(ctx context.Context, locator string, opts AcceptOptions) (*AcceptResult, error) {
	ctx, span := telemetry.Start(ctx, "jetway.schedule.accept", telemetry.AttrLocator.String(locator))
	defer span.End()
	want := map[int]bool{}
	for _, ref := range opts.Segments {
		want[ref] = true
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			return nil, err
		}
		expected := rec.Version
		now := g.now()
		res := &AcceptResult{PNR: rec}
		var details []string
		for i := range rec.Segments {
			s := &rec.Segments[i]
			if s.Type != pnr.SegmentAir || (len(want) > 0 && !want[s.Ref]) {
				continue
			}
			to, removed, ok := rescode.Accepted(rescode.ActionCode(s.Status))
			if !ok {
				continue
			}
			a := AcceptedSegment{Ref: s.Ref, Flight: s.Carrier + s.FlightNum, From: s.Status, To: string(to), Removed: removed}
			if removed {
				a.To = "XX"
			}
			details = append(details, fmt.Sprintf("%s %s -> %s", s.Describe(), a.From, a.To))
			s.Status = a.To
			res.Segments = append(res.Segments, a)
		}
		if len(res.Segments) == 0 {
			return res, ErrNothingToAccept
		}
		events := []store.Event{{Type: "schedule_accepted", At: now, Actor: opts.By,
			Detail: strings.Join(details, "; ") + reasonSuffix(opts.Note)}}
		if !hasLiveSegment(rec) {
			rec.Status = pnr.StatusCancelled
			events = append(events, store.Event{Type: "record_cancelled", At: now, Actor: opts.By, Detail: "no live segment remains"})
		}
		rec.UpdatedAt = now
		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			return nil, fmt.Errorf("gateway: persist an acceptance: %w", err)
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		res.Worked = g.workAccepted(ctx, rec, res.Segments, opts)
		span.SetAttributes(telemetry.AttrRecordID.String(rec.ID))
		return res, nil
	}
	return nil, fmt.Errorf("gateway: gave up accepting a schedule change after %d attempts: %w", maxAttempts, lastErr)
}

// workAccepted clears the pending tasks of the schedule-change queue for
// the segments that an acceptance changed, and those of the record that
// name no segment. It returns the number that it cleared.
func (g *Gateway) workAccepted(ctx context.Context, rec *pnr.PNR, changed []AcceptedSegment, opts AcceptOptions) int {
	if g.Queues == nil {
		return 0
	}
	items, err := g.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange, PNRID: rec.ID})
	if err != nil {
		g.Log.Error("could not read the tasks of an accepted schedule change", "locator", rec.RecordLocator, "err", err)
		return 0
	}
	refs := map[int]bool{}
	for _, a := range changed {
		refs[a.Ref] = true
	}
	note := "accepted"
	if opts.Note != "" {
		note += ": " + opts.Note
	}
	n := 0
	for _, it := range items {
		// The list has the pending tasks and no other.
		if it.SegmentRef != 0 && !refs[it.SegmentRef] {
			continue
		}
		if err := g.Queues.Work(ctx, it.ID, opts.By, note); err != nil {
			g.Log.Error("could not work the task of an accepted schedule change", "locator", rec.RecordLocator, "err", err)
			continue
		}
		n++
	}
	return n
}

// scheduleStatus puts the status of a schedule change on the segments of a
// record that are on a flight, when the gateway is set to (ScheduleStatus).
// to gives the new status for the status that a segment has, and "" for a
// segment to leave. It returns the segments that it changed.
func (g *Gateway) scheduleStatus(ctx context.Context, rec *pnr.PNR, refs []int, to func(status string) string, msg *store.Message) (int, error) {
	want := map[int]bool{}
	for _, ref := range refs {
		want[ref] = true
	}
	for attempt := 0; attempt < 5; attempt++ {
		expected := rec.Version
		var details []string
		for i := range rec.Segments {
			s := &rec.Segments[i]
			if !want[s.Ref] {
				continue
			}
			now := to(s.Status)
			if now == "" || now == s.Status {
				continue
			}
			details = append(details, fmt.Sprintf("%s %s -> %s", s.Describe(), s.Status, now))
			s.Status = now
		}
		if len(details) == 0 {
			return 0, nil
		}
		rec.UpdatedAt = msg.At
		ev := store.Event{Type: "schedule_status", Detail: strings.Join(details, "; "), MessageID: msg.ID, Actor: "schedule", At: msg.At}
		err := g.Store.UpdatePNR(ctx, rec, expected, []store.Event{ev})
		switch {
		case err == nil:
			g.Bus.Publish(EvPNR, g.pnrView(rec))
			return len(details), nil
		case errors.Is(err, store.ErrConflict):
			fresh, gerr := g.Store.GetPNR(ctx, rec.RecordLocator)
			if gerr != nil {
				return 0, gerr
			}
			*rec = *fresh
			continue
		default:
			return 0, err
		}
	}
	return 0, store.ErrConflict
}
