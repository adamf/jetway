package gateway_test

import (
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// soon is a date as the wire has it, 30 days after today. A test that books
// a flight gives it this date. A fixed date is outside the booking window of
// pnr.ResolveDate on 1 day of each year, 14 days after it: the tests that
// booked on 16DEC failed on 30 December.
var soon = pnr.FormatDate(time.Now().UTC().AddDate(0, 0, 30))
