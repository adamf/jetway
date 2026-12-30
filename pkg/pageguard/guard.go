// Package pageguard reads the script of a web page and finds each place
// where the page writes HTML from a value that is not escaped. It is for
// the tests of a page: jetway's console has such a test, and an embedder
// can give its own pages the same one.
//
// A page is safe when text goes into it as text. The guard holds a page
// to 1 rule that it can read from the script alone: each value that is
// joined into HTML is a constant, a number that the script worked out,
// the result of the page's escape function, or HTML that the same script
// built by the same rule. It follows the plus signs, the 2 arms of a
// choice, map and join, the page's own functions and the variables that
// hold HTML. It knows no types: a field of data that holds a number is
// not a number to the guard, and the page must pass it through the escape
// function too.
//
// What the guard sees:
//   - a value of innerHTML or outerHTML, by a dot, by a constant in
//     brackets, through Object.assign or through a pattern; the HTML of
//     insertAdjacentHTML, setHTMLUnsafe, createContextualFragment and
//     parseFromString; and write of a document;
//   - where each value of a sum is put in the markup: a value that is the
//     name of a tag or of an attribute, the value of an attribute with no
//     quotes, or a value in an attribute for an event is a finding, also
//     when it is escaped;
//   - an attribute for an event in the markup or in a string of the
//     script, with quotes or with none, and a javascript: address;
//   - an address (href, src, action, a new location of the window, of the
//     document or of a frame, open, setAttribute and setAttributeNS)
//     that begins with a value, with a slash and a value, or with the
//     name of a scheme and a value, and not with a path of the page's own
//     site or with the page's function for addresses;
//   - eval in each form, new Function, import(), a timer whose code is
//     not a function that is written there or the name of a function of
//     the page, a script element that the script makes, and setAttribute
//     with a name that is not a constant;
//   - a name that gets a value with =, +=, ||=, ??= or &&=, through
//     window, in a pattern or in the head of a loop; a list or an object
//     that gets a value by push, fill, an index or a property, at any
//     depth; and a statement that ends at a line end with no semicolon.
//
// What it does not see. The response headers are the wall for these.
//   - A value that reaches HTML through a second name for the same list,
//     object, document or location (const l=location).
//   - A value in a style attribute, in a style set by setAttribute, or in
//     the text of a style element: it can change the look of the page.
//   - An address in a meta refresh, or in the to of an SVG set element.
//   - The name of a tag from a value in createElement, and the tag script
//     made from 2 constants.
//   - The names of attributes that the page's own function takes from an
//     object of the data.
//   - The navigation interface (navigation.navigate), and Object.assign
//     of an object of the data onto an element.
//   - A tag that 1 statement opens and another statement closes: the
//     markup is read 1 sum at a time.
//   - A function of another file, and an escape function that is wrong.
//   - What a browser does with a response that is not a page.
package pageguard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Options say which parts of a script the guard takes on trust.
type Options struct {
	// Trusted are blocks of script that the guard does not read: the
	// page's helper with its escape function. The caller tests them.
	Trusted []string
	// Escape are the names of the functions of the trusted blocks whose
	// result is safe to put into HTML, between tags or in an attribute
	// that has quotes.
	Escape []string
	// Address are the names of the functions of the trusted blocks whose
	// result is safe as a whole address in href or src.
	Address []string
	// Scripts are the addresses of scripts of other sites that the page
	// may load. Each other script of another site is a finding.
	Scripts []string
	// Every makes the guard give each part of a value that is not safe.
	// Without it the guard gives the first part, which is enough for a
	// test to fail.
	Every bool
}

// Finding is 1 place where a page can make markup from data.
type Finding struct {
	// Rule is what the place breaks.
	Rule string
	// Near is the text of the script at the place.
	Near string
	// Before, Text and After are the place as the script has it, with
	// some characters on each side: enough to find it in the source.
	Before, Text, After string
}

func (f Finding) String() string { return f.Rule + ": " + f.Near }

var (
	scriptRe  = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
	handlerRe = regexp.MustCompile(`(?i)(^|[\s'"/])on[a-z]{3,}\s*=`)
	jsURLRe   = regexp.MustCompile(`(?i)javascript\s*:`)
	srcRe     = regexp.MustCompile(`(?i)(?:^|\s)src\s*=\s*["']?([^"'\s>]+)`)
)

// CheckPage checks a whole page: its markup, and its scripts as 1 script.
func CheckPage(page string, o Options) []Finding {
	var out []Finding
	var scripts []string
	markup := scriptRe.ReplaceAllStringFunc(page, func(m string) string {
		sub := scriptRe.FindStringSubmatch(m)
		if src := srcRe.FindStringSubmatch(sub[1]); src != nil {
			if !siteRe.MatchString(src[1]) && !slices.Contains(o.Scripts, src[1]) {
				out = append(out, Finding{Rule: "a script comes from another site", Near: clip(src[1])})
			}
			return ""
		}
		scripts = append(scripts, sub[2])
		return ""
	})
	for _, m := range regexp.MustCompile(`(?is)<[a-z][^>]*>`).FindAllString(markup, -1) {
		if handlerRe.MatchString(m) {
			out = append(out, Finding{Rule: "the markup has an attribute for an event: add a listener in the script", Near: clip(m)})
		}
		if jsURLRe.MatchString(m) {
			out = append(out, Finding{Rule: "the markup has a javascript: address", Near: clip(m)})
		}
	}
	return append(out, CheckScript(strings.Join(scripts, "\n;\n"), o)...)
}

