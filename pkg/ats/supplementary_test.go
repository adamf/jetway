package ats

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The examples of item 19 in EUROCONTROL's IFPS Users Manual, items 105
// and 106.
const ifpsItem19 = "E/0430 P/89 R/UV S/PDM J/LFU D/4 160 C ORANGE A/WHITE WITH GREEN TAIL N/EXTRA POLAR SURVIVAL EQUIPMENT CARRIED C/WILKINSON"

func TestItem19AsTheManualGivesIt(t *testing.T) {
	want := []Item{{"E", "0430"}, {"P", "89"}, {"R", "UV"}, {"S", "PDM"}, {"J", "LFU"}, {"D", "4 160 C ORANGE"},
		{"A", "WHITE WITH GREEN TAIL"}, {"N", "EXTRA POLAR SURVIVAL EQUIPMENT CARRIED"}, {"C", "WILKINSON"}}
	if got := parseSupplementary(ifpsItem19); !reflect.DeepEqual(got, want) {
		t.Errorf("item 19 %v, want %v", got, want)
	}
	// The manual's modification of an endurance, verbatim: field 22 with
	// the whole of item 19.
	m, err := Parse("(CHG-ABC123-LFPG1200-EGLL-DOF/210302-19/E/0330 P/123)")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Item{{"19", "E/0330 P/123"}}; !reflect.DeepEqual(m.Amendments, want) || m.OtherValue("DOF") != "210302" {
		t.Errorf("amendments %v, other %v", m.Amendments, m.Other)
	}
	// The manual's example of an endurance: 2 hours 46 minutes.
	if got := Endurance(2*time.Hour + 46*time.Minute + 59*time.Second); got != (Item{"E", "0246"}) {
		t.Errorf("endurance %v, want E/0246", got)
	}
	if got := Endurance(13*time.Hour + 5*time.Minute); got != (Item{"E", "1305"}) {
		t.Errorf("endurance %v, want E/1305", got)
	}
}

// A filed flight plan with item 19 after item 18, and the alternates of
// item 16 as the manual's item 77 has them: "-EDDM0100 EDDF EDDT".
func TestAFlightPlanWithItem19(t *testing.T) {
	fpl := &Message{Type: TypeFPL, AircraftID: "DLH123", Rules: "I", FlightType: "S", AircraftType: "A320", Wake: "M",
		Equipment: "SDE2E3FGHIRWXY/LB1", Departure: "EDDH", EOBT: "0900", Route: "N0450F350 DCT",
		Destination: "EDDM", EET: "0100", Alternates: []string{"EDDF", "EDDT"},
		Other:         []Item{{"DOF", "270124"}, {"REG", "DAIZA"}},
		Supplementary: []Item{Endurance(3*time.Hour + 15*time.Minute), {"P", "150"}}}
	text, err := Build(fpl)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-EDDM0100 EDDF EDDT\n-DOF/270124 REG/DAIZA\n-E/0315 P/150)"; !strings.HasSuffix(text, want) {
		t.Fatalf("the message is\n%s\nand does not end %q", text, want)
	}
	back, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Other, fpl.Other) || !reflect.DeepEqual(back.Supplementary, fpl.Supplementary) || !reflect.DeepEqual(back.Alternates, fpl.Alternates) {
		t.Errorf("read back: other %v, item 19 %v, alternates %v", back.Other, back.Supplementary, back.Alternates)
	}
	if back.SupplementaryValue("E") != "0315" || back.SupplementaryValue("P") != "150" || back.SupplementaryValue("C") != "" {
		t.Errorf("item 19 by indicator: %v", back.Supplementary)
	}
	// An item 19 of 1 element.
	fpl.Supplementary = []Item{Endurance(3*time.Hour + 15*time.Minute)}
	if text, _ = Build(fpl); !strings.HasSuffix(text, "-DOF/270124 REG/DAIZA\n-E/0315)") {
		t.Errorf("with the endurance alone the message ends %q", text[len(text)-30:])
	}
	// A hyphen in an element of item 19 divides it into 2 fields, as a
	// hyphen in a remark does. Both are of item 19, and a space joins them.
	back, err = Parse("(FPL-DLH123-IS\n-A320/M-S/C\n-EDDH0900\n-N0450F350 DCT\n-EDDM0100\n-REG/DAIZA\n-E/0430 A/BLUE-WHITE C/DENKE)")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Item{{"E", "0430"}, {"A", "BLUE WHITE"}, {"C", "DENKE"}}; !reflect.DeepEqual(back.Supplementary, want) || back.OtherValue("REG") != "DAIZA" {
		t.Errorf("item 19 %v, want %v", back.Supplementary, want)
	}
	// A plan with no item 19 is written as it was.
	fpl.Supplementary = nil
	if text, _ = Build(fpl); !strings.HasSuffix(text, "-DOF/270124 REG/DAIZA)") {
		t.Errorf("with no item 19 the message ends %q", text[len(text)-30:])
	}
	if back, _ = Parse(text); back.Supplementary != nil || back.OtherValue("REG") != "DAIZA" {
		t.Errorf("read back with no item 19: other %v, item 19 %v", back.Other, back.Supplementary)
	}
	// An endurance that follows the last element of item 18 with a space,
	// as the manual's form of the SPL has it.
	back, err = Parse("(FPL-DLH123-IS\n-A320/M-S/C\n-EDDH0900\n-N0450F350 DCT\n-EDDM0100 EDDF\n-REG/DAIZA RMK/CHARTER E/0640 P/9 R/V)")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Item{{"E", "0640"}, {"P", "9"}, {"R", "V"}}; !reflect.DeepEqual(back.Supplementary, want) || back.OtherValue("RMK") != "CHARTER" {
		t.Errorf("item 19 %v, remark %q", back.Supplementary, back.OtherValue("RMK"))
	}
	// A remark with a stroke after 1 letter is a remark: nothing but an
	// endurance of 4 figures begins item 19 inside item 18.
	back, err = Parse("(FPL-DLH123-IS\n-A320/M-S/C\n-EDDH0900\n-N0450F350 DCT\n-EDDM0100\n-RMK/TCAS A/C EQUIPPED E/TBN)")
	if err != nil {
		t.Fatal(err)
	}
	if back.Supplementary != nil || back.OtherValue("RMK") != "TCAS A/C EQUIPPED E/TBN" {
		t.Errorf("a remark was read as item 19: %v, remark %q", back.Supplementary, back.OtherValue("RMK"))
	}
}

