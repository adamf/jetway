package dcs

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// sec2 parsers 12. dcs.ParsePSM adds each line that it does not know to
// the text of the last service of the passenger above it
// (messages.go: cur.Services[n-1].Text = strings.TrimSpace(... + " " + t),
// 2 places). Each such line makes the whole text again: the work and the
// allocation are the square of the number of lines, as in mvt.Parse
// (proof 11). The gateway calls it on each Type B message whose text
// begins with PSM.
func TestSec2Parsers12PSMServiceTextIsQuadratic(t *testing.T) {
	var last time.Duration
	var lastSize int
	for _, lines := range []int{10000, 20000, 40000} {
		text := "PSM\nBA0117/16DEC LHR PART1\n-JFK 1PAX/1SSR\nY CLASS 1PAX/1SSR\n1SMITH/JOHN 12A\n WCHR NEEDS HELP\n" +
			strings.Repeat("X\n", lines) + "ENDPSM"
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		m, err := ParsePSM(text)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("PSM of %6d bytes, %5d lines: %8s, %6.0f MiB allocated, the service text is %d bytes",
			len(text), lines, took.Round(time.Millisecond), float64(after.TotalAlloc-before.TotalAlloc)/(1<<20),
			len(m.Groups[0].Passengers[0].Services[0].Text))
		last, lastSize = took, len(text)
	}
	scale := float64(4<<20) / float64(lastSize)
	t.Logf("a message of 4 MiB is %.0f times the last one: about %s by the square", scale, time.Duration(float64(last)*scale*scale).Round(time.Minute))
	if last > 500*time.Millisecond {
		t.Fatalf("a service message of %d bytes took %s to parse; the time is the square of the size", lastSize, last.Round(time.Millisecond))
	}
}
