package padis

import (
	"fmt"
	"strconv"
	"time"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/rescode"
)

// BuildOptions parameterises message construction.
type BuildOptions struct {
	Sender     edifact.Party
	Recipient  edifact.Party
	ControlRef string
	MessageRef string
	Now        time.Time
	// SyntaxVersion selects the ISO 9735 version to declare. 3 is the safe
	// default for IATA traffic.
	SyntaxVersion int
	Test          bool
	// Charset is the repertoire the interchange will be encoded on. It is
	// needed at build time, not only at encode time, because the free text
	// this node authors has to be made to fit before it is placed in a
	// segment: UNOA has no lowercase, and an agent identifier such as "web"
	// would otherwise make the whole message unencodable. Zero means UNOA.
	Charset *edifact.Charset
}

// text prepares a value this node authored for the declared repertoire.
//
// Only for text this node writes or forwards. Bytes received from a partner
// are evidence and are kept exactly as they arrived -- that rule is about the
// stored message, and an outbound message is a new artefact this node is
// responsible for making encodable.
func (o BuildOptions) text(s string) string {
	c := o.Charset
	if c == nil {
		c = edifact.CharsetUNOA
	}
	return c.Sanitise(s)
}

func (o BuildOptions) now() time.Time {
	if o.Now.IsZero() {
		return time.Now().UTC()
	}
	return o.Now.UTC()
}

func (o BuildOptions) msgRef() string {
	if o.MessageRef == "" {
		return "1"
	}
	return o.MessageRef
}

// paoresID is the message identifier for the reservation response.
func messageID(t string) edifact.MessageID {
	return edifact.MessageID{Type: t, Version: "96", Release: "1", ControllingAgency: "IA"}
}

func newInterchange(t string, o BuildOptions) *edifact.Interchange {
	now := o.now()
	v := o.SyntaxVersion
	if v == 0 {
		v = 3
	}
	return edifact.NewInterchange(edifact.UNBParams{
		CharsetID: "UNOA", SyntaxVersion: v,
		Sender: o.Sender, Recipient: o.Recipient,
		Date: now.Format("060102"), Time: now.Format("1504"),
		ControlRef: o.ControlRef, AppRef: t, Test: o.Test,
	})
}

// Message function codes carried in the MSG segment, from UN/EDIFACT data
// element 1225. The distinction decode logic branches on: a request expects an
// answer, a response is one, and a cancellation is an advisory -- the sender
// has already cancelled, and nothing in it asks the recipient to decide
// anything.
const (
	FuncCancellation = "1"
	FuncRequest      = "11"
	FuncResponse     = "22"
)

// MessageFunction returns the 1225 function code of m's MSG segment, or ""
// when the message carries none.
func MessageFunction(m edifact.Message) string {
	for _, seg := range m.Find("MSG") {
		if fn := seg.Get(0, 1); fn != "" {
			return fn
		}
	}
	return ""
}

// BuildPAOREQ renders a reservation request for the segments of p operated by
// carrier.
func BuildPAOREQ(p *pnr.PNR, carrier string, o BuildOptions) (*edifact.Interchange, error) {
	body := []edifact.Segment{
		edifact.Seg("MSG", edifact.Comp("", FuncRequest)), // 11: request
		edifact.Seg("ORG", edifact.Comp(o.text(p.Origin.Party), o.text(p.Origin.Agent))),
	}
	if p.RecordLocator != "" {
		body = append(body, edifact.Seg("RCI", edifact.Comp(p.Origin.Party, p.RecordLocator, "")))
	}
	// The carrier's own locator, when the booking has one, so that a leg
	// added later is filed against the record the carrier already holds.
	// See airimp.BuildSell.
	for _, l := range p.Locators {
		if l.Owner == carrier && l.Value != "" {
			body = append(body, edifact.Seg("RCI", edifact.Comp(l.Owner, l.Value, "")))
		}
	}
	body = append(body, tifSegments(p)...)

	n := 0
	for _, s := range p.Segments {
		if s.Carrier != carrier || s.Type != pnr.SegmentAir {
			continue
		}
		body = append(body, tvlSegment(s), edifact.Seg("RPI",
			edifact.Simple(strconv.Itoa(s.Seats)), edifact.Simple("NN")))
		n++
	}
	if n == 0 {
		return nil, fmt.Errorf("padis: record has no %s segments to request", carrier)
	}
	body = append(body, ssrSegments(p, carrier)...)
	for _, c := range p.Contacts {
		body = append(body, edifact.Seg("IFT", edifact.Comp("3", "1"), edifact.Simple(c.Text)))
	}
	for _, osi := range p.OSIs {
		body = append(body, edifact.Seg("IFT", edifact.Comp("4", "28"), edifact.Simple(osi.Text)))
	}

	ic := newInterchange(MsgPAOREQ, o)
	ic.AddMessage(o.msgRef(), messageID(MsgPAOREQ), body...)
	ic.Finalize()
	return ic, nil
}