// The supplementary flight plan: fields 7, 13, 16 and 18, and item 19.
func TestTheSupplementaryFlightPlan(t *testing.T) {
	spl := &Message{Type: TypeSPL, AircraftID: "SAW502A", SSR: "A1234", Departure: "EDDW", EOBT: "0920",
		Destination: "EKCH", EET: "0400", Alternates: []string{"EKVB"},
		Other:         []Item{{"REG", "GBZTA"}, {"RMK", "CHARTER"}},
		Supplementary: []Item{{"E", "0640"}, {"P", "9"}, {"R", "V"}, {"J", "L"}, {"A", "BLUE"}, {"C", "DENKE"}}}
	text, err := Build(spl)
	if err != nil {
		t.Fatal(err)
	}
	if want := "(SPL-SAW502A/A1234-EDDW0920-EKCH0400 EKVB\n-REG/GBZTA RMK/CHARTER\n-E/0640 P/9 R/V J/L A/BLUE C/DENKE)"; text != want {
		t.Fatalf("the message is\n%s\nwant\n%s", text, want)
	}
	if !Looks(text) {
		t.Error("an SPL does not look like an ATS message")
	}
	back, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, spl) {
		t.Errorf("read back %+v, want %+v", back, spl)
	}
	// The form of the manual: item 19 after item 18 with a space.
	back, err = Parse("(SPL-SAW502A-EDDW0920-EKCH0400 EKVB-REG/GBZTA RMK/CHARTER E/0640 P/9)")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Item{{"E", "0640"}, {"P", "9"}}; !reflect.DeepEqual(back.Supplementary, want) || back.OtherValue("RMK") != "CHARTER" || back.Destination != "EKCH" {
		t.Errorf("item 19 %v, remark %q, destination %q", back.Supplementary, back.OtherValue("RMK"), back.Destination)
	}
	for name, m := range map[string]*Message{
		"no item 19":     {Type: TypeSPL, AircraftID: "SAW502A", Departure: "EDDW", Destination: "EKCH"},
		"no departure":   {Type: TypeSPL, AircraftID: "SAW502A", Destination: "EKCH", Supplementary: []Item{{"E", "0640"}}},
		"no destination": {Type: TypeSPL, AircraftID: "SAW502A", Departure: "EDDW", Supplementary: []Item{{"E", "0640"}}},
	} {
		if _, err := Build(m); err == nil {
			t.Errorf("an SPL with %s was built", name)
		}
	}
	if _, err := Parse("(SPL-SAW502A-EDDW0920)"); err == nil {
		t.Error("an SPL with no destination was read")
	}
}
