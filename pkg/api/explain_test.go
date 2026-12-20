package api

import (
	"strings"
	"testing"
)

// An availability message must be explained as availability. Explaining it with
// the reservation grammar produced a wall of "unrecognised element" warnings
// for a message that was in fact understood and applied.
func TestExplainAvailability(t *testing.T) {
	raw := []byte("QU LONRM1J\r\n.DFWRMAA 290315\r\n" +
		"AVS\r\nAA0050/28SEP/DFWLHR\r\nF/O2 J/O5 Y/O3 M/O5 Z/C\r\n")

	e := Explain(raw)
	if !strings.Contains(e.Format, "AVS") {
		t.Errorf("format = %q, want an AVS format", e.Format)
	}
	if !strings.Contains(e.Summary, "5 entries") {
		t.Errorf("summary = %q, want the entry count", e.Summary)
	}
	for _, d := range e.Diagnostics {
		if d.Layer == "airimp" {
			t.Errorf("availability must not be run through the reservation grammar: %+v", d)
		}
		if d.Severity == "warn" && d.Code == "unrecognised_element" {
			t.Errorf("unexpected unrecognised element: %+v", d)
		}
	}
	if len(e.Parts) != 1 {
		t.Fatalf("parts = %d, want one per segment", len(e.Parts))
	}
	if !strings.Contains(e.Parts[0].Wire, "AA0050") {
		t.Errorf("part does not name the flight: %q", e.Parts[0].Wire)
	}
	if n := len(e.Parts[0].Fields); n != 5 {
		t.Errorf("fields = %d, want one per class", n)
	}
	// The envelope is still Type B and must still be shown.
	var sawOrigin bool
	for _, f := range e.Envelope {
		if f.Name == "Origin" && f.Value == "DFWRMAA" {
			sawOrigin = true
		}
	}
	if !sawOrigin {
		t.Errorf("the Type B envelope should still be explained: %+v", e.Envelope)
	}
}

// A booking must still be explained with the reservation grammar.
func TestExplainBookingIsUnaffected(t *testing.T) {
	raw := []byte("QU LHRRMBA\r\n.LONRM1J 121430\r\nSS\r\nBA0175Y15JUNLHRJFKNN1\r\n1SMITH/JOHNMR\r\n")
	e := Explain(raw)
	if !strings.Contains(e.Summary, "AIRIMP") {
		t.Errorf("summary = %q", e.Summary)
	}
	if len(e.Parts) != 2 {
		t.Errorf("parts = %d, want segment and name", len(e.Parts))
	}
}

// env is a Type B envelope for a body, as a link delivers it.
func env(body string) []byte {
	return []byte("QU LHRRMBA\r\n.LONRM1J 121430\r\n" + strings.ReplaceAll(body, "\n", "\r\n") + "\r\n")
}