// CheckScript checks 1 script.
func CheckScript(js string, o Options) []Finding {
	trusted := false
	for _, b := range o.Trusted {
		if b != "" && strings.Contains(js, b) {
			trusted = true
			js = strings.ReplaceAll(js, b, "\n")
		}
	}
	t, err := lex(js, 0)
	if err != nil {
		return []Finding{{Rule: "the script does not read", Near: err.Error()}}
	}
	t = members(t)
	c := &checker{src: js, t: t, o: o, trusted: trusted, joined: map[string]bool{},
		esc: map[string]bool{}, addr: map[string]bool{}, unsafe: map[string]bool{},
		defs: map[string][]def{}, assigns: map[string][][]tok{}, vars: map[string]ty{}, funcs: map[string]ty{}, seen: map[string]bool{}, whys: map[string][]tok{}, leaves: new([][]tok)}
	for _, n := range o.Escape {
		c.esc[n] = true
	}
	for _, n := range o.Address {
		c.addr[n] = true
	}
	c.collect()
	c.sinks()
	return c.out
}

// ty is what the guard knows of a value.
type ty int

const (
	bad  ty = iota // may hold markup from data
	text           // a constant, a number, or escaped: safe in HTML
	list           // a list of safe values
	obj            // an object of safe values
)

// def is 1 definition of a function: an expression, or the block of its
// body.
type def struct {
	expr  []tok
	block []tok
}

type checker struct {
	src     string
	t       []tok
	o       Options
	trusted bool
	esc     map[string]bool
	addr    map[string]bool
	unsafe  map[string]bool // parameters, and names bound by a pattern or a loop
	joined  map[string]bool // names that get a value with +=, ||=, ??= or &&=
	defs    map[string][]def
	assigns map[string][][]tok
	vars    map[string]ty
	funcs   map[string]ty
	seen    map[string]bool
	whys    map[string][]tok
	leaves  *[][]tok
	out     []Finding
}

func (c *checker) text(t []tok) string {
	if len(t) == 0 {
		return ""
	}
	return clip(c.src[t[0].pos:t[len(t)-1].end])
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:120] + " … " + s[len(s)-30:]
	}
	return s
}

func (c *checker) find(rule string, t []tok) {
	f := Finding{Rule: rule, Near: c.text(t)}
	if len(t) > 0 {
		a, b := t[0].pos, t[len(t)-1].end
		f.Before, f.Text, f.After = c.src[max(0, a-28):a], c.src[a:b], c.src[b:min(len(c.src), b+28)]
	}
	if key := f.String(); !c.seen[key] {
		c.seen[key] = true
		c.out = append(c.out, f)
	}
}

var keywords = map[string]bool{"const": true, "let": true, "var": true, "return": true, "if": true, "else": true, "for": true, "while": true,
	"do": true, "new": true, "typeof": true, "void": true, "delete": true, "in": true, "of": true, "function": true, "async": true, "await": true,
	"try": true, "catch": true, "finally": true, "throw": true, "switch": true, "case": true, "default": true, "break": true, "continue": true,
	"class": true, "this": true, "null": true, "undefined": true, "true": true, "false": true, "instanceof": true, "yield": true}

// names marks each name in t as one that the guard does not follow.
func (c *checker) names(t []tok) {
	for _, x := range t {
		if x.k == kIdent && !keywords[x.s] {
			c.unsafe[x.s] = true
		}
	}
}

// collect reads the script 1 time for its functions, their parameters,
// and each value that a name is given.
func (c *checker) collect() {
	c.collectIn(c.t)
	// A name that has a function and a value is not followed as a value.
	for _, m := range []map[string]bool{c.esc, c.addr} {
		for n := range m {
			if len(c.defs[n]) > 0 || len(c.assigns[n]) > 0 {
				c.out = append(c.out, Finding{Rule: "the page has its own " + n + ": use the shared one", Near: n})
			}
			if c.unsafe[n] {
				c.out = append(c.out, Finding{Rule: "a parameter or a name of a pattern has the name " + n + ": it hides the shared function", Near: n})
			}
		}
	}
	// The guard takes these names as the language has them.
	for _, n := range []string{"Number", "String", "Math", "Date", "Boolean", "parseInt", "parseFloat", "isNaN", "isFinite"} {
		if len(c.defs[n]) > 0 || len(c.assigns[n]) > 0 || c.unsafe[n] {
			c.out = append(c.out, Finding{Rule: "the page gives " + n + " a meaning of its own", Near: n})
		}
	}
}

// assignOp says whether a token gives the name before it a value.
func assignOp(t tok) bool {
	return t.is("=") || t.is("+=") || t.is("||=") || t.is("??=") || t.is("&&=")
}

