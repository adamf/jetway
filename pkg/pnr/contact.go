package pnr

// The passenger's contact for operations.
//
// An airline that cancels or retimes a flight must be able to reach the
// passenger. The industry carries the contact in the record as 3 special
// service requests: CTCE for an e-mail address, CTCM for a mobile phone
// number and CTCR for a passenger who refused to give a contact. IATA
// Resolution 830d has the rule for agents, and the element formats are in
// AIRIMP. Both are paid and were not read.
//
// What this file follows was read on a public page: Delta's agency policy
// "Compliance With IATA Standard of SSRCTCE/M/R Fields for Customer Contact
// Data" (pro.delta.com). That page gives the 3 codes, the entries of 6
// reservation systems, and the rule for an e-mail address:
//
//	"//" in place of "@"
//	".." in place of "_"
//	"./" where a "-" is needed
//
// It also says that a language may follow the contact after a slash, as an
// ISO 639-1 code, and that a phone number has its country code. The
// entries on that page have the text after the status and a slash:
// SSRCTCEYYHK1/J.SMITH//YAHOO.COM.
//
// The rule is not a bijection. "A._B" and "A_.B" are both written "A...B".
// EncodeContactEmail refuses an address that does not read back as it was
// written, so that no passenger is told at another person's address.
//
// The codes carry personal data. A mapper that makes an SSR from one of
// them marks CTCE and CTCM sensitive, as it marks DOCS.

import (
	"errors"
	"fmt"
	"strings"
)

// The codes of the 3 contact requests.
const (
	SSRContactEmail   = "CTCE"
	SSRContactMobile  = "CTCM"
	SSRContactRefused = "CTCR"
)

// AnyCarrier is the airline designator that the published entries carry
// in a contact request that is for every carrier of the itinerary.
const AnyCarrier = "YY"

// IsContactSSR says a service code is 1 of the 3 contact requests.
func IsContactSSR(code string) bool {
	switch strings.ToUpper(code) {
	case SSRContactEmail, SSRContactMobile, SSRContactRefused:
		return true
	}
	return false
}

// ContactSensitive says a contact request carries personal data: the
// e-mail address and the phone number do, the refusal does not.
func ContactSensitive(code string) bool {
	switch strings.ToUpper(code) {
	case SSRContactEmail, SSRContactMobile:
		return true
	}
	return false
}

// ErrContact is the error of a contact that the element cannot carry.
var ErrContact = errors.New("pnr: the contact cannot be carried in a service request")

// EncodeContactEmail writes an e-mail address as the free text of an SSR
// CTCE: upper case, with the 3 substitutes. A teletype link carries no
// "@" and no "_", and a "-" before a digit reads as a name association.
//
// It refuses an address that the text cannot carry: one with no "@" or
// with 2, one with a "/" or a space, one with a character outside the
// letters, the digits and ".+_-", and one that does not read back as it
// was written.
func EncodeContactEmail(address string) (string, error) {
	a := strings.TrimSpace(address)
	local, domain, ok := strings.Cut(a, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") {
		return "", fmt.Errorf("%w: %q is not an address with 1 @", ErrContact, address)
	}
	for _, r := range a {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '+' || r == '_' || r == '-' || r == '@':
		default:
			return "", fmt.Errorf("%w: the address has %q, which has no substitute", ErrContact, r)
		}
	}
	text := strings.NewReplacer("@", "//", "_", "..", "-", "./").Replace(strings.ToUpper(a))
	if got, _ := DecodeContactEmail(text); got != strings.ToLower(a) {
		return "", fmt.Errorf("%w: %q is written %q, which reads back as %q", ErrContact, address, text, got)
	}
	return text, nil
}

// DecodeContactEmail reads the free text of an SSR CTCE: the address in
// lower case, and the language code when the text has one. A text with no
// "//" has no address, and the address is then empty.
//
// The address is in lower case because the element is in upper case and
// does not say which letters were small. A mailbox name is compared
// without case by the systems in common use.
func DecodeContactEmail(text string) (address, language string) {
	t := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/")))
	at := strings.Index(t, "//")
	if at <= 0 {
		return "", ""
	}
	// A local part that ends with a dash is written "./" before the "//".
	for at+2 < len(t) && t[at+2] == '/' && at > 0 && t[at-1] == '.' {
		at++
	}
	local, rest := t[:at], t[at+2:]
	if i := strings.LastIndex(rest, "/"); i >= 0 && isLanguage(rest[i+1:]) && !strings.HasSuffix(rest[:i], ".") {
		rest, language = rest[:i], rest[i+1:]
	}
	sub := strings.NewReplacer("./", "-", "..", "_")
	local, rest = sub.Replace(local), sub.Replace(rest)
	if local == "" || rest == "" || strings.ContainsAny(local+rest, "/ @") {
		return "", ""
	}
	return strings.ToLower(local + "@" + rest), language
}

// EncodeContactMobile writes a phone number as the free text of an SSR
// CTCM: the digits, with the country code first and no sign before it. It
// refuses a number of fewer than 7 digits or more than 15. The 2 bounds
// are this package's own, and no page was read for them.
func EncodeContactMobile(number string) (string, error) {
	var b strings.Builder
	for _, r := range number {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' || r == ' ' || r == '-' || r == '(' || r == ')' || r == '.':
		default:
			return "", fmt.Errorf("%w: the phone number has %q", ErrContact, r)
		}
	}
	if n := b.Len(); n < 7 || n > 15 {
		return "", fmt.Errorf("%w: a phone number has 7 to 15 digits with its country code, and %q has %d", ErrContact, number, b.Len())
	}
	return b.String(), nil
}

