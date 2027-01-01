package avs

import (
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/pnr"
)

// The tests in this file hold the scanners of a line to the regular
// expressions that read the lines before them. The expressions are the
// reference: a line that an expression takes, its scanner takes with the
// same fields, and a line that an expression refuses, its scanner refuses.

var (
	refFlightRe = regexp.MustCompile(
		`^(?:AVS +)?([A-Z0-9]{2}) ?(\d{1,4}[A-Z]?)[/ ]+(\d{2}[A-Z]{3})[/ ]+([A-Z]{3})[/ ]?([A-Z]{3})$`)
	refStatusTokenRe = regexp.MustCompile(`^([A-Z])[/ ]?([A-Z]{1,2})(\d{1,4})?$`)
	refSingleRe      = regexp.MustCompile(
		`^(?:AVS +)?([A-Z0-9]{2}) ?(\d{1,4}[A-Z]?)[/ ]+(\d{2}[A-Z]{3})[/ ]+([A-Z]{3})[/ ]?([A-Z]{3})[/ ]+([A-Z])[/ ]?([A-Z]{1,2})(\d{1,4})?$`)
)

// agree fails the test when a scanner and its expression read 1 line in 2
// ways. It returns how many of the 3 forms the line has.
func agree(t testing.TB, line string) int {
	t.Helper()
	taken := 0
	want := refFlightRe.FindStringSubmatch(line)
	h, ok := scanFlight(line)
	if ok != (want != nil) || (ok && !reflect.DeepEqual([]string{h.carrier, h.number, h.date, h.board, h.off}, want[1:])) {
		t.Fatalf("the flight line %q: the scanner gives %v %+v and the expression %q", line, ok, h, want)
	}
	if ok {
		taken++
	}
	want = refSingleRe.FindStringSubmatch(line)
	h, class, code, count, ok := scanSingle(line)
	if ok != (want != nil) || (ok && !reflect.DeepEqual([]string{h.carrier, h.number, h.date, h.board, h.off, class, code, count}, want[1:])) {
		t.Fatalf("the self-contained line %q: the scanner gives %v %+v %q %q %q and the expression %q", line, ok, h, class, code, count, want)
	}
	if ok {
		taken++
	}
	for _, f := range append(strings.Fields(line), line) {
		want = refStatusTokenRe.FindStringSubmatch(f)
		class, code, count, ok := scanToken(f)
		if ok != (want != nil) || (ok && !reflect.DeepEqual([]string{class, code, count}, want[1:])) {
			t.Fatalf("the status token %q: the scanner gives %v %q %q %q and the expression %q", f, ok, class, code, count, want)
		}
	}
	if _, _, _, ok := scanToken(line); ok {
		taken++
	}
	return taken
}

// refParse is Profile.Parse as it was with the regular expressions.
func refParse(p *Profile, text string, now time.Time) *Message {
	m := &Message{Text: text, Profile: p.Name}
	var ctx context
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line == MessageIdentifier {
			continue
		}
		var unmapped []string
		seen := map[string]bool{}
		add := func(code string) {
			if _, ok := p.Status[code]; ok || seen[code] {
				return
			}
			seen[code] = true
			unmapped = append(unmapped, code)
		}
		if sm := refSingleRe.FindStringSubmatch(line); sm != nil {
			add(sm[7])
		} else {
			for _, f := range strings.Fields(line) {
				if tm := refStatusTokenRe.FindStringSubmatch(f); tm != nil {
					add(tm[2])
				}
			}
		}
		for _, code := range unmapped {
			m.diag(Error, i+1, "unmapped_status_code",
				"status code %q is not mapped in profile %q; availability for that class was dropped", code, p.Name)
		}
		matched := false
		if sm := refSingleRe.FindStringSubmatch(line); sm != nil {
			if depart, err := pnr.ResolveDate(sm[3], now); err == nil {
				if e, ok := p.entry(sm[1], sm[2], depart, sm[4], sm[5], sm[6], sm[7], sm[8], now); ok {
					m.Entries = append(m.Entries, e)
					matched = true
				}
			}
		}
		if fm := refFlightRe.FindStringSubmatch(line); !matched && fm != nil {
			if depart, err := pnr.ResolveDate(fm[3], now); err == nil {
				ctx = context{Carrier: fm[1], FlightNum: fm[2], WireDate: fm[3], Board: fm[4], Off: fm[5], Depart: depart, valid: true}
				matched = true
			}
		}
		if fields := strings.Fields(line); !matched && ctx.valid && len(fields) > 0 {
			var out []avail.Entry
			all := true
			for _, f := range fields {
				tm := refStatusTokenRe.FindStringSubmatch(f)
				if tm == nil {
					all = false
					break
				}
				if e, ok := p.entry(ctx.Carrier, ctx.FlightNum, ctx.Depart, ctx.Board, ctx.Off, tm[1], tm[2], tm[3], now); ok {
					out = append(out, e)
				}
			}
			if all {
				m.Entries = append(m.Entries, out...)
				matched = true
			}
		}
		if !matched {
			m.diag(Warn, i+1, "unrecognised_line", "no recognizer in profile %q claimed %q", p.Name, line)
		}
	}
	return m
}