func (c *checker) collectIn(t []tok) {
	for i := 0; i < len(t); i++ {
		x := t[i]
		switch {
		case x.k == kTmpl:
			for _, sub := range x.subs {
				c.collectIn(sub)
			}
		case x.k == kIdent && !keywords[x.s] && i+1 < len(t) && t[i+1].is("("):
			// A method of an object or of a class: name(parameters){.
			if p := closer(t, i+1); p > 0 && p+1 < len(t) && t[p+1].is("{") {
				c.names(t[i+2 : p])
			}
		case x.ident("function"):
			j, name := i+1, ""
			if j < len(t) && t[j].is("*") {
				j++
			}
			if j < len(t) && t[j].k == kIdent {
				name = t[j].s
				j++
			}
			if j >= len(t) || !t[j].is("(") {
				continue
			}
			p := closer(t, j)
			if p < 0 || p+1 >= len(t) || !t[p+1].is("{") {
				continue
			}
			c.names(t[j+1 : p])
			b := closer(t, p+1)
			if b < 0 {
				continue
			}
			// row=function(x){...} gives the name row a function too.
			if name == "" && i >= 2 && t[i-1].is("=") && t[i-2].k == kIdent && (i < 3 || !t[i-3].is(".")) {
				name = t[i-2].s
			}
			if name != "" {
				c.defs[name] = append(c.defs[name], def{block: t[p+2 : b]})
			}
		case x.is("=>"):
			// The parameters are the name before the arrow, or the
			// brackets before it.
			start := i - 1
			if start >= 0 && t[start].is(")") {
				if o := opener(t, start); o >= 0 {
					c.names(t[o+1 : start])
					start = o
				}
			} else if start >= 0 && t[start].k == kIdent {
				c.names(t[start : start+1])
			}
			if start >= 1 && t[start-1].ident("async") {
				start--
			}
			var d def
			if i+1 < len(t) && t[i+1].is("{") {
				b := closer(t, i+1)
				if b < 0 {
					continue
				}
				d.block = t[i+2 : b]
			} else {
				d.expr = t[i+1 : exprEnd(t, i+1)]
			}
			if start >= 2 && t[start-1].is("=") && t[start-2].k == kIdent && (start < 3 || !t[start-3].is(".")) {
				c.defs[t[start-2].s] = append(c.defs[t[start-2].s], d)
			}
		case x.ident("const") || x.ident("let") || x.ident("var"):
			if i+1 < len(t) && (t[i+1].is("{") || t[i+1].is("[")) {
				if e := closer(t, i+1); e > 0 {
					c.names(t[i+2 : e])
				}
			}
			if i+2 < len(t) && t[i+1].k == kIdent && (t[i+2].ident("of") || t[i+2].ident("in")) {
				c.names(t[i+1 : i+2])
			}
		case x.ident("catch"):
			if i+1 < len(t) && t[i+1].is("(") {
				if e := closer(t, i+1); e > 0 {
					c.names(t[i+2 : e])
				}
			}
		case x.ident("for"):
			// for(x of list) and for([a,b] of list) with no declaration.
			if i+3 < len(t) && t[i+1].is("(") {
				j := i + 2
				if t[j].is("[") || t[j].is("{") {
					if e := closer(t, j); e > 0 && e+1 < len(t) && (t[e+1].ident("of") || t[e+1].ident("in")) {
						c.names(t[j+1 : e])
					}
				} else if t[j].k == kIdent && (t[j+1].ident("of") || t[j+1].ident("in")) {
					c.names(t[j : j+1])
				}
			}
		case x.is("=") && i >= 2 && (t[i-1].is("}") || t[i-1].is("]")):
			// A pattern with no declaration: ({name}=d), [a,b]=list. A
			// value in brackets before "=" marks the names of its index
			// too, which costs nothing.
			if o := opener(t, i-1); o >= 0 {
				c.names(t[o+1 : i-1])
				for _, y := range t[o+1 : i-1] {
					if y.ident("innerHTML") || y.ident("outerHTML") {
						c.find("HTML is written through a pattern: give innerHTML its value in a statement of its own", t[o:i])
					}
				}
			}
		case x.k == kIdent && !keywords[x.s] && i+1 < len(t) && assignOp(t[i+1]):
			// A name gets a value: name=, and window.name= for a name of
			// the whole script. A property of another object is not it.
			if i > 0 && (t[i-1].is(".") || t[i-1].is("?.")) && !(i >= 2 && (t[i-2].ident("window") || t[i-2].ident("globalThis") || t[i-2].ident("self")) && (i < 3 || !t[i-3].is("."))) {
				break
			}
			c.assigns[x.s] = append(c.assigns[x.s], t[i+2:exprEnd(t, i+2)])
			if !t[i+1].is("=") {
				c.joined[x.s] = true
			}
		}
	}
}

// returns gives each expression that a block returns. It does not go
// into a function inside the block.
func returns(b []tok) [][]tok {
	var out [][]tok
	for i := 0; i < len(b); i++ {
		switch {
		case b[i].ident("function"):
			for j := i + 1; j < len(b); j++ {
				if b[j].is("{") {
					if e := closer(b, j); e > 0 {
						i = e
					}
					break
				}
			}
		case b[i].is("=>") && i+1 < len(b) && b[i+1].is("{"):
			if e := closer(b, i+1); e > 0 {
				i = e
			}
		case b[i].ident("return"):
			e := exprEnd(b, i+1)
			if e > i+1 {
				out = append(out, b[i+1:e])
			}
			i = e - 1
		}
	}
	return out
}

