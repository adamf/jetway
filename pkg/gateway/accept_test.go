package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// statusOf is the status of a record's segment as the store has it.
func statusOf(t *testing.T, gw *Gateway, locator string, ref int) string {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	sg := rec.SegmentByRef(ref)
	if sg == nil {
		t.Fatalf("%s has no segment %d", locator, ref)
	}
	return sg.Status
}

// pendingTasks is the codes of a record's pending tasks on the
// schedule-change queue, each with the reference of its segment.
func pendingTasks(t *testing.T, gw *Gateway, rec *pnr.PNR) map[string]int {
	t.Helper()
	items, err := gw.Store.ListQueue(context.Background(), store.QueueFilter{Queue: store.QueueScheduleChange, PNRID: rec.ID})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, it := range items {
		if it.Pending() {
			out[it.Code] = it.SegmentRef
		}
	}
	return out
}

// A schedule message changes the status of the segments that it is about,
// when the gateway is set to. BA0117 of 16 December is cancelled.
//
//   - C1 holds it confirmed (HK): the segment becomes UN. C1 also holds
//     BA0999 of that day, which the message is not about: it stays HK.
//   - C2 holds it on the waitlist (HL): the status stays.
//   - C3 holds BA0117 of 17 December: the status stays.
//
// The flight is then put back, and the UN segment becomes TK. The agent
// accepts: the segment is HK again, and the 2 tasks of the record are
// worked.
//
// A gateway that is not set to leaves each status as it is.
func TestAScheduleMessageChangesTheStatusOfASegment(t *testing.T) {
	gw := scheduleNode(t)
	gw.ScheduleStatus = true
	ctx := context.Background()
	now := time.Now().UTC()
	c1 := &pnr.PNR{RecordLocator: "CNL001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN", Title: "MR", Type: pnr.PaxAdult}},
		Segments: []pnr.Segment{
			{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Board: "LHR", Off: "JFK", Status: "HK", WireDate: "16DEC"},
			{Ref: 2, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0999", Board: "JFK", Off: "BOS", Status: "HK", WireDate: "16DEC"}}}
	contact, err := pnr.ContactSSR(pnr.SSRContactEmail, pnr.AnyCarrier, 0, "j.smith@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	c1.SSRs = append(c1.SSRs, contact)
	if err := gw.Store.CreatePNR(ctx, c1, nil); err != nil {
		t.Fatal(err)
	}
	// The passenger of C1 is told of the cancellation, and that the flight
	// flies again: the second word goes to a segment that is UN.
	var told []string
	gw.Notify = &notify.Notifier{Sink: notify.SinkFunc(func(_ context.Context, n notify.Notice) error {
		told = append(told, n.Locator+" "+string(n.Kind))
		return nil
	})}
	c2 := &pnr.PNR{RecordLocator: "CNL002", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Board: "LHR", Off: "JFK", Status: "HL", WireDate: "16DEC"}}}
	if err := gw.Store.CreatePNR(ctx, c2, nil); err != nil {
		t.Fatal(err)
	}
	heldRecord(t, gw, "CNL003", "BA", "0117", "17DEC")
	if _, err := gw.Ingest(ctx, "BA", scheduleMsg("ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK")); err != nil {
		t.Fatal(err)
	}
	for loc, want := range map[string]string{"CNL001": "UN", "CNL002": "HL", "CNL003": "HK"} {
		if got := statusOf(t, gw, loc, 1); got != want {
			t.Errorf("after the cancellation %s has the status %s, want %s", loc, got, want)
		}
	}
	evs, _ := gw.Store.Events(ctx, c1.ID)
	said := ""
	for _, ev := range evs {
		if ev.Type == "schedule_status" {
			said = ev.Detail
		}
	}
	if !strings.Contains(said, "HK -> UN") {
		t.Errorf("the record's event for the status is %q, want HK -> UN in it", said)
	}
	if _, err := gw.Ingest(ctx, "BA", scheduleMsg("ASM\nUTC\nRIN\nBA0117/16DEC\nLHR JFK")); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, gw, "CNL001", 1); got != "TK" {
		t.Errorf("after the flight was put back CNL001 has the status %s, want TK", got)
	}
	if got := statusOf(t, gw, "CNL001", 2); got != "HK" {
		t.Errorf("the flight that no message was about has the status %s, want HK", got)
	}
	if got := strings.Join(told, ", "); got != "CNL001 cancelled, CNL001 reinstated" {
		t.Errorf("the notices are %q, want the cancellation and the reinstatement for CNL001", got)
	}
	if got := statusOf(t, gw, "CNL002", 1); got != "HL" {
		t.Errorf("after the flight was put back the waitlisted segment has the status %s, want HL", got)
	}
	if got := pendingTasks(t, gw, c1); len(got) != 2 {
		t.Fatalf("CNL001 has the pending tasks %v, want that of the cancellation and that of the reinstatement", got)
	}
	res, err := gw.AcceptSchedule(ctx, "CNL001", AcceptOptions{By: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, gw, "CNL001", 1); got != "HK" || res.Worked != 2 || len(pendingTasks(t, gw, c1)) != 0 {
		t.Errorf("after the acceptance CNL001 has the status %s, %d tasks worked and the pending tasks %v: want HK, 2 and none", got, res.Worked, pendingTasks(t, gw, c1))
	}

	plain := scheduleNode(t)
	heldRecord(t, plain, "CNL001", "BA", "0117", "16DEC")
	if _, err := plain.Ingest(ctx, "BA", scheduleMsg("ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK")); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, plain, "CNL001", 1); got != "HK" {
		t.Errorf("a gateway that is not set to change the status left %s, want HK", got)
	}
}

