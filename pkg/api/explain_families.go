package api

import (
	"fmt"
	"strings"

	"github.com/adamf/jetway/pkg/acars"
	"github.com/adamf/jetway/pkg/baggage"
	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/mvt"
	"github.com/adamf/jetway/pkg/pnl"
	"github.com/adamf/jetway/pkg/ssim"
	"github.com/adamf/jetway/pkg/store"
)

// The Type B families that are not about a booking.
//
// The gateway branches a Type B message to its family's codec before the
// reservation grammar sees it: schedule, movement, datalink, name list,
// departure control, baggage, availability, in that order (decodeTypeB).
// The console's explanation follows the same order with the same tests,
// so that a message the systems applied is shown as what it is. Each
// explanation is the codec's own reading: the fields are what the codec
// parsed, and nothing here knows the wire a second time. A line that the
// codec did not break into fields is shown as it came.

// explainFamily explains a Type B text that belongs to a family other
// than the reservation grammar's and availability's. It reports false
// when the text belongs to none of them.
func explainFamily(text string, e *Explained) bool {
	switch {
	case ssim.IsSchedule(text):
		explainSchedule(text, e)
	case mvt.IsMovement(text):
		explainMovement(text, e)
	case acars.IsOOOI(text):
		explainDatalink(text, e)
	case pnl.IsNameList(text):
		explainNameList(text, e)
	case dcs.IsDepartureControl(text):
		explainDeparture(text, e)
	case baggage.IsBaggage(text):
		explainBaggage(text, e)
	case baggage.IsTracing(text):
		explainTracing(text, e)
	default:
		return false
	}
	return true
}

