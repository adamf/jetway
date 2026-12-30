package pageguard

import "strings"

// An escaped value is safe between tags and inside the quotes of an
// attribute. It is not safe as the name of a tag or of an attribute, as
// the value of an attribute with no quotes, or as the start of an
// address. So the guard reads the constants of a sum as markup, from
// left to right, and knows where each value of the sum is put.

// place is where the reader is in the markup.
type place int

const (
	inText    place = iota // between tags
	inTagName              // after "<"
	inTag                  // inside a tag, between attributes
	inName                 // in the name of an attribute
	afterEq                // after the "=" of an attribute
	inBare                 // in a value with no quotes
	inQuoted               // in a value with quotes
)

// markup is the state of the reader.
type markup struct {
	at    place
	quote byte
	attr  string // the attribute's name, in small letters
	val   string // the constant start of the attribute's value
	data  bool   // a value is in the attribute's value already
}

// same says whether 2 arms of a choice leave the reader in 1 place:
// between tags, in the same quotes of the same attribute, or inside a tag
// and outside the value of an attribute.
func (m markup) same(o markup) bool {
	open := func(p place) bool { return p == inTagName || p == inTag || p == inName }
	switch {
	case m.at == inQuoted || o.at == inQuoted:
		return m.at == o.at && m.quote == o.quote && m.attr == o.attr
	case open(m.at) && open(o.at):
		return true
	}
	return m.at == o.at
}

func letter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// constant reads a constant of the script as markup.
func (c *checker) constant(m *markup, s string, at []tok) {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		space := ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
		switch m.at {
		case inText:
			// "<" begins a tag when a letter, "/" or "!" follows it. A
			// "<" at the end of the constant is taken as one: what
			// follows it is the tag's name.
			if ch == '<' && (i+1 == len(s) || letter(s[i+1]) || s[i+1] == '/' || s[i+1] == '!') {
				m.at = inTagName
			}
		case inTagName:
			switch {
			case ch == '>':
				m.at = inText
			case space:
				m.at = inTag
			}
		case inTag:
			switch {
			case ch == '>':
				m.at = inText
			case space || ch == '/':
			default:
				m.at, m.attr = inName, strings.ToLower(string(ch))
			}
		case inName:
			switch {
			case ch == '=':
				if strings.HasPrefix(m.attr, "on") && len(m.attr) > 4 {
					c.find("a string of the script has an attribute for an event: add a listener and keep the value in a data attribute", at)
				}
				m.at = afterEq
			case ch == '>':
				m.at = inText
			case space:
				m.at = inTag
			default:
				m.attr += strings.ToLower(string(ch))
			}
		case afterEq:
			switch {
			case ch == '"' || ch == '\'':
				m.at, m.quote, m.val, m.data = inQuoted, ch, "", false
			case ch == '>':
				m.at = inText
			case space:
			default:
				m.at, m.val, m.data = inBare, string(ch), false
			}
		case inBare:
			switch {
			case ch == '>':
				m.at = inText
			case space:
				m.at = inTag
			}
		case inQuoted:
			if ch == m.quote {
				m.at = inTag
			} else if len(m.val) < 256 {
				m.val += string(ch)
			}
		}
	}
}

var addressAttr = map[string]bool{"href": true, "src": true, "action": true, "formaction": true, "poster": true, "data": true,
	"xlink:href": true, "ping": true, "background": true, "manifest": true, "srcset": true}

// value is a value of the data at the reader's place.
func (c *checker) value(m *markup, e []tok) {
	switch m.at {
	case inText:
	case inQuoted:
		switch {
		case strings.HasPrefix(m.attr, "on"):
			c.find("an attribute for an event has a value in it: add a listener in the script and keep the value in a data attribute", e)
		case m.attr == "srcdoc":
			c.find("a frame's document is written from a value", e)
		case addressAttr[m.attr] && !m.data:
			ok := false
			if m.val == "" {
				ok = c.address(e)
			} else {
				ok = addressBegins(m.val, true)
			}
			if !ok {
				c.find("an address begins with a value: begin it with a path of this site, or pass the whole address through the function for addresses", e)
			}
		}
		m.data = true
	default:
		c.find("a value is inside a tag and not inside the quotes of an attribute: the name of a tag or of an attribute is a constant, and a value has quotes", e)
	}
}