// sameMessage fails the test when Parse and refParse read a text in 2 ways.
func sameMessage(t testing.TB, text string) int {
	t.Helper()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	got, want := Default.Parse(text, at), refParse(Default, text, at)
	if !reflect.DeepEqual(got.Entries, want.Entries) {
		t.Fatalf("the text %q: Parse gives %d entries and the expressions %d:\n%+v\n%+v", text, len(got.Entries), len(want.Entries), got.Entries, want.Entries)
	}
	if !reflect.DeepEqual(got.Diagnostics, want.Diagnostics) {
		t.Fatalf("the text %q: Parse says %v and the expressions %v", text, got.Diagnostics, want.Diagnostics)
	}
	return len(got.Entries)
}

// randomLine is a line from the characters of the 3 forms, or a line of a
// form with 1 character changed, added or taken out.
func randomLine(rng *rand.Rand) string {
	parts := []string{"AVS", " ", " ", "/", "/", "A", "B", "Y", "Z", "O", "C", "L", "0", "1", "7", "9", "27SEP", "LHR", "JFK", "BA", "U2", "0175", "12A", "é", "-", "a"}
	valid := []string{"BA0175/27SEP/LHRJFK", "AVS BA 175A 27SEP LHR/JFK", "BA0175 27SEP LHRJFK Y O4", "AVS  U2 1/01JAN/AAA BBB/J/CL9999", "Y/O", "J/C4", "M LA", "YO", "Y/O J/C M/L4"}
	switch rng.Intn(3) {
	case 0:
		var b strings.Builder
		for i, n := 0, 1+rng.Intn(12); i < n; i++ {
			b.WriteString(parts[rng.Intn(len(parts))])
		}
		return b.String()
	case 1:
		return valid[rng.Intn(len(valid))]
	}
	line := []byte(valid[rng.Intn(len(valid))])
	at := rng.Intn(len(line))
	c := parts[rng.Intn(len(parts))]
	switch rng.Intn(3) {
	case 0:
		return string(line[:at]) + c + string(line[at+1:])
	case 1:
		return string(line[:at]) + c + string(line[at:])
	}
	return string(line[:at]) + string(line[at+1:])
}

