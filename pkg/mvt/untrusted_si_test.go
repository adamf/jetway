package mvt

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// sec2 parsers 11. mvt.Parse takes each line that begins with SI and adds
// it to the text that it has (applyLine: m.SI += "\n" + text). Each such
// line makes the whole text again, so the work and the allocation are the
// square of the number of lines. The gateway calls mvt.Parse on each Type
// B message whose text begins with MVT, MVA or DIV, on the goroutine that
// reads the link. A frame may be 4 MiB.
//
// The test parses 3 messages, each 2 times the size of the one before.
func TestSec2Parsers11MVTSupplementaryLinesAreQuadratic(t *testing.T) {
	var last time.Duration
	var lastSize int
	for _, lines := range []int{20000, 40000, 80000} {
		text := "MVT\nBA117/26.GBZHA.LHR\nAD1207/1220 EA1500 JFK\n" + strings.Repeat("SI A\n", lines)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		m, err := Parse(text)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("MVT of %7d bytes, %6d SI lines: %8s, %6.0f MiB allocated, SI is %d bytes",
			len(text), lines, took.Round(time.Millisecond), float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), len(m.SI))
		last, lastSize = took, len(text)
	}
	// At 4 MiB the same ratio gives (4 MiB / size)^2 times the last time.
	scale := float64(4<<20) / float64(lastSize)
	t.Logf("a message of 4 MiB is %.1f times the last one: about %s by the square", scale, time.Duration(float64(last)*scale*scale).Round(time.Second))
	if last > 500*time.Millisecond {
		t.Fatalf("a movement message of %d bytes took %s to parse; the time is the square of the size", lastSize, last.Round(time.Millisecond))
	}
}
