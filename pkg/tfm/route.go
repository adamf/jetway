package tfm

import (
	"fmt"
	"regexp"
	"strings"
)

// The route advisory. Its head is labelled lines. A line that begins with
// spaces continues the line before it. The text of INCLUDE TRAFFIC is
// broken at 51 characters, also inside a word, so 2 full lines join with
// no space between them. After the label ROUTES come the routes as a
// table. The columns of the table are where the words of its heading
// are.
//
// The table has 2 forms. In the first, each line has origins, a
// destination and the whole route. In the second, a part with the heading
// FROM has the origins and the first segments of the routes, and a part
// with the heading TO has the destinations and the last segments.
//
// The last lines are the name of the initiative (TMI ID), and then the
// effective time and the signature, which Parse reads for each advisory.

// trafficWidth is the width at which the text of INCLUDE TRAFFIC is
// broken, and the widths that follow are those of the columns of the
// routes: of the first column and of the route in the form with 2 parts,
// and of the origin, the destination and the route in the form with all
// of a route on a line. originWrap and originWrapWhole are the widths at
// which the origins are broken. The advisories that were read have these
// widths, but for originWrap, which they bound between 29 and 33.
const (
	trafficWidth    = 51
	partFirst       = 37
	partRoute       = 31
	wholeOrigin     = 20
	wholeDest       = 21
	wholeRoute      = 27
	originWrap      = 30
	originWrapWhole = 18
)

var routeLabels = map[string]bool{
	"NAME": true, "CONSTRAINED AREA": true, "REASON": true, "INCLUDE TRAFFIC": true, "FACILITIES INCLUDED": true,
	"FLIGHT STATUS": true, "VALID": true, "PROBABILITY OF EXTENSION": true, "REMARKS": true, "ASSOCIATED RESTRICTIONS": true,
	"MODIFICATIONS": true, "ROUTES": true, "TMI ID": true,
}

