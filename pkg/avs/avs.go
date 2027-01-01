// Package avs decodes and builds Availability Status messages.
//
// AVS is how a carrier grants free sale: it broadcasts, over Type B, which
// booking classes may be sold without asking. A distribution system caches
// that and sells against it, which is what removes a round trip from every
// booking.
//
// # What is guessed and what is not
//
// The normative source is AIRIMP Chapter 4, which is a paid IATA publication.
// Its published contents page names the shape -- segment status code families
// C, AS, L and LA, then Numeric Availability Status Messages as Options 1, 2
// and 3, each marked bilateral, plus selective query and enhanced data
// messages. Three numbered options that are explicitly bilateral is the
// standard saying the numeric form is agreed per partner rather than fixed.
//
// So this package makes the grammar a Profile and the status-code meanings
// configuration. That is not a workaround for the paywall; it is what the
// standard describes.
//
// The default status map contains only codes whose meaning is not in doubt.
// Anything else decodes to a diagnostic naming the unmapped code rather than a
// guess, because a wrong guess here does not fail loudly -- it sells seats that
// were never offered.
package avs

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/pnr"
)

// MessageIdentifier is the identifier an AVS message carries.
const MessageIdentifier = "AVS"

// IsAvailability reports whether Type B text carries availability rather than a
// booking.
//
// Exported because two places need the same answer -- the pipeline, to route
// the message, and the console, to explain it. When they disagreed, the console
// ran availability through the reservation grammar and reported every line as
// unrecognised.
func IsAvailability(text string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		return l == MessageIdentifier || strings.HasPrefix(l, MessageIdentifier+" ")
	}
	return false
}

// StatusMap translates a carrier's status codes into distribution statuses.
type StatusMap map[string]avail.Status

// DefaultStatusMap holds only the codes whose meaning is unambiguous across
// links. It is deliberately short.
//
// AIRIMP names further families -- AS, LA, and the numeric A and L codes --
// whose meanings are in the paid manual and, for the numeric ones, agreed
// bilaterally. They are absent here on purpose: an unmapped code produces a
// diagnostic an operator must resolve, whereas a guessed one quietly grants
// free sale on a class the carrier may have closed.
var DefaultStatusMap = StatusMap{
	"O": avail.Open,
	"C": avail.Closed,
	"L": avail.Waitlist,
	"R": avail.Request,
}

