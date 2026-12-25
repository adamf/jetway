package padis

import (
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
)

// A passenger's frequent flyer numbers go to a government in FTI, with
// the airline and the number apart. A number that a record keeps with no
// colon, UA123456789, is read as the airline UA and the number
// 123456789. Before this version it went as 1 component.
func TestPNRGOVHasEachFrequentFlyerNumber(t *testing.T) {
	p := guidePush()
	p.Records[0].PNR.Passengers[0].FrequentFlyer = []string{"UA123456789", "BA:12345678", "?"}
	ic, err := BuildPNRGOV(p, BuildOptions{Sender: edifact.Party{ID: "1A"}, Recipient: edifact.Party{ID: "KRC"}, ControlRef: "1"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true, Charset: edifact.CharsetUNOA})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "FTI+UA:123456789'") || !strings.Contains(text, "FTI+BA:12345678'") || strings.Count(text, "FTI+") != 2 {
		t.Errorf("the push has the numbers as:\n%s", text)
	}
	back, err := edifact.Parse(out, edifact.ParseOptions{Strict: true})
	if err != nil || back.HasErrors() {
		t.Fatalf("reparse: %v %+v", err, back.Diagnostics)
	}
	got, err := ParsePNRGOV(back.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if ff := got.Records[0].PNR.Passengers[0].FrequentFlyers(); len(ff) != 2 || ff[0].Carrier != "UA" || ff[0].Number != "123456789" || ff[1].String() != "BA:12345678" {
		t.Errorf("the numbers are read back as %+v", ff)
	}
}
