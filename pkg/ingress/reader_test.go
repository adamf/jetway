package ingress

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/matip"
	"github.com/adamf/jetway/pkg/transport"
)

// longTimeout sets the outboxes of a test to 8 frames and a send timeout
// of 1 minute. A reader that waits 1 time for room in an outbox then
// waits longer than the test allows.
func longTimeout(t *testing.T) {
	t.Helper()
	oldDepth, oldTimeout := transport.OutboxDepth, transport.SendTimeout
	transport.OutboxDepth, transport.SendTimeout = 8, time.Minute
	t.Cleanup(func() { transport.OutboxDepth, transport.SendTimeout = oldDepth, oldTimeout })
}

// A partner sends 200 frames to a TCP listener and reads nothing. The
// handler answers each frame on the link of the partner with 64 KiB, as a
// node with no spool does. The answers fill the socket and then the 8
// places of the outbox. The listener reads all 200 frames: its reader
// does not wait for its writer, and the answers that have no room are
// refused at once. Until v0.1.150 the reader of a listener that is not a
// relay waited the whole send timeout at the first full outbox.
func TestTheReaderOfATCPListenerNeverWaitsForItsWriter(t *testing.T) {
	longTimeout(t)
	tcp, err := NewTCP(config.Ingress{
		Name: "link", Type: "tcp", Addr: "127.0.0.1:0",
		Framing:  config.Framing{Kind: "length_prefix", HeaderBytes: 4},
		Identify: config.Identify{ByCIDR: map[string]string{"127.0.0.0/8": "BA"}},
	}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	tcp.OutboxDepth = 8
	if err := tcp.Listen(); err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	big := make([]byte, 64<<10)
	var read, refused atomic.Int64
	go tcp.Start(ctx, func(ctx context.Context, m Message) (Receipt, error) { //nolint:errcheck
		read.Add(1)
		if err := tcp.Send(ctx, m.Peer, big); errors.Is(err, transport.ErrCongested) {
			refused.Add(1)
		}
		return Receipt{}, nil
	})
	waitListening(t, tcp.Addr())

	conn, err := net.Dial("tcp", tcp.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	f, _ := FramerFor(config.Framing{Kind: "length_prefix", HeaderBytes: 4})
	for i := 0; i < 200; i++ {
		if err := f.WriteFrame(conn, []byte("frame")); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	for read.Load() < 200 {
		select {
		case <-ctx.Done():
			t.Fatalf("the listener read %d of 200 frames in 10 seconds while its answers were not read: its reader waited for its writer", read.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if refused.Load() == 0 {
		t.Errorf("no answer was refused, and the partner read none of 200 answers of 64 KiB")
	}
}

// The same for a MATIP listener. The partner opens a session, sends 400
// messages and receives nothing. The handler answers each with 30,000
// bytes on the session of the partner. The listener reads all 400.
func TestTheReaderOfAMATIPListenerNeverWaitsForItsWriter(t *testing.T) {
	longTimeout(t)
	m, err := NewMATIP(config.Ingress{Name: "circuit", Type: "matip", Addr: "127.0.0.1:0", Identify: config.Identify{Peer: "YY"}}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Listen(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	big := bytes.Repeat([]byte("A"), 30000)
	var read, refused atomic.Int64
	go m.Start(ctx, func(ctx context.Context, msg Message) (Receipt, error) { //nolint:errcheck
		read.Add(1)
		if err := m.Send(ctx, msg.Peer, big); errors.Is(err, transport.ErrCongested) {
			refused.Add(1)
		}
		return Receipt{}, nil
	})
	waitListening(t, m.Addr())

	conn, err := net.Dial("tcp", m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sess, err := matip.Dial(conn, matip.Config{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; i < 400; i++ {
			if err := sess.Send([]byte("ZCZC FRAME NNNN")); err != nil {
				return
			}
		}
	}()
	for read.Load() < 400 {
		select {
		case <-ctx.Done():
			t.Fatalf("the listener read %d of 400 messages in 10 seconds while its answers were not read: its reader waited for its writer", read.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if refused.Load() == 0 {
		t.Errorf("no answer was refused, and the partner read none of 400 answers of 30,000 bytes")
	}
}