// An agent accepts the schedule changes of a record. The record has 5
// segments and 4 pending tasks.
//
//	1  BA0117  TK  new times         a task for the time change
//	2  BA0119  UN  does not operate  a task for the cancellation
//	3  BA0121  HK  as it was         a task for an aircraft change
//	4  BA0123  TL  on the waitlist, new times
//	5  BA0125  XX  cancelled before
//
// The fourth task names no segment. The acceptance makes segment 1 HK and
// segment 4 HL, and takes segment 2 off. Segment 3 and segment 5 stay as
// they are. The tasks of segments 1 and 2 are worked, and so is the task
// that names no segment: 3. The task of segment 3 stays. No message goes
// to the carrier. A second acceptance has nothing to accept.
func TestAnAgentAcceptsAScheduleChange(t *testing.T) {
	gw := scheduleNode(t)
	sent := 0
	gw.Sender = SenderFunc(func(ctx context.Context, peer string, raw []byte) error { sent++; return nil })
	ctx := context.Background()
	now := time.Now().UTC()
	seg := func(ref int, flight, status string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: flight, Board: "LHR", Off: "JFK", Status: status, WireDate: "16DEC"}
	}
	rec := &pnr.PNR{RecordLocator: "ACC001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{seg(1, "0117", "TK"), seg(2, "0119", "UN"), seg(3, "0121", "HK"), seg(4, "0123", "TL"), seg(5, "0125", "XX")}}
	if err := gw.Store.CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	for _, task := range []struct {
		code string
		ref  int
	}{{"schedule_tim", 1}, {"schedule_cnl", 2}, {"schedule_eqt", 3}, {"schedule_note", 0}} {
		var sg *pnr.Segment
		if task.ref != 0 {
			sg = rec.SegmentByRef(task.ref)
		}
		if _, err := gw.Queues.PlaceForSegment(ctx, rec, sg, store.QueueScheduleChange, task.code, "a schedule change", ""); err != nil {
			t.Fatal(err)
		}
	}
	res, err := gw.AcceptSchedule(ctx, "ACC001", AcceptOptions{By: "agent 12345678", Note: "the customer was told by telephone"})
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[int]string{1: "HK", 2: "XX", 3: "HK", 4: "HL", 5: "XX"} {
		if got := statusOf(t, gw, "ACC001", ref); got != want {
			t.Errorf("segment %d has the status %s after the acceptance, want %s", ref, got, want)
		}
	}
	if len(res.Segments) != 3 || res.Worked != 3 {
		t.Fatalf("the acceptance changed %d segments and worked %d tasks, want 3 and 3: %+v", len(res.Segments), res.Worked, res.Segments)
	}
	for _, a := range res.Segments {
		want := map[int]AcceptedSegment{1: {Ref: 1, Flight: "BA0117", From: "TK", To: "HK"}, 2: {Ref: 2, Flight: "BA0119", From: "UN", To: "XX", Removed: true},
			4: {Ref: 4, Flight: "BA0123", From: "TL", To: "HL"}}[a.Ref]
		if a != want {
			t.Errorf("the acceptance reports %+v, want %+v", a, want)
		}
	}
	if got := pendingTasks(t, gw, rec); len(got) != 1 || got["schedule_eqt"] != 3 {
		t.Errorf("the pending tasks after the acceptance are %v, want that of segment 3 alone", got)
	}
	stored, _ := gw.Store.GetPNR(ctx, "ACC001")
	evs, _ := gw.Store.Events(ctx, stored.ID)
	said := ""
	for _, ev := range evs {
		if ev.Type == "schedule_accepted" {
			said = ev.Actor + ": " + ev.Detail
		}
	}
	if !strings.HasPrefix(said, "agent 12345678: ") || !strings.Contains(said, "TK -> HK") || !strings.Contains(said, "UN -> XX") || !strings.Contains(said, "the customer was told by telephone") {
		t.Errorf("the record's event for the acceptance is %q", said)
	}
	if stored.Status == pnr.StatusCancelled {
		t.Error("the record is cancelled, and it holds 3 flights")
	}
	if sent != 0 {
		t.Errorf("the acceptance sent %d messages, want none", sent)
	}
	if _, err := gw.AcceptSchedule(ctx, "ACC001", AcceptOptions{By: "agent"}); !errors.Is(err, ErrNothingToAccept) {
		t.Errorf("a second acceptance: %v, want that there is nothing to accept", err)
	}
}

