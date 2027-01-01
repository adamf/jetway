package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// LogSink writes a line to a log for each notice. It is for a node that
// has no service to send with yet, and for a test.
//
// The line has the contact with most of it hidden: the message log of a
// node holds no personal data, and a passenger's e-mail address is
// personal data. The text of the notice is not in the line, because it
// names the passenger's flight.
type LogSink struct {
	Log *slog.Logger
}

// Deliver implements Sink.
func (s LogSink) Deliver(ctx context.Context, n Notice) error {
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	log.InfoContext(ctx, "notice", "id", n.ID, "kind", string(n.Kind), "locator", n.Locator, "passengers", len(n.Passengers),
		"channel", string(n.Channel), "to", Mask(n.To), "flight", n.Flight.Carrier+n.Flight.Number, "date", n.Flight.Date)
	return nil
}

// Mask hides most of a contact for a log: the first character of an
// e-mail address's mailbox and its domain, or the last 2 digits of a
// phone number.
func Mask(contact string) string {
	if local, domain, ok := strings.Cut(contact, "@"); ok {
		if local == "" {
			return "***@" + domain
		}
		return local[:1] + "***@" + domain
	}
	if len(contact) <= 2 {
		return "***"
	}
	return "***" + contact[len(contact)-2:]
}

// HTTPSink posts each notice as JSON to a URL: the service that sends the
// e-mail or the text message. An answer with a status of 200 to 299 says
// the service took the notice. Any other answer is an error, and the
// Notifier records the passenger as not reached.
//
// The body is the Notice. It has the passenger's name and contact, so the
// URL must be one that the airline trusts with them, over TLS.
type HTTPSink struct {
	URL string
	// Header is sent with each request: a key for the service.
	Header http.Header
	// Client is the client to post with. Nil is a client with a timeout
	// of 10 seconds.
	Client *http.Client
}

// The client follows no redirect: a notice goes to the address of the
// configuration, and a service that answers with another address does
// not get the passenger's notice posted there.
var defaultClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// Deliver implements Sink.
func (s HTTPSink) Deliver(ctx context.Context, n Notice) error {
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, vs := range s.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	client := s.Client
	if client == nil {
		client = defaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("notify: post the notice: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("notify: the service answered %s", resp.Status)
	}
	return nil
}