func merge(a, b ty) ty {
	if a == bad || b == bad {
		return bad
	}
	if a == b {
		return a
	}
	return text
}

// funcTy is what a function of the page returns.
func (c *checker) funcTy(name string) (ty, []tok) {
	if v, ok := c.funcs[name]; ok {
		return v, c.whys[name]
	}
	c.funcs[name] = text // a function that calls itself
	out := text
	var why []tok
	for _, d := range c.defs[name] {
		exprs := [][]tok{d.expr}
		if d.expr == nil {
			exprs = returns(d.block)
		}
		for _, e := range exprs {
			v, w := c.eval(e)
			if v == bad && why == nil {
				why = w
			}
			out = merge(out, v)
		}
	}
	if len(c.defs[name]) == 0 {
		out = bad
	}
	c.funcs[name] = out
	if out == bad {
		c.whys[name] = why
	}
	return out, why
}

// varTy is what a name of the script holds: safe when each value that the
// script gives it is safe, and it is no parameter.
func (c *checker) varTy(name string) ty {
	if v, ok := c.vars[name]; ok {
		return v
	}
	if c.unsafe[name] || len(c.assigns[name]) == 0 {
		c.vars[name] = bad
		return bad
	}
	c.vars[name] = text // a name that is joined to itself
	out := ty(-1)
	for _, e := range c.assigns[name] {
		v, _ := c.eval(e)
		if out < 0 {
			out = v
		} else {
			out = merge(out, v)
		}
	}
	// What the script puts into a list or an object after it made it.
	t := c.t
	for i := 0; i+2 < len(t) && out != bad; i++ {
		if !t[i].ident(name) || (i > 0 && (t[i-1].is(".") || t[i-1].is("?."))) {
			continue
		}
		// Object.assign(name, other) puts what other has into name.
		if i >= 4 && t[i-1].is("(") && t[i-2].ident("assign") && t[i-3].is(".") && t[i-4].ident("Object") {
			if e := closer(t, i-1); e > i+1 {
				for _, a := range splitTop(t[i+2:e], ",") {
					if v, _ := c.eval(a); v != obj {
						out = bad
					}
				}
			}
			continue
		}
		// The path from the name to what is changed: rows.push(x),
		// cols[i].push(x), view.rows.push(x), cells.fill(x), lab[k]=v,
		// lab.a=v.
		j := i + 1
		for j+1 < len(t) {
			if t[j].is("[") {
				e := closer(t, j)
				if e < 0 {
					break
				}
				j = e + 1
				continue
			}
			if (t[j].is(".") || t[j].is("?.")) && t[j+1].k == kIdent && !mutator[t[j+1].s] {
				j += 2
				continue
			}
			break
		}
		switch {
		case j+2 < len(t) && t[j].is(".") && mutator[t[j+1].s]:
			if !t[j+2].is("(") {
				out = bad // rows.push.apply(rows, list)
				break
			}
			if e := closer(t, j+2); e > 0 {
				for _, a := range splitTop(t[j+3:e], ",") {
					if len(a) == 0 {
						continue
					}
					if v, _ := c.eval(a); v == bad {
						out = bad
					}
				}
			}
		case j > i+1 && j < len(t) && assignOp(t[j]):
			if v, _ := c.eval(t[j+1 : exprEnd(t, j+1)]); v == bad {
				out = bad
			}
		}
	}
	c.vars[name] = out
	return out
}

// mutator are the methods that put a value into a list, a set or a map.
var mutator = map[string]bool{"push": true, "unshift": true, "splice": true, "fill": true, "add": true, "set": true, "copyWithin": true}

