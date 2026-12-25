// Package tfm reads and writes the traffic flow management advisories of
// the Air Traffic Control System Command Center (ATCSCC) of the Federal
// Aviation Administration (FAA). The command centre publishes each advisory
// as text. An advisory says that a ground delay program, a ground stop or
// an airspace flow program is proposed, in force or cancelled, or that a
// route is required.
//
// The forms are those of the advisories that the FAA's advisories database
// had on 23 December 2026 and 9 July 2026
// (https://www.fly.faa.gov/adv/advAdvisoryForm). The tests read those
// texts. FAA Order JO 7210.3 lists the items of each advisory: paragraph
// 18-10-6 for a ground delay program, 18-13-4 for a ground stop and
// 18-20-4 for a route advisory
// (https://www.faa.gov/air_traffic/publications/atpubs/foa_html/chap18_section_10.html).
// The order does not give the layout of the text. The layout here is what
// the advisories that were read have.
//
//	ATCSCC ADVZY 082 MSP/ZMP 12/23/2026 CDM GROUND DELAY PROGRAM
//	CTL ELEMENT: MSP
//	ELEMENT TYPE: APT
//	ADL TIME: 1726Z
//	DELAY ASSIGNMENT MODE: UDP
//	ARRIVALS ESTIMATED FOR: 23/1800Z - 24/0559Z
//	CUMULATIVE PROGRAM PERIOD: 23/1800Z - 24/0559Z
//	PROGRAM RATE: 20/20/20/20/20/20/20/24/30/30/60/60
//	FLT INCL: ALL CONTIGUOUS US DEP
//	DEP SCOPE: (ALL+CZY_AP) ZLA ZAU ZLC ZTL ZDC ZNY ZHU ZJX ZFW ZOB ZDV
//	 ZOA ZSE ZBW ZMA ZKC ZME ZID ZAB ZMP
//	...
//	231727-240659
//	26/12/23 17:29
//
// The database shows an advisory in parts: the header, the message, the
// effective time and the signature, each under a label. The text of a
// route advisory has the effective time and the signature as its last 2
// lines. Parse reads both forms, and Build writes the second form for each
// kind.
//
// The package also reads a row of the command centre's page of current
// restrictions (https://www.fly.faa.gov/restrictions/), which has the
// miles-in-trail restrictions in force.
//
// The messages by which a carrier substitutes its flights between the
// slots of a program are not here. Their forms are in documents of the
// FAA's collaborative decision making programme that are files, and no
// public page has them.
package tfm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Kind is the kind of an advisory.
type Kind string

// The kinds. An advisory of another kind is KindText, and its body is
// kept as lines.
const (
	KindGDP           Kind = "GDP"   // ground delay program
	KindGS            Kind = "GS"    // ground stop
	KindAFP           Kind = "AFP"   // airspace flow program
	KindRoute         Kind = "ROUTE" // a route advisory, required or not
	KindRerouteCancel Kind = "REROUTE CANCELLATION"
	KindText          Kind = "TEXT"
)

// Advisory is one advisory.
type Advisory struct {
	// Number is the advisory's number on its day. Facility is the element
	// that the advisory is about and its centre (MSP/ZMP), the name of a
	// flow constrained area (FCAJX7), or DCC for the command centre. Date
	// is as written: 12/23/2026.
	Number   int
	Facility string
	Date     string
	// Title is the rest of the header: CDM GROUND DELAY PROGRAM.
	Title string
	Kind  Kind
	// Proposed says the program is proposed and not yet in force. Cancelled
	// says the advisory cancels a program or a stop.
	Proposed, Cancelled bool
	// One of these is set, by the kind and by Cancelled.
	Program *Program
	Stop    *Stop
	Cancel  *Cancel
	Route   *Route
	// Names is the routes that a reroute cancellation cancels.
	Names []string
	// Text is the body of an advisory of KindText, and of a reroute
	// cancellation the lines after its first.
	Text []string
	// Effective is the time for which the advisory is in force, and
	// Signature the time at which it was sent, as written: 26/12/23 17:29.
	// SignedBy is the position that sent a route advisory.
	Effective Period
	Signature string
	SignedBy  string
}

// Time is a day of the month and a time of that day in UTC. The zero
// Time is no time.
type Time struct{ Day, Hour, Min int }

// IsZero says the time is not set.
func (t Time) IsZero() bool { return t.Day == 0 }

