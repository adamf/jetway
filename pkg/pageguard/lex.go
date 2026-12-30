package pageguard

import (
	"fmt"
	"strings"
)

// kind is the kind of a token of a script.
type kind int

const (
	kPunct kind = iota
	kIdent
	kNum
	kStr
	kTmpl
	kRegex
)

// tok is 1 token of a script. A string has its value in s. A template
// has its fixed parts in parts and the tokens of each ${...} in subs.
type tok struct {
	k        kind
	s        string
	pos, end int
	parts    []string
	subs     [][]tok
	// nl says that a line end is before the token. A statement with no
	// semicolon ends there.
	nl bool
	// re is of a closing bracket: a slash after it begins a regular
	// expression, because the bracket closes a block or the condition of
	// an if, and no value.
	re bool
}

func (t tok) is(s string) bool    { return t.k == kPunct && t.s == s }
func (t tok) ident(s string) bool { return t.k == kIdent && t.s == s }

// puncts are the punctuators of more than 1 character, the longest first.
var puncts = []string{
	">>>=", "...", "===", "!==", "**=", "<<=", ">>=", ">>>", "&&=", "||=", "??=",
	"=>", "==", "!=", "<=", ">=", "&&", "||", "??", "?.", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "**", "<<", ">>",
}

func identStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func identPart(c byte) bool { return identStart(c) || (c >= '0' && c <= '9') }

// lex cuts a script into tokens. base is added to each position, so that
// the tokens of a template's ${...} have their place in the whole script.
func lex(src string, base int) ([]tok, error) {
	var out []tok
	// stack has, for each bracket that is open, whether a regular
	// expression can follow the bracket that closes it.
	var stack []bool
	nl := false
	i := 0
	for i < len(src) {
		c := src[i]
		before := len(out)
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if c == '\n' {
				nl = true
			}
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				return nil, fmt.Errorf("a comment has no end at %d", base+i)
			}
			if strings.Contains(src[i:i+j+4], "\n") {
				nl = true
			}
			i += j + 4
		case c == '"' || c == '\'':
			j, err := skipQuoted(src, i)
			if err != nil {
				return nil, fmt.Errorf("%v at %d", err, base+i)
			}
			out = append(out, tok{k: kStr, s: unescape(src[i+1 : j-1]), pos: base + i, end: base + j})
			i = j
		case c == '`':
			t, j, err := lexTemplate(src, i, base)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
			i = j
		case c >= '0' && c <= '9' || (c == '.' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9'):
			j := i + 1
			for j < len(src) && (identPart(src[j]) || src[j] == '.') {
				j++
			}
			out = append(out, tok{k: kNum, s: src[i:j], pos: base + i, end: base + j})
			i = j
		case identStart(c):
			j := i + 1
			for j < len(src) && identPart(src[j]) {
				j++
			}
			out = append(out, tok{k: kIdent, s: src[i:j], pos: base + i, end: base + j})
			i = j
		case c == '/' && regexAfter(out):
			j, err := skipRegex(src, i)
			if err != nil {
				return nil, fmt.Errorf("%v at %d", err, base+i)
			}
			out = append(out, tok{k: kRegex, s: src[i:j], pos: base + i, end: base + j})
			i = j
		default:
			p := string(c)
			for _, q := range puncts {
				if strings.HasPrefix(src[i:], q) {
					p = q
					break
				}
			}
			out = append(out, tok{k: kPunct, s: p, pos: base + i, end: base + i + len(p)})
			i += len(p)
		}
		if len(out) == before {
			continue
		}
		last := &out[before]
		last.nl, nl = nl, false
		if last.k != kPunct {
			continue
		}
		switch last.s {
		case "(":
			// The condition of an if, a while, a for or a with.
			cond := before > 0 && out[before-1].k == kIdent && (before < 2 || !out[before-2].is(".")) &&
				(out[before-1].s == "if" || out[before-1].s == "while" || out[before-1].s == "for" || out[before-1].s == "with")
			stack = append(stack, cond)
		case "{":
			stack = append(stack, blockBegins(out[:before]))
		case "[":
			stack = append(stack, false)
		case ")", "}", "]":
			if n := len(stack); n > 0 {
				last.re, stack = stack[n-1], stack[:n-1]
			}
		}
	}
	return out, nil
}