// group divides a list of origins or destinations into its members. A
// centre with airports left out is 1 member: ZJX(-CAE -CHS).
func group(s string) []string {
	var out []string
	depth := 0
	cur := ""
	for _, w := range strings.Fields(s) {
		if depth > 0 {
			cur += " " + w
		} else {
			cur = w
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
		if depth <= 0 {
			out = append(out, cur)
			depth = 0
		}
	}
	if depth > 0 {
		out = append(out, cur)
	}
	return out
}

func parseRoute(body []string) (*Route, error) {
	r := &Route{}
	// The head: to the label ROUTES.
	i := 0
	type head struct {
		label string
		parts []string
	}
	var heads []head
	for ; i < len(body); i++ {
		l := body[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, " ") && len(heads) > 0 {
			h := &heads[len(heads)-1]
			h.parts = append(h.parts, strings.TrimLeft(l, " "))
			continue
		}
		m := labelRe.FindStringSubmatch(l)
		if m == nil || !routeLabels[m[1]] {
			if m != nil {
				r.Other = append(r.Other, Field{Label: m[1], Value: strings.TrimSpace(m[2])})
				continue
			}
			return nil, fmt.Errorf("tfm: a route advisory has the line %q before its routes", l)
		}
		if m[1] == "ROUTES" || m[1] == "TMI ID" {
			break
		}
		v := ""
		if len(l) > len(m[1])+2 {
			v = l[len(m[1])+2:]
		}
		heads = append(heads, head{label: m[1], parts: []string{v}})
	}
	for _, h := range heads {
		v := strings.TrimSpace(strings.Join(h.parts, " "))
		var err error
		switch h.label {
		case "NAME":
			r.Name = v
		case "CONSTRAINED AREA":
			r.ConstrainedArea = v
		case "REASON":
			r.Reason = v
		case "INCLUDE TRAFFIC":
			// A full line was broken where it was full.
			v = ""
			for k, p := range h.parts {
				if k > 0 && len(h.parts[k-1]) < trafficWidth {
					v += " "
				}
				v += p
			}
			v = strings.Join(strings.Fields(v), " ")
			r.IncludeTraffic = v
			if from, to, ok := strings.Cut(v, " DEPARTURES TO "); ok {
				r.Origins, r.Destinations = strings.Split(from, "/"), strings.Split(to, "/")
			}
		case "FACILITIES INCLUDED":
			r.Facilities = strings.Split(v, "/")
		case "FLIGHT STATUS":
			r.FlightStatus = v
		case "VALID":
			if v != "" {
				err = r.valid(v)
			}
		case "PROBABILITY OF EXTENSION":
			r.Extension = v
		case "REMARKS":
			r.Remarks = v
		case "ASSOCIATED RESTRICTIONS":
			r.Restrictions = v
		case "MODIFICATIONS":
			r.Modifications = v
		}
		if err != nil {
			return nil, err
		}
	}
	if r.Name == "" {
		return nil, fmt.Errorf("tfm: a route advisory has no name")
	}
	// The routes.
	part := ""
	var cols []int
	var cur *RouteLine
	flush := func() {
		if cur != nil {
			cur.Route = strings.Join(strings.Fields(cur.Route), " ")
			r.Routes = append(r.Routes, *cur)
			cur = nil
		}
	}
	cell := func(l string, k int) string {
		lo := cols[k]
		hi := len(l)
		if k+1 < len(cols) {
			hi = min(cols[k+1], len(l))
		}
		if lo >= len(l) {
			return ""
		}
		return strings.TrimSpace(l[lo:hi])
	}
	var origins, dests string
	take := func() {
		if cur != nil {
			cur.Origins, cur.Destinations = group(origins), group(dests)
		}
		flush()
		origins, dests = "", ""
	}
	for ; i < len(body); i++ {
		l := body[i]
		t := strings.TrimSpace(l)
		switch {
		case l == "ROUTES:" || t == "":
			continue
		case l == "FROM:" || l == "TO:":
			take()
			part, cols = strings.TrimSuffix(t, ":"), nil
			continue
		case strings.HasPrefix(l, "TMI ID:"):
			take()
			r.TMIID = strings.TrimSpace(strings.TrimPrefix(t, "TMI ID:"))
			continue
		case strings.HasPrefix(l, "ORIG") || strings.HasPrefix(l, "DEST"):
			take()
			cols = []int{0}
			if strings.HasPrefix(l, "ORIG") {
				if d := strings.Index(l, "DEST"); d > 0 {
					cols = append(cols, d)
					part = ""
				}
			}
			at := strings.Index(l, "ROUTE")
			if at <= cols[len(cols)-1] {
				return nil, fmt.Errorf("tfm: the heading %q of the routes has no route after its other columns", t)
			}
			cols = append(cols, at)
			continue
		case strings.HasPrefix(l, "----"):
			continue
		}
		if cols == nil {
			return nil, fmt.Errorf("tfm: a route advisory has the line %q with no heading over it", t)
		}
		first, route := cell(l, 0), cell(l, len(cols)-1)
		dest := ""
		if len(cols) == 3 {
			dest = cell(l, 1)
		}
		// A line begins a route when it has a destination, in the form
		// with a column for one. In a part of origins it begins a route
		// when its route begins with the mark >, and in a part of
		// destinations when it names one.
		begins := cur == nil
		switch {
		case len(cols) == 3:
			begins = begins || dest != ""
		case part == "FROM":
			begins = begins || strings.HasPrefix(route, ">")
		default:
			begins = begins || first != ""
		}
		if begins {
			take()
			cur = &RouteLine{Part: part}
		}
		switch {
		case len(cols) == 3:
			origins += " " + first
			dests += " " + dest
		case part == "TO":
			dests += " " + first
		default:
			origins += " " + first
		}
		cur.Route += " " + route
	}
	take()
	return r, nil
}

// valid reads the value of VALID: ETD 231100 TO 231700, or FCA ENTRY TIME
// FROM 231100 TO 231700.
func (r *Route) valid(v string) error {
	f := strings.Fields(v)
	n := len(f)
	if n < 4 || f[n-2] != "TO" {
		return fmt.Errorf("tfm: VALID: %q has no 2 times", v)
	}
	from, err := parseTime(f[n-3])
	if err != nil {
		return err
	}
	to, err := parseTime(f[n-1])
	if err != nil {
		return err
	}
	by := f[:n-3]
	if len(by) > 0 && by[len(by)-1] == "FROM" {
		by = by[:len(by)-1]
	}
	r.ValidBy, r.Valid = strings.Join(by, " "), Period{From: from, To: to}
	return nil
}

// cut breaks a text into lines of a width, at the spaces. A word that is
// longer than the width is broken where a line is full. full says a line
// that is full joins the next with no space, as INCLUDE TRAFFIC has it: a
// line that ends at a space is then shorter than the width.
func cut(text string, w int, full bool) []string {
	limit := w
	if full {
		limit = w - 1
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(text) {
		for {
			switch {
			case line == "" && len(word) <= limit:
				line, word = word, ""
			case line == "":
				out = append(out, word[:w])
				word = word[w:]
				if word == "" {
					break
				}
				continue
			case len(line)+1+len(word) <= limit:
				line, word = line+" "+word, ""
			default:
				out = append(out, line)
				line = ""
				continue
			}
			break
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}

// field writes a labelled line of the head. The lines after the first
// begin under the value.
func field(b *strings.Builder, label, value string, w int, full bool) {
	lines := cut(value, w, full)
	if len(lines) == 0 {
		b.WriteString(label + ": \n")
		return
	}
	pad := strings.Repeat(" ", len(label)+2)
	for i, l := range lines {
		// A line that is not full has a space after it when another
		// follows, as the advisories that were read have.
		if full && i+1 < len(lines) && len(l) < w {
			l += " "
		}
		if i == 0 {
			b.WriteString(label + ": " + l + "\n")
		} else {
			b.WriteString(pad + l + "\n")
		}
	}
}

func pad(s string, w int) string {
	if len(s) >= w {
		return s
	}
	return s + strings.Repeat(" ", w-len(s))
}

// rows writes the lines of 1 route under the columns of the widths.
func rows(b *strings.Builder, cells [][]string, widths []int) {
	n := 0
	for _, c := range cells {
		n = max(n, len(c))
	}
	for i := 0; i < n; i++ {
		line := ""
		for k, c := range cells {
			v := ""
			if i < len(c) {
				v = c[i]
			}
			line += pad(v, widths[k])
		}
		b.WriteString(line + "\n")
	}
}

func (r *Route) validText() string {
	if r.Valid.IsZero() {
		return ""
	}
	by := r.ValidBy
	if strings.HasSuffix(by, "ENTRY TIME") {
		by += " FROM"
	}
	return strings.TrimSpace(by + " " + r.Valid.From.Compact() + " TO " + r.Valid.To.Compact())
}

// memberRe is an airport or a centre of a line of routes, alone or with
// the airports that it leaves out.
var memberRe = regexp.MustCompile(`^[A-Z0-9]{2,5}(\(-[A-Z0-9]{2,5}( -[A-Z0-9]{2,5})*\))?$`)

// check says the lines of routes can be written: each origin and each
// destination is an airport or a centre. A word of another form at the
// start of a line can read as a heading of the table.
func (r *Route) check() error {
	for _, l := range r.Routes {
		if l.Part != "" && l.Part != "FROM" && l.Part != "TO" {
			return fmt.Errorf("tfm: a line of routes is of the part %q", l.Part)
		}
		for _, m := range append(append([]string(nil), l.Origins...), l.Destinations...) {
			if !memberRe.MatchString(m) || strings.HasPrefix(m, "ORIG") || strings.HasPrefix(m, "DEST") {
				return fmt.Errorf("tfm: %q is not an airport or a centre of a route", m)
			}
		}
	}
	return nil
}

func (r *Route) build(b *strings.Builder) {
	field(b, "NAME", r.Name, width, false)
	field(b, "CONSTRAINED AREA", r.ConstrainedArea, width, false)
	field(b, "REASON", r.Reason, width, false)
	traffic := r.IncludeTraffic
	if traffic == "" && len(r.Origins) > 0 {
		traffic = strings.Join(r.Origins, "/") + " DEPARTURES TO " + strings.Join(r.Destinations, "/")
	}
	field(b, "INCLUDE TRAFFIC", traffic, trafficWidth, true)
	field(b, "FACILITIES INCLUDED", strings.Join(r.Facilities, "/"), width, false)
	field(b, "FLIGHT STATUS", r.FlightStatus, width, false)
	field(b, "VALID", r.validText(), width, false)
	field(b, "PROBABILITY OF EXTENSION", r.Extension, width, false)
	field(b, "REMARKS", r.Remarks, width-len("REMARKS: "), false)
	field(b, "ASSOCIATED RESTRICTIONS", r.Restrictions, width-len("ASSOCIATED RESTRICTIONS: "), false)
	field(b, "MODIFICATIONS", r.Modifications, width-len("MODIFICATIONS: "), false)
	for _, f := range r.Other {
		field(b, f.Label, f.Value, width, false)
	}
	b.WriteString("ROUTES:\n\n")
	part := "-"
	for _, l := range r.Routes {
		if l.Part != part {
			if part != "-" {
				b.WriteString("\n\n")
			}
			part = l.Part
			switch part {
			case "FROM":
				b.WriteString("FROM:\n" + pad("ORIG", partFirst) + "ROUTE - ORIGIN SEGMENTS\n" + pad("----", partFirst) + "-----------------------\n")
			case "TO":
				b.WriteString("TO:\n" + pad("DEST", partFirst) + "ROUTE - DESTINATION SEGMENTS\n" + pad("----", partFirst) + "----------------------------\n")
			default:
				b.WriteString(pad("ORIG", wholeOrigin) + pad("DEST", wholeDest) + "ROUTE\n" + pad("----", wholeOrigin) + pad("----", wholeDest) + "-----\n")
			}
		}
		switch part {
		case "FROM":
			rows(b, [][]string{cut(strings.Join(l.Origins, " "), originWrap, false), cut(l.Route, partRoute, false)}, []int{partFirst, partRoute})
		case "TO":
			rows(b, [][]string{cut(strings.Join(l.Destinations, " "), originWrap, false), cut(l.Route, partRoute, false)}, []int{partFirst, partRoute})
		default:
			rows(b, [][]string{cut(strings.Join(l.Origins, " "), originWrapWhole, false), cut(strings.Join(l.Destinations, " "), originWrapWhole, false), cut(l.Route, wholeRoute, false)},
				[]int{wholeOrigin, wholeDest, wholeRoute})
		}
	}
	b.WriteString("\n")
	if part == "" {
		b.WriteString("\n")
	}
	if r.TMIID != "" {
		b.WriteString("TMI ID: " + r.TMIID + "\n")
	}
}
