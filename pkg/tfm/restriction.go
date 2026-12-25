package tfm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Restriction is one row of the command centre's page of current
// restrictions (https://www.fly.faa.gov/restrictions/). A facility asks
// for a restriction, and another provides it. The text of a restriction
// is what a traffic manager wrote, and most rows have no fixed form.
type Restriction struct {
	// Requesting and Providing are the 2 facilities: ZOA and ZLA.
	Requesting, Providing string
	// Text is the restriction as written: SFO SERFR 10MIT 0045-0700
	// ZOA:ZLA.
	Text string
	// Start and Stop are as written: 12/25/2026 0045.
	Start, Stop string
	// MIT is the miles-in-trail restriction of the row, and nil for a row
	// that is not one.
	MIT *MilesInTrail
}

// MilesInTrail is a miles-in-trail restriction: the miles that the
// providing facility keeps between aircraft of 1 flow when it gives them
// to the requesting facility.
type MilesInTrail struct {
	// Airports is the destinations of the flow. Via is the fix or the
	// route that the flow is on, when the row names one.
	Airports []string
	Via      string
	Miles    int
	// PerAirport says the miles are between aircraft to 1 airport, and
	// not between all aircraft of the row.
	PerAirport bool
	// From and To are the times of the row, each as hhmm.
	From, To string
	// Requesting and Providing are the 2 facilities after the times.
	Requesting, Providing string
}

var (
	mitRe  = regexp.MustCompile(`^(\d{1,3})MIT$`)
	spanRe = regexp.MustCompile(`^(\d{4})-(\d{4})$`)
	pairRe = regexp.MustCompile(`^([A-Z0-9]{2,4}):([A-Z0-9]{2,4})$`)
)

// ParseMIT reads the text of a restriction as a miles-in-trail
// restriction. It says false for a text that is not one.
func ParseMIT(text string) (*MilesInTrail, bool) {
	f := strings.Fields(text)
	at := -1
	for i, w := range f {
		if mitRe.MatchString(w) {
			at = i
			break
		}
	}
	if at < 1 || at > 2 {
		return nil, false
	}
	m := &MilesInTrail{Airports: strings.Split(f[0], ",")}
	if at == 2 {
		m.Via = f[1]
	}
	m.Miles, _ = strconv.Atoi(mitRe.FindStringSubmatch(f[at])[1])
	if m.Miles == 0 {
		return nil, false
	}
	rest := f[at+1:]
	if len(rest) >= 2 && rest[0] == "PER" && rest[1] == "ARPT" {
		m.PerAirport, rest = true, rest[2:]
	}
	for _, w := range rest {
		switch {
		case spanRe.MatchString(w):
			s := spanRe.FindStringSubmatch(w)
			m.From, m.To = s[1], s[2]
		case pairRe.MatchString(w):
			p := pairRe.FindStringSubmatch(w)
			m.Requesting, m.Providing = p[1], p[2]
		default:
			return nil, false
		}
	}
	return m, true
}

// String is the restriction as the page has it: SFO SERFR 10MIT 0045-0700
// ZOA:ZLA.
func (m *MilesInTrail) String() string {
	parts := []string{strings.Join(m.Airports, ",")}
	if m.Via != "" {
		parts = append(parts, m.Via)
	}
	parts = append(parts, fmt.Sprintf("%dMIT", m.Miles))
	if m.PerAirport {
		parts = append(parts, "PER", "ARPT")
	}
	if m.From != "" || m.To != "" {
		parts = append(parts, m.From+"-"+m.To)
	}
	if m.Requesting != "" || m.Providing != "" {
		parts = append(parts, m.Requesting+":"+m.Providing)
	}
	return strings.Join(parts, " ")
}

// ParseRestriction reads a row of the page: its 5 cells.
func ParseRestriction(requesting, providing, text, start, stop string) Restriction {
	r := Restriction{Requesting: strings.TrimSpace(requesting), Providing: strings.TrimSpace(providing),
		Text: strings.Join(strings.Fields(text), " "), Start: strings.TrimSpace(start), Stop: strings.TrimSpace(stop)}
	if m, ok := ParseMIT(r.Text); ok {
		r.MIT = m
	}
	return r
}
