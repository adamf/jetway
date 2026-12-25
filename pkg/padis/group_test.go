package padis

import (
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/pnr"
)

// A group booking with no individual names goes to a government as the
// group's name with the qualifier G, as the TIF segment of the open
// source GTAS parser reads it: TIF+SEETHE WORLD:G. The record of the
// group SKI TOUR holds 12 seats on the flight and names nobody. It is
// pushed, and read back as a group of that name with the 12 seats of its
// flight. A record with no traveller and no group is still left out.
func TestAGroupWithNoNamesInPNRGOV(t *testing.T) {
	p := guidePush()
	seg := p.Records[0].PNR.Segments[0]
	seg.Seats = 12
	p.Records = append(p.Records,
		GovRecord{PNR: &pnr.PNR{RecordLocator: "GROUP1", Group: &pnr.Group{Name: "SKI TOUR", Size: 12}, Segments: []pnr.Segment{seg}}},
		GovRecord{PNR: &pnr.PNR{RecordLocator: "EMPTY1", Segments: []pnr.Segment{seg}}},
	)
	// A group that has names goes with its names, and not as a group with
	// none.
	named := *p.Records[0].PNR
	named.Group = &pnr.Group{Name: "CHOIR", Size: 12}
	if segs := govRecordSegments(GovRecord{PNR: &named}, p, BuildOptions{}); len(segs) == 0 {
		t.Error("a group with names is not pushed")
	} else {
		for _, s := range segs {
			if s.Tag == "TIF" && s.Get(0, 1) == "G" {
				t.Errorf("a group with names is pushed as a group with none: %+v", s)
			}
		}
	}
	ic, err := BuildPNRGOV(p, BuildOptions{Sender: edifact.Party{ID: "1A"}, Recipient: edifact.Party{ID: "KRC"}, ControlRef: "1"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true, Charset: edifact.CharsetUNOA})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "TIF+SKI TOUR:G'") || !strings.Contains(text, "EQN+2'") || strings.Contains(text, "EMPTY1") {
		t.Fatalf("the push:\n%s", text)
	}
	back, err := edifact.Parse(out, edifact.ParseOptions{Strict: true})
	if err != nil || back.HasErrors() {
		t.Fatalf("reparse: %v %+v", err, back.Diagnostics)
	}
	got, err := ParsePNRGOV(back.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 2 {
		t.Fatalf("%d records were read back, want 2", len(got.Records))
	}
	first, group := got.Records[0].PNR, got.Records[1].PNR
	if first.Group != nil || len(first.Passengers) != 2 {
		t.Errorf("the record of 2 passengers is read as the group %+v with %d passengers", first.Group, len(first.Passengers))
	}
	if group.RecordLocator != "GROUP1" || group.Group == nil || group.Group.Name != "SKI TOUR" || group.Group.Size != 12 || len(group.Passengers) != 0 || group.Unnamed() != 12 {
		t.Errorf("the group record is read back as %+v with %d passengers", group.Group, len(group.Passengers))
	}
}