// String is the time as a program advisory has it: 23/1800Z.
func (t Time) String() string {
	if t.IsZero() {
		return ""
	}
	return fmt.Sprintf("%02d/%02d%02dZ", t.Day, t.Hour, t.Min)
}

// Compact is the time as a route advisory has it: 231800.
func (t Time) Compact() string {
	if t.IsZero() {
		return ""
	}
	return fmt.Sprintf("%02d%02d%02d", t.Day, t.Hour, t.Min)
}

// On is the time as a date: the day of the month of that number that is
// nearest to ref.
func (t Time) On(ref time.Time) time.Time {
	ref = ref.UTC()
	best := time.Time{}
	for _, months := range []int{-1, 0, 1} {
		first := time.Date(ref.Year(), ref.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
		c := time.Date(first.Year(), first.Month(), t.Day, t.Hour, t.Min, 0, 0, time.UTC)
		if c.Month() != first.Month() {
			continue
		}
		if best.IsZero() || absDuration(c.Sub(ref)) < absDuration(best.Sub(ref)) {
			best = c
		}
	}
	return best
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// TimeOf is the Time of a date.
func TimeOf(t time.Time) Time {
	t = t.UTC()
	return Time{Day: t.Day(), Hour: t.Hour(), Min: t.Minute()}
}

// Period is a time from which and a time to which.
type Period struct{ From, To Time }

// IsZero says the period is not set.
func (p Period) IsZero() bool { return p.From.IsZero() && p.To.IsZero() }

func (p Period) String() string {
	if p.IsZero() {
		return ""
	}
	return p.From.String() + " - " + p.To.String()
}

// Scope is the departures that a program or a stop takes.
type Scope struct {
	// Name is the word that the advisory has in parentheses: ALL,
	// ALL+CZY_AP, MANUAL, 2ndTier, Internal.
	Name string
	// Facilities is the centres, and for a stop the airports, whose
	// departures are taken.
	Facilities []string
	// DistanceNM is the distance from the airport within which departures
	// are taken, in nautical miles, when the scope is a distance.
	DistanceNM int
}

// Condition is the impacting condition: WEATHER / SNOW-ICE.
type Condition struct{ Category, Detail string }

func (c Condition) String() string {
	if c.Category == "" && c.Detail == "" {
		return ""
	}
	return c.Category + " / " + c.Detail
}

// Field is a line of an advisory that this package gives no name, kept as
// it was.
type Field struct{ Label, Value string }

// Program is a ground delay program or an airspace flow program, in force
// or proposed.
type Program struct {
	// Element is the airport or the flow constrained area, and ElementType
	// APT or FCA. Altitudes is the altitudes of a flow constrained area:
	// FL180 TO FL600.
	Element, ElementType, Altitudes string
	// ADLTime is the time of the demand list that the program was made
	// from, as hhmm.
	ADLTime string
	// Mode is the delay assignment mode: UDP, DAS or GAAP.
	Mode string
	// EstimatedFor is the arrivals, or the entries of a flow constrained
	// area, that the program takes. Cumulative is the period of the
	// program with its earlier revisions.
	EstimatedFor, Cumulative Period
	// Rates is the program rate: flights in each hour of EstimatedFor.
	Rates []int
	// FlightsIncluded is as written: ALL CONTIGUOUS US DEP.
	FlightsIncluded string
	Scope           Scope
	// Exempt is the departure facilities that the program does not take.
	// Canadian is the airports of Canada whose departures it takes, and
	// CanadianNone says the advisory has the word NONE for them.
	Exempt       []string
	Canadian     []string
	CanadianNone bool
	// DelayTable is the centre that the delay assignment table applies to.
	DelayTable string
	// MaxDelay and AvgDelay are in minutes.
	MaxDelay, AvgDelay int
	Condition          Condition
	// Comments is the comment, with a line break where its writer made
	// one.
	Comments string
	// UpdatesBy is the time by which users answer a proposed program.
	UpdatesBy Time
	Other     []Field
}

// Delays is the total, the longest and the mean delay of a stop, in
// minutes.
type Delays struct{ Total, Max, Avg int }

// Stop is a ground stop.
type Stop struct {
	Element, ElementType string
	ADLTime              string
	Period               Period
	Scope                Scope
	Previous, New        Delays
	// Extension is the probability of extension: LOW, MEDIUM or HIGH.
	Extension string
	Condition Condition
	Comments  string
	Other     []Field
}

// Cancel is the cancellation of a program or of a stop.
type Cancel struct {
	Element, ElementType string
	ADLTime              string
	Period               Period
	// Notes is the lines with no label: FLIGHTS MAY RECEIVE NEW EDCTS DUE
	// TO AN ACTIVE AFP.
	Notes    []string
	Comments string
	Other    []Field
}

// Route is a route advisory.
type Route struct {
	// Category and Action are the 2 words of the title: ROUTE RQD, FCA
	// RQD, ROUTE RMD. FlightList says the title has /FL: a list of flights
	// goes with the advisory.
	Category, Action string
	FlightList       bool
	Name             string
	ConstrainedArea  string
	Reason           string
	// IncludeTraffic is the traffic that the route is for, as written and
	// on 1 line. Origins and Destinations are its 2 parts when it has the
	// words DEPARTURES TO.
	IncludeTraffic        string
	Origins, Destinations []string
	Facilities            []string
	FlightStatus          string
	// ValidBy says what the times of Valid are: ETD, or FCA ENTRY TIME.
	ValidBy   string
	Valid     Period
	Extension string
	Remarks   string
	// Restrictions is the associated restrictions, miles-in-trail for one.
	Restrictions  string
	Modifications string
	Routes        []RouteLine
	// TMIID names the initiative: RRDCC517.
	TMIID string
	Other []Field
}

// RouteLine is one line of the routes of a route advisory.
type RouteLine struct {
	// Part is FROM for a line of origin segments and TO for a line of
	// destination segments. It is empty for a line with an origin, a
	// destination and the whole route.
	Part string
	// Origins and Destinations are airports and centres. A centre can
	// leave airports out: ZJX(-CAE -CHS -JAX -SAV).
	Origins, Destinations []string
	// Route is the route. The marks > and < are at the 2 ends of the
	// segment that must be flown as written.
	Route string
}

// Looks says the text is an advisory: it begins with the header.
func Looks(text string) bool {
	return strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "ATCSCC ADVZY ")
}

var (
	headerRe    = regexp.MustCompile(`^ATCSCC ADVZY (\d{1,4}) (\S+) (\d{2}/\d{2}/\d{2,4}) (\S.*)$`)
	slashTimeRe = regexp.MustCompile(`^(\d{2})/(\d{2})(\d{2})Z?$`)
	compactRe   = regexp.MustCompile(`^(\d{2})(\d{2})(\d{2})$`)
	effectiveRe = regexp.MustCompile(`^(\d{6})-(\d{6})$`)
	signatureRe = regexp.MustCompile(`^(\d{2}/\d{2}/\d{2} \d{2}:\d{2})(?:\s+(\S+))?$`)
	routeTitle  = regexp.MustCompile(`^([A-Z]+) (RQD|RMD|PLN|FYI)( /FL)?$`)
	labelRe     = regexp.MustCompile(`^([A-Z][A-Z0-9 ,/]*[A-Z]):(?:[ \t]+(.*)|$)`)
	adlRe       = regexp.MustCompile(`^(\d{4})Z?$`)
	scopeNameRe = regexp.MustCompile(`^\(([^)]*)\)\s*(.*)$`)
	distanceRe  = regexp.MustCompile(`^(\d+)\s*(?:NM)?$`)
)

func parseTime(s string) (Time, error) {
	s = strings.TrimSpace(s)
	m := slashTimeRe.FindStringSubmatch(s)
	if m == nil {
		m = compactRe.FindStringSubmatch(s)
	}
	if m == nil {
		return Time{}, fmt.Errorf("tfm: %q is not a day and a time", s)
	}
	d, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	mi, _ := strconv.Atoi(m[3])
	if d < 1 || d > 31 || h > 23 || mi > 59 {
		return Time{}, fmt.Errorf("tfm: %q is not a day and a time", s)
	}
	return Time{Day: d, Hour: h, Min: mi}, nil
}

func parsePeriod(s string) (Period, error) {
	parts := strings.SplitN(s, " - ", 2)
	if len(parts) != 2 {
		return Period{}, fmt.Errorf("tfm: %q is not a period", s)
	}
	from, err := parseTime(parts[0])
	if err != nil {
		return Period{}, err
	}
	to, err := parseTime(parts[1])
	if err != nil {
		return Period{}, err
	}
	return Period{From: from, To: to}, nil
}

func parseScope(s string) Scope {
	s = strings.TrimSpace(s)
	var sc Scope
	if m := distanceRe.FindStringSubmatch(s); m != nil {
		sc.DistanceNM, _ = strconv.Atoi(m[1])
		return sc
	}
	if m := scopeNameRe.FindStringSubmatch(s); m != nil {
		sc.Name, s = m[1], m[2]
	}
	sc.Facilities = strings.Fields(s)
	return sc
}

func (sc Scope) String() string {
	if sc.DistanceNM > 0 {
		return strconv.Itoa(sc.DistanceNM)
	}
	s := strings.Join(sc.Facilities, " ")
	if sc.Name != "" {
		s = strings.TrimSpace("(" + sc.Name + ") " + s)
	}
	return s
}

func parseCondition(s string) Condition {
	parts := strings.SplitN(s, "/", 2)
	c := Condition{Category: strings.TrimSpace(parts[0])}
	if len(parts) == 2 {
		c.Detail = strings.TrimSpace(parts[1])
	}
	return c
}

func parseDelays(s string) (Delays, error) {
	parts := strings.Split(s, "/")
	if len(parts) != 3 {
		return Delays{}, fmt.Errorf("tfm: %q is not a total, a longest and a mean delay", s)
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return Delays{}, fmt.Errorf("tfm: %q is not a total, a longest and a mean delay", s)
		}
		n[i] = v
	}
	return Delays{Total: n[0], Max: n[1], Avg: n[2]}, nil
}

