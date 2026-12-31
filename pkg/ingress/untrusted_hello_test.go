package ingress

import (
	"context"
	"io"
	"log/slog"
	"net"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
)

// sec2 parsers 5. A stranger with no token opens a connection to a
// listener that identifies by hello and requires a token (the form of the
// public switch ports of wholesky), and sends 4 bytes: the length header
// of a frame of 4 MiB. transport.LengthPrefix.ReadFrame makes the buffer
// of that size before the body comes, and readHello holds it for the 10 s
// of the hello's deadline. The hello is JSON of about 100 bytes, and its
// frame has the bound of a message: 4 MiB.
//
// The test opens 32 connections 2 times and reads the heap of the process.
// The listener takes 4096 connections at a time.
func TestSec2Parsers5FourBytesBeforeTheHelloAllocate4MiB(t *testing.T) {
	tcp, err := NewTCP(config.Ingress{
		Name: "link-net", Type: "tcp", Addr: "127.0.0.1:0",
		Framing:      config.Framing{Kind: "length_prefix", HeaderBytes: 4},
		Identify:     config.Identify{ByHello: true},
		RequireToken: true, IdleTimeout: 30 * time.Minute,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := tcp.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handled := 0
	go tcp.Start(ctx, func(context.Context, Message) (Receipt, error) { handled++; return Receipt{}, nil }) //nolint:errcheck
	defer tcp.Close()

	const conns = 32
	wave := func() []net.Conn {
		var out []net.Conn
		for i := 0; i < conns; i++ {
			c, err := net.Dial("tcp", tcp.Addr())
			if err != nil {
				t.Fatal(err)
			}
			// 0x00400000 = 4 MiB, the default bound of a frame. No body follows.
			if _, err := c.Write([]byte{0x00, 0x40, 0x00, 0x00}); err != nil {
				t.Fatal(err)
			}
			out = append(out, c)
		}
		time.Sleep(500 * time.Millisecond)
		return out
	}
	rss := func() float64 {
		var ru syscall.Rusage
		syscall.Getrusage(syscall.RUSAGE_SELF, &ru) //nolint:errcheck
		if runtime.GOOS == "darwin" {
			return float64(ru.Maxrss) / (1 << 20)
		}
		return float64(ru.Maxrss) / (1 << 10)
	}
	var m0, m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	rss0 := rss()

	first := wave()
	runtime.ReadMemStats(&m1)
	for _, c := range first {
		c.Close()
	}
	time.Sleep(300 * time.Millisecond)
	runtime.GC()
	second := wave()
	runtime.ReadMemStats(&m2)
	rss2 := rss()
	for _, c := range second {
		c.Close()
	}

	grew := float64(m1.HeapAlloc-m0.HeapAlloc) / (1 << 20)
	t.Logf("%d connections, %d bytes sent in all, no hello, no token, %d messages handled", conns, 4*conns, handled)
	t.Logf("heap in use: %.1f MiB before, %.1f MiB with the first %d connections open (+%.0f MiB), %.1f MiB with the second %d",
		float64(m0.HeapAlloc)/(1<<20), float64(m1.HeapAlloc)/(1<<20), conns, grew, float64(m2.HeapAlloc)/(1<<20), conns)
	t.Logf("most memory of the process: %.0f MiB before, %.0f MiB after the second wave", rss0, rss2)
	if grew > 16 {
		t.Fatalf("%d bytes from a stranger made the listener allocate %.0f MiB: %.1f MiB for each connection, for 10 s, and the listener takes 4096 connections",
			4*conns, grew, grew/conns)
	}
}
