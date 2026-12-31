// Package pnl implements the Passenger Name List and the Additions and
// Deletions List: the messages a reservations system sends the airport so
// check-in knows who is coming.
//
// The formats are IATA Recommended Practices 1707/1708. The practices
// themselves are paywalled; this implementation is reconstructed from freely
// published vendor documentation and worked examples, which agree on the
// shape: a header naming the flight, date, boarding point and part number;
// groups headed by destination, seat count and booking class; name items of
// party size, surname and given names; dotted elements carrying the record
// locator and services; and an END line that says whether more parts follow.
// Element coverage is the commonly published core, not the full directory.
package pnl

import (
	"fmt"
	"strconv"
	"strings"
)

// Kind distinguishes the full list from the update to it.
type Kind string

const (
	KindPNL Kind = "PNL"
	KindADL Kind = "ADL"
)

// Change is an ADL section marker. The practice fixes their order: deletions,
// then additions, then changes.
type Change string

const (
	ChangeDEL Change = "DEL"
	ChangeADD Change = "ADD"
	ChangeCHG Change = "CHG"
)

// Name is one name item: a party travelling together under one surname.
type Name struct {
	// Party is the leading count: 2COSTA/ANAMRS/TIAGOMSTR is two people.
	Party   int
	Surname string
	// Givens are the given-name-and-title runs, one per person, exactly as
	// the wire carries them: RUIMR, ANAMRS, TIAGOMSTR.
	Givens []string
	// Group and GroupSeats are the party or group identification that ends
	// the name: 1 or 2 letters, and the seats of the whole party or group.
	// 2DOE/JACKMR/JANEMS-C3 is 2 of the 3 passengers of party C. Each item
	// of 1 group has the same letters and the same count. The seats that a
	// group holds with no name are an item with the surname ZZ: 7ZZ/STCR-A8.
	Group      string
	GroupSeats int
	// Elements are the dotted items after the name, verbatim: .L/A1B2C3 is
	// the record locator, .R/VGML HK1 a service request. Kept as text
	// because the airport reads them forward; nothing here acts on them.
	Elements []string
}

// Group is one destination-and-class block of the list.
type Group struct {
	Dest  string
	Count int
	Class string
	// Names carries a PNL group's items.
	Names []Name
	// Sections carries an ADL group's items, in DEL, ADD, CHG order.
	Sections []Section
}

// Section is one ADL change block.
type Section struct {
	Change Change
	Names  []Name
}

// Message is one part of a name list.
type Message struct {
	Kind   Kind
	Flight string // e.g. BA0117
	Date   string // DDMMM
	Board  string
	Part   int
	// Final reports whether this part ends the list (ENDPNL/ENDADL) or more
	// parts follow (ENDPART n).
	Final  bool
	Groups []Group
}

// IsNameList reports whether a Type B text is a PNL or ADL.
func IsNameList(text string) bool {
	first := firstLine(text)
	return first == "PNL" || first == "ADL"
}

func firstLine(text string) string {
	for _, ln := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}

// Build renders one part.
func Build(m *Message) (string, error) {
	if m.Kind != KindPNL && m.Kind != KindADL {
		return "", fmt.Errorf("pnl: kind must be PNL or ADL, not %q", m.Kind)
	}
	if m.Flight == "" || m.Date == "" || m.Board == "" {
		return "", fmt.Errorf("pnl: flight, date and board point are all required")
	}
	part := m.Part
	if part <= 0 {
		part = 1
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", m.Kind)
	fmt.Fprintf(&b, "%s/%s %s PART%d\n", m.Flight, m.Date, m.Board, part)
	for _, g := range m.Groups {
		fmt.Fprintf(&b, "-%s%02d%s\n", g.Dest, g.Count, g.Class)
		if m.Kind == KindPNL {
			for _, n := range g.Names {
				b.WriteString(nameLine(n) + "\n")
			}
			continue
		}
		for _, sec := range g.Sections {
			fmt.Fprintf(&b, "%s\n", sec.Change)
			for _, n := range sec.Names {
				b.WriteString(nameLine(n) + "\n")
			}
		}
	}
	if m.Final {
		fmt.Fprintf(&b, "END%s", m.Kind)
	} else {
		fmt.Fprintf(&b, "ENDPART%d", part)
	}
	return b.String(), nil
}

// NameLine renders one name item as the wire carries it, for the other
// list messages of the family -- final sales, ticket lists -- that share
// the form.
func NameLine(n Name) string { return nameLine(n) }

// ParseName reads one name item. It is the same parser the list uses,
// exported for the messages that borrow the PNL name form.
func ParseName(t string) (Name, error) { return parseName(strings.TrimSpace(t)) }

// IsContinuation reports whether a line continues the name item above
// it: more given names, or more elements, folded onto their own line.
func IsContinuation(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/")
}

// Continue adds what a continuation line carries to the name item that
// it continues. It is exported for the messages that borrow the PNL name
// form: what NameLines folds, they read back with this.
func Continue(last *Name, line string) {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "/") {
		more, rest, _ := strings.Cut(t, " ")
		last.Givens = append(last.Givens, strings.Split(strings.TrimPrefix(more, "/"), "/")...)
		last.splitGroup()
		t = strings.TrimSpace(rest)
	}
	last.Elements = append(last.Elements, splitElements(t)...)
}

