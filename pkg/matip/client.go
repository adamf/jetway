package matip

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/transport"
)

// Client keeps a MATIP session up to a listener, redialing with backoff, the
// way an airline host keeps its circuit to a network up. It mirrors the plain
// transport client's contract so an assembly can swap one for the other: Run
// blocks until the context ends, Send fails cleanly while the session is
// down, and cancellation takes an idle session down promptly.
type Client struct {
	Addr   string
	Config Config
	Log    *slog.Logger
	// OnMessage handles each Type B message the session delivers.
	OnMessage func(ctx context.Context, raw []byte) error
	// OnUp is called each time a session is established.
	OnUp func()

	// now is the clock, and after the wait before a dial. A test sets
	// them. With none set they are time.Now and time.After.
	now   func() time.Time
	after func(time.Duration) <-chan time.Time

	mu   sync.Mutex
	sess *Session
}

// Run dials and keeps the session up until ctx is cancelled. Reconnection
// backs off to a ceiling rather than retrying immediately. The wait before
// a dial has the rule of the client of a link (transport.Redial): a
// session that was up for as long as the wait before its dial starts the
// wait again from its first step.
func (c *Client) Run(ctx context.Context) error {
	redial := transport.Redial{First: transport.RedialFirst, Max: transport.RedialMax}
	for {
		if ctx.Err() != nil {
			return nil
		}
		up, err := c.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		wait := redial.Wait(up)
		if err != nil {
			c.log().Warn("matip session ended", "addr", c.Addr, "err", err, "retry_in", wait)
		}
		after := time.After
		if c.after != nil {
			after = c.after
		}
		select {
		case <-ctx.Done():
			return nil
		case <-after(wait):
		}
	}
}

// clock is the time of the client.
func (c *Client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// session dials, and reads the session until it ends. It gives back the
// time for which the session was up: 0 when the dial or the open failed.
func (c *Client) session(ctx context.Context) (time.Duration, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return 0, err
	}
	// Receive only notices cancellation when a packet arrives, and an idle
	// session sees none. Closing the conn is what actually takes it down.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	sess, err := Dial(conn, c.Config)
	if err != nil {
		conn.Close()
		return 0, err
	}
	c.mu.Lock()
	c.sess = sess
	c.mu.Unlock()
	c.log().Info("matip session up", "addr", c.Addr)
	upAt := c.clock()
	if c.OnUp != nil {
		c.OnUp()
	}

	// The handler runs on the goroutine that reads the session. What it
	// sends must not wait for a writer.
	reading := transport.WithNoWait(ctx)
	var rerr error
	for {
		raw, err := sess.Receive()
		if err != nil {
			rerr = err
			break
		}
		if c.OnMessage != nil {
			if herr := c.OnMessage(reading, raw); herr != nil {
				c.log().Error("matip handler failed", "err", herr)
			}
		}
	}

	c.mu.Lock()
	if c.sess == sess {
		c.sess = nil
	}
	c.mu.Unlock()
	up := c.clock().Sub(upAt)
	sess.Close(CloseNormal) //nolint:errcheck
	if ctx.Err() != nil {
		return up, nil
	}
	return up, rerr
}

// Send transmits one Type B message on the current session.
func (c *Client) Send(ctx context.Context, peer string, raw []byte) error {
	c.mu.Lock()
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return fmt.Errorf("matip: session to %s is not up", c.Addr)
	}
	return s.SendFrom(ctx, raw)
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}