// Clone copies the map so a link profile can extend it without side effects.
func (m StatusMap) Clone() StatusMap {
	out := make(StatusMap, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Severity and Diagnostic mirror the other codec packages.
type Severity int

const (
	Info Severity = iota
	Warn
	Error
)

func (s Severity) String() string {
	switch s {
	case Info:
		return "info"
	case Warn:
		return "warn"
	case Error:
		return "error"
	}
	return "unknown"
}

// Diagnostic is a non-fatal observation.
type Diagnostic struct {
	Severity Severity
	Line     int
	Code     string
	Detail   string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s:%d:%s: %s", d.Severity, d.Line, d.Code, d.Detail)
}

// Message is a decoded availability status message.
type Message struct {
	// Entries are the availability beliefs the message asserts.
	Entries []avail.Entry
	// Text is the message text as received.
	Text        string
	Profile     string
	Diagnostics []Diagnostic
}

// HasErrors reports whether anything was lost.
func (m *Message) HasErrors() bool {
	for _, d := range m.Diagnostics {
		if d.Severity == Error {
			return true
		}
	}
	return false
}

func (m *Message) diag(sev Severity, line int, code, format string, args ...any) {
	m.Diagnostics = append(m.Diagnostics, Diagnostic{sev, line, code, fmt.Sprintf(format, args...)})
}

// Profile is a per-link AVS grammar.
type Profile struct {
	Name   string
	Status StatusMap
	// Recognizers are tried first to last on each line.
	Recognizers []Recognizer
}

// context carries the flight a bare class/status line applies to.
type context struct {
	Carrier, FlightNum, WireDate, Board, Off string
	Depart                                   time.Time
	valid                                    bool
}

// Recognizer interprets one line, updating the flight context or emitting
// entries against it.
type Recognizer struct {
	Name  string
	Match func(line string, ctx *context, p *Profile, now time.Time) ([]avail.Entry, bool)
}

// MaxSeats is the largest seat count this profile can carry in a status token.
//
// The wire field is a small number of digits and the recognisers bound it, so
// the builder clamps to the same bound rather than emitting a token its own
// parser would reject. Found by round-tripping: Build produced four-digit
// counts that Parse dropped as unrecognised lines, in silence, which is the
// decoder-depending-on-its-own-output failure this package now fuzzes for.
const MaxSeats = 9999

// The 3 forms of a line. Each is read by a scanner that takes the same
// lines as the regular expression beside it, which the tests keep as the
// reference (scan_test.go). A carrier sends the availability of each flight
// in each round, and a distribution system reads each line of each message.
// With the regular expressions a line was matched 2 times, 1 time for its
// unmapped codes and 1 time by its recognizer, and each match made a slice.
//
// A flight line names the segment that following status lines apply to:
//
//	BA0175/27SEP/LHRJFK
//	^(?:AVS +)?([A-Z0-9]{2}) ?(\d{1,4}[A-Z]?)[/ ]+(\d{2}[A-Z]{3})[/ ]+([A-Z]{3})[/ ]?([A-Z]{3})$
//
// A status line carries one or more class/status pairs, each optionally
// with a seat count for the numeric form:
//
//	Y/O J/C M/L4
//	^([A-Z])[/ ]?([A-Z]{1,2})(\d{1,4})?$
//
// A self-contained line names the flight and one class:
//
//	BA0175 27SEP LHRJFK Y O4
//	the flight line, then [/ ]+ and the status token

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isSep(c byte) bool   { return c == '/' || c == ' ' }

// flightHead is the fields of a flight line.
type flightHead struct{ carrier, number, date, board, off string }

// scanHead reads a flight line from the start of s. It returns the fields
// and what is left of s after the off point.
func scanHead(s string) (h flightHead, rest string, ok bool) {
	// (?:AVS +)? : a line that begins with AVS and a space has no other
	// reading, because the carrier is 2 characters and a digit follows it.
	if strings.HasPrefix(s, "AVS ") {
		s = strings.TrimLeft(s[3:], " ")
	}
	// ([A-Z0-9]{2}) ?
	if len(s) < 2 || !(isUpper(s[0]) || isDigit(s[0])) || !(isUpper(s[1]) || isDigit(s[1])) {
		return h, "", false
	}
	h.carrier, s = s[:2], s[2:]
	if len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	// (\d{1,4}[A-Z]?)
	n := 0
	for n < len(s) && n < 4 && isDigit(s[n]) {
		n++
	}
	if n == 0 {
		return h, "", false
	}
	if n < len(s) && isUpper(s[n]) {
		n++
	}
	h.number, s = s[:n], s[n:]
	// [/ ]+(\d{2}[A-Z]{3})
	if s, ok = skipSeps(s); !ok {
		return h, "", false
	}
	if len(s) < 5 || !isDigit(s[0]) || !isDigit(s[1]) || !isUpper(s[2]) || !isUpper(s[3]) || !isUpper(s[4]) {
		return h, "", false
	}
	h.date, s = s[:5], s[5:]
	// [/ ]+([A-Z]{3})[/ ]?([A-Z]{3})
	if s, ok = skipSeps(s); !ok {
		return h, "", false
	}
	if len(s) < 3 || !isUpper(s[0]) || !isUpper(s[1]) || !isUpper(s[2]) {
		return h, "", false
	}
	h.board, s = s[:3], s[3:]
	if len(s) > 0 && isSep(s[0]) {
		s = s[1:]
	}
	if len(s) < 3 || !isUpper(s[0]) || !isUpper(s[1]) || !isUpper(s[2]) {
		return h, "", false
	}
	h.off, s = s[:3], s[3:]
	return h, s, true
}

// skipSeps takes 1 separator or more from the start of s.
func skipSeps(s string) (string, bool) {
	n := 0
	for n < len(s) && isSep(s[n]) {
		n++
	}
	return s[n:], n > 0
}

// scanToken reads a status token that is the whole of s: a class, a status
// code of 1 or 2 letters, and a count of 1 to 4 digits or no count.
func scanToken(s string) (class, code, count string, ok bool) {
	if len(s) < 2 || !isUpper(s[0]) {
		return "", "", "", false
	}
	class, s = s[:1], s[1:]
	if isSep(s[0]) {
		s = s[1:]
	}
	n := 0
	for n < len(s) && n < 2 && isUpper(s[n]) {
		n++
	}
	if n == 0 {
		return "", "", "", false
	}
	code, s = s[:n], s[n:]
	if len(s) > 4 {
		return "", "", "", false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return "", "", "", false
		}
	}
	return class, code, s, true
}

// scanFlight reads a line that is a flight line and no more.
func scanFlight(line string) (flightHead, bool) {
	h, rest, ok := scanHead(line)
	return h, ok && rest == ""
}

// scanSingle reads a self-contained line: a flight line, 1 separator or
// more, and 1 status token.
func scanSingle(line string) (h flightHead, class, code, count string, ok bool) {
	h, rest, ok := scanHead(line)
	if !ok {
		return h, "", "", "", false
	}
	if rest, ok = skipSeps(rest); !ok {
		return h, "", "", "", false
	}
	class, code, count, ok = scanToken(rest)
	return h, class, code, count, ok
}

func matchSingle(line string, ctx *context, p *Profile, now time.Time) ([]avail.Entry, bool) {
	h, class, code, count, ok := scanSingle(line)
	if !ok {
		return nil, false
	}
	depart, err := pnr.ResolveDate(h.date, now)
	if err != nil {
		return nil, false
	}
	e, ok := p.entry(h.carrier, h.number, depart, h.board, h.off, class, code, count, now)
	if !ok {
		return nil, false
	}
	return []avail.Entry{e}, true
}

func matchFlight(line string, ctx *context, p *Profile, now time.Time) ([]avail.Entry, bool) {
	h, ok := scanFlight(line)
	if !ok {
		return nil, false
	}
	depart, err := pnr.ResolveDate(h.date, now)
	if err != nil {
		return nil, false
	}
	*ctx = context{
		Carrier: h.carrier, FlightNum: h.number, WireDate: h.date,
		Board: h.board, Off: h.off, Depart: depart, valid: true,
	}
	return nil, true
}

func matchStatuses(line string, ctx *context, p *Profile, now time.Time) ([]avail.Entry, bool) {
	if !ctx.valid {
		return nil, false
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return nil, false
	}
	// The tokens of a line are of 1 flight: the key of the flight is made
	// 1 time, and each entry has it with its own class. A class is 1
	// capital letter, which is the form that a key has it in.
	flight := avail.NewKey(ctx.Carrier, ctx.FlightNum, ctx.Depart, ctx.Board, ctx.Off, "")
	var out []avail.Entry
	for i, f := range fields {
		class, code, count, ok := scanToken(f)
		if !ok {
			return nil, false // all-or-nothing: a partial match is not this line
		}
		key := flight
		key.Class = class
		e, ok := p.entryAt(key, code, count, now)
		if !ok {
			continue
		}
		if out == nil {
			out = make([]avail.Entry, 0, len(fields)-i)
		}
		out = append(out, e)
	}
	return out, true
}

// entry builds an availability entry, returning false when the status code is
// not mapped.
func (p *Profile) entry(carrier, flight string, depart time.Time,
	board, off, class, code, count string, now time.Time) (avail.Entry, bool) {

	if _, known := p.Status[code]; !known {
		return avail.Entry{}, false
	}
	return p.entryAt(avail.NewKey(carrier, flight, depart, board, off, class), code, count, now)
}

// entryAt is entry for a key that is made already.
func (p *Profile) entryAt(key avail.Key, code, count string, now time.Time) (avail.Entry, bool) {
	status, known := p.Status[code]
	if !known {
		return avail.Entry{}, false
	}
	e := avail.Entry{Key: key, Status: status, Source: avail.SourceAVS, AsOf: now}
	if count != "" {
		if n, err := strconv.Atoi(count); err == nil {
			e.Seats, e.SeatsKnown = n, true
			// A count of zero is the carrier saying none are left, whatever the
			// letter alongside it says.
			if n == 0 {
				e.Status = avail.Closed
			}
		}
	}
	return e, true
}

// Default is the baseline profile.
//
// Recognizer order matters: the self-contained form is tried before the flight
// line, because a flight line is a prefix of it.
var Default = &Profile{
	Name:   "avs-default",
	Status: DefaultStatusMap,
	Recognizers: []Recognizer{
		{Name: "single", Match: matchSingle},
		{Name: "flight", Match: matchFlight},
		{Name: "statuses", Match: matchStatuses},
	},
}

// Clone returns a copy that can be adjusted for one link.
func (p *Profile) Clone(name string) *Profile {
	c := &Profile{Name: name, Status: p.Status.Clone()}
	c.Recognizers = append(c.Recognizers, p.Recognizers...)
	return c
}

// Parse decodes AVS message text using the default profile.
func Parse(text string, now time.Time) *Message { return Default.Parse(text, now) }

// Parse decodes AVS message text.
//
// now anchors the resolution of bare DDMMM dates and stamps the resulting
// beliefs. Pass the time the message was received, so replay reproduces the
// original reading.
func (p *Profile) Parse(text string, now time.Time) *Message {
	m := &Message{Text: text, Profile: p.Name}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var ctx context

	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line == MessageIdentifier {
			continue
		}
		// Unmapped codes are reported independently of whether a recognizer
		// claimed the line. A line carrying one mapped code and one unmapped
		// one is otherwise silently half-applied, which is the worst outcome:
		// availability that looks complete and is not.
		for _, code := range unmappedCodes(line, p) {
			m.diag(Error, i+1, "unmapped_status_code",
				"status code %q is not mapped in profile %q; availability for that class was dropped",
				code, p.Name)
		}

		matched := false
		for _, r := range p.Recognizers {
			entries, ok := r.Match(line, &ctx, p, now)
			if !ok {
				continue
			}
			m.Entries = append(m.Entries, entries...)
			matched = true
			break
		}
		if !matched {
			m.diag(Warn, i+1, "unrecognised_line",
				"no recognizer in profile %q claimed %q", p.Name, line)
		}
	}
	return m
}