// eval says what a value is. With bad it gives the part that is not
// safe.
func (c *checker) eval(t []tok) (ty, []tok) {
	for len(t) > 1 && t[0].is("(") && closer(t, 0) == len(t)-1 {
		t = t[1 : len(t)-1]
	}
	if len(t) == 0 {
		return bad, t
	}
	// A function is not a value that HTML can take.
	if len(splitTop(t, "=>")) > 1 {
		return bad, t
	}
	// A choice: each arm.
	for i := 0; i < len(t); i++ {
		if t[i].is("(") || t[i].is("[") || t[i].is("{") {
			e := closer(t, i)
			if e < 0 {
				return bad, t
			}
			i = e
			continue
		}
		if !t[i].is("?") {
			continue
		}
		depth, colon := 0, -1
		for j := i + 1; j < len(t) && colon < 0; j++ {
			switch {
			case t[j].is("(") || t[j].is("[") || t[j].is("{"):
				e := closer(t, j)
				if e < 0 {
					return bad, t
				}
				j = e
			case t[j].is("?"):
				depth++
			case t[j].is(":"):
				if depth == 0 {
					colon = j
				}
				depth--
			}
		}
		if colon < 0 {
			return bad, t
		}
		a, why := c.eval(t[i+1 : colon])
		if a == bad && !c.o.Every {
			return bad, why
		}
		b, why2 := c.eval(t[colon+1:])
		if a == bad {
			return bad, why
		}
		if b == bad {
			return bad, why2
		}
		return merge(a, b), nil
	}
	if p := splitTop(t, "||", "??"); len(p) > 1 {
		out := text
		for i, x := range p {
			v, why := c.eval(x)
			if v == bad {
				return bad, why
			}
			if i == 0 {
				out = v
			} else {
				out = merge(out, v)
			}
		}
		return out, nil
	}
	if p := splitTop(t, "&&"); len(p) > 1 {
		// The value is the last operand, or an operand before it that
		// is false, 0, empty or nothing: that has no markup.
		return c.eval(p[len(p)-1])
	}
	if len(splitTop(t, "===", "!==", "==", "!=", "<", ">", "<=", ">=")) > 1 {
		return text, nil
	}
	// x instanceof y and x in y are truth values. A property with the
	// name in, as d.in, is not the operator.
	// The loop begins at the start of the value, so that a bracket there
	// is passed over whole: what is inside it is not of this value.
	for i := 0; i < len(t); i++ {
		if t[i].is("(") || t[i].is("[") || t[i].is("{") {
			e := closer(t, i)
			if e < 0 {
				return bad, t
			}
			i = e
			continue
		}
		if i > 0 && (t[i].ident("instanceof") || t[i].ident("in")) && !t[i-1].is(".") && !t[i-1].is("?.") {
			return text, nil
		}
	}
	if p := c.plus(t); len(p) > 1 {
		var first []tok
		failed := false
		for _, x := range p {
			if v, why := c.eval(x); v == bad {
				if !c.o.Every {
					return bad, why
				}
				if !failed {
					failed, first = true, why
				}
				*c.leaves = append(*c.leaves, why)
			}
		}
		// Where each value of the sum is put in the markup.
		var m markup
		c.read(&m, t)
		if failed {
			return bad, first
		}
		return text, nil
	}
	// 1 operand of a sum. A sign, a not or typeof gives a number, a
	// truth value or a constant.
	if t[0].is("+") || t[0].is("-") || t[0].is("!") || t[0].is("~") || t[0].is("++") || t[0].is("--") || t[0].ident("typeof") || t[0].ident("void") {
		return text, nil
	}
	// Arithmetic gives a number. The loop begins at the start of the
	// value, as the loop above.
	for i := 0; i < len(t); i++ {
		if t[i].is("(") || t[i].is("[") || t[i].is("{") {
			e := closer(t, i)
			if e < 0 {
				return bad, t
			}
			i = e
			continue
		}
		if i > 0 && t[i].k == kPunct {
			switch t[i].s {
			case "-", "*", "/", "%", "**", "&", "|", "^", "<<", ">>", ">>>":
				return text, nil
			}
		}
	}
	return c.postfix(t)
}

// plus cuts t at each plus that has 2 operands.
func (c *checker) plus(t []tok) [][]tok {
	var out [][]tok
	start := 0
	for j := 0; j < len(t); j++ {
		if t[j].is("(") || t[j].is("[") || t[j].is("{") {
			e := closer(t, j)
			if e < 0 {
				return [][]tok{t}
			}
			j = e
			continue
		}
		// A name after a dot is a property, with any name: d.in, d.of.
		property := j >= 2 && t[j-1].k == kIdent && (t[j-2].is(".") || t[j-2].is("?."))
		if t[j].is("+") && j > start && (endsValue(t[j-1]) || property) {
			out = append(out, t[start:j])
			start = j + 1
		}
	}
	return append(out, t[start:])
}

// address says whether a value is safe as a whole address: a call of the
// page's function for addresses, or a choice between such values and
// constants that stay on the site.
func (c *checker) address(t []tok) bool {
	for len(t) > 1 && t[0].is("(") && closer(t, 0) == len(t)-1 {
		t = t[1 : len(t)-1]
	}
	if len(t) == 0 {
		return false
	}
	if t[0].k == kStr {
		return addressBegins(t[0].s, len(t) > 1)
	}
	if t[0].k == kTmpl {
		return len(t[0].parts) > 0 && addressBegins(t[0].parts[0], len(t) > 1 || len(t[0].subs) > 0)
	}
	if t[0].k == kIdent && len(t) > 1 && t[1].is("(") && closer(t, 1) == len(t)-1 {
		return c.addr[t[0].s]
	}
	if t[0].ident("URL") && len(t) > 3 && t[1].is(".") && t[2].ident("createObjectURL") {
		return true
	}
	return false
}

var localRe = regexp.MustCompile(`^(/[^/\\]|/$|#|\?|\./|\.\./|[A-Za-z0-9_.-]+(/|\?|$)|https?://[A-Za-z0-9.-]+(:[0-9]+)?/)`)

// siteRe is an address of the page's own site.
// joinRe is the constant start of an address that a value follows.
var joinRe = regexp.MustCompile(`^(/[^/\\]|#|\?|\./|\.\./|[A-Za-z0-9_.-]+[/?#]|https?://[A-Za-z0-9.-]+(:[0-9]+)?/)`)

var siteRe = regexp.MustCompile(`^(/[^/\\]|\./|\.\./|[A-Za-z0-9_.-]+(/|\?|$))`)

// localAddress says whether an address that begins with this constant
// stays on the page's own site, or on a site that the constant names
// whole.
func localAddress(s string) bool {
	return localRe.MatchString(s)
}

