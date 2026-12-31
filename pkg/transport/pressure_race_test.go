package transport

import (
	"fmt"
	"sync"
	"testing"
)

// A goroutine reads the pressure of the links while 200 links come up and
// go down. Each link has its label from the moment that LinkPressure can
// see it: the reader never reads a label that an owner writes. Under the
// race detector this test fails for an outbox that is in the list of the
// live outboxes before its label is set. The label that the reader gets
// for the fullest link is a label of this test or of another live link,
// and never a part of one.
func TestThePressureOfALinkThatComesUp(t *testing.T) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if p := LinkPressure(); p.Links < 0 || p.Deepest > p.Size {
				t.Errorf("the pressure is %+v", p)
				return
			}
		}
	}()
	for i := 0; i < 200; i++ {
		o := NewOutboxFor(fmt.Sprintf("P%03d", i), i%2 == 0, 4, func([]byte) error { return nil }, nil)
		if o.Peer != fmt.Sprintf("P%03d", i) || o.NoWait != (i%2 == 0) {
			t.Fatalf("outbox %d has the label %q and NoWait %v", i, o.Peer, o.NoWait)
		}
		if err := o.Send([]byte("x")); err != nil {
			t.Fatalf("outbox %d: %v", i, err)
		}
		o.Close()
	}
	close(stop)
	wg.Wait()
}

// The fullest link has the label that it was made with. A link with 4
// frames sent, whose writer holds the first, has 3 in a queue of 8, and is
// the fullest of this test's links: the pressure names it.
func TestThePressureNamesTheFullestLink(t *testing.T) {
	hold, took := make(chan struct{}), make(chan struct{}, 4)
	o := NewOutboxFor("FULL", false, 8, func([]byte) error { took <- struct{}{}; <-hold; return nil }, nil)
	defer func() { close(hold); o.Close() }()
	for i := 0; i < 4; i++ {
		if err := o.Send([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	// The writer has the first frame, and 3 wait.
	<-took
	p := LinkPressure()
	if p.Peer != "FULL" || p.Deepest != 3 || p.Size != 8 {
		t.Errorf("the pressure is %+v, want the link FULL with 3 of 8", p)
	}
}