// maxNameLine is the longest a name item's line may run: a Type B text
// line is 64 characters, and the transmission systems count from 1.
const maxNameLine = 63

// nameLines renders a name item as the wire carries it, folded to the line
// length: the party count, surname and given names first, then the dotted
// elements packed after them. What does not fit continues on the next line,
// indented one space -- more given names begin with a slash, more elements
// with a dot -- which is how a list keeps a family of six with a ticket
// number each inside sixty-four characters.
func nameLines(n Name) []string {
	party := n.Party
	if party <= 0 {
		party = max(1, len(n.Givens))
	}
	var lines []string
	cur := fmt.Sprintf("%d%s", party, n.Surname)
	for _, g := range n.Givens {
		if len(cur)+1+len(g) > maxNameLine {
			lines = append(lines, cur)
			cur = " "
		}
		cur += "/" + g
	}
	if n.Group != "" && n.GroupSeats > 0 {
		cur += fmt.Sprintf("-%s%d", n.Group, n.GroupSeats)
	}
	for _, e := range n.Elements {
		if len(cur)+1+len(e) > maxNameLine {
			lines = append(lines, cur)
			cur = " " + e
			continue
		}
		cur += " " + e
	}
	return append(lines, cur)
}

// NameLines renders one name item as the wire carries it, folded to the
// line length, for the other messages that borrow the PNL name form.
func NameLines(n Name) []string { return nameLines(n) }

func nameLine(n Name) string { return strings.Join(nameLines(n), "\n") }

// linesPerPart keeps each part inside the Type B 60-line envelope, leaving
// room for the address block a transmission system prepends.
const linesPerPart = 50

// BuildParts renders a whole list, partitioned so every part is a legal
// Type B message. Groups split across parts repeat their heading with the
// count of names carried in that part.
func BuildParts(kind Kind, flight, date, board string, groups []Group) ([]string, error) {
	var parts []string
	cur := &Message{Kind: kind, Flight: flight, Date: date, Board: board, Part: 1}
	lines := 2 // identifier and header

	flush := func(final bool) error {
		cur.Final = final
		text, err := Build(cur)
		if err != nil {
			return err
		}
		parts = append(parts, text)
		cur = &Message{Kind: kind, Flight: flight, Date: date, Board: board, Part: len(parts) + 1}
		lines = 2
		return nil
	}

	for _, g := range groups {
		if kind == KindPNL {
			pending := g.Names
			for len(pending) > 0 {
				room := linesPerPart - lines - 1 // group heading
				if room < 1 {
					if err := flush(false); err != nil {
						return nil, err
					}
					continue
				}
				// Take names while their lines fit: a folded item is
				// more than one line, so the room is counted in lines
				// rendered, not in names.
				take, used := 0, 0
				for take < len(pending) {
					n := len(nameLines(pending[take]))
					// An item that does not fit begins the next part,
					// unless it is the first item of a part: a part
					// with names in it does not take an item past its
					// room.
					if used+n > room && (take > 0 || lines > 2) {
						break
					}
					used += n
					take++
					if used >= room {
						break
					}
				}
				if take == 0 {
					if err := flush(false); err != nil {
						return nil, err
					}
					continue
				}
				cur.Groups = append(cur.Groups, Group{
					Dest: g.Dest, Count: countOf(pending[:take]), Class: g.Class,
					Names: pending[:take],
				})
				lines += 1 + used
				pending = pending[take:]
			}
			continue
		}
		// ADL groups are small -- they carry a day's changes, not a cabin --
		// so they move whole; a group too big for the remaining room starts
		// the next part.
		need := 1
		for _, sec := range g.Sections {
			need++
			for _, n := range sec.Names {
				need += len(nameLines(n))
			}
		}
		if lines+need+1 > linesPerPart && len(cur.Groups) > 0 {
			if err := flush(false); err != nil {
				return nil, err
			}
		}
		cur.Groups = append(cur.Groups, g)
		lines += need
	}
	if err := flush(true); err != nil {
		return nil, err
	}
	return parts, nil
}

func countOf(names []Name) int {
	n := 0
	for _, x := range names {
		p := x.Party
		if p <= 0 {
			p = max(1, len(x.Givens))
		}
		n += p
	}
	return n
}