// blockBegins says whether a brace after these tokens begins a block of
// statements, and not an object.
func blockBegins(out []tok) bool {
	if len(out) == 0 {
		return true
	}
	last := out[len(out)-1]
	if last.k == kIdent {
		return last.s == "else" || last.s == "do" || last.s == "try" || last.s == "finally"
	}
	return last.k == kPunct && (last.s == ")" || last.s == "=>" || last.s == ";" || last.s == "{" || last.s == "}")
}

// members reads a constant in brackets after a value as a property:
// el["innerHTML"] is el.innerHTML. The guard then has 1 form to look for.
func members(t []tok) []tok {
	out := make([]tok, 0, len(t))
	for i := 0; i < len(t); i++ {
		x := t[i]
		if x.k == kTmpl {
			for n := range x.subs {
				x.subs[n] = members(x.subs[n])
			}
		}
		if x.is("[") && i+2 < len(t) && t[i+1].k == kStr && t[i+2].is("]") && len(out) > 0 && memberName(t[i+1].s) {
			if prev := out[len(out)-1]; (prev.k == kIdent && !keywordBefore[prev.s]) || prev.is(")") || prev.is("]") {
				out = append(out, tok{k: kPunct, s: ".", pos: x.pos, end: x.pos + 1, nl: x.nl},
					tok{k: kIdent, s: t[i+1].s, pos: t[i+1].pos, end: t[i+2].end})
				i += 2
				continue
			}
		}
		out = append(out, x)
	}
	return out
}

func memberName(s string) bool {
	if s == "" || !identStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !identPart(s[i]) {
			return false
		}
	}
	return true
}

// keywordBefore are the words after which a bracket begins a list, and
// a slash begins a regular expression.
var keywordBefore = map[string]bool{"return": true, "typeof": true, "case": true, "in": true, "of": true, "delete": true, "void": true,
	"throw": true, "new": true, "else": true, "do": true, "instanceof": true, "yield": true, "await": true}

// regexAfter says whether a slash after these tokens begins a regular
// expression: it does where a value cannot end.
func regexAfter(out []tok) bool {
	if len(out) == 0 {
		return true
	}
	last := out[len(out)-1]
	switch last.k {
	case kNum, kStr, kTmpl, kRegex:
		return false
	case kIdent:
		// A name after a dot is a property, with any name: d.in / 60 is
		// a division.
		if n := len(out); n >= 2 && (out[n-2].is(".") || out[n-2].is("?.")) {
			return false
		}
		return keywordBefore[last.s]
	}
	switch last.s {
	case ")", "}":
		// After the condition of an if, or after a block.
		return last.re
	case "]", "++", "--":
		return false
	}
	return true
}

func skipQuoted(src string, i int) (int, error) {
	q := src[i]
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case q:
			return j + 1, nil
		case '\n':
			return 0, fmt.Errorf("a string has no end")
		}
	}
	return 0, fmt.Errorf("a string has no end")
}

func skipRegex(src string, i int) (int, error) {
	class := false
	for j := i + 1; j < len(src); j++ {
		switch c := src[j]; {
		case c == '\\':
			j++
		case c == '\n':
			return 0, fmt.Errorf("a regular expression has no end")
		case c == '[':
			class = true
		case c == ']':
			class = false
		case c == '/' && !class:
			j++
			for j < len(src) && identPart(src[j]) {
				j++
			}
			return j, nil
		}
	}
	return 0, fmt.Errorf("a regular expression has no end")
}

// lexTemplate reads a template that begins at src[i].
func lexTemplate(src string, i, base int) (tok, int, error) {
	t := tok{k: kTmpl, pos: base + i}
	start := i + 1
	for j := i + 1; j < len(src); j++ {
		switch {
		case src[j] == '\\':
			j++
		case src[j] == '`':
			t.parts = append(t.parts, unescape(src[start:j]))
			t.end = base + j + 1
			return t, j + 1, nil
		case src[j] == '$' && j+1 < len(src) && src[j+1] == '{':
			t.parts = append(t.parts, unescape(src[start:j]))
			e, err := skipBraces(src, j+2)
			if err != nil {
				return t, 0, fmt.Errorf("%v at %d", err, base+j)
			}
			sub, err := lex(src[j+2:e], base+j+2)
			if err != nil {
				return t, 0, err
			}
			t.subs = append(t.subs, sub)
			j = e
			start = e + 1
		}
	}
	return t, 0, fmt.Errorf("a template has no end at %d", base+i)
}