func (d Delays) String() string { return fmt.Sprintf("%d / %d / %d", d.Total, d.Max, d.Avg) }

func parseRates(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, "/") {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || v < 0 {
			return nil, fmt.Errorf("tfm: %q is not a program rate", s)
		}
		out = append(out, v)
	}
	return out, nil
}

func parseADL(s string) (string, error) {
	m := adlRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", fmt.Errorf("tfm: %q is not an ADL time", s)
	}
	return m[1], nil
}

// adl is the time of the demand list as an advisory has it: 1726Z.
func adl(hhmm string) string {
	if hhmm == "" {
		return ""
	}
	return hhmm + "Z"
}

// The labels of the lines that the page of the database puts around the
// parts of an advisory.
var pageLabels = map[string]bool{"MESSAGE:": true, "RAW TEXT:": true, "EFFECTIVE TIME:": true, "SIGNATURE:": true}

// Parse reads an advisory: the header, the body, and the effective time
// and the signature when the text has them.
func Parse(text string) (*Advisory, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	// Each other space is a space: a tab is not part of a word.
	text = strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, text)
	lines := strings.Split(text, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("tfm: no advisory")
	}
	m := headerRe.FindStringSubmatch(strings.TrimSpace(lines[0]))
	if m == nil {
		return nil, fmt.Errorf("tfm: the text does not begin with the header of an advisory")
	}
	a := &Advisory{Facility: m[2], Date: m[3], Title: strings.TrimSpace(m[4])}
	a.Number, _ = strconv.Atoi(m[1])
	// The body: each line that is not a label of the page, the effective
	// time or the signature.
	var body []string
	for _, l := range lines[1:] {
		t := strings.TrimSpace(l)
		switch {
		case pageLabels[t]:
			continue
		case effectiveRe.MatchString(t):
			e := effectiveRe.FindStringSubmatch(t)
			from, err1 := parseTime(e[1])
			to, err2 := parseTime(e[2])
			if err1 == nil && err2 == nil {
				a.Effective = Period{From: from, To: to}
				continue
			}
		case signatureRe.MatchString(t):
			s := signatureRe.FindStringSubmatch(t)
			a.Signature, a.SignedBy = s[1], s[2]
			continue
		}
		body = append(body, strings.TrimRight(l, " \t"))
	}
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
	}
	for len(body) > 0 && body[0] == "" {
		body = body[1:]
	}
	var err error
	switch title := a.Title; {
	case title == "CDM GROUND DELAY PROGRAM", title == "CDM PROPOSED GROUND DELAY PROGRAM":
		a.Kind, a.Proposed = KindGDP, strings.Contains(title, "PROPOSED")
		a.Program, err = parseProgram(body)
	case title == "CDM AIRSPACE FLOW PROGRAM", title == "CDM PROPOSED AIRSPACE FLOW PROGRAM":
		a.Kind, a.Proposed = KindAFP, strings.Contains(title, "PROPOSED")
		a.Program, err = parseProgram(body)
	case title == "CDM GROUND DELAY PROGRAM CNX":
		a.Kind, a.Cancelled = KindGDP, true
		a.Cancel, err = parseCancel(body)
	case title == "CDM AIRSPACE FLOW PROGRAM CNX":
		a.Kind, a.Cancelled = KindAFP, true
		a.Cancel, err = parseCancel(body)
	case title == "CDM GS CNX":
		a.Kind, a.Cancelled = KindGS, true
		a.Cancel, err = parseCancel(body)
	case title == "CDM GROUND STOP":
		a.Kind = KindGS
		a.Stop, err = parseStop(body)
	case title == "REROUTE CANCELLATION":
		a.Kind, a.Cancelled = KindRerouteCancel, true
		for i, l := range body {
			name, ok := strings.CutSuffix(strings.TrimSpace(l), " HAS BEEN CANCELLED.")
			if !ok {
				a.Text = trimBlank(body[i:])
				break
			}
			a.Names = append(a.Names, name)
		}
		if len(a.Names) == 0 {
			err = fmt.Errorf("tfm: a reroute cancellation names no route")
		}
	case routeTitle.MatchString(title) && hasLabel(body, "NAME"):
		t := routeTitle.FindStringSubmatch(title)
		a.Kind = KindRoute
		a.Route, err = parseRoute(body)
		if a.Route != nil {
			a.Route.Category, a.Route.Action, a.Route.FlightList = t[1], t[2], t[3] != ""
		}
	default:
		a.Kind, a.Text = KindText, body
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

func trimBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func hasLabel(body []string, label string) bool {
	for _, l := range body {
		if strings.HasPrefix(l, label+":") {
			return true
		}
	}
	return false
}

// item is one labelled line of a body with the lines that continue it,
// or a line with no label.
type item struct {
	label string
	lines []string
}

// items divides the body of a program or stop advisory into its labelled
// lines. A line that begins with a space continues the line before it.
// known says which labels the advisory has: a line of a comment can have
// a colon too.
func items(body []string, known map[string]bool) []item {
	var out []item
	for _, l := range body {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, " ") && len(out) > 0 {
			last := &out[len(out)-1]
			last.lines[len(last.lines)-1] += " " + strings.TrimSpace(l)
			continue
		}
		if m := labelRe.FindStringSubmatch(l); m != nil && (known == nil || known[m[1]] || len(out) == 0 || out[len(out)-1].label != "COMMENTS") {
			out = append(out, item{label: m[1], lines: []string{strings.TrimSpace(m[2])}})
			continue
		}
		if len(out) > 0 && out[len(out)-1].label == "COMMENTS" {
			last := &out[len(out)-1]
			last.lines = append(last.lines, strings.TrimSpace(l))
			continue
		}
		out = append(out, item{lines: []string{strings.TrimSpace(l)}})
	}
	return out
}