var (
	textOf = map[string]bool{"toLocaleString": true, "toString": true, "padStart": true, "padEnd": true, "substring": true, "substr": true,
		"slice": true, "trim": true, "trimStart": true, "trimEnd": true, "toUpperCase": true, "toLowerCase": true, "toLocaleTimeString": true,
		"toLocaleDateString": true, "toISOString": true, "toUTCString": true, "toDateString": true, "toTimeString": true, "getTime": true,
		"getFullYear": true, "getMonth": true, "getDate": true, "getHours": true, "getMinutes": true, "getSeconds": true, "getUTCHours": true,
		"getUTCMinutes": true, "getUTCDate": true, "getUTCDay": true, "getDay": true, "repeat": true, "valueOf": true, "charAt": true}
	number = map[string]bool{"toFixed": true, "toPrecision": true, "toExponential": true}
	listOf = map[string]bool{"filter": true, "slice": true, "sort": true, "reverse": true, "toSorted": true, "toReversed": true}
)

// postfix says what a name, a constant or a bracket is, with the calls
// and properties after it.
func (c *checker) postfix(t []tok) (ty, []tok) {
	cur, i := bad, 1
	// deep is the part inside a function or a callback that is not safe:
	// it says more than the whole call does.
	var deep []tok
	group := func(at int) int {
		e := closer(t, at)
		if e < 0 {
			return len(t) - 1
		}
		return e
	}
	safe := func(e []tok) bool {
		v, _ := c.eval(e)
		return v != bad
	}
	each := func(e []tok) bool {
		if len(e) == 0 {
			return true
		}
		for _, a := range splitTop(e, ",") {
			if len(a) > 0 && !safe(a) {
				return false
			}
		}
		return true
	}
	switch x := t[0]; {
	case x.k == kStr || x.k == kNum:
		cur = text
	case x.k == kTmpl:
		cur = text
		for _, sub := range x.subs {
			if v, why := c.eval(sub); v == bad {
				return bad, why
			}
		}
		if len(x.subs) > 0 {
			var m markup
			c.read(&m, t[:1])
		}
	case x.is("("):
		e := group(0)
		cur, deep = c.eval(t[1:e])
		i = e + 1
	case x.is("["):
		e := group(0)
		if each(t[1:e]) {
			cur = list
		}
		i = e + 1
	case x.is("{"):
		e := group(0)
		cur = obj
		if e > 1 {
			for _, el := range splitTop(t[1:e], ",") {
				if len(el) == 0 {
					continue
				}
				if kv := splitTop(el, ":"); len(kv) > 1 {
					el = el[len(kv[0])+1:]
				}
				if !safe(el) {
					cur = bad
				}
			}
		}
		i = e + 1
	case x.k == kIdent:
		call := len(t) > 1 && t[1].is("(")
		switch {
		case x.s == "null" || x.s == "undefined" || x.s == "true" || x.s == "false" || x.s == "NaN" || x.s == "Infinity":
			cur = text
		case x.s == "new":
			if len(t) < 2 || !t[1].ident("Date") {
				return bad, t
			}
			cur, i = text, 2
			if len(t) > 2 && t[2].is("(") {
				i = group(2) + 1
			}
		case x.s == "Math" || ((x.s == "Number" || x.s == "Date") && !call):
			// Math.round(x), Math.PI, Number.isInteger(x), Date.now().
			if len(t) < 3 || !t[1].is(".") || t[2].k != kIdent {
				return bad, t
			}
			cur, i = text, 3
			if len(t) > 3 && t[3].is("(") {
				i = group(3) + 1
			}
		case call && (x.s == "Number" || x.s == "parseInt" || x.s == "parseFloat" || x.s == "Boolean" || x.s == "isNaN" || x.s == "isFinite"):
			cur, i = text, group(1)+1
		case call && x.s == "String":
			e := group(1)
			if safe(t[2:e]) {
				cur = text
			}
			i = e + 1
		case call:
			e := group(1)
			switch {
			case c.esc[x.s] || c.addr[x.s]:
				if !c.trusted {
					c.find("the script calls "+x.s+" and has not the shared helper", t[:e+1])
				}
				cur = text
			case len(c.defs[x.s]) > 0 && !c.unsafe[x.s]:
				// A name that is a parameter in some function may be
				// another function there.
				v, why := c.funcTy(x.s)
				if v == bad {
					deep = why
				}
				cur = v
			}
			i = e + 1
		default:
			cur = c.varTy(x.s)
		}
	default:
		return bad, t
	}
	for i < len(t) {
		switch {
		case (t[i].is(".") || t[i].is("?.")) && i+1 < len(t) && t[i+1].k == kIdent:
			m := t[i+1].s
			if i+2 >= len(t) || !t[i+2].is("(") {
				// A property: of an object of safe values it is safe.
				if cur == obj {
					cur = text
				} else {
					cur = bad
				}
				i += 2
				continue
			}
			e := group(i + 2)
			args := t[i+3 : e]
			switch {
			case number[m]:
				cur = text
			case m == "map" || m == "flatMap":
				v, why := c.callback(args)
				cur, deep = bad, why
				if v != bad {
					cur, deep = list, nil
				}
			case m == "join" && cur == list && (len(args) == 0 || safe(args)):
				cur = text
			case m == "concat" && cur != bad && each(args):
			case listOf[m] && cur == list:
			case textOf[m] && cur == text && (!(m == "padStart" || m == "padEnd") || each(args)):
			default:
				cur = bad
			}
			i = e + 1
		case t[i].is("["):
			if cur == list || cur == obj {
				cur = text
			} else {
				cur = bad
			}
			i = group(i) + 1
		case t[i].is("++") || t[i].is("--"):
			cur = text
			i++
		default:
			return bad, t
		}
	}
	if cur == bad {
		if deep != nil {
			return bad, deep
		}
		return bad, t
	}
	return cur, nil
}