// Parse reads one part back into its structure.
func Parse(text string) (*Message, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var clean []string
	for _, ln := range lines {
		if t := strings.TrimRight(ln, " "); strings.TrimSpace(t) != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) < 3 {
		return nil, fmt.Errorf("pnl: message too short to be a name list")
	}
	m := &Message{Kind: Kind(strings.TrimSpace(clean[0]))}
	if m.Kind != KindPNL && m.Kind != KindADL {
		return nil, fmt.Errorf("pnl: identifier %q is not PNL or ADL", clean[0])
	}
	// Header: BA0117/16DEC LHR PART1
	head := strings.Fields(clean[1])
	if len(head) < 2 {
		return nil, fmt.Errorf("pnl: header %q lacks flight and board point", clean[1])
	}
	fd := strings.SplitN(head[0], "/", 2)
	if len(fd) != 2 {
		return nil, fmt.Errorf("pnl: header %q lacks a /date", clean[1])
	}
	m.Flight, m.Date, m.Board = fd[0], fd[1], head[1]
	m.Part = 1
	for _, f := range head[2:] {
		if strings.HasPrefix(f, "PART") {
			if n, err := strconv.Atoi(f[4:]); err == nil {
				if n < 1 || n > MaxParts {
					return nil, fmt.Errorf("pnl: part %d is not from 1 to %d", n, MaxParts)
				}
				m.Part = n
			}
		}
	}

	var g *Group
	var sec *Section
	closeSection := func() {
		if g != nil && sec != nil {
			g.Sections = append(g.Sections, *sec)
			sec = nil
		}
	}
	closeGroup := func() {
		closeSection()
		if g != nil {
			m.Groups = append(m.Groups, *g)
			g = nil
		}
	}
	for _, ln := range clean[2:] {
		t := strings.TrimSpace(ln)
		switch {
		case t == "END"+string(m.Kind):
			m.Final = true
			closeGroup()
			return m, nil
		case strings.HasPrefix(t, "ENDPART"):
			m.Final = false
			closeGroup()
			return m, nil
		case strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/"):
			// A continuation of the name item above: more given names, or
			// more elements, folded onto their own line.
			var last *Name
			switch {
			case sec != nil && len(sec.Names) > 0:
				last = &sec.Names[len(sec.Names)-1]
			case g != nil && len(g.Names) > 0:
				last = &g.Names[len(g.Names)-1]
			default:
				return nil, fmt.Errorf("pnl: continuation %q before any name", t)
			}
			Continue(last, t)
		case strings.HasPrefix(t, "-"):
			closeGroup()
			ng, err := parseGroupHead(t)
			if err != nil {
				return nil, err
			}
			g = &ng
		case t == "DEL" || t == "ADD" || t == "CHG":
			if g == nil {
				return nil, fmt.Errorf("pnl: change marker %s before any group", t)
			}
			closeSection()
			sec = &Section{Change: Change(t)}
		default:
			n, err := parseName(t)
			if err != nil {
				return nil, err
			}
			switch {
			case sec != nil:
				sec.Names = append(sec.Names, n)
			case g != nil:
				g.Names = append(g.Names, n)
			default:
				return nil, fmt.Errorf("pnl: name %q before any group heading", t)
			}
		}
	}
	return nil, fmt.Errorf("pnl: message has no END line")
}

func parseGroupHead(t string) (Group, error) {
	// -OPO03Y: destination, zero-padded count, class. The count width varies
	// in published examples, so any digit run is accepted.
	body := strings.TrimPrefix(t, "-")
	if len(body) < 5 {
		return Group{}, fmt.Errorf("pnl: group heading %q is too short", t)
	}
	i := 3
	for i < len(body) && body[i] >= '0' && body[i] <= '9' {
		i++
	}
	count, err := strconv.Atoi(body[3:i])
	if err != nil || i == len(body) {
		return Group{}, fmt.Errorf("pnl: group heading %q lacks a count and class", t)
	}
	return Group{Dest: body[:3], Count: count, Class: body[i:]}, nil
}

func parseName(t string) (Name, error) {
	fields := strings.Fields(t)
	if len(fields) == 0 {
		return Name{}, fmt.Errorf("pnl: empty name item")
	}
	head := fields[0]
	i := 0
	for i < len(head) && head[i] >= '0' && head[i] <= '9' {
		i++
	}
	if i == 0 {
		return Name{}, fmt.Errorf("pnl: name item %q lacks its party count", t)
	}
	party, err := strconv.Atoi(head[:i])
	if err != nil || party > MaxParty {
		return Name{}, fmt.Errorf("pnl: name item %.40q has a party count over %d", t, MaxParty)
	}
	parts := strings.Split(head[i:], "/")
	n := Name{Party: party, Surname: parts[0]}
	if n.Surname == "" {
		return Name{}, fmt.Errorf("pnl: name item %q lacks a surname", t)
	}
	n.Givens = append(n.Givens, parts[1:]...)
	n.splitGroup()
	// Everything after the name is elements; dotted items may carry spaces
	// (.R/VGML HK1), so split on the dots, not the blanks.
	rest := strings.TrimSpace(strings.TrimPrefix(t, head))
	for _, e := range splitElements(rest) {
		n.Elements = append(n.Elements, e)
	}
	return n, nil
}