// BuildPAORES renders a reservation response answering req, where outcomes maps
// a segment key to the status code decided for it.
func BuildPAORES(req edifact.Message, p *pnr.PNR, outcomes map[string]string, locator, carrier string, o BuildOptions) (*edifact.Interchange, error) {
	body := []edifact.Segment{
		edifact.Seg("MSG", edifact.Comp("", FuncResponse)),
	}
	// RCI carries every locator known for the booking. The requester files the
	// reply against their own locator, so omitting it leaves them unable to
	// match the answer to the request.
	var rci []edifact.Element
	if locator != "" {
		rci = append(rci, edifact.Comp(carrier, locator, ""))
	}
	for _, l := range p.Locators {
		if l.Owner != carrier && l.Value != "" {
			rci = append(rci, edifact.Comp(l.Owner, l.Value, ""))
		}
	}
	if len(rci) > 0 {
		body = append(body, edifact.Segment{Tag: "RCI", Elements: rci})
	}
	body = append(body, tifSegments(p)...)
	for _, s := range p.Segments {
		if s.Carrier != carrier {
			continue
		}
		status, ok := outcomes[s.Key()]
		if !ok {
			// A segment that nobody decided is answered NO only when it
			// waits for an answer. The record may hold other segments
			// that this request did not name: a seat confirmed earlier,
			// or one cancelled. The response says nothing about them.
			// Answered NO, a held seat read as refused at the requester.
			if s.Status != "HN" && s.Status != "PN" && !rescode.ActionCode(s.Status).NeedsReply() {
				continue
			}
			status = "NO"
		}
		body = append(body, tvlSegment(s), edifact.Seg("RPI",
			edifact.Simple(strconv.Itoa(s.Seats)), edifact.Simple(status)))
	}
	body = append(body, ssrSegments(p, carrier)...)

	ic := newInterchange(MsgPAORES, o)
	ic.AddMessage(o.msgRef(), messageID(MsgPAORES), body...)
	ic.Finalize()
	return ic, nil
}

func tvlSegment(s pnr.Segment) edifact.Segment {
	dep := FormatTVLDate(s.Depart)
	if s.Type == pnr.SegmentSurface {
		// Date, board and off point are conditional for a surface gap.
		return edifact.Seg("TVL",
			edifact.Simple(""), edifact.Simple(s.Board), edifact.Simple(s.Off),
			edifact.Simple(""), edifact.Simple("ARNK"))
	}
	return edifact.Seg("TVL",
		edifact.Comp(dep, s.DepartTime, dep, s.ArriveTime),
		edifact.Simple(s.Board),
		edifact.Simple(s.Off),
		edifact.Comp(s.Carrier, s.OperatingCarrier),
		edifact.Comp(s.FlightNum, s.Class),
	)
}

// tifSegments groups passengers by surname, one TIF per surname, which is how
// the format expects a family to be carried.
func tifSegments(p *pnr.PNR) []edifact.Segment {
	var order []string
	byName := map[string][]pnr.Passenger{}
	for _, pax := range p.Passengers {
		if _, seen := byName[pax.Surname]; !seen {
			order = append(order, pax.Surname)
		}
		byName[pax.Surname] = append(byName[pax.Surname], pax)
	}
	var out []edifact.Segment
	for _, sn := range order {
		els := []edifact.Element{edifact.Simple(sn)}
		for _, pax := range byName[sn] {
			// The given name and title travel concatenated, and the second
			// component is the traveller type, not the title.
			t := pax.Type
			if t == "" {
				t = pnr.PaxAdult
				if pax.Infant {
					t = pnr.PaxInfant
				}
			}
			els = append(els, edifact.Comp(pax.Given+pax.Title, string(t), strconv.Itoa(pax.Ref)))
		}
		out = append(out, edifact.Segment{Tag: "TIF", Elements: els})
	}
	return out
}