// callback says what the function that map is given returns.
func (c *checker) callback(args []tok) (ty, []tok) {
	if len(args) == 1 && args[0].k == kIdent {
		if c.esc[args[0].s] {
			return text, nil
		}
		return c.funcTy(args[0].s)
	}
	for i := 0; i < len(args); i++ {
		if args[i].is("(") || args[i].is("[") || args[i].is("{") {
			e := closer(args, i)
			if e < 0 {
				return bad, args
			}
			i = e
			continue
		}
		if !args[i].is("=>") {
			continue
		}
		body := args[i+1:]
		if len(body) > 0 && body[0].is("{") && closer(body, 0) == len(body)-1 {
			out := text
			for _, r := range returns(body[1 : len(body)-1]) {
				v, why := c.eval(r)
				if v == bad {
					return bad, why
				}
				out = merge(out, v)
			}
			return out, nil
		}
		return c.eval(body)
	}
	if len(args) > 0 && args[0].ident("function") {
		for j := 1; j < len(args); j++ {
			if args[j].is("{") {
				e := closer(args, j)
				if e < 0 {
					break
				}
				for _, r := range returns(args[j+1 : e]) {
					if v, why := c.eval(r); v == bad {
						return bad, why
					}
				}
				return text, nil
			}
		}
	}
	return bad, args
}

var (
	litHandler = regexp.MustCompile(`(?i)(^|[\s'"/])on[a-z]{3,}\s*=\s*['"\\]`)
	// bareHandler is an attribute for an event with no quotes, in a tag of 1 constant.
	bareHandler = regexp.MustCompile(`(?i)<[a-z][^<>]*\son[a-z]{3,}\s*=`)
	litScript   = regexp.MustCompile(`(?i)<script\b`)
)

