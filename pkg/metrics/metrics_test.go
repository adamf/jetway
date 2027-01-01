package metrics

import (
	"math"
	"runtime"
	"strings"
	"sync"
	"testing"
	"weak"
)

func TestCounterAndLabels(t *testing.T) {
	r := NewRegistry()
	r.Counter("jetway_messages_total", "messages seen", Labels{"peer": "BA", "direction": "in"})
	r.Counter("jetway_messages_total", "messages seen", Labels{"peer": "BA", "direction": "in"})
	r.Counter("jetway_messages_total", "messages seen", Labels{"peer": "AA", "direction": "in"})

	out := r.String()
	if !strings.Contains(out, `jetway_messages_total{direction="in",peer="BA"} 2`) {
		t.Errorf("BA counter wrong:\n%s", out)
	}
	if !strings.Contains(out, `jetway_messages_total{direction="in",peer="AA"} 1`) {
		t.Errorf("AA counter wrong:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE jetway_messages_total counter") {
		t.Errorf("missing TYPE line:\n%s", out)
	}
	// Labels must render in a stable order or every scrape looks like a change.
	if strings.Count(out, "jetway_messages_total{") != 2 {
		t.Errorf("expected exactly two series:\n%s", out)
	}
}

func TestGaugeRoundTripsFloats(t *testing.T) {
	r := NewRegistry()
	for _, v := range []float64{0, 1, -3.5, 1e9, 0.000001, math.MaxInt32} {
		r.Gauge("g", "help", nil, v)
		if got := fromBits(r.families["g"].get(nil).value.Load()); got != v {
			t.Errorf("gauge %v round-tripped to %v", v, got)
		}
	}
}

func TestHistogramBucketsAreCumulative(t *testing.T) {
	r := NewRegistry()
	for _, v := range []float64{0.0005, 0.003, 0.02, 7} {
		r.Observe("lat", "latency", Labels{"stage": "decode"}, v)
	}
	out := r.String()
	// 0.0005 falls in every bucket from .001 up.
	if !strings.Contains(out, `lat_bucket{le="0.001",stage="decode"} 1`) {
		t.Errorf("first bucket wrong:\n%s", out)
	}
	if !strings.Contains(out, `lat_bucket{le="0.005",stage="decode"} 2`) {
		t.Errorf("cumulative bucket wrong:\n%s", out)
	}
	if !strings.Contains(out, `lat_bucket{le="+Inf",stage="decode"} 4`) {
		t.Errorf("+Inf bucket must equal the total:\n%s", out)
	}
	if !strings.Contains(out, `lat_count{stage="decode"} 4`) {
		t.Errorf("count wrong:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE lat histogram") {
		t.Errorf("missing TYPE line:\n%s", out)
	}
}

func TestLabelValuesAreEscaped(t *testing.T) {
	r := NewRegistry()
	r.Counter("c", "help", Labels{"err": `bad "quote" and \slash`})
	out := r.String()
	if !strings.Contains(out, `err="bad \"quote\" and \\slash"`) {
		t.Errorf("label not escaped:\n%s", out)
	}
}

func TestOnCollect(t *testing.T) {
	r := NewRegistry()
	r.OnCollect(func() { r.Gauge("depth", "queue depth", nil, 42) })
	if !strings.Contains(r.String(), "depth 42") {
		t.Errorf("collector did not run:\n%s", r.String())
	}
}

func TestConcurrentUse(t *testing.T) {
	r := NewRegistry()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				r.Counter("c", "help", Labels{"peer": "BA"})
				r.Observe("h", "help", nil, float64(j)/1000)
				r.Gauge("g", "help", nil, float64(i))
				_ = r.String()
			}
		}(i)
	}
	wg.Wait()
	if !strings.Contains(r.String(), `c{peer="BA"} 5000`) {
		t.Errorf("lost increments under concurrency:\n%s", r.String())
	}
}

// A hook that is taken out is not called at the next collection, and the
// hooks beside it are called as before, in their order. The function that
// takes a hook out can be called 2 times, and the registry then holds the
// hooks that it held before the hook came.
func TestAHookThatIsTakenOutIsNotCalledAgain(t *testing.T) {
	r := NewRegistry()
	var calls []string
	r.OnCollect(func() { calls = append(calls, "first") })
	remove := r.OnCollect(func() { calls = append(calls, "second") })
	r.OnCollect(func() { calls = append(calls, "third") })
	if r.Hooks() != 3 {
		t.Fatalf("the registry holds %d hooks, want 3", r.Hooks())
	}
	_ = r.String()
	if got := strings.Join(calls, " "); got != "first second third" {
		t.Fatalf("a collection called %q, want first second third", got)
	}
	calls = nil
	remove()
	if r.Hooks() != 2 {
		t.Fatalf("after a hook is taken out the registry holds %d hooks, want 2", r.Hooks())
	}
	_ = r.String()
	if got := strings.Join(calls, " "); got != "first third" {
		t.Errorf("the collection after a hook is taken out called %q, want first third", got)
	}
	remove()
	if r.Hooks() != 2 {
		t.Errorf("a second call took another hook out: the registry holds %d, want 2", r.Hooks())
	}
	// The hook of a second registry is not the hook of the first.
	other := NewRegistry()
	otherRemove := other.OnCollect(func() {})
	otherRemove()
	if r.Hooks() != 2 || other.Hooks() != 0 {
		t.Errorf("the registries hold %d and %d hooks, want 2 and 0", r.Hooks(), other.Hooks())
	}
}

// The registry does not hold what a hook can reach after the hook is
// taken out. The hook of this test reads a value of 1 MB. A weak pointer
// to the value is nil after 2 collections, and it is not nil while the
// hook is in the registry.
func TestTheRegistryLetsGoOfWhatAHookThatIsTakenOutHeld(t *testing.T) {
	r := NewRegistry()
	hook, w := hookThatHolds()
	remove := r.OnCollect(hook)
	hook = nil
	runtime.GC()
	runtime.GC()
	if w.Value() == nil {
		t.Fatal("the registry does not hold what its hook reads: the test holds the registry to nothing")
	}
	remove()
	runtime.GC()
	runtime.GC()
	if w.Value() != nil {
		t.Error("the registry still holds what a hook read, after the hook is taken out")
	}
}

// hookThatHolds is a hook that reads a value of 1 MB, and a weak pointer
// to that value. Nothing but the hook holds the value.
func hookThatHolds() (func(), weak.Pointer[[1 << 20]byte]) {
	v := new([1 << 20]byte)
	return func() { _ = v[0] }, weak.Make(v)
}