// DecodeContactMobile reads the free text of an SSR CTCM: the digits of
// the number, and the language code when the text has one. A published
// entry has a space in the number, so spaces are passed over.
func DecodeContactMobile(text string) (number, language string) {
	t := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/")))
	if i := strings.LastIndex(t, "/"); i >= 0 && isLanguage(t[i+1:]) {
		t, language = t[:i], t[i+1:]
	}
	var b strings.Builder
	for _, r := range t {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '+':
		default:
			return "", ""
		}
	}
	if b.Len() < 7 || b.Len() > 15 {
		return "", ""
	}
	return b.String(), language
}

// isLanguage says a text has the form of an ISO 639-1 code: 2 letters.
// The codes are not checked against the standard's list, because a
// published entry carries one that is not on it.
func isLanguage(s string) bool {
	if len(s) != 2 {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// PassengerContact is how an airline reaches 1 passenger about a change
// to a flight.
type PassengerContact struct {
	// PaxRef is the passenger. Shared says the contact is the booking's
	// and not the passenger's own: the request named no passenger.
	PaxRef int  `json:"pax_ref"`
	Shared bool `json:"shared,omitempty"`
	// Email is the address in lower case, and Mobile the digits of the
	// number with its country code. Each is empty when the record has
	// none.
	Email  string `json:"email,omitempty"`
	Mobile string `json:"mobile,omitempty"`
	// Language is the ISO 639-1 code that the contact carries, in upper
	// case, or empty.
	Language string `json:"language,omitempty"`
	// Refused says the record has an SSR CTCR and no contact: the
	// passenger refused to give one.
	Refused bool `json:"refused,omitempty"`
}

// Reachable says the passenger has an address or a number.
func (c PassengerContact) Reachable() bool { return c.Email != "" || c.Mobile != "" }

// ContactFor is the contact of 1 passenger of the record: the requests
// that name the passenger, and for what those do not give, the requests
// that name nobody. A request that names nobody is the booking's, and each
// passenger of the booking is reached by it.
//
// A request whose text does not read as a contact gives none: the element
// stays on the record as it came.
func (p *PNR) ContactFor(paxRef int) PassengerContact {
	out := PassengerContact{PaxRef: paxRef}
	own, shared := PassengerContact{}, PassengerContact{}
	for _, s := range p.SSRs {
		if !IsContactSSR(s.Code) || (s.PaxRef != 0 && s.PaxRef != paxRef) {
			continue
		}
		c := &own
		if s.PaxRef == 0 {
			c = &shared
		}
		switch strings.ToUpper(s.Code) {
		case SSRContactEmail:
			// The first request that reads as an address is the address.
			if a, lang := DecodeContactEmail(s.Text); c.Email == "" {
				c.Email = a
				if c.Language == "" {
					c.Language = lang
				}
			}
		case SSRContactMobile:
			if n, lang := DecodeContactMobile(s.Text); c.Mobile == "" {
				c.Mobile = n
				if c.Language == "" {
					c.Language = lang
				}
			}
		case SSRContactRefused:
			c.Refused = true
		}
	}
	switch {
	case own.Reachable():
		out.Email, out.Mobile, out.Language = own.Email, own.Mobile, own.Language
	case own.Refused:
		// The passenger's own refusal stands over the booking's contact.
		out.Refused = true
	case shared.Reachable():
		out.Email, out.Mobile, out.Language, out.Shared = shared.Email, shared.Mobile, shared.Language, true
	case shared.Refused:
		out.Refused, out.Shared = true, true
	}
	return out
}

// ContactSSR makes the service request for a contact: an SSR CTCE for an
// e-mail address, an SSR CTCM for a phone number, or an SSR CTCR for a
// refusal, where value is the reason and may be empty. language is an ISO
// 639-1 code or empty. paxRef names the passenger, and 0 is the booking.
// carrier is the airline that the request is for, and AnyCarrier is every
// carrier of the itinerary.
func ContactSSR(code, carrier string, paxRef int, value, language string) (SSR, error) {
	code = strings.ToUpper(code)
	s := SSR{Code: code, Carrier: strings.ToUpper(carrier), Status: "HK", Count: 1, PaxRef: paxRef, Sensitive: ContactSensitive(code)}
	var err error
	switch code {
	case SSRContactEmail:
		s.Text, err = EncodeContactEmail(value)
	case SSRContactMobile:
		s.Text, err = EncodeContactMobile(value)
	case SSRContactRefused:
		s.Text = strings.ToUpper(strings.TrimSpace(value))
		if s.Text == "" {
			s.Text = "REFUSED"
		}
		return s, nil
	default:
		return SSR{}, fmt.Errorf("%w: %q is not a contact request", ErrContact, code)
	}
	if err != nil {
		return SSR{}, err
	}
	if language = strings.ToUpper(strings.TrimSpace(language)); language != "" {
		if !isLanguage(language) {
			return SSR{}, fmt.Errorf("%w: %q is not a language code of 2 letters", ErrContact, language)
		}
		s.Text += "/" + language
	}
	return s, nil
}