func comment(lines []string) string {
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

var programLabels = map[string]bool{
	"CTL ELEMENT": true, "ELEMENT TYPE": true, "ALTITUDES INCLUDED": true, "ADL TIME": true, "DELAY ASSIGNMENT MODE": true,
	"ARRIVALS ESTIMATED FOR": true, "ENTRY ESTIMATED FOR": true, "CUMULATIVE PROGRAM PERIOD": true, "ANTICIPATED CUMULATIVE PROGRAM PERIOD": true,
	"PROGRAM RATE": true, "ANTICIPATED PROGRAM RATE": true, "FLT INCL": true, "DEP SCOPE": true, "EXEMPT DEP FACILITIES": true,
	"CANADIAN DEP ARPTS INCLUDED": true, "DELAY ASSIGNMENT TABLE APPLIES TO": true, "MAXIMUM DELAY": true, "ANTICIPATED MAXIMUM DELAY": true,
	"AVERAGE DELAY": true, "ANTICIPATED AVERAGE DELAY": true, "IMPACTING CONDITION": true, "COMMENTS": true, "USER UPDATES MUST BE RECEIVED BY": true,
	"GROUND STOP PERIOD": true, "DEP FACILITIES INCLUDED": true, "PREVIOUS TOTAL, MAXIMUM, AVERAGE DELAYS": true, "NEW TOTAL, MAXIMUM, AVERAGE DELAYS": true,
	"PROBABILITY OF EXTENSION": true, "GDP CNX PERIOD": true, "GS CNX PERIOD": true, "AFP CNX PERIOD": true,
}

func parseProgram(body []string) (*Program, error) {
	p := &Program{}
	var err error
	for _, it := range items(body, programLabels) {
		v := it.lines[0]
		if v == "" && it.label != "" && it.label != "COMMENTS" {
			// A label with nothing after it says nothing.
			continue
		}
		switch strings.TrimPrefix(it.label, "ANTICIPATED ") {
		case "CTL ELEMENT":
			p.Element = v
		case "ELEMENT TYPE":
			p.ElementType = v
		case "ALTITUDES INCLUDED":
			p.Altitudes = v
		case "ADL TIME":
			p.ADLTime, err = parseADL(v)
		case "DELAY ASSIGNMENT MODE":
			p.Mode = v
		case "ARRIVALS ESTIMATED FOR", "ENTRY ESTIMATED FOR":
			p.EstimatedFor, err = parsePeriod(v)
		case "CUMULATIVE PROGRAM PERIOD":
			p.Cumulative, err = parsePeriod(v)
		case "PROGRAM RATE":
			p.Rates, err = parseRates(v)
		case "FLT INCL":
			p.FlightsIncluded = v
		case "DEP SCOPE":
			p.Scope = parseScope(v)
		case "EXEMPT DEP FACILITIES":
			p.Exempt = strings.Fields(v)
		case "CANADIAN DEP ARPTS INCLUDED":
			if v == "NONE" {
				p.CanadianNone = true
			} else {
				p.Canadian = strings.Fields(v)
			}
		case "DELAY ASSIGNMENT TABLE APPLIES TO":
			p.DelayTable = v
		case "MAXIMUM DELAY":
			p.MaxDelay, err = strconv.Atoi(v)
		case "AVERAGE DELAY":
			p.AvgDelay, err = strconv.Atoi(v)
		case "IMPACTING CONDITION":
			p.Condition = parseCondition(v)
		case "COMMENTS":
			p.Comments = comment(it.lines)
		case "USER UPDATES MUST BE RECEIVED BY":
			p.UpdatesBy, err = parseTime(v)
		default:
			p.Other = append(p.Other, Field{Label: it.label, Value: strings.Join(it.lines, " ")})
		}
		if err != nil {
			return nil, fmt.Errorf("tfm: %s: %w", it.label, err)
		}
	}
	if p.Element == "" {
		return nil, fmt.Errorf("tfm: a program names no element")
	}
	return p, nil
}

func parseStop(body []string) (*Stop, error) {
	s := &Stop{}
	var err error
	for _, it := range items(body, programLabels) {
		v := it.lines[0]
		if v == "" && it.label != "" && it.label != "COMMENTS" {
			// A label with nothing after it says nothing.
			continue
		}
		switch it.label {
		case "CTL ELEMENT":
			s.Element = v
		case "ELEMENT TYPE":
			s.ElementType = v
		case "ADL TIME":
			s.ADLTime, err = parseADL(v)
		case "GROUND STOP PERIOD":
			s.Period, err = parsePeriod(v)
		case "DEP FACILITIES INCLUDED":
			s.Scope = parseScope(v)
		case "PREVIOUS TOTAL, MAXIMUM, AVERAGE DELAYS":
			s.Previous, err = parseDelays(v)
		case "NEW TOTAL, MAXIMUM, AVERAGE DELAYS":
			s.New, err = parseDelays(v)
		case "PROBABILITY OF EXTENSION":
			s.Extension = v
		case "IMPACTING CONDITION":
			s.Condition = parseCondition(v)
		case "COMMENTS":
			s.Comments = comment(it.lines)
		default:
			s.Other = append(s.Other, Field{Label: it.label, Value: strings.Join(it.lines, " ")})
		}
		if err != nil {
			return nil, fmt.Errorf("tfm: %s: %w", it.label, err)
		}
	}
	if s.Element == "" {
		return nil, fmt.Errorf("tfm: a ground stop names no element")
	}
	return s, nil
}

func parseCancel(body []string) (*Cancel, error) {
	c := &Cancel{}
	var err error
	for _, it := range items(body, programLabels) {
		v := it.lines[0]
		if v == "" && it.label != "" && it.label != "COMMENTS" {
			// A label with nothing after it says nothing.
			continue
		}
		switch it.label {
		case "CTL ELEMENT":
			c.Element = v
		case "ELEMENT TYPE":
			c.ElementType = v
		case "ADL TIME":
			c.ADLTime, err = parseADL(v)
		case "GDP CNX PERIOD", "GS CNX PERIOD", "AFP CNX PERIOD":
			c.Period, err = parsePeriod(v)
		case "COMMENTS":
			c.Comments = comment(it.lines)
		case "":
			c.Notes = append(c.Notes, it.lines...)
		default:
			c.Other = append(c.Other, Field{Label: it.label, Value: strings.Join(it.lines, " ")})
		}
		if err != nil {
			return nil, fmt.Errorf("tfm: %s: %w", it.label, err)
		}
	}
	if c.Element == "" {
		return nil, fmt.Errorf("tfm: a cancellation names no element")
	}
	return c, nil
}

// width is the longest line of an advisory. The advisories that were read
// break a longer line and begin the next with a space.
const width = 68

// wrap writes a labelled line, broken at width with each next line after
// 1 space.
func wrap(b *strings.Builder, label, value string) {
	line := label + ":"
	if label == "" {
		line = ""
	}
	for i, w := range strings.Fields(value) {
		switch {
		case i == 0 && label == "":
			line = w
		case i == 0:
			line += " " + w
		case len(line)+1+len(w) > width:
			b.WriteString(line + "\n")
			line = " " + w
		default:
			line += " " + w
		}
	}
	b.WriteString(line + "\n")
}

// wrapComment writes the comment: each of its lines broken at width.
func wrapComment(b *strings.Builder, text string) {
	lines := strings.Split(text, "\n")
	wrap(b, "COMMENTS", lines[0])
	for _, l := range lines[1:] {
		line := ""
		for i, w := range strings.Fields(l) {
			switch {
			case i == 0:
				line = w
			case len(line)+1+len(w) > width:
				b.WriteString(line + "\n")
				line = " " + w
			default:
				line += " " + w
			}
		}
		b.WriteString(line + "\n")
	}
}

func (p *Program) build(b *strings.Builder, kind Kind, proposed bool) {
	ant := ""
	if proposed {
		ant = "ANTICIPATED "
	}
	wrap(b, "CTL ELEMENT", p.Element)
	wrap(b, "ELEMENT TYPE", p.ElementType)
	if p.Altitudes != "" {
		wrap(b, "ALTITUDES INCLUDED", p.Altitudes)
	}
	wrap(b, "ADL TIME", adl(p.ADLTime))
	wrap(b, "DELAY ASSIGNMENT MODE", p.Mode)
	if kind == KindAFP {
		wrap(b, "ENTRY ESTIMATED FOR", p.EstimatedFor.String())
	} else {
		wrap(b, "ARRIVALS ESTIMATED FOR", p.EstimatedFor.String())
	}
	wrap(b, ant+"CUMULATIVE PROGRAM PERIOD", p.Cumulative.String())
	rates := make([]string, len(p.Rates))
	for i, r := range p.Rates {
		rates[i] = strconv.Itoa(r)
	}
	wrap(b, ant+"PROGRAM RATE", strings.Join(rates, "/"))
	wrap(b, "FLT INCL", p.FlightsIncluded)
	wrap(b, "DEP SCOPE", p.Scope.String())
	if len(p.Exempt) > 0 {
		wrap(b, "EXEMPT DEP FACILITIES", strings.Join(p.Exempt, " "))
	}
	switch {
	case len(p.Canadian) > 0:
		wrap(b, "CANADIAN DEP ARPTS INCLUDED", strings.Join(p.Canadian, " "))
	case p.CanadianNone:
		wrap(b, "CANADIAN DEP ARPTS INCLUDED", "NONE")
	}
	if p.DelayTable != "" {
		wrap(b, "DELAY ASSIGNMENT TABLE APPLIES TO", p.DelayTable)
	}
	for _, f := range p.Other {
		wrap(b, f.Label, f.Value)
	}
	wrap(b, ant+"MAXIMUM DELAY", strconv.Itoa(p.MaxDelay))
	wrap(b, ant+"AVERAGE DELAY", strconv.Itoa(p.AvgDelay))
	wrap(b, "IMPACTING CONDITION", p.Condition.String())
	wrapComment(b, p.Comments)
	if !p.UpdatesBy.IsZero() {
		wrap(b, "USER UPDATES MUST BE RECEIVED BY", p.UpdatesBy.String())
	}
}

func (s *Stop) build(b *strings.Builder) {
	wrap(b, "CTL ELEMENT", s.Element)
	wrap(b, "ELEMENT TYPE", s.ElementType)
	wrap(b, "ADL TIME", adl(s.ADLTime))
	wrap(b, "GROUND STOP PERIOD", s.Period.String())
	wrap(b, "DEP FACILITIES INCLUDED", s.Scope.String())
	wrap(b, "PREVIOUS TOTAL, MAXIMUM, AVERAGE DELAYS", s.Previous.String())
	wrap(b, "NEW TOTAL, MAXIMUM, AVERAGE DELAYS", s.New.String())
	for _, f := range s.Other {
		wrap(b, f.Label, f.Value)
	}
	wrap(b, "PROBABILITY OF EXTENSION", s.Extension)
	wrap(b, "IMPACTING CONDITION", s.Condition.String())
	wrapComment(b, s.Comments)
}

func (c *Cancel) build(b *strings.Builder, kind Kind) {
	wrap(b, "CTL ELEMENT", c.Element)
	wrap(b, "ELEMENT TYPE", c.ElementType)
	wrap(b, "ADL TIME", adl(c.ADLTime))
	wrap(b, string(kind)+" CNX PERIOD", c.Period.String())
	for _, n := range c.Notes {
		b.WriteString(n + "\n")
	}
	for _, f := range c.Other {
		wrap(b, f.Label, f.Value)
	}
	wrapComment(b, c.Comments)
}

// title is the title that an advisory of the kind has.
func (a *Advisory) title() (string, error) {
	switch a.Kind {
	case KindGDP, KindAFP:
		name := "GROUND DELAY PROGRAM"
		if a.Kind == KindAFP {
			name = "AIRSPACE FLOW PROGRAM"
		}
		switch {
		case a.Cancelled:
			return "CDM " + name + " CNX", nil
		case a.Proposed:
			return "CDM PROPOSED " + name, nil
		}
		return "CDM " + name, nil
	case KindGS:
		if a.Cancelled {
			return "CDM GS CNX", nil
		}
		return "CDM GROUND STOP", nil
	case KindRerouteCancel:
		return "REROUTE CANCELLATION", nil
	case KindRoute:
		if a.Route == nil || a.Route.Category == "" || a.Route.Action == "" {
			return "", fmt.Errorf("tfm: a route advisory needs a category and an action")
		}
		t := a.Route.Category + " " + a.Route.Action
		if a.Route.FlightList {
			t += " /FL"
		}
		return t, nil
	}
	if a.Title == "" {
		return "", fmt.Errorf("tfm: an advisory needs a title")
	}
	return a.Title, nil
}

// Build writes the advisory: the header, the body, the effective time and
// the signature. The title is that of the advisory's kind.
func Build(a *Advisory) (string, error) {
	if a.Facility == "" || strings.ContainsAny(a.Facility, " \n") || a.Date == "" {
		return "", fmt.Errorf("tfm: an advisory needs a facility and a date")
	}
	title, err := a.title()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ATCSCC ADVZY %03d %s %s %s\n", a.Number, a.Facility, a.Date, title)
	switch {
	case a.Kind == KindRoute:
		if err := a.Route.check(); err != nil {
			return "", err
		}
		a.Route.build(&b)
	case a.Kind == KindRerouteCancel:
		if len(a.Names) == 0 {
			return "", fmt.Errorf("tfm: a reroute cancellation names no route")
		}
		for _, n := range a.Names {
			b.WriteString(n + " HAS BEEN CANCELLED.\n")
		}
		if len(a.Text) > 0 {
			b.WriteString("\n" + strings.Join(a.Text, "\n") + "\n")
		}
	case a.Cancelled && a.Cancel != nil:
		a.Cancel.build(&b, a.Kind)
	case a.Program != nil && (a.Kind == KindGDP || a.Kind == KindAFP):
		a.Program.build(&b, a.Kind, a.Proposed)
	case a.Stop != nil && a.Kind == KindGS:
		a.Stop.build(&b)
	case a.Kind == KindText:
		for _, l := range a.Text {
			b.WriteString(l + "\n")
		}
	default:
		return "", fmt.Errorf("tfm: the advisory has no body of its kind")
	}
	if !a.Effective.IsZero() {
		b.WriteString(a.Effective.From.Compact() + "-" + a.Effective.To.Compact() + "\n")
	}
	if a.Signature != "" {
		b.WriteString(a.Signature)
		if a.SignedBy != "" {
			b.WriteString("  " + a.SignedBy)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