// read reads a value of the script as markup: a constant moves the
// reader, a choice between constants moves it the same way by each arm,
// and each other value is a value of the data at the reader's place.
func (c *checker) read(m *markup, e []tok) {
	for len(e) > 1 && e[0].is("(") && closer(e, 0) == len(e)-1 {
		e = e[1 : len(e)-1]
	}
	if len(e) == 0 {
		return
	}
	arms := func(list [][]tok) {
		first := *m
		for i, a := range list {
			n := *m
			if a != nil {
				c.read(&n, a)
			}
			if i == 0 {
				first = n
			} else if !n.same(first) {
				c.find("the arms of a choice leave the markup in 2 places: a tag or an attribute is open after 1 arm and not after another", e)
			}
		}
		*m = first
	}
	if len(splitTop(e, "=>")) > 1 {
		c.value(m, e)
		return
	}
	if q, colon := choice(e); q >= 0 {
		arms([][]tok{e[q+1 : colon], e[colon+1:]})
		return
	}
	if p := splitTop(e, "||", "??"); len(p) > 1 {
		arms(p)
		return
	}
	if p := splitTop(e, "&&"); len(p) > 1 {
		// The last operand, or nothing.
		arms([][]tok{p[len(p)-1], nil})
		return
	}
	if p := c.plus(e); len(p) > 1 {
		for _, x := range p {
			c.read(m, x)
		}
		return
	}
	if len(e) == 1 {
		switch x := e[0]; x.k {
		case kStr, kNum:
			c.constant(m, x.s, e)
			return
		case kTmpl:
			for n, part := range x.parts {
				c.constant(m, part, e)
				if n < len(x.subs) {
					c.read(m, x.subs[n])
				}
			}
			return
		case kIdent:
			if alts, ok := c.constants(x.s); ok {
				var list [][]tok
				for _, a := range alts {
					list = append(list, a)
				}
				arms(list)
				return
			}
		}
	}
	c.value(m, e)
}

// choice gives the places of the "?" and of its ":" in a value that is a
// choice, or -1.
func choice(t []tok) (int, int) {
	for i := 0; i < len(t); i++ {
		if t[i].is("(") || t[i].is("[") || t[i].is("{") {
			e := closer(t, i)
			if e < 0 {
				return -1, -1
			}
			i = e
			continue
		}
		if !t[i].is("?") {
			continue
		}
		depth := 0
		for j := i + 1; j < len(t); j++ {
			switch {
			case t[j].is("(") || t[j].is("[") || t[j].is("{"):
				e := closer(t, j)
				if e < 0 {
					return -1, -1
				}
				j = e
			case t[j].is("?"):
				depth++
			case t[j].is(":"):
				if depth == 0 {
					return i, j
				}
				depth--
			}
		}
		return -1, -1
	}
	return -1, -1
}

// constants gives the values that a name of the script can have, when
// each value that the script gives it is a constant or a choice between
// constants: dis = can ? "" : " disabled".
func (c *checker) constants(name string) ([][]tok, bool) {
	if c.unsafe[name] || c.joined[name] || len(c.assigns[name]) == 0 {
		return nil, false
	}
	var out [][]tok
	var add func(e []tok) bool
	add = func(e []tok) bool {
		for len(e) > 1 && e[0].is("(") && closer(e, 0) == len(e)-1 {
			e = e[1 : len(e)-1]
		}
		if q, colon := choice(e); q >= 0 {
			return add(e[q+1:colon]) && add(e[colon+1:])
		}
		if len(e) == 1 && (e[0].k == kStr || e[0].k == kNum) {
			out = append(out, e)
			return true
		}
		return false
	}
	for _, e := range c.assigns[name] {
		if !add(e) {
			return nil, false
		}
	}
	return out, true
}

// addressBegins says whether an address that begins with this constant
// stays on the page's own site, or on a site that the constant names
// whole. With more, a value follows the constant: the constant must then
// end the name of the site or begin a path, so that the value can add
// no scheme and no site.
func addressBegins(s string, more bool) bool {
	if !more {
		return localRe.MatchString(s)
	}
	return joinRe.MatchString(s)
}