// unmappedCodes returns every status code on a line that parsed structurally
// but has no meaning configured.
func unmappedCodes(line string, p *Profile) []string {
	var out []string
	add := func(code string) {
		if _, ok := p.Status[code]; ok {
			return
		}
		for _, have := range out {
			if have == code {
				return
			}
		}
		out = append(out, code)
	}
	if _, _, code, _, ok := scanSingle(line); ok {
		add(code)
		return out
	}
	for _, f := range strings.Fields(line) {
		if _, code, _, ok := scanToken(f); ok {
			add(code)
		}
	}
	return out
}

// Build renders availability entries as AVS message text, grouping classes by
// segment. codeFor inverts the profile's status map.
func (p *Profile) Build(entries []avail.Entry) string {
	inverse := map[avail.Status]string{}
	// Prefer the shortest code for a status, so a map with synonyms is stable.
	for code, st := range p.Status {
		if cur, ok := inverse[st]; !ok || len(code) < len(cur) || (len(code) == len(cur) && code < cur) {
			inverse[st] = code
		}
	}

	type group struct {
		head    string
		classes []string
	}
	var order []string
	byFlight := map[string]*group{}

	for _, e := range entries {
		code, ok := inverse[e.Status]
		if !ok {
			continue
		}
		date, err := time.Parse("2006-01-02", e.Key.Date)
		if err != nil {
			continue
		}
		head := fmt.Sprintf("%s%s/%s/%s%s",
			e.Key.Carrier, e.Key.FlightNum, pnr.FormatDate(date), e.Key.Board, e.Key.Off)
		g, seen := byFlight[head]
		if !seen {
			g = &group{head: head}
			byFlight[head] = g
			order = append(order, head)
		}
		tok := e.Key.Class + "/" + code
		if e.SeatsKnown {
			// Clamped, because a token this profile cannot read back is worse
			// than an understated one. A seat count is an assertion of "at
			// least this many free", so MaxSeats is true when the real figure
			// is higher -- whereas an unparseable line asserts nothing and is
			// dropped in silence at the far end.
			tok += strconv.Itoa(min(e.Seats, MaxSeats))
		}
		g.classes = append(g.classes, tok)
	}

	var b strings.Builder
	b.WriteString(MessageIdentifier)
	for _, head := range order {
		g := byFlight[head]
		b.WriteString("\n" + g.head + "\n" + strings.Join(g.classes, " "))
	}
	return b.String()
}

// Build renders entries using the default profile.
func Build(entries []avail.Entry) string { return Default.Build(entries) }