// An acceptance that names its segments changes those and no other. The
// record has BA0117 and BA0119, each TK with a task. The agent accepts
// segment 2: segment 1 is TK with its task, and segment 2 is HK.
//
// A record whose 1 segment does not operate is cancelled by the acceptance.
func TestAnAcceptanceOfNamedSegments(t *testing.T) {
	gw := scheduleNode(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seg := func(ref int, flight, status string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: flight, Board: "LHR", Off: "JFK", Status: status, WireDate: "16DEC"}
	}
	rec := &pnr.PNR{RecordLocator: "ACC002", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{seg(1, "0117", "TK"), seg(2, "0119", "TK")}}
	if err := gw.Store.CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	for ref := 1; ref <= 2; ref++ {
		if _, err := gw.Queues.PlaceForSegment(ctx, rec, rec.SegmentByRef(ref), store.QueueScheduleChange, "schedule_tim", "new times", ""); err != nil {
			t.Fatal(err)
		}
	}
	res, err := gw.AcceptSchedule(ctx, "ACC002", AcceptOptions{Segments: []int{2}, By: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := statusOf(t, gw, "ACC002", 1), statusOf(t, gw, "ACC002", 2); a != "TK" || b != "HK" || res.Worked != 1 {
		t.Errorf("the segments are %s and %s with %d tasks worked, want TK, HK and 1", a, b, res.Worked)
	}
	if got := pendingTasks(t, gw, rec); len(got) != 1 || got["schedule_tim"] != 1 {
		t.Errorf("the pending tasks are %v, want that of segment 1", got)
	}

	gone := &pnr.PNR{RecordLocator: "ACC003", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now, Segments: []pnr.Segment{seg(1, "0117", "UN")}}
	if err := gw.Store.CreatePNR(ctx, gone, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.AcceptSchedule(ctx, "ACC003", AcceptOptions{By: "agent"}); err != nil {
		t.Fatal(err)
	}
	if stored, _ := gw.Store.GetPNR(ctx, "ACC003"); stored.Status != pnr.StatusCancelled || stored.Segments[0].Status != "XX" {
		t.Errorf("a record whose 1 flight does not operate is %s with the segment %s after the acceptance, want it cancelled", stored.Status, stored.Segments[0].Status)
	}
}

// The flights that a passenger holds in place of one that does not operate
// have the status TK until the agent accepts. The record holds BA0119
// confirmed and BA0121 on the waitlist, and BA0123 confirmed, which the
// advice does not name and leaves. The advice makes BA0119 TK and
// puts 1 task on the queue for it. BA0121 is not a confirmed holding, and
// stays. The acceptance makes BA0119 HK and works the task. An advice
// that names no confirmed holding has nothing to do.
func TestTheNewFlightsOfAPassengerAreTK(t *testing.T) {
	gw := scheduleNode(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seg := func(ref int, flight, status string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: flight, Board: "LHR", Off: "JFK", Status: status, WireDate: "16DEC"}
	}
	rec := &pnr.PNR{RecordLocator: "ADV001", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Segments: []pnr.Segment{seg(1, "0117", "XX"), seg(2, "0119", "HK"), seg(3, "0121", "HL"), seg(4, "0123", "HK")}}
	if err := gw.Store.CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.AdviseSchedule(ctx, "ADV001", AdviseOptions{Segments: []int{2, 3}, By: "irops", Reason: "rebooked BA0117 -> BA0119"}); err != nil {
		t.Fatal(err)
	}
	if a, b, c := statusOf(t, gw, "ADV001", 2), statusOf(t, gw, "ADV001", 3), statusOf(t, gw, "ADV001", 4); a != "TK" || b != "HL" || c != "HK" {
		t.Errorf("the segments are %s, %s and %s after the advice, want TK, HL and HK", a, b, c)
	}
	if got := pendingTasks(t, gw, rec); len(got) != 1 || got[CodeScheduleMoved] != 2 {
		t.Errorf("the pending tasks are %v, want 1 for segment 2 with the code %s", got, CodeScheduleMoved)
	}
	if _, err := gw.AdviseSchedule(ctx, "ADV001", AdviseOptions{Segments: []int{3}, By: "irops"}); !errors.Is(err, ErrNothingToAccept) {
		t.Errorf("an advice for a waitlisted segment: %v, want that there is nothing", err)
	}
	res, err := gw.AcceptSchedule(ctx, "ADV001", AcceptOptions{By: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, gw, "ADV001", 2); got != "HK" || res.Worked != 1 || len(pendingTasks(t, gw, rec)) != 0 {
		t.Errorf("after the acceptance the segment is %s with %d tasks worked, want HK and 1", got, res.Worked)
	}
}