// The scanners read 300,000 lines as the expressions do. The lines are
// random, and at least 20,000 of them have each form: a test of lines that
// no form takes holds the scanners to nothing.
func TestTheScannersReadALineAsTheExpressionsDo(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	flights, singles, tokens := 0, 0, 0
	for i := 0; i < 300000; i++ {
		line := randomLine(rng)
		agree(t, line)
		if _, ok := scanFlight(line); ok {
			flights++
		}
		if _, _, _, _, ok := scanSingle(line); ok {
			singles++
		}
		if _, _, _, ok := scanToken(line); ok {
			tokens++
		}
	}
	if flights < 20000 || singles < 20000 || tokens < 20000 {
		t.Fatalf("of 300,000 lines, %d are flight lines, %d self-contained lines and %d status tokens: want 20,000 of each", flights, singles, tokens)
	}
	// The limits of each field, by hand.
	for line, forms := range map[string]int{
		"BA0175/27SEP/LHRJFK":          1, // a flight line
		"BA01756/27SEP/LHRJFK":         0, // 5 digits
		"BA0175AB/27SEP/LHRJFK":        0, // 2 letters after the number
		"BA  0175/27SEP/LHRJFK":        0, // 2 spaces after the carrier
		"AVS BA0175/27SEP/LHRJFK":      1,
		"AVSBA0175/27SEP/LHRJFK":       0, // AV is the carrier, and S is no digit
		"BA0175/27SEP/LHR//JFK":        0, // 2 separators between the airports
		"BA0175/27SEP/LHRJFK ":         0, // a separator at the end
		"BA0175 27SEP LHRJFK Y O4":     1, // a self-contained line
		"BA0175 27SEP LHRJFK Y O":      1,
		"BA0175 27SEP LHRJFK Y":        0, // no status code
		"BA0175 27SEP LHRJFK YABC":     0, // 3 letters of status code
		"BA0175 27SEP LHRJFK Y O12345": 0, // 5 digits of count
		"Y/O":                          1, // a status token
		"YO":                           1,
		"Y/OL9999":                     1,
		"Y//O":                         0,
		"Y":                            0,
		"y/O":                          0,
	} {
		if got := agree(t, line); got != forms {
			t.Errorf("the line %q has %d forms, want %d", line, got, forms)
		}
	}
}

// Parse gives the entries and the diagnostics that it gave with the
// expressions, for 20,000 texts of 1 to 12 random lines. The texts give
// 15,148 entries: the test wants 10,000 at the least.
func TestParseReadsATextAsItDidWithTheExpressions(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	entries := 0
	for i := 0; i < 20000; i++ {
		var lines []string
		if rng.Intn(2) == 0 {
			lines = append(lines, MessageIdentifier)
		}
		for j, n := 0, 1+rng.Intn(12); j < n; j++ {
			lines = append(lines, randomLine(rng))
		}
		sep := "\n"
		if rng.Intn(4) == 0 {
			sep = "\r\n"
		}
		entries += sameMessage(t, strings.Join(lines, sep))
	}
	if entries < 10000 {
		t.Fatalf("the 20,000 texts give %d entries: the texts do not test Parse", entries)
	}
}

func FuzzParseAgreesWithTheExpressions(f *testing.F) {
	f.Add("AVS\nBA0175/27SEP/LHRJFK\nY/O J/C M/L")
	f.Add("AVS\nBA0175 27SEP LHRJFK Y O\nAA0050 27SEP DFWLHR J C")
	f.Add("AVS\nBA0175/27SEP/LHRJFK\nY/O4 J/O0 Q/ZZ")
	f.Add("AVS BA 175A 27SEP LHR/JFK\nY/AS J/LA\nSOMETHING ELSE")
	f.Fuzz(func(t *testing.T, text string) {
		for _, line := range strings.Split(text, "\n") {
			agree(t, line)
		}
		sameMessage(t, text)
	})
}

// benchText is the availability of 200 flights with 12 classes each, as
// Build writes it: 400 lines.
func benchText() string {
	var entries []avail.Entry
	classes := "FJCDYBMHQKLT"
	for f := 0; f < 200; f++ {
		for c := 0; c < len(classes); c++ {
			entries = append(entries, avail.Entry{
				Key:    avail.NewKey("UA", fmt.Sprintf("%04d", 100+f), time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC), "ORD", "DEN", classes[c:c+1]),
				Status: avail.Open, Seats: (f + c) % 10, SeatsKnown: true})
		}
	}
	return Build(entries)
}

// Parse of the availability of 200 flights, with the scanners and with the
// expressions that they took the place of.
func BenchmarkParse(b *testing.B) {
	text := benchText()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	if n := len(Parse(text, at).Entries); n != 2400 {
		b.Fatalf("the text has %d entries, want 2400", n)
	}
	b.Run("scanners", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			Parse(text, at)
		}
	})
	b.Run("expressions", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			refParse(Default, text, at)
		}
	})
}