// ssrSegments is the record's service requests for a carrier. A contact
// request (CTCE, CTCM, CTCR) for any carrier goes to each, and it names
// its passenger in a second element, as the PNRGOV guide carries the
// traveller reference of an SSR. Without the reference the receiver had
// the contact of 1 passenger as the contact of the whole booking.
func ssrSegments(p *pnr.PNR, carrier string) []edifact.Segment {
	var out []edifact.Segment
	for _, s := range p.SSRs {
		contact := pnr.IsContactSSR(s.Code)
		forAny := contact && s.Carrier == pnr.AnyCarrier
		if s.Carrier != "" && s.Carrier != carrier && !forAny {
			continue
		}
		els := []edifact.Element{edifact.Comp(
			s.Code, s.Status, strconv.Itoa(s.Count), carrier, "", "", s.Text)}
		if contact && s.PaxRef > 0 {
			els = append(els, edifact.Comp("", "", strconv.Itoa(s.PaxRef)))
		}
		out = append(out, edifact.Seg("SSR", els...))
	}
	return out
}

// BuildCancel renders a cancellation for a carrier's segments.
//
// The cancellation is expressed by the reservation action on each segment
// rather than by a distinct message type: an RPI carrying XX against the
// travel segments, inside a PAOREQ. That much follows from the action code
// vocabulary, which is shared with the teletype side and is not in doubt.
//
// Whether a carrier expects a separate message function code here is the part
// this cannot check, because the PADIS directories are paywalled. If a link
// wants one, that is a per-link profile question, and this is the default.
//
// refs names the segments to cancel by record position. Nil cancels every
// segment this carrier holds.
func BuildCancel(p *pnr.PNR, carrier string, refs []int, o BuildOptions) (*edifact.Interchange, error) {
	want := map[int]bool{}
	for _, r := range refs {
		want[r] = true
	}

	body := []edifact.Segment{
		// A cancellation, not a request: stamping this "11" once made carriers
		// answer cancels as if they were sells, refusing the already-cancelled
		// segments with NO.
		edifact.Seg("MSG", edifact.Comp("", FuncCancellation)),
		edifact.Seg("ORG", edifact.Comp(o.text(p.Origin.Party), o.text(p.Origin.Agent))),
	}
	// Both locators. A cancellation the carrier cannot match to a booking is a
	// cancellation that does not happen.
	if p.RecordLocator != "" {
		body = append(body, edifact.Seg("RCI", edifact.Comp(p.Origin.Party, p.RecordLocator, "")))
	}
	for _, l := range p.Locators {
		if l.Owner == carrier && l.Value != "" {
			body = append(body, edifact.Seg("RCI", edifact.Comp(l.Owner, l.Value, "")))
		}
	}
	body = append(body, tifSegments(p)...)

	n := 0
	for _, s := range p.Segments {
		if s.Carrier != carrier || s.Type != pnr.SegmentAir {
			continue
		}
		// Already-cancelled segments are skipped by default -- a partial
		// cancel must not re-cancel the rest -- but a caller naming refs
		// explicitly is re-issuing, and gets exactly what it asked for.
		if len(want) > 0 {
			if !want[s.Ref] {
				continue
			}
		} else if s.Status == "XX" {
			continue
		}
		body = append(body, tvlSegment(s), edifact.Seg("RPI",
			edifact.Simple(strconv.Itoa(s.Seats)), edifact.Simple(string(rescode.Cancel))))
		n++
	}
	if n == 0 {
		return nil, fmt.Errorf("padis: record has no %s segments left to cancel", carrier)
	}

	ic := newInterchange(MsgPAOREQ, o)
	ic.AddMessage(o.msgRef(), messageID(MsgPAOREQ), body...)
	ic.Finalize()
	return ic, nil
}