// skipBraces gives the place of the brace that closes a ${ whose content
// begins at i.
func skipBraces(src string, i int) (int, error) {
	depth := 0
	for j := i; j < len(src); j++ {
		switch src[j] {
		case '"', '\'':
			e, err := skipQuoted(src, j)
			if err != nil {
				return 0, err
			}
			j = e - 1
		case '`':
			_, e, err := lexTemplate(src, j, 0)
			if err != nil {
				return 0, err
			}
			j = e - 1
		case '{':
			depth++
		case '}':
			if depth == 0 {
				return j, nil
			}
			depth--
		}
	}
	return 0, fmt.Errorf("a ${ has no end")
}

// unescape gives the value of the text between the quotes of a string,
// as far as the checks need it: a quote or a backslash after a backslash
// is itself.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// closer gives the index of the bracket that closes the one at t[i], or
// -1.
func closer(t []tok, i int) int {
	depth := 0
	for j := i; j < len(t); j++ {
		if t[j].k != kPunct {
			continue
		}
		switch t[j].s {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// opener gives the index of the bracket that the one at t[i] closes, or
// -1.
func opener(t []tok, i int) int {
	depth := 0
	for j := i; j >= 0; j-- {
		if t[j].k != kPunct {
			continue
		}
		switch t[j].s {
		case ")", "]", "}":
			depth++
		case "(", "[", "{":
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// exprEnd gives the index after the expression that begins at t[i]: the
// next comma or semicolon outside brackets, or the bracket that closes
// what the expression is in.
func exprEnd(t []tok, i int) int {
	for j := i; j < len(t); j++ {
		// A statement with no semicolon ends at a line end, where the
		// token before ends a value and the token after cannot go on
		// with it: a name, a number, a string.
		if j > i && t[j].nl && valueEnds(t, j-1) && statementBegins(t[j]) {
			return j
		}
		if t[j].k != kPunct {
			continue
		}
		switch t[j].s {
		case "(", "[", "{":
			c := closer(t, j)
			if c < 0 {
				return len(t)
			}
			j = c
		case ")", "]", "}", ";", ",":
			return j
		}
	}
	return len(t)
}

// splitTop cuts t at each token outside brackets that is 1 of seps.
func splitTop(t []tok, seps ...string) [][]tok {
	var out [][]tok
	start := 0
	for j := 0; j < len(t); j++ {
		if t[j].k != kPunct {
			continue
		}
		switch t[j].s {
		case "(", "[", "{":
			c := closer(t[:], j)
			if c < 0 {
				return [][]tok{t}
			}
			j = c
			continue
		}
		for _, s := range seps {
			if t[j].s == s {
				out = append(out, t[start:j])
				start = j + 1
				break
			}
		}
	}
	return append(out, t[start:])
}

// endsValue says whether a token can end a value. A plus or a minus after
// such a token has 2 operands.
func endsValue(t tok) bool {
	switch t.k {
	case kNum, kStr, kTmpl, kRegex:
		return true
	case kIdent:
		// in and of are not here: each is a name of a variable too, and
		// a plus after a variable has 2 operands.
		switch t.s {
		case "return", "typeof", "case", "delete", "void", "throw", "new", "else", "do", "await":
			return false
		}
		return true
	}
	return t.s == ")" || t.s == "]" || t.s == "}" || t.s == "++" || t.s == "--"
}

// valueEnds is endsValue for the token at t[i], which is a property with
// any name when a dot is before it.
func valueEnds(t []tok, i int) bool {
	if i >= 1 && t[i].k == kIdent && (t[i-1].is(".") || t[i-1].is("?.")) {
		return true
	}
	return endsValue(t[i])
}

// statementBegins says whether a token on a new line, after a value,
// begins a new statement.
func statementBegins(t tok) bool {
	switch t.k {
	case kNum, kStr:
		return true
	case kIdent:
		return t.s != "in" && t.s != "instanceof"
	}
	return t.s == "++" || t.s == "--"
}