// splitGroup takes the party or group identification off the end of the
// name: a hyphen, 1 or 2 letters and the seats of the party. A surname
// with a hyphen has no digits after it, and stays whole.
func (n *Name) splitGroup() {
	last := &n.Surname
	if len(n.Givens) > 0 {
		last = &n.Givens[len(n.Givens)-1]
	}
	i := strings.LastIndex(*last, "-")
	if i < 0 {
		return
	}
	id := (*last)[i+1:]
	k := 0
	for k < len(id) && id[k] >= 'A' && id[k] <= 'Z' {
		k++
	}
	if k < 1 || k > 2 || k == len(id) {
		return
	}
	seats, err := strconv.Atoi(id[k:])
	if err != nil || seats <= 0 {
		return
	}
	n.Group, n.GroupSeats = id[:k], seats
	*last = (*last)[:i]
}

// FrequentFlyerElement is the element of a name list that carries a
// member's number to the airport: the code of the service request, the
// programme's airline and the number, as in .R/FQTV AI 43211. When the
// item has more than 1 passenger the element names its passenger after a
// hyphen, with the count 1: .R/FQTV JD 98765432-1BAKER/JANEMRS. name is
// that passenger as the item writes it, BAKER/JANEMRS, or empty.
func FrequentFlyerElement(code, carrier, number, name string) string {
	el := ".R/" + strings.ToUpper(code) + " " + strings.ToUpper(carrier) + " " + number
	if name != "" {
		el += "-1" + name
	}
	return el
}

// ReadFrequentFlyer reads an element that carries a member's number: a
// request, .R/FQTV AI 43211, with the passenger that it names, or the
// frequent traveller element, .F/KL 123456789, which is read as FQTV. ok
// is false for any other element.
func ReadFrequentFlyer(el string) (code, carrier, number, name string, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(el, ".F/"):
		code, rest = "FQTV", strings.TrimPrefix(el, ".F/")
	case len(el) > 8 && el[7] == ' ' && (strings.HasPrefix(el, ".R/FQTV") || strings.HasPrefix(el, ".R/FQTR") || strings.HasPrefix(el, ".R/FQTU") || strings.HasPrefix(el, ".R/FQTS")):
		code, rest = el[3:7], strings.TrimSpace(el[7:])
	default:
		return "", "", "", "", false
	}
	if i := strings.Index(rest, "-"); i >= 0 {
		name = strings.TrimSpace(rest[i+1:])
		rest = strings.TrimSpace(rest[:i])
		// The count before the name is 1 passenger.
		name = strings.TrimLeft(name, "0123456789")
	}
	f := strings.Fields(rest)
	if len(f) != 2 || len(f[0]) != 2 {
		return "", "", "", "", false
	}
	return code, f[0], f[1], name, true
}

// GroupName is the name of the item's corporate or group name element,
// .C/, or "" when it has none.
func (n Name) GroupName() string {
	for _, e := range n.Elements {
		if strings.HasPrefix(e, ".C/") {
			return strings.TrimSpace(strings.TrimPrefix(e, ".C/"))
		}
	}
	return ""
}

func splitElements(rest string) []string {
	if rest == "" {
		return nil
	}
	var out []string
	start := -1
	for i := 0; i < len(rest); i++ {
		if rest[i] == '.' && (i == 0 || rest[i-1] == ' ') &&
			i+1 < len(rest) && rest[i+1] >= 'A' && rest[i+1] <= 'Z' {
			if start >= 0 {
				out = append(out, strings.TrimSpace(rest[start:i]))
			}
			start = i
		}
	}
	if start >= 0 {
		out = append(out, strings.TrimSpace(rest[start:]))
	} else if s := strings.TrimSpace(rest); s != "" {
		out = append(out, s)
	}
	return out
}

// MaxParty is the most passengers that 1 name item of a list stands for,
// and MaxParts the highest part number of a list. A count is 2 digits
// and a part number 3. The departure control makes 1 passenger for each
// of a party and looks at each part below the last: before v0.1.143 a
// list of 87 bytes with a count of 20 digits used the memory of the node.
const (
	MaxParty = 99
	MaxParts = 999
)