// textLines is the text's lines with content, as they came.
func textLines(text string) []string {
	var out []string
	for _, ln := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// lineParts shows each line as it came, for a message or a part of one
// that is not broken into fields.
func lineParts(lines []string) []Part {
	out := make([]Part, 0, len(lines))
	for _, ln := range lines {
		out = append(out, Part{Kind: "line", Wire: ln})
	}
	return out
}

// unreadable is the explanation of a message whose family is known and
// whose codec refused it: the complaint, and every line as it came.
func unreadable(e *Explained, layer, code, text string, err error) {
	e.Summary = "unreadable: " + err.Error()
	e.Diagnostics = append(e.Diagnostics, store.Diagnostic{Layer: layer, Severity: "warn", Code: code, Detail: err.Error()})
	e.Parts = lineParts(textLines(text))
}

// put adds a field when it has a value.
func put(fields []Field, name, value, note string) []Field {
	if value == "" {
		return fields
	}
	return append(fields, Field{Name: name, Value: value, Note: note})
}

func explainMovement(text string, e *Explained) {
	e.Format = "Type B / MVT"
	m, err := mvt.Parse(text)
	if err != nil {
		unreadable(e, "mvt", "unreadable_movement", text, err)
		return
	}
	var what []string
	head := Part{Kind: "flight", Wire: m.Flight + "/" + m.Day + "." + m.Registration + "." + m.Station}
	head.Fields = put(head.Fields, "Flight", m.Flight, "")
	head.Fields = put(head.Fields, "Day", m.Day, "the scheduled day of departure, UTC")
	head.Fields = put(head.Fields, "Registration", m.Registration, "")
	head.Fields = put(head.Fields, "Station", m.Station, "the airport of the movement")
	if m.Correction {
		head.Note = "a correction: it replaces an earlier message"
	}
	e.Parts = append(e.Parts, head)
	pair := func(kind, wire, first, second string, tp *mvt.TimePair) {
		if tp == nil {
			return
		}
		p := Part{Kind: kind, Wire: wire}
		p.Fields = put(p.Fields, first, strings.TrimSpace(tp.DayA+" "+tp.First), "HHMM, UTC")
		p.Fields = put(p.Fields, second, strings.TrimSpace(tp.DayB+" "+tp.Second), "HHMM, UTC")
		e.Parts = append(e.Parts, p)
	}
	if m.AD != nil {
		what = append(what, "departure")
	}
	pair("AD", "actual departure", "Off blocks", "Airborne", m.AD)
	if m.AA != nil {
		what = append(what, "arrival")
	}
	pair("AA", "actual arrival", "Touchdown", "On blocks", m.AA)
	if m.FR != nil {
		what = append(what, "return from airborne")
	}
	pair("FR", "return from airborne", "Touchdown", "On blocks", m.FR)
	single := func(kind, name, value, note string) {
		if value == "" {
			return
		}
		e.Parts = append(e.Parts, Part{Kind: kind, Wire: name, Fields: []Field{{Name: name, Value: value, Note: note}}})
	}
	single("RR", "Return to ramp", m.RR, "HHMM")
	if m.EA != nil {
		single("EA", "Estimated arrival", strings.TrimSpace(strings.TrimSpace(m.EA.Day+" "+m.EA.Time)+" "+m.EA.Airport), "touchdown, and the airport where the message gives one")
	}
	if m.ED != "" || m.EO != "" || m.EB != "" || m.NI != "" {
		what = append(what, "estimate")
	}
	single("ED", "Estimated departure", m.ED, "DDHHMM")
	single("EO", "Estimated take-off", m.EO, "HHMM")
	single("EB", "Estimated on blocks", m.EB, "HHMM")
	single("NI", "Next information", m.NI, "DDHHMM")
	delays := func(kind string, list []mvt.Delay) {
		if len(list) == 0 {
			return
		}
		p := Part{Kind: kind, Wire: "delay"}
		for _, d := range list {
			p.Fields = append(p.Fields, Field{Name: "Delay", Value: "code " + d.Code + " for " + d.Duration, Note: "the reason code, and the duration as HHMM"})
		}
		e.Parts = append(e.Parts, p)
	}
	delays("DL", m.Delays)
	delays("EDL", m.ExtraDelays)
	single("DLA", "Delay sub codes", strings.Join(m.SubCodes, " "), "")
	single("DR", "Diversion reason", m.DR, "")
	if len(m.Pax) > 0 {
		parts := make([]string, len(m.Pax))
		for i, n := range m.Pax {
			parts[i] = fmt.Sprint(n)
		}
		single("PX", "Passengers", strings.Join(parts, "/"), "seats occupied, for each destination where the message splits them")
	}
	single("FLD", "Flight leg date", m.FLD, "the scheduled day of departure of the leg")
	single("SI", "Supplementary information", m.SI, "free text")
	for _, u := range m.Unrecognised {
		e.Parts = append(e.Parts, Part{Kind: "unknown", Wire: u, Unrecognised: true, Note: "the movement codec could not place this line; kept as it came"})
		e.Diagnostics = append(e.Diagnostics, store.Diagnostic{Layer: "mvt", Severity: "info", Code: "unrecognised_line", Detail: u})
	}
	if len(what) == 0 {
		what = []string{"advice"}
	}
	e.Summary = fmt.Sprintf("%s %s at %s: %s", m.Kind, m.Flight, m.Station, strings.Join(what, ", "))
}

func explainBaggage(text string, e *Explained) {
	first := strings.Fields(textLines(text)[0])[0]
	e.Format = "Type B / " + first
	m, err := baggage.Parse(text)
	if err != nil {
		unreadable(e, "baggage", "unreadable_bag_message", text, err)
		return
	}
	bags := 0
	for _, t := range m.Tags {
		bags += max(t.Count, 1)
	}
	summary := string(m.Kind)
	if m.Change != "" {
		summary += " " + m.Change
	}
	if m.Outbound != nil {
		summary += " for " + m.Outbound.Flight + "/" + m.Outbound.Date
	}
	e.Summary = fmt.Sprintf("%s, %d bags", summary, bags)
	if bags == 1 {
		e.Summary = summary + ", 1 bag"
	}
	if m.Version != "" {
		e.Parts = append(e.Parts, Part{Kind: "version", Wire: ".V/" + m.Version,
			Fields: []Field{{Name: "Version", Value: m.Version, Note: "the version, then L local, T transfer or X terminating, then the airport"}}})
	}
	leg := func(kind, wire, name, city string, l *baggage.FlightLeg) {
		if l == nil {
			return
		}
		p := Part{Kind: kind, Wire: wire}
		p.Fields = put(p.Fields, name, l.Flight, "")
		p.Fields = put(p.Fields, "Date", l.Date, "DDMMM")
		p.Fields = put(p.Fields, city, l.City, "")
		p.Fields = put(p.Fields, "Class", l.Class, "")
		e.Parts = append(e.Parts, p)
	}
	leg("outbound", "outbound flight", "Outbound flight", "To", m.Outbound)
	leg("inbound", "inbound flight", "Inbound flight", "From", m.Inbound)
	leg("onward", "onward flight", "Onward flight", "To", m.Onward)
	for _, t := range m.Tags {
		e.Parts = append(e.Parts, Part{Kind: "tags", Wire: "bag tags", Fields: []Field{
			{Name: "First tag", Value: t.Number, Note: "the 10-digit licence plate"},
			{Name: "Tags", Value: fmt.Sprint(max(t.Count, 1)), Note: "consecutive tags from the first"}}})
	}
	if m.Surname != "" {
		p := Part{Kind: "passenger", Wire: "passenger"}
		p.Fields = put(p.Fields, "Surname", m.Surname, "")
		p.Fields = put(p.Fields, "Given", strings.Join(m.Givens, ", "), "")
		e.Parts = append(e.Parts, p)
	}
	for _, el := range m.Elements {
		e.Parts = append(e.Parts, Part{Kind: "element", Wire: el, Note: "kept as it came"})
	}
}

func explainTracing(text string, e *Explained) {
	first := strings.Fields(textLines(text)[0])[0]
	e.Format = "Type B / " + first
	f, err := baggage.ParseTracing(text)
	if err != nil {
		unreadable(e, "baggage", "unreadable_tracing_file", text, err)
		return
	}
	what := map[baggage.Kind]string{baggage.KindAHL: "a bag that did not arrive", baggage.KindOHD: "a bag on hand that nobody claimed", baggage.KindFWD: "a bag forwarded to its passenger"}[f.Kind]
	e.Summary = fmt.Sprintf("%s %s: %s, at %s for %s", f.Kind, f.Reference, what, f.Station, f.Carrier)
	head := Part{Kind: "file", Wire: string(f.Kind) + " " + f.Reference}
	head.Fields = put(head.Fields, "Reference", f.Reference, "the station, the carrier and a serial")
	head.Fields = put(head.Fields, "Station", f.Station, "the office that holds the file")
	head.Fields = put(head.Fields, "Carrier", f.Carrier, "")
	head.Fields = put(head.Fields, "Matches", f.Matches, "the file that this one answers")
	head.Fields = put(head.Fields, "Forward to", f.ForwardTo, "")
	e.Parts = append(e.Parts, head)
	for _, t := range f.Tags {
		e.Parts = append(e.Parts, Part{Kind: "tags", Wire: "bag tags", Fields: []Field{
			{Name: "First tag", Value: t.Number, Note: "the 10-digit licence plate"},
			{Name: "Tags", Value: fmt.Sprint(max(t.Count, 1))}}})
	}
	bag := Part{Kind: "bag", Wire: "the bag and its passenger"}
	bag.Fields = put(bag.Fields, "Surname", f.Surname, "")
	bag.Fields = put(bag.Fields, "Given", strings.Join(f.Givens, ", "), "")
	bag.Fields = put(bag.Fields, "Colour and type", f.ColourType, "the IATA colour and type codes")
	bag.Fields = put(bag.Fields, "Routing", strings.Join(f.Routing, " "), "")
	bag.Fields = put(bag.Fields, "Contact", f.Contact, "")
	bag.Fields = put(bag.Fields, "Text", f.Text, "")
	if len(bag.Fields) > 0 {
		e.Parts = append(e.Parts, bag)
	}
	for _, l := range f.Flights {
		p := Part{Kind: "flight", Wire: l.Flight + "/" + l.Date}
		p.Fields = put(p.Fields, "Flight", l.Flight, "")
		p.Fields = put(p.Fields, "Date", l.Date, "DDMMM")
		e.Parts = append(e.Parts, p)
	}
	for _, el := range f.Elements {
		e.Parts = append(e.Parts, Part{Kind: "element", Wire: el, Note: "kept as it came"})
	}
}

func explainNameList(text string, e *Explained) {
	lines := textLines(text)
	e.Format = "Type B / " + lines[0]
	m, err := pnl.Parse(text)
	if err != nil {
		unreadable(e, "pnl", "unreadable_name_list", text, err)
		return
	}
	total := 0
	for _, g := range m.Groups {
		total += g.Count
	}
	e.Summary = fmt.Sprintf("%s for %s/%s from %s, part %d, %d passengers in %d groups", m.Kind, m.Flight, m.Date, m.Board, m.Part, total, len(m.Groups))
	if m.Final {
		e.Summary += ", the last part"
	}
	head := Part{Kind: "flight", Wire: lines[min(1, len(lines)-1)]}
	head.Fields = put(head.Fields, "Flight", m.Flight, "")
	head.Fields = put(head.Fields, "Date", m.Date, "DDMMM")
	head.Fields = put(head.Fields, "Board", m.Board, "")
	head.Fields = put(head.Fields, "Part", fmt.Sprint(m.Part), "")
	e.Parts = append(e.Parts, head)
	for _, g := range m.Groups {
		names := len(g.Names)
		for _, s := range g.Sections {
			names += len(s.Names)
		}
		e.Parts = append(e.Parts, Part{Kind: "group", Wire: fmt.Sprintf("-%s%02d%s", g.Dest, g.Count, g.Class), Fields: []Field{
			{Name: "Destination", Value: g.Dest},
			{Name: "Class", Value: g.Class},
			{Name: "Passengers", Value: fmt.Sprint(g.Count)},
			{Name: "Name lines", Value: fmt.Sprint(names), Note: "a line can carry a party of several"}}})
	}
}

func explainDeparture(text string, e *Explained) {
	lines := textLines(text)
	e.Format = "Type B / " + lines[0]
	m, err := dcs.Parse(text)
	if err != nil {
		unreadable(e, "dcs", "unreadable_departure_message", text, err)
		return
	}
	e.Summary = string(m.Kind) + " for " + m.Flight
	if m.Date != "" {
		e.Summary += "/" + m.Date
	}
	if m.Board != "" {
		e.Summary += " from " + m.Board
	}
	head := Part{Kind: "flight", Wire: lines[min(1, len(lines)-1)]}
	head.Fields = put(head.Fields, "Flight", m.Flight, "")
	head.Fields = put(head.Fields, "Date", m.Date, "")
	head.Fields = put(head.Fields, "Board", m.Board, "")
	e.Parts = append(e.Parts, head)
	if len(lines) > 2 {
		e.Parts = append(e.Parts, lineParts(lines[2:])...)
	}
}

func explainDatalink(text string, e *Explained) {
	e.Format = "Type B / ACARS"
	m, err := acars.Parse(text)
	if err != nil {
		unreadable(e, "acars", "unreadable_datalink_report", text, err)
		return
	}
	to := m.Destination
	if to == "" {
		to = m.Arrival
	}
	e.Summary = fmt.Sprintf("datalink %s report: %s, %s, %s to %s", m.Kind, m.Flight, m.Registration, m.Departure, to)
	p := Part{Kind: "report", Wire: string(m.Kind)}
	p.Fields = put(p.Fields, "Flight", m.Flight, "")
	p.Fields = put(p.Fields, "Registration", m.Registration, "")
	p.Fields = put(p.Fields, "Departure", m.Departure, "ICAO")
	p.Fields = put(p.Fields, "Destination", m.Destination, "ICAO")
	p.Fields = put(p.Fields, "Arrival", m.Arrival, "ICAO")
	p.Fields = put(p.Fields, "Out", m.Out, "off the gate, HHMM")
	p.Fields = put(p.Fields, "Off", m.Off, "off the ground, HHMM")
	p.Fields = put(p.Fields, "On", m.On, "on the ground, HHMM")
	p.Fields = put(p.Fields, "In", m.In, "on the gate, HHMM")
	p.Fields = put(p.Fields, "Fuel on board", m.FuelOnBoard, "as written")
	p.Fields = put(p.Fields, "Boarded fuel", m.BoardedFuel, "as written")
	e.Parts = append(e.Parts, p)
	if s := m.Service; s != nil {
		sp := Part{Kind: "service", Wire: "datalink service"}
		sp.Fields = put(sp.Fields, "Provider", s.Provider, "")
		sp.Fields = put(sp.Fields, "Ground station", s.Station, "")
		sp.Fields = put(sp.Fields, "Time", s.Time, "DDHHMM")
		sp.Fields = put(sp.Fields, "Message number", s.Number, "")
		e.Parts = append(e.Parts, sp)
	}
	for _, el := range m.Elements {
		e.Parts = append(e.Parts, Part{Kind: "element", Wire: el.ID + " " + el.Value, Note: "an element that the codec keeps and does not read"})
	}
	if m.Text != "" {
		e.Parts = append(e.Parts, Part{Kind: "text", Wire: m.Text})
	}
}

func explainSchedule(text string, e *Explained) {
	lines := textLines(text)
	e.Format = "Type B / " + lines[0]
	m, err := ssim.Parse(text)
	if err != nil {
		unreadable(e, "ssim", "unreadable_schedule_message", text, err)
		return
	}
	for _, d := range m.Diagnostics {
		e.Diagnostics = append(e.Diagnostics, store.Diagnostic{Layer: "ssim", Severity: d.Severity.String(), Code: d.Code, Detail: d.Detail, Line: d.Line})
	}
	e.Summary = fmt.Sprintf("%s %s for %s", m.Kind, m.Action, m.Flight)
	if m.Period.From != "" {
		e.Summary += "/" + m.Period.From
		if !m.Period.Single() {
			e.Summary += " to " + m.Period.To
		}
	}
	head := Part{Kind: "flight", Wire: m.Flight.String()}
	head.Fields = put(head.Fields, "Action", string(m.Action), "")
	head.Fields = put(head.Fields, "Times", string(m.TimeMode), "")
	head.Fields = put(head.Fields, "Carrier", m.Flight.Carrier, "")
	head.Fields = put(head.Fields, "Flight", m.Flight.Number, "")
	head.Fields = put(head.Fields, "From", m.Period.From, "")
	head.Fields = put(head.Fields, "To", m.Period.To, "")
	head.Fields = put(head.Fields, "Days", m.Period.Days, "1 is Monday")
	head.Fields = put(head.Fields, "Equipment", m.Equipment, "")
	e.Parts = append(e.Parts, head)
	for _, l := range m.Legs {
		p := Part{Kind: "leg", Wire: l.String()}
		p.Fields = put(p.Fields, "Board", l.Board, "")
		p.Fields = put(p.Fields, "Off", l.Off, "")
		p.Fields = put(p.Fields, "Depart", l.Depart, "HHMM")
		p.Fields = put(p.Fields, "Arrive", l.Arrive, "HHMM")
		p.Fields = put(p.Fields, "Equipment", l.Equipment, "")
		e.Parts = append(e.Parts, p)
	}
	for _, f := range m.Fragments {
		e.Parts = append(e.Parts, Part{Kind: "unknown", Wire: f, Unrecognised: true, Note: "no recognizer claimed this line; kept as it came"})
	}
}