// sinks finds each place where the script writes HTML or sets an
// address, and checks the value.
func (c *checker) sinks() {
	t := c.t
	check := func(rule string, e []tok) {
		*c.leaves = (*c.leaves)[:0]
		if v, why := c.eval(e); v == bad {
			if len(why) == 0 {
				why = e
			}
			c.find(rule, why)
			for _, l := range *c.leaves {
				if len(l) > 0 {
					c.find(rule, l)
				}
			}
		}
	}
	for i := 0; i < len(t); i++ {
		x := t[i]
		prop := i > 0 && (t[i-1].is(".") || t[i-1].is("?."))
		next := func(s string) bool { return i+1 < len(t) && t[i+1].is(s) }
		switch {
		case x.k == kStr || x.k == kTmpl:
			for _, s := range append([]string{x.s}, x.parts...) {
				if litHandler.MatchString(s) || bareHandler.MatchString(s) {
					c.find("a string of the script has an attribute for an event: add a listener and keep the value in a data attribute", t[i:i+1])
				}
				if jsURLRe.MatchString(s) {
					c.find("a string of the script has a javascript: address", t[i:i+1])
				}
				if litScript.MatchString(s) {
					c.find("a string of the script has a script element", t[i:i+1])
				}
			}
			if x.k == kTmpl {
				for _, sub := range x.subs {
					sc := &checker{src: c.src, t: sub, o: c.o, trusted: c.trusted, esc: c.esc, addr: c.addr, unsafe: c.unsafe, defs: c.defs,
						assigns: c.assigns, vars: c.vars, funcs: c.funcs, seen: c.seen, whys: c.whys, leaves: c.leaves, joined: c.joined}
					sc.sinks()
					c.out = append(c.out, sc.out...)
				}
			}
		case prop && (x.s == "innerHTML" || x.s == "outerHTML") && i+1 < len(t) && assignOp(t[i+1]):
			check("HTML is written from a value that is not escaped: pass it through the escape function, or set textContent", t[i+2:exprEnd(t, i+2)])
		case x.ident("assign") && prop && i >= 2 && t[i-2].ident("Object") && next("("):
			// Object.assign(el, {innerHTML: ...}).
			e := closer(t, i+1)
			if e < 0 {
				continue
			}
			for n, a := range splitTop(t[i+2:e], ",") {
				if n == 0 || len(a) < 2 || !a[0].is("{") || closer(a, 0) != len(a)-1 {
					continue
				}
				for _, el := range splitTop(a[1:len(a)-1], ",") {
					kv := splitTop(el, ":")
					if len(kv) < 2 || len(kv[0]) != 1 {
						continue
					}
					switch key, v := kv[0][0].s, el[2:]; key {
					case "innerHTML", "outerHTML":
						check("HTML is written from a value that is not escaped: pass it through the escape function, or set textContent", v)
					case "srcdoc":
						c.find("a frame's document is written from the script", el)
					case "href", "src", "action", "formAction", "location":
						if !c.address(v) {
							c.find("an address is set from a value: begin it with a path of this site, or pass the whole address through the function for addresses", v)
						}
					}
				}
			}
		case prop && (x.s == "setHTMLUnsafe" || x.s == "setHTML" || x.s == "createContextualFragment" || x.s == "parseFromString") && next("("):
			if e := closer(t, i+1); e > 0 {
				if a := splitTop(t[i+2:e], ","); len(a[0]) > 0 {
					check("HTML is written from a value that is not escaped: pass it through the escape function, or set textContent", a[0])
				}
			}
		case prop && x.s == "insertAdjacentHTML" && next("("):
			if e := closer(t, i+1); e > 0 {
				if a := splitTop(t[i+2:e], ","); len(a) == 2 {
					check("HTML is written from a value that is not escaped: pass it through the escape function, or set textContent", a[1])
				} else {
					c.find("insertAdjacentHTML has not 2 arguments", t[i:e+1])
				}
			}
		case prop && (x.s == "write" || x.s == "writeln") && next("("):
			// document.write, and write of a document with another name.
			if e := closer(t, i+1); e > 0 {
				check("HTML is written from a value that is not escaped: pass it through the escape function, or set textContent", t[i+2:e])
			}
		case prop && x.s == "srcdoc" && next("="):
			c.find("a frame's document is written from the script", t[i-1:exprEnd(t, i+2)])
		case x.k == kIdent && (prop && (x.s == "href" || x.s == "src" || x.s == "action" || x.s == "formAction") || x.s == "location") && i+1 < len(t) && assignOp(t[i+1]):
			// location=, window.location=, document.location=, and the
			// location of a frame's window.
			e := t[i+2 : exprEnd(t, i+2)]
			if !c.address(e) {
				c.find("an address is set from a value: begin it with a path of this site, or pass the whole address through the function for addresses", e)
			}
		case x.k == kIdent && (x.s == "assign" || x.s == "replace") && prop && i >= 2 && t[i-2].ident("location") && next("("),
			x.ident("open") && prop && i >= 2 && t[i-2].ident("window") && next("("),
			x.ident("open") && !prop && next("(") && len(c.defs["open"]) == 0 && (i == 0 || !t[i-1].ident("function")):
			if e := closer(t, i+1); e > 0 {
				a := splitTop(t[i+2:e], ",")
				if !c.address(a[0]) {
					c.find("an address is opened from a value: begin it with a path of this site, or pass the whole address through the function for addresses", a[0])
				}
			}
		case (x.ident("setAttribute") || x.ident("setAttributeNS")) && prop && next("("):
			e := closer(t, i+1)
			if e < 0 {
				continue
			}
			a := splitTop(t[i+2:e], ",")
			if x.s == "setAttributeNS" && len(a) == 3 {
				a = a[1:] // the namespace is first
			}
			if len(a) != 2 || len(a[0]) != 1 || a[0][0].k != kStr {
				c.find("setAttribute has a name that is not a constant", t[i:e+1])
				continue
			}
			switch n := strings.ToLower(a[0][0].s); {
			case strings.HasPrefix(n, "on"), n == "srcdoc":
				c.find("setAttribute sets an attribute that holds script", t[i:e+1])
			case n == "href" || n == "src" || n == "xlink:href" || n == "action" || n == "formaction":
				if !c.address(a[1]) {
					c.find("an address is set from a value: begin it with a path of this site, or pass the whole address through the function for addresses", a[1])
				}
			}
		case x.ident("eval"):
			// eval(x), window.eval(x) and (0,eval)(x).
			c.find("eval runs a string as script", t[i:min(i+6, len(t))])
		case x.ident("import") && next("("):
			c.find("import() loads a script by an address", t[i:min(i+6, len(t))])
		case x.ident("Function") && next("(") && !prop:
			c.find("Function makes script from a string", t[i:min(i+6, len(t))])
		case (x.ident("setTimeout") || x.ident("setInterval")) && next("("):
			// The code of a timer is a function that is written there, or
			// the name of a function of the page. A value that holds a
			// string is run as script.
			e := closer(t, i+1)
			if e < 0 {
				continue
			}
			a := splitTop(t[i+2:e], ",")[0]
			named := len(a) == 1 && a[0].k == kIdent && len(c.defs[a[0].s]) > 0
			written := len(a) > 0 && (a[0].ident("function") || a[0].ident("async") || len(splitTop(a, "=>")) > 1)
			if !named && !written {
				c.find("a timer has code that is not a function of the page: a string is run as script", t[i:min(e+1, i+8)])
			}
		case (x.ident("createElement") || x.ident("createElementNS")) && prop && next("("):
			if e := closer(t, i+1); e > 0 {
				for _, a := range t[i+2 : e] {
					if a.k == kStr && strings.EqualFold(a.s, "script") {
						c.find("the script makes a script element", t[i:e+1])
					}
				}
			}
		}
	}
}

// Describe gives the findings as lines of text, for a test's message.
func Describe(f []Finding) string {
	var b strings.Builder
	for _, x := range f {
		fmt.Fprintf(&b, "\n  %s\n      %s", x.Rule, x.Near)
	}
	return b.String()
}