// Every Type B family that the gateway decodes is explained by its own
// grammar. The console explained all but availability with the
// reservation grammar: a movement message or a baggage message that the
// systems had applied read "AIRIMP unknown", with a warning for each of
// its lines. The bodies here are the published examples that each codec
// is tested against.
func TestExplainEachTypeBFamilyByItsOwnGrammar(t *testing.T) {
	field := func(e *Explained, name string) string {
		for _, p := range e.Parts {
			for _, f := range p.Fields {
				if f.Name == name {
					return f.Value
				}
			}
		}
		return ""
	}
	for _, c := range []struct {
		name, body    string
		format        string   // the family the format names
		summary       []string // what the summary says
		fields        map[string]string
		unrecognised  int
		keepsEveryRow bool
	}{
		{name: "movement, OAG's departure example",
			body:    "MVT\nSD200/21.PMDFG.CDG\nAD1100/1115 EA1500 FRA\nDL72/0015\nPX112\nSI DEICING",
			format:  "MVT",
			summary: []string{"SD200", "CDG", "departure"},
			fields:  map[string]string{"Flight": "SD200", "Registration": "PMDFG", "Off blocks": "1100", "Airborne": "1115", "Estimated arrival": "1500 FRA", "Delay": "code 72 for 0015", "Passengers": "112", "Supplementary information": "DEICING"}},
		{name: "movement, the arrival",
			body:    "MVT\nSD200/22.PMDFG.FRA\nAA1515/1520\nFLD22",
			format:  "MVT",
			summary: []string{"SD200", "FRA", "arrival"},
			fields:  map[string]string{"Touchdown": "1515", "On blocks": "1520"}},
		{name: "baggage, the minimum source message",
			body:    "BSM\n.V/1TZRH\n.F/SR101/18APR/JFK/F\n.N/0085123456003\nENDBSM",
			format:  "BSM",
			summary: []string{"BSM", "SR101", "3 bags"},
			fields:  map[string]string{"Outbound flight": "SR101", "Date": "18APR", "To": "JFK", "First tag": "0085123456", "Tags": "3"}},
		{name: "name list",
			body:    "PNL\nTP1234/16JUL LIS PART1\n-OPO03Y\n1ALMEIDA/RUIMR .L/A1B2C3\n2COSTA/ANAMRS/TIAGOMSTR .R/CHLD HK1\n-FAO02Y\n1BRAGA/LUISAMS .R/WCHR HK1\n1DUARTE/CARLOSMR .L/X9Y8Z7\nENDPNL",
			format:  "PNL",
			summary: []string{"PNL", "TP1234", "16JUL", "LIS", "5 passengers"},
			fields:  map[string]string{"Destination": "OPO", "Class": "Y", "Passengers": "3"}},
		{name: "load message",
			body:    "LDM\nBA0117/16.GBZHA.Y180.2/6\n-JFK.150/0/0.T2850.1/1200.2/1650.PAX/150.PAD/0\nSI NIL",
			format:  "LDM",
			summary: []string{"LDM", "BA0117"}},
		{name: "datalink, OAG's out report",
			body:    "DEP\nFI JA401/AN CC-AWE/DA SPJC/DS SCEL/OT 0030/FB /BF\nDT DDL LIM 010030 M17A",
			format:  "ACARS",
			summary: []string{"JA401", "CC-AWE", "SPJC", "SCEL"},
			fields:  map[string]string{"Out": "0030", "Registration": "CC-AWE"}},
		{name: "tracing, a bag that did not arrive",
			body:    "AHL CLTAA09324\n.V/CLTAA\n.NM/BURNS\n.TN/0380022564001\n.CT/BK22\n.RT/PBI/CLT\n.FD/AA3004/26NOV\n.TX/PAX ARRIVED WITHOUT BAG SHORT SHIPPED EX PBI\nENDAHL",
			format:  "AHL",
			summary: []string{"AHL", "CLTAA09324", "did not arrive", "CLT"},
			fields:  map[string]string{"Reference": "CLTAA09324", "Surname": "BURNS", "First tag": "0380022564", "Routing": "PBI CLT", "Flight": "AA3004"}},
		{name: "schedule, a cancellation",
			body:    "ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK",
			format:  "ASM",
			summary: []string{"ASM", "CNL", "BA0117"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := Explain(env(c.body))
			if !strings.Contains(e.Format, c.format) || strings.Contains(e.Format, "AIRIMP") {
				t.Errorf("format = %q, want the %s family", e.Format, c.format)
			}
			for _, want := range c.summary {
				if !strings.Contains(e.Summary, want) {
					t.Errorf("summary = %q, want it to say %q", e.Summary, want)
				}
			}
			for _, d := range e.Diagnostics {
				if d.Layer == "airimp" {
					t.Errorf("run through the reservation grammar: %+v", d)
				}
			}
			for name, want := range c.fields {
				if got := field(e, name); got != want {
					t.Errorf("field %q = %q, want %q", name, got, want)
				}
			}
			for _, p := range e.Parts {
				if p.Unrecognised {
					t.Errorf("a part that the codec read is marked unrecognised: %+v", p)
				}
			}
			if len(e.Parts) == 0 {
				t.Error("no parts")
			}
			// The envelope is still Type B.
			if len(e.Envelope) == 0 || e.Envelope[2].Value != "LONRM1J" {
				t.Errorf("the envelope: %+v", e.Envelope)
			}
		})
	}
}

// A message of a family that its codec cannot read is still shown, with
// the codec's own complaint and each line as it came: it is the message
// an operator most needs to see. A line that a codec could not place is
// shown as such.
func TestExplainKeepsWhatACodecCannotRead(t *testing.T) {
	e := Explain(env("MVT\nnot a movement line"))
	if !strings.Contains(e.Format, "MVT") || !strings.Contains(e.Summary, "unreadable") {
		t.Errorf("an unreadable movement: format %q, summary %q", e.Format, e.Summary)
	}
	if len(e.Diagnostics) == 0 || e.Diagnostics[len(e.Diagnostics)-1].Layer != "mvt" {
		t.Errorf("no complaint from the movement codec: %+v", e.Diagnostics)
	}
	if len(e.Parts) != 2 || e.Parts[1].Wire != "not a movement line" {
		t.Errorf("the lines are not kept: %+v", e.Parts)
	}

	e = Explain(env("MVT\nSD200/21.PMDFG.CDG\nAD1100/1115\nZZ99 SOMETHING NEW"))
	var odd []Part
	for _, p := range e.Parts {
		if p.Unrecognised {
			odd = append(odd, p)
		}
	}
	if len(odd) != 1 || odd[0].Wire != "ZZ99 SOMETHING NEW" {
		t.Errorf("the line that the codec could not place: %+v, of %+v", odd, e.Parts)
	}
}
