package node

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/store"
)

// startedAndClosed builds a node, starts it, and closes it. It gives weak
// pointers to the node and to its gateway, and the hooks that the registry
// of the process held while the node ran.
func startedAndClosed(t *testing.T) (weak.Pointer[Node], weak.Pointer[gateway.Gateway], int) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := leasedConfig("host-a")
	cfg.Lease.Enabled = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := Build(ctx, cfg, log, Options{Store: store.NewMem(), LocatorSecret: []byte("s"), SkipConsole: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	running := metrics.Default.Hooks()
	n.Close()
	return weak.Make(n), weak.Make(n.Gateway), running
}

// A node that is closed leaves the registry of the process with the hooks
// that it had before, and the process lets go of the node. 5 nodes are
// built, started and closed. While a node runs the registry has 2 hooks of
// it: the availability cache, and the retry queue with the spool. After the
// 5 the registry has the hooks that it had at the start, and the weak
// pointers to the 5 nodes and to their gateways are nil after some
// collections.
//
// Before, Close took no hook out. The registry is a variable of the
// package, so a process that closed a node kept the node, its gateway, its
// availability cache and its store for as long as it ran.
func TestANodeThatIsClosedLeavesNoHookAndIsLetGo(t *testing.T) {
	before := metrics.Default.Hooks()
	var nodes []weak.Pointer[Node]
	var gateways []weak.Pointer[gateway.Gateway]
	for i := 0; i < 5; i++ {
		n, g, running := startedAndClosed(t)
		if running != before+2 {
			t.Fatalf("node %d: the registry holds %d hooks while the node runs, want the %d of before and 2 of the node", i, running, before)
		}
		nodes, gateways = append(nodes, n), append(gateways, g)
	}
	if got := metrics.Default.Hooks(); got != before {
		t.Errorf("after 5 nodes are closed the registry holds %d hooks, want the %d of before", got, before)
	}
	// The goroutines of a node end when its context ends, and they hold
	// the node until then.
	held := 0
	for wait := time.Now().Add(10 * time.Second); time.Now().Before(wait); time.Sleep(50 * time.Millisecond) {
		runtime.GC()
		held = 0
		for i := range nodes {
			if nodes[i].Value() != nil || gateways[i].Value() != nil {
				held++
			}
		}
		if held == 0 {
			break
		}
	}
	if held != 0 {
		t.Errorf("the process still holds %d of 5 nodes that are closed, or their gateways", held)
	}
	// A page of the registry after the nodes are gone calls no hook of
	// them: a hook of a closed node reads a store that is closed.
	_ = metrics.Default.String()
}
