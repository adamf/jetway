package node

import (
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/notify"
)

// notifierFor is the notifier that the configuration asks for, or nil when
// it names no sink. The configuration was validated: the sink is log or
// http.
func notifierFor(cfg config.Notify, log *slog.Logger) *notify.Notifier {
	switch cfg.Sink {
	case "log":
		return &notify.Notifier{Sink: notify.LogSink{Log: log}, Log: log}
	case "http":
		h := http.Header{}
		for k, v := range cfg.Headers {
			// A key for the service is a secret: it is read from the
			// environment, as the console's admin token is.
			if strings.HasPrefix(v, "$") {
				v = os.Getenv(v[1:])
			}
			h.Set(k, v)
		}
		return &notify.Notifier{Sink: notify.HTTPSink{URL: cfg.URL, Header: h}, Log: log}
	}
	return nil
}
