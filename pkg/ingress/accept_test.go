package ingress

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

// A listener goes on after an error of Accept that is not its own close.
// The process can be at its limit of open files for a moment, and the
// error of that moment ended the listener for the life of the process.
// The listener waits 5 ms, then 2 times as long after each error that
// follows, and 1 s at the most.
func TestAListenerGoesOnAfterAnAcceptError(t *testing.T) {
	ctx := context.Background()
	full := &net.OpError{Op: "accept", Net: "tcp", Err: syscall.EMFILE}
	var pause time.Duration
	for i, want := range []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond} {
		start := time.Now()
		if !acceptAgain(ctx, full, &pause) || pause != want {
			t.Fatalf("error %d of accept: go on and a pause of %s; want %s", i+1, pause, want)
		}
		if waited := time.Since(start); waited < want {
			t.Errorf("error %d of accept: the listener waited %s, want %s or more", i+1, waited, want)
		}
	}
	pause = 800 * time.Millisecond
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if acceptAgain(stopped, full, &pause) {
		t.Error("a listener whose context is over goes on")
	}
	// 2 times 800 ms is over the most: the pause is 1 s.
	pause = 800 * time.Millisecond
	if !acceptAgain(ctx, full, &pause) || pause != time.Second {
		t.Errorf("after a pause of 800 ms the pause is %s, want 1 s", pause)
	}
	if pause = 0; acceptAgain(ctx, net.ErrClosed, &pause) || pause != 0 {
		t.Error("a listener that is closed goes on")
	}
	if acceptAgain(ctx, &net.OpError{Op: "accept", Err: net.ErrClosed}, &pause) {
		t.Error("a listener whose socket is closed goes on")
	}
	pause = time.Second
	start := time.Now()
	if !acceptAgain(ctx, errors.New("any other error"), &pause) || pause != time.Second || time.Since(start) < time.Second {
		t.Errorf("the pause is %s after a pause of 1 s, want 1 s", pause)
	}
}
