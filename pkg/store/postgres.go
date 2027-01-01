package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/adamf/jetway/pkg/metrics"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/ulid"
)

// Postgres is the production Store.
type Postgres struct {
	pool *pgxpool.Pool

	// Now, when set, stamps defaults instead of the wall clock. Set before
	// use; read without a lock.
	Now func() time.Time

	// RetireGrace is how long after its last flight a record may be
	// retired: it sets purge_at, the partition a record lives in. Set on the
	// root store before any Node view is taken. Zero means three days.
	RetireGrace time.Duration

	// node is which system's rows this store sees. The empty string is the
	// single-tenant deployment; Node returns a view for any other.
	node string
	// shared marks a Node view, whose Close must leave the pool alone.
	shared bool
	// parts remembers which daily partitions exist, shared by every view.
	parts *partitionCache
}

// partitionCache is the set of daily partitions this process has seen or
// made, so a write does not ask the catalogue every time.
type partitionCache struct {
	mu   sync.Mutex
	have map[string]bool
	// pending is a creation in flight, closed when it finishes, so a
	// thousand writes on the first second of a day wait for one attempt
	// rather than each queueing on the catalogue.
	pending map[string]chan struct{}
	// failed is when a creation last failed. A partition that cannot be
	// made -- the default partition already holds rows of its day, or the
	// catalogue is slow -- is not tried again for a while, and the writes
	// go to the default partition, which RetireBefore also clears.
	failed map[string]time.Time
}

// purgeAt is the day a record may be retired: the departure of its last air
// segment plus the grace, or a year from creation when it holds no flight.
func (s *Postgres) purgeAt(p *pnr.PNR) time.Time {
	grace := s.RetireGrace
	if grace <= 0 {
		grace = 72 * time.Hour
	}
	var last time.Time
	for _, sg := range p.Segments {
		if sg.Type == pnr.SegmentAir && sg.Depart.After(last) {
			last = sg.Depart
		}
	}
	if last.IsZero() {
		base := p.CreatedAt
		if base.IsZero() {
			base = s.now()
		}
		return base.UTC().AddDate(1, 0, 0).Truncate(24 * time.Hour)
	}
	return last.UTC().Add(grace).Truncate(24 * time.Hour)
}

// locatorHeld reports whether a system already holds a live record under a
// locator. The unique index carries the partition key, so it alone cannot
// refuse the same locator on a different retirement day; this can.
func locatorHeld(ctx context.Context, tx pgx.Tx, node, locator string) (bool, error) {
	if locator == "" {
		return false, nil
	}
	var held bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pnr WHERE node=$1 AND record_locator=$2)`, node, locator).Scan(&held)
	return held, err
}

// partitionRetry is how long a partition that could not be made is left
// alone before the next write tries again; partitionOccupiedRetry is the
// wait when the default partition holds rows of the day, which only
// retirement can change.
const (
	partitionRetry         = 5 * time.Minute
	partitionOccupiedRetry = time.Hour
)

// partitionBound is the form of a bound of a daily partition: a moment
// with its offset from UTC, which each session reads as the same moment.
const partitionBound = "2006-01-02 15:04:05+00"

// partitionCreateTimeout bounds one attempt at the catalogue. It is
// detached from the writer's own deadline: a booking has a second, the
// catalogue may need to scan a default partition for longer than that,
// and the booking must not be what aborts it.
const partitionCreateTimeout = 2 * time.Minute

// ensurePartitions makes sure a daily partition exists for each purge day
// given, on both partitioned tables, and never stops a write to do it. One
// attempt runs at a time per day, on its own deadline; a writer waits for
// it only as long as its own context allows. If the partition cannot be
// made the row lands in the default partition, which is what the default
// partition is for, and the attempt is not repeated for partitionRetry.
// Creation takes an advisory lock so two processes writing the same first
// record of a day do not race the catalogue.
func (s *Postgres) ensurePartitions(ctx context.Context, days ...time.Time) error {
	for _, d := range days {
		day := d.UTC().Truncate(24 * time.Hour)
		key := day.Format("20060102")
		s.parts.mu.Lock()
		if s.parts.have[key] || time.Since(s.parts.failed[key]) < partitionRetry {
			s.parts.mu.Unlock()
			continue
		}
		wait, running := s.parts.pending[key]
		if !running {
			wait = make(chan struct{})
			s.parts.pending[key] = wait
			go s.createPartitions(key, day, wait)
		}
		s.parts.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			// The writer's deadline is nearer than the catalogue's; write
			// into the default partition and let the attempt finish.
		}
	}
	return nil
}

// errOccupiedDefault is why a daily partition cannot be created: rows of
// its day already sit in the default partition, and the catalogue refuses
// a partition whose range they fall in.
var errOccupiedDefault = errors.New("the default partition holds rows of that day")

func (s *Postgres) createPartitions(key string, day time.Time, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), partitionCreateTimeout)
	defer cancel()
	// A day is a day of UTC, as purge_at is. The bounds say so. A bound
	// with no zone is read in the time zone of the session: on a server
	// that keeps another zone the partition of a day then began hours
	// after the day did, and the rows of the day did not fit it.
	next := day.AddDate(0, 0, 1)
	from, to := day.Format(partitionBound), next.Format(partitionBound)
	// Creating a partition makes the catalogue scan the default partition
	// for rows of the new range, under a lock that stops every reader of
	// the table for as long as the scan takes. Look first, under a share
	// lock: if the default partition already holds rows of the day the
	// creation cannot succeed, and there is no reason to stop the world
	// to find that out.
	var occupied bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ONLY pnr_default WHERE purge_at >= $1 AND purge_at < $2)
		OR EXISTS (SELECT 1 FROM ONLY pnr_event_default WHERE purge_at >= $1 AND purge_at < $2)`, day, next).Scan(&occupied)
	if err == nil && occupied {
		err = errOccupiedDefault
	}
	if err == nil {
		err = s.tx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('jetway_pnr_partitions'))`); err != nil {
				return err
			}
			for _, table := range []string{"pnr", "pnr_event"} {
				q := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s_p_%s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
					table, key, table, from, to)
				if _, err := tx.Exec(ctx, q); err != nil {
					return err
				}
			}
			return nil
		})
	}
	retry := partitionRetry
	if errors.Is(err, errOccupiedDefault) {
		// Only retirement empties the default partition; asking again in
		// five minutes would scan it again for nothing.
		retry = partitionOccupiedRetry
	}
	s.parts.mu.Lock()
	delete(s.parts.pending, key)
	if err == nil {
		s.parts.have[key] = true
		delete(s.parts.failed, key)
	} else {
		s.parts.failed[key] = time.Now().Add(retry - partitionRetry)
	}
	s.parts.mu.Unlock()
	close(done)
	if err != nil {
		metrics.Counter("jetway_store_partition_failures_total", "daily partitions that could not be created; rows go to the default partition",
			metrics.Labels{"day": key})
		slog.Warn("store: partition could not be created; writing to the default partition",
			"day", key, "err", err, "retry_in", retry.String())
	}
}

// Retired is what RetireBefore removed.
type Retired struct {
	Partitions int // daily partitions dropped, across both tables
	Records    int // rows deleted from the default partitions
	QueueItems int // queue items whose record is gone
}

// RetireBefore retires every record whose purge day has passed: the daily
// partitions of records and events with an upper bound at or before the
// cutoff are dropped, rows that landed in the default partitions are
// deleted, and queue items left pointing at nothing go too. It acts on the
// whole database, not one system's view: retention is the deployment's
// policy, and a day is a day for everyone in the book.
func (s *Postgres) RetireBefore(ctx context.Context, cutoff time.Time) (Retired, error) {
	var out Retired
	if s.node != "" {
		return s.retireOwn(ctx, cutoff)
	}
	var drop []string
	// The catalogue prints a bound in the time zone of the session, so the
	// bounds are read in a transaction that keeps UTC. On a server that
	// keeps a zone with minutes in its offset, the bound has a form that
	// partitionUpper does not read: its partition was never dropped.
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT c.relname, pg_get_expr(c.relpartbound, c.oid)
			FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent IN ('pnr'::regclass, 'pnr_event'::regclass)`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name, bound string
			if err := rows.Scan(&name, &bound); err != nil {
				return err
			}
			upper, ok := partitionUpper(bound)
			if ok && !upper.After(cutoff) {
				drop = append(drop, name)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return out, fmt.Errorf("store: retire: %w", err)
	}
	for _, name := range drop {
		if _, err := s.pool.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{name}.Sanitize()); err != nil {
			return out, fmt.Errorf("store: retire %s: %w", name, err)
		}
		out.Partitions++
		s.parts.mu.Lock()
		delete(s.parts.have, strings.TrimPrefix(strings.TrimPrefix(name, "pnr_event_p_"), "pnr_p_"))
		s.parts.mu.Unlock()
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM pnr_default WHERE purge_at < $1`, cutoff)
	if err != nil {
		return out, fmt.Errorf("store: retire default: %w", err)
	}
	out.Records = int(tag.RowsAffected())
	if _, err := s.pool.Exec(ctx, `DELETE FROM pnr_event_default WHERE purge_at < $1`, cutoff); err != nil {
		return out, fmt.Errorf("store: retire default events: %w", err)
	}
	tag, err = s.pool.Exec(ctx, `DELETE FROM queue_item q WHERE NOT EXISTS (SELECT 1 FROM pnr p WHERE p.id = q.pnr_id)`)
	if err != nil {
		return out, fmt.Errorf("store: retire queue: %w", err)
	}
	out.QueueItems = int(tag.RowsAffected())
	// A default partition that has just been emptied is dead space until
	// vacuum gets to it -- two gigabytes of it after a conversion. Empty is
	// the moment to truncate, which gives the space back at once.
	for _, table := range []string{"pnr_default", "pnr_event_default"} {
		var n int64
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err == nil && n == 0 {
			if _, err := s.pool.Exec(ctx, `TRUNCATE `+table); err != nil {
				return out, fmt.Errorf("store: retire truncate %s: %w", table, err)
			}
		}
	}
	return out, nil
}

// retireOwn is RetireBefore for the view of 1 system in a database that
// several systems share: it deletes the records, the events and the
// queue items of this system whose purge day has passed, and drops no
// partition, because a partition has the rows of each system. Until
// v0.1.146 a view retired the whole database: the admin token of 1
// tenant, at POST /api/admin/retire, deleted the records of each tenant.
// The store with no node drops the partitions, as before: that store is
// the deployment's own.
func (s *Postgres) retireOwn(ctx context.Context, cutoff time.Time) (Retired, error) {
	var out Retired
	if _, err := s.pool.Exec(ctx, `DELETE FROM pnr_event WHERE node = $1 AND purge_at < $2`, s.node, cutoff); err != nil {
		return out, fmt.Errorf("store: retire events of %s: %w", s.node, err)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM pnr WHERE node = $1 AND purge_at < $2`, s.node, cutoff)
	if err != nil {
		return out, fmt.Errorf("store: retire records of %s: %w", s.node, err)
	}
	out.Records = int(tag.RowsAffected())
	tag, err = s.pool.Exec(ctx, `DELETE FROM queue_item q WHERE q.node = $1 AND NOT EXISTS (SELECT 1 FROM pnr p WHERE p.id = q.pnr_id)`, s.node)
	if err != nil {
		return out, fmt.Errorf("store: retire queue of %s: %w", s.node, err)
	}
	out.QueueItems = int(tag.RowsAffected())
	return out, nil
}

// partitionUpper reads the upper bound out of a range partition's bound
// expression: FOR VALUES FROM ('2025-11-26 00:00:00+00') TO ('2025-11-27 00:00:00+00').
func partitionUpper(bound string) (time.Time, bool) {
	i := strings.LastIndex(bound, "TO (")
	if i < 0 {
		return time.Time{}, false
	}
	v := strings.Trim(strings.TrimSuffix(bound[i+4:], ")"), "' ")
	for _, layout := range []string{"2006-01-02 15:04:05-07", "2006-01-02 15:04:05+00", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Node returns a view of the same database scoped to one system.
//
// A hosted platform runs many carriers' reservations systems on one book of
// record. Each gets a Node view: its rows are written with its name and its
// queries see only those, so a locator, a flight lookup or a queue listing
// on one carrier's system never surfaces another's booking. The pool is
// shared; closing a view is a no-op, and the root store's Close is the one
// that releases it.
func (s *Postgres) Node(name string) *Postgres {
	c := *s
	c.node = name
	c.shared = true
	return &c
}

func (s *Postgres) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// OpenPostgres connects and verifies the schema is present.
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: bad DSN: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Postgres{pool: pool, parts: &partitionCache{have: map[string]bool{}, pending: map[string]chan struct{}{}, failed: map[string]time.Time{}}}, nil
}

func (s *Postgres) Close() error {
	if s.shared {
		return nil
	}
	s.pool.Close()
	return nil
}

func (s *Postgres) AppendMessage(ctx context.Context, m *Message) error {
	if m.ID == "" {
		m.ID = ulid.New()
	}
	diags, err := json.Marshal(nonNilDiags(m.Diagnostics))
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO message (id, direction, at, transport, peer, format, kind,
		                     raw, sha256, size_bytes, status, error, dedup_key,
		                     pnr_id, correlation_id, diagnostics, possible_duplicate,
		                     trace_id, span_id, node)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`,
		m.ID, m.Direction, m.At, m.Transport, m.Peer, m.Format, nullIfEmpty(m.Kind),
		m.Raw, m.SHA256, m.Size, m.Status, nullIfEmpty(m.Error), nullIfEmpty(m.DedupKey),
		nullIfEmpty(m.PNRID), nullIfEmpty(m.CorrelationID), diags, m.PossibleDuplicate,
		nullIfEmpty(m.TraceID), nullIfEmpty(m.SpanID), s.node)
	if err != nil {
		return fmt.Errorf("store: append message: %w", err)
	}
	return nil
}

func (s *Postgres) UpdateMessage(ctx context.Context, m *Message) error {
	diags, err := json.Marshal(nonNilDiags(m.Diagnostics))
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE message SET status=$2, error=$3, kind=$4, format=$5,
		                   pnr_id=$6, correlation_id=$7, dedup_key=$8, diagnostics=$9,
		                   possible_duplicate=$10
		WHERE id=$1 AND node=$11`,
		m.ID, m.Status, nullIfEmpty(m.Error), nullIfEmpty(m.Kind), m.Format,
		nullIfEmpty(m.PNRID), nullIfEmpty(m.CorrelationID), nullIfEmpty(m.DedupKey), diags,
		m.PossibleDuplicate, s.node)
	if err != nil {
		return fmt.Errorf("store: update message: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const messageColumns = `id, direction, at, transport, peer, format,
	coalesce(kind,''), raw, sha256, size_bytes, status, coalesce(error,''),
	coalesce(dedup_key,''), coalesce(pnr_id,''), coalesce(correlation_id,''), diagnostics,
	possible_duplicate, coalesce(trace_id,''), coalesce(span_id,'')`

func scanMessage(row pgx.Row) (*Message, error) {
	var m Message
	var diags []byte
	err := row.Scan(&m.ID, &m.Direction, &m.At, &m.Transport, &m.Peer, &m.Format,
		&m.Kind, &m.Raw, &m.SHA256, &m.Size, &m.Status, &m.Error,
		&m.DedupKey, &m.PNRID, &m.CorrelationID, &diags, &m.PossibleDuplicate,
		&m.TraceID, &m.SpanID)
	if err != nil {
		return nil, err
	}
	if len(diags) > 0 {
		_ = json.Unmarshal(diags, &m.Diagnostics)
	}
	return &m, nil
}

func (s *Postgres) GetMessage(ctx context.Context, id string) (*Message, error) {
	m, err := scanMessage(s.pool.QueryRow(ctx, `SELECT `+messageColumns+` FROM message WHERE id=$1 AND node=$2`, id, s.node))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Postgres) ListMessages(ctx context.Context, f MessageFilter) ([]*Message, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+messageColumns+` FROM message
		WHERE ($1='' OR peer=$1)
		  AND ($2='' OR pnr_id=$2)
		  AND ($3='' OR status=$3)
		  AND ($4='' OR id>$4)
		  AND node=$6
		ORDER BY id DESC LIMIT $5`,
		f.Peer, f.PNRID, string(f.Status), f.SinceID, limit, s.node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	// Query descending so a limit keeps the newest; hand back chronological.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *Postgres) FindByDedupKey(ctx context.Context, peer, key string) (string, bool, error) {
	return s.findKey(ctx, Inbound, peer, key)
}

func (s *Postgres) FindOutboundByKey(ctx context.Context, peer, key string) (string, bool, error) {
	return s.findKey(ctx, Outbound, peer, key)
}

func (s *Postgres) findKey(ctx context.Context, dir Direction, peer, key string) (string, bool, error) {
	if key == "" {
		return "", false, nil
	}
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM message
		WHERE peer=$1 AND dedup_key=$2 AND direction=$3 AND node=$4
		ORDER BY id ASC LIMIT 1`, peer, key, string(dir), s.node).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (s *Postgres) CreatePNR(ctx context.Context, p *pnr.PNR, events []Event) error {
	if p.ID == "" {
		p.ID = ulid.New()
	}
	p.Version = 1
	state, err := json.Marshal(p)
	if err != nil {
		return err
	}
	pa := s.purgeAt(p)
	if err := s.ensurePartitions(ctx, pa); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if held, err := locatorHeld(ctx, tx, s.node, p.RecordLocator); err != nil {
			return err
		} else if held {
			return ErrDuplicate
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO pnr (id, record_locator, version, status, created_at, updated_at, state, next_deadline, node, purge_at, keys)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			p.ID, p.RecordLocator, p.Version, p.Status, p.CreatedAt, p.UpdatedAt, state,
			p.NextDeadline(), s.node, pa, recordKeys(p))
		if err != nil {
			if isUniqueViolation(err) {
				return ErrDuplicate
			}
			return err
		}
		return insertEvents(ctx, tx, s.node, p.ID, 0, events, s.now, pa)
	})
}

// Acquire implements Leaser: one row per system, taken when free or lapsed.
// The insert-or-update is a single statement, so two standbys racing for a
// lapsed lease cannot both win.
func (s *Postgres) Acquire(ctx context.Context, system, holder string, ttl time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO system_lease (system, holder, expires_at, taken_at)
		VALUES ($1, $2, now() + $3::interval, now())
		ON CONFLICT (system) DO UPDATE
		   SET holder = EXCLUDED.holder, expires_at = EXCLUDED.expires_at, taken_at = now()
		 WHERE system_lease.expires_at < now() OR system_lease.holder = EXCLUDED.holder`,
		system, holder, ttl.String())
	if err != nil {
		return false, fmt.Errorf("store: acquire lease: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Renew implements Leaser.
func (s *Postgres) Renew(ctx context.Context, system, holder string, ttl time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE system_lease SET expires_at = now() + $3::interval
		 WHERE system = $1 AND holder = $2 AND expires_at > now()`, system, holder, ttl.String())
	if err != nil {
		return false, fmt.Errorf("store: renew lease: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Release implements Leaser.
func (s *Postgres) Release(ctx context.Context, system, holder string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM system_lease WHERE system = $1 AND holder = $2`, system, holder)
	return err
}

// Ping implements Pinger.
func (s *Postgres) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// RevenueByLeg implements Store with one aggregate: each priced record's
// total shared evenly across its live air segments, summed per leg.
func (s *Postgres) RevenueByLeg(ctx context.Context, wireDate string) ([]LegRevenue, error) {
	rows, err := s.pool.Query(ctx, `
		WITH live AS (
			SELECT id, (state->'pricing'->>'total')::bigint AS total,
			       (SELECT count(*) FROM jsonb_array_elements(state->'segments') x
			         WHERE x->>'type' = 'air' AND coalesce(x->>'status','') <> 'XX') AS legs,
			       state->'segments' AS segs
			FROM pnr
			WHERE node = $1 AND status <> 'cancelled' AND state ? 'pricing'
		)
		SELECT upper(coalesce(nullif(seg->>'operating_carrier',''), seg->>'carrier')), ltrim(seg->>'flight_num','0'),
		       upper(seg->>'wire_date'), upper(coalesce(seg->>'board','')), sum(total / legs)::bigint
		FROM live, jsonb_array_elements(segs) seg
		WHERE legs > 0 AND seg->>'type' = 'air' AND coalesce(seg->>'status','') <> 'XX'
		  AND ($2 = '' OR upper(seg->>'wire_date') = upper($2))
		GROUP BY 1, 2, 3, 4
		ORDER BY 1, 2, 4`, s.node, wireDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LegRevenue
	for rows.Next() {
		var r LegRevenue
		if err := rows.Scan(&r.Carrier, &r.FlightNum, &r.WireDate, &r.Board, &r.Cents); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SoldSeats implements Store with one aggregate over the segments of the
// node's live records; leading zeros on flight numbers are dropped so the
// two spellings carriers use count as one flight.
func (s *Postgres) SoldSeats(ctx context.Context, carrier, wireDate string) ([]SoldSeats, error) {
	// With a date, the key of the day narrows the count to the records
	// that have a segment of the carrier on it. With no date the count
	// reads each record of the node.
	narrow, args := "", []any{s.node, carrier, wireDate}
	if carrier != "" && wireDate != "" {
		narrow, args = "AND keys @> $4", append(args, []string{keyOfDay(carrier, wireDate)})
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ltrim(seg->>'flight_num', '0'), upper(seg->>'wire_date'), coalesce(seg->>'board',''), coalesce(seg->>'class',''), coalesce(seg->>'status',''),
		       sum(coalesce((seg->>'seats')::int, 0))::int
		FROM pnr, jsonb_array_elements(state->'segments') seg
		WHERE node = $1 AND status <> 'cancelled' `+narrow+`
		  AND seg->>'type' = 'air' AND seg->>'carrier' = $2 AND coalesce(seg->>'status','') <> 'XX'
		  AND ($3 = '' OR upper(seg->>'wire_date') = upper($3))
		GROUP BY 1, 2, 3, 4, 5
		ORDER BY 1, 2, 3, 4, 5`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SoldSeats
	for rows.Next() {
		r := SoldSeats{Carrier: carrier}
		if err := rows.Scan(&r.FlightNum, &r.WireDate, &r.Board, &r.Class, &r.Status, &r.Seats); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadPNRs implements Store with COPY: one stream for the records, one for
// their events, in one transaction, so a batch lands whole or not at all.
// Through a transaction-pooling proxy COPY is fine -- it is one statement
// inside the transaction the pool already pins to a connection.
func (s *Postgres) LoadPNRs(ctx context.Context, recs []*pnr.PNR, actor string) error {
	if len(recs) == 0 {
		return nil
	}
	now := s.now()
	rows := make([][]any, 0, len(recs))
	events := make([][]any, 0, len(recs))
	days := map[time.Time]bool{}
	for _, p := range recs {
		if p.ID == "" {
			p.ID = ulid.New()
		}
		p.Version = 1
		if p.CreatedAt.IsZero() {
			p.CreatedAt = now
		}
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt = p.CreatedAt
		}
		state, err := json.Marshal(p)
		if err != nil {
			return err
		}
		pa := s.purgeAt(p)
		days[pa.UTC().Truncate(24*time.Hour)] = true
		// The keys go with the row. The database makes them for a row
		// that comes with none, with a second write of the row.
		rows = append(rows, []any{p.ID, p.RecordLocator, p.Version, string(p.Status), p.CreatedAt, p.UpdatedAt, state, p.NextDeadline(), s.node, pa, recordKeys(p)})
		events = append(events, []any{ulid.New(), p.ID, int64(1), "loaded", nil, nil, nil, nullIfEmpty(actor), p.CreatedAt, s.node, pa})
	}
	dayList := make([]time.Time, 0, len(days))
	for d := range days {
		dayList = append(dayList, d)
	}
	if err := s.ensurePartitions(ctx, dayList...); err != nil {
		return err
	}
	locators := make([]string, 0, len(recs))
	for _, p := range recs {
		if p.RecordLocator != "" {
			locators = append(locators, p.RecordLocator)
		}
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pnr WHERE node=$1 AND record_locator = ANY($2))`, s.node, locators).Scan(&held); err != nil {
			return err
		}
		if held {
			return ErrDuplicate
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"pnr"},
			[]string{"id", "record_locator", "version", "status", "created_at", "updated_at", "state", "next_deadline", "node", "purge_at", "keys"},
			pgx.CopyFromRows(rows))
		if err != nil {
			if isUniqueViolation(err) {
				return ErrDuplicate
			}
			return err
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"pnr_event"},
			[]string{"id", "pnr_id", "seq", "type", "detail", "payload", "message_id", "actor", "at", "node", "purge_at"},
			pgx.CopyFromRows(events))
		return err
	})
}

func (s *Postgres) UpdatePNR(ctx context.Context, p *pnr.PNR, expected int64, events []Event) error {
	p.Version = expected + 1
	state, err := json.Marshal(p)
	if err != nil {
		return err
	}
	pa := s.purgeAt(p)
	if err := s.ensurePartitions(ctx, pa); err != nil {
		return err
	}
	// The record and its events go in 1 statement. A statement is 1 round
	// trip to the database and its own transaction: the record and the
	// events are written together or not at all. Until v0.1.129 the write
	// was a transaction of 4 statements and 1 more for each event, and each
	// was a round trip.
	//
	// The version predicate is the whole point: if another writer got here
	// first, the update affects no rows, no event is written, and the
	// caller must re-read. A changed purge day moves the row to its new
	// partition. The last line reads the table as it was before the
	// statement: a record that is there and was not updated is a conflict.
	ev := columnsOf(events, s.now)
	var updated int64
	var found bool
	err = s.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE pnr SET version=$2, status=$3, updated_at=$4, state=$5, record_locator=$6,
			               next_deadline=$8, purge_at=$10
			WHERE id=$1 AND version=$7 AND node=$9
			RETURNING id
		), ins AS (
			INSERT INTO pnr_event (id, pnr_id, seq, type, detail, payload, message_id, actor, at, node, purge_at)
			SELECT e.id, upd.id, (SELECT coalesce(max(seq),0) FROM pnr_event WHERE pnr_id=$1) + e.ord,
			       e.type, e.detail, e.payload::jsonb, e.message_id, e.actor, e.at, $9, $10
			FROM upd, `+eventRows(11)+`
		)
		SELECT (SELECT count(*) FROM upd), EXISTS (SELECT 1 FROM pnr WHERE id=$1 AND node=$9)`,
		p.ID, p.Version, p.Status, p.UpdatedAt, state, p.RecordLocator, expected,
		p.NextDeadline(), s.node, pa,
		ev.ids, ev.types, ev.details, ev.payloads, ev.messages, ev.actors, ev.at).Scan(&updated, &found)
	switch {
	case err != nil:
		return err
	case updated == 1:
		return nil
	case found:
		return ErrConflict
	}
	return ErrNotFound
}

func (s *Postgres) DividePNR(ctx context.Context, parent *pnr.PNR, expected int64,
	child *pnr.PNR, parentEvents, childEvents []Event) error {

	if child.ID == "" {
		child.ID = ulid.New()
	}
	child.Version = 1
	parent.Version = expected + 1
	parentState, err := json.Marshal(parent)
	if err != nil {
		return err
	}
	childState, err := json.Marshal(child)
	if err != nil {
		return err
	}

	parentPA, childPA := s.purgeAt(parent), s.purgeAt(child)
	if err := s.ensurePartitions(ctx, parentPA, childPA); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		// The parent goes first, so a losing writer rolls back before the
		// child locator is consumed. Creating the child first and failing here
		// is the torn write this method exists to make impossible.
		tag, err := tx.Exec(ctx, `
			UPDATE pnr SET version=$2, status=$3, updated_at=$4, state=$5, record_locator=$6,
			               next_deadline=$8, purge_at=$10
			WHERE id=$1 AND version=$7 AND node=$9`,
			parent.ID, parent.Version, parent.Status, parent.UpdatedAt, parentState,
			parent.RecordLocator, expected, parent.NextDeadline(), s.node, parentPA)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT true FROM pnr WHERE id=$1 AND node=$2`, parent.ID, s.node).Scan(&exists); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
			return ErrConflict
		}
		var maxSeq int64
		if err := tx.QueryRow(ctx,
			`SELECT coalesce(max(seq),0) FROM pnr_event WHERE pnr_id=$1`, parent.ID).Scan(&maxSeq); err != nil {
			return err
		}
		if err := insertEvents(ctx, tx, s.node, parent.ID, maxSeq, parentEvents, s.now, parentPA); err != nil {
			return err
		}

		if held, err := locatorHeld(ctx, tx, s.node, child.RecordLocator); err != nil {
			return err
		} else if held {
			return ErrDuplicate
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO pnr (id, record_locator, version, status, created_at, updated_at, state, next_deadline, node, purge_at, keys)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			child.ID, child.RecordLocator, child.Version, child.Status,
			child.CreatedAt, child.UpdatedAt, childState, child.NextDeadline(), s.node, childPA, recordKeys(child)); err != nil {
			if isUniqueViolation(err) {
				return ErrDuplicate
			}
			return err
		}
		return insertEvents(ctx, tx, s.node, child.ID, 0, childEvents, s.now, childPA)
	})
}

// eventColumns is the events of 1 write as 1 array for each column, so
// that 1 statement writes them all. A text that is empty is NULL in the
// table.
type eventColumns struct {
	ids, types                          []string
	details, payloads, messages, actors []*string
	at                                  []time.Time
}

// columnsOf gives each event its id and its time where it has none, as
// the store does for an event, and does not change the caller's events.
func columnsOf(events []Event, now func() time.Time) eventColumns {
	c := eventColumns{ids: []string{}, types: []string{}, details: []*string{}, payloads: []*string{}, messages: []*string{}, actors: []*string{}, at: []time.Time{}}
	opt := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	for _, e := range events {
		if e.ID == "" {
			e.ID = ulid.New()
		}
		if e.At.IsZero() {
			e.At = now()
		}
		c.ids = append(c.ids, e.ID)
		c.types = append(c.types, e.Type)
		c.details = append(c.details, opt(e.Detail))
		c.payloads = append(c.payloads, opt(string(e.Payload)))
		c.messages = append(c.messages, opt(e.MessageID))
		c.actors = append(c.actors, opt(e.Actor))
		c.at = append(c.at, e.At)
	}
	return c
}

// eventRows is the FROM item that turns the 7 arrays of eventColumns, the
// parameters from number first, into 1 row for each event. ord is the
// place of the event in the write, from 1.
func eventRows(first int) string {
	return fmt.Sprintf(`unnest($%d::text[], $%d::text[], $%d::text[], $%d::text[], $%d::text[], $%d::text[], $%d::timestamptz[])
			     WITH ORDINALITY AS e(id, type, detail, payload, message_id, actor, at, ord)`,
		first, first+1, first+2, first+3, first+4, first+5, first+6)
}

// insertEvents writes the events of a record in 1 statement, with the
// sequence numbers that follow startSeq.
func insertEvents(ctx context.Context, tx pgx.Tx, node, pnrID string, startSeq int64, events []Event, now func() time.Time, purgeAt time.Time) error {
	if len(events) == 0 {
		return nil
	}
	ev := columnsOf(events, now)
	_, err := tx.Exec(ctx, `
		INSERT INTO pnr_event (id, pnr_id, seq, type, detail, payload, message_id, actor, at, node, purge_at)
		SELECT e.id, $1::text, $2::bigint + e.ord, e.type, e.detail, e.payload::jsonb, e.message_id, e.actor, e.at, $3::text, $4::timestamptz
		FROM `+eventRows(5),
		pnrID, startSeq, node, purgeAt,
		ev.ids, ev.types, ev.details, ev.payloads, ev.messages, ev.actors, ev.at)
	return err
}

// scanPNRRow decodes one (state, version) row into a record.
func scanPNRRow(row pgx.Row) (*pnr.PNR, error) {
	var state []byte
	var version int64
	if err := row.Scan(&state, &version); err != nil {
		return nil, err
	}
	var p pnr.PNR
	if err := json.Unmarshal(state, &p); err != nil {
		return nil, fmt.Errorf("store: decode pnr state: %w", err)
	}
	// The column is authoritative for the version: the projection is written
	// in the same transaction but the column is what the concurrency check
	// reads.
	p.Version = version
	return &p, nil
}

func (s *Postgres) getPNR(ctx context.Context, where string, arg any) (*pnr.PNR, error) {
	var state []byte
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT state, version FROM pnr WHERE node=$2 AND `+where+` ORDER BY purge_at DESC LIMIT 1`, arg, s.node).Scan(&state, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p pnr.PNR
	if err := json.Unmarshal(state, &p); err != nil {
		return nil, fmt.Errorf("store: decode pnr state: %w", err)
	}
	// The column is authoritative for the version: the projection is written in
	// the same transaction but the column is what the concurrency check reads.
	p.Version = version
	return &p, nil
}

func (s *Postgres) GetPNR(ctx context.Context, locator string) (*pnr.PNR, error) {
	return s.getPNR(ctx, "record_locator=$1", locator)
}

func (s *Postgres) GetPNRByID(ctx context.Context, id string) (*pnr.PNR, error) {
	return s.getPNR(ctx, "id=$1", id)
}

func (s *Postgres) ListPNRs(ctx context.Context, limit int) ([]*pnr.PNR, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx,
		`SELECT state, version FROM pnr WHERE node=$2 ORDER BY updated_at DESC LIMIT $1`, limit, s.node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pnr.PNR
	for rows.Next() {
		var state []byte
		var version int64
		if err := rows.Scan(&state, &version); err != nil {
			return nil, err
		}
		var p pnr.PNR
		if err := json.Unmarshal(state, &p); err != nil {
			return nil, err
		}
		p.Version = version
		out = append(out, &p)
	}
	return out, rows.Err()
}

func (s *Postgres) Events(ctx context.Context, pnrID string) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, pnr_id, seq, type, coalesce(detail,''), payload,
		       coalesce(message_id,''), coalesce(actor,''), at
		FROM pnr_event WHERE pnr_id=$1 ORDER BY seq`, pnrID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var payload []byte
		if err := rows.Scan(&e.ID, &e.PNRID, &e.Seq, &e.Type, &e.Detail,
			&payload, &e.MessageID, &e.Actor, &e.At); err != nil {
			return nil, err
		}
		e.Payload = payload
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Postgres) NextLocatorCounter(ctx context.Context) (uint64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT nextval('locator_counter')`).Scan(&n); err != nil {
		return 0, err
	}
	return uint64(n), nil
}

func (s *Postgres) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op once committed
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func isUniqueViolation(err error) bool {
	// 23505 is unique_violation. Matching on the code rather than the message
	// keeps this working across locales and server versions.
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "23505"
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nonNilDiags(d []Diagnostic) []Diagnostic {
	if d == nil {
		return []Diagnostic{}
	}
	return d
}

const queueColumns = `id, queue, pnr_id, coalesce(locator,''), code, reason,
	coalesce(message_id,''), segment_ref, placed_at, placed_by,
	worked_at, coalesce(worked_by,''), coalesce(note,'')`

func scanQueueItem(row pgx.Row) (*QueueItem, error) {
	var q QueueItem
	if err := row.Scan(&q.ID, &q.Queue, &q.PNRID, &q.Locator, &q.Code, &q.Reason,
		&q.MessageID, &q.SegmentRef, &q.PlacedAt, &q.PlacedBy,
		&q.WorkedAt, &q.WorkedBy, &q.Note); err != nil {
		return nil, err
	}
	return &q, nil
}

func (s *Postgres) Enqueue(ctx context.Context, item *QueueItem) error {
	if item.ID == "" {
		item.ID = ulid.New()
	}
	if item.PlacedAt.IsZero() {
		item.PlacedAt = s.now()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO queue_item (id, queue, pnr_id, locator, code, reason,
		                        message_id, segment_ref, placed_at, placed_by, node)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		item.ID, item.Queue, item.PNRID, nullIfEmpty(item.Locator), item.Code, item.Reason,
		nullIfEmpty(item.MessageID), item.SegmentRef, item.PlacedAt, item.PlacedBy, s.node)
	if err != nil {
		// The partial unique index fires when this record is already pending on
		// this queue for this reason, which is the sweeper running again rather
		// than an error.
		if isUniqueViolation(err) {
			return ErrDuplicate
		}
		return fmt.Errorf("store: enqueue: %w", err)
	}
	return nil
}

func (s *Postgres) WorkQueueItem(ctx context.Context, id, by, note string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE queue_item SET worked_at=now(), worked_by=$2, note=$3
		WHERE id=$1 AND worked_at IS NULL AND node=$4`, id, by, nullIfEmpty(note), s.node)
	if err != nil {
		return fmt.Errorf("store: work queue item: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	// Nothing updated: either the item does not exist or someone already
	// worked it. Those are different answers to the caller.
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT true FROM queue_item WHERE id=$1 AND node=$2`, id, s.node).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	return ErrConflict
}

func (s *Postgres) ListQueue(ctx context.Context, f QueueFilter) ([]*QueueItem, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+queueColumns+` FROM queue_item
		WHERE ($1='' OR queue=$1)
		  AND ($2='' OR pnr_id=$2)
		  AND ($3 OR worked_at IS NULL)
		  AND node=$5
		ORDER BY id DESC LIMIT $4`,
		f.Queue, f.PNRID, f.IncludeWorked, limit, s.node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*QueueItem
	for rows.Next() {
		q, err := scanQueueItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *Postgres) QueueCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT queue, count(*) FROM queue_item WHERE worked_at IS NULL AND node=$1 GROUP BY queue`, s.node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

// findOnePNR returns the newest record of this node that has a key and
// that has what the key stands for.
//
// The key narrows and has decides: 2 records can have 1 key, because the
// parts of a key are joined with a character that a part can hold.
func (s *Postgres) findOnePNR(ctx context.Context, key string, has func(*pnr.PNR) bool) (*pnr.PNR, error) {
	rows, err := s.pool.Query(ctx, findOneSQL, []string{key}, s.node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPNRRow(rows)
		if err != nil {
			return nil, err
		}
		if has(p) {
			return p, nil
		}
	}
	return nil, rows.Err()
}

// foundBy is the search of a lookup: the rows of 1 node that have a key
// (keys.go), as a subquery with no order and no limit. where is the test
// of the key with any other test, and node is the parameter that has the
// node.
//
// The lookups want the newest rows first, and a few of them. With the
// order and the limit beside the search, the planner can take the rows in
// the order of the index on (node, updated_at) and test each row until it
// has enough. It does so when it expects many matches. Before the keys,
// the search was a containment in the whole state, for which the planner
// has no statistics, and a lookup that matched few rows or no row read
// each record of the node: in a book of 245,428 records of 1 carrier, the
// lookup of a ticket number that no record has took 4,917 ms.
//
// OFFSET 0 keeps the subquery apart, and the planner plans it for all its
// rows: the index of the keys finds them. The planner has statistics for
// the keys of a table that is analysed, and no statistics for a table that
// is new: the subquery does not depend on them. The node is tested with an
// expression that no index has. The planner otherwise reads each entry of
// the node in the index on (node, updated_at) to join the 2 sets, for a
// lookup that finds 1 row.
func foundBy(where, node string) string {
	return `SELECT state, version, updated_at, id FROM pnr WHERE (` + where + `) AND node || '' = ` + node + ` OFFSET 0`
}

// findOneSQL is the query of findOnePNR: $1 is an array with the key and
// $2 is the node. It has no limit: findOnePNR reads until a record has
// what the key stands for, which is the first record but for 2 records
// with 1 key.
var findOneSQL = `SELECT state, version FROM (` + foundBy("keys @> $1", "$2") + `) found
	ORDER BY updated_at DESC`

// onFlightSQL is the query of 1 page of findOnFlight. The parameters are
// an array with the key of the flight, the status of a cancelled record,
// whether a cancelled record counts, the node, the rows of a page and the
// rows before it.
var onFlightSQL = `SELECT state, version FROM (` + foundBy("keys @> $1 AND (status <> $2 OR $3)", "$4") + `) found
	ORDER BY updated_at DESC, id DESC LIMIT $5 OFFSET $6`

func (s *Postgres) FindPNRByDocument(ctx context.Context, compactNumber string) (*pnr.PNR, error) {
	// A document number is three digits of airline code and ten of serial, and
	// it is stored split, so the key has it split too.
	if len(compactNumber) != 13 {
		return nil, nil
	}
	code, serial := compactNumber[:3], compactNumber[3:]
	return s.findOnePNR(ctx, keyOfTicket(code, serial), func(p *pnr.PNR) bool {
		for i := range p.Tickets {
			if n := p.Tickets[i].Number; n.AirlineCode == code && n.Serial == serial {
				return true
			}
		}
		return false
	})
}

func (s *Postgres) FindPNRByExternalLocator(ctx context.Context, owner, value string) (*pnr.PNR, error) {
	if value == "" {
		return nil, nil
	}
	return s.findOnePNR(ctx, keyOfLocator(owner, value), func(p *pnr.PNR) bool {
		for _, l := range p.Locators {
			if l.Value == value && (owner == "" || l.Owner == owner) {
				return true
			}
		}
		return false
	})
}

func (s *Postgres) FindPNRsByFlight(ctx context.Context, flightKey, wireDate string, limit int) ([]*pnr.PNR, error) {
	return s.findOnFlight(ctx, flightKey, wireDate, limit, false)
}

// FindPNRsEverOnFlight implements Store.
func (s *Postgres) FindPNRsEverOnFlight(ctx context.Context, flightKey, wireDate string, limit int) ([]*pnr.PNR, error) {
	return s.findOnFlight(ctx, flightKey, wireDate, limit, true)
}

func (s *Postgres) findOnFlight(ctx context.Context, flightKey, wireDate string, limit int, ever bool) ([]*pnr.PNR, error) {
	carrier, number := splitFlightKey(flightKey)
	if carrier == "" || number == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10000
	}

	// The key of a flight has its number with no leading zero, and its
	// date in capitals: each spelling of the flight is 1 key. The key
	// narrows, and SegmentOnFlight decides. The key is of a segment of
	// any status and any type, so the rows are a superset, and stopping at
	// the first page could report fewer bookings on a flight than are
	// really on it -- which is the class of quiet wrong answer these
	// lookups exist to remove. Page until the rows run out.
	//
	// The search is a subquery of its own (foundBy): a page is the newest
	// rows of what the key finds, and the order of a page does not choose
	// how the rows are found.
	key := []string{keyOfFlight(carrier, number, wireDate)}

	const page = 500
	var out []*pnr.PNR
	for offset := 0; len(out) < limit; offset += page {
		rows, err := s.pool.Query(ctx, onFlightSQL, key, string(pnr.StatusCancelled), ever, s.node, page, offset)
		if err != nil {
			return nil, err
		}
		n := 0
		for rows.Next() {
			n++
			p, err := scanPNRRow(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			match := pnrOnFlight
			if ever {
				match = pnrEverOnFlight
			}
			if match(p, flightKey, wireDate) {
				out = append(out, p)
				if len(out) >= limit {
					break
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if n < page {
			break
		}
	}
	return out, nil
}

// splitFlightKey separates a flight key such as "BA117" into its parts.
//
// The designator is the first two characters, not everything before the
// first digit: U2, 4U and 2B are real designators, and scanning for a digit
// splits them in half. Same defect, same fix, as NormaliseFlightKey.
func splitFlightKey(key string) (carrier, number string) {
	if len(key) < 3 {
		return "", ""
	}
	return key[:2], key[2:]
}

func (s *Postgres) FindPNRsStale(ctx context.Context, before time.Time, limit int) ([]*pnr.PNR, error) {
	if limit <= 0 {
		limit = 10000
	}
	// Ascending, served by pnr_stale_idx: the most overdue first, so a limit
	// drops the least urgent work rather than hiding all of it behind fresh
	// records.
	return s.queryPNRs(ctx,
		`SELECT state, version FROM pnr
		 WHERE status <> $1 AND updated_at < $2 AND node=$4
		 ORDER BY updated_at ASC LIMIT $3`,
		string(pnr.StatusCancelled), before, limit, s.node)
}

func (s *Postgres) FindPNRsDueBy(ctx context.Context, deadline time.Time, limit int) ([]*pnr.PNR, error) {
	if limit <= 0 {
		limit = 10000
	}
	// next_deadline is maintained on write because a deadline buried in the
	// JSONB state cannot be range-scanned. Served by pnr_deadline_idx.
	return s.queryPNRs(ctx,
		`SELECT state, version FROM pnr
		 WHERE status <> $1 AND next_deadline IS NOT NULL AND next_deadline < $2 AND node=$4
		 ORDER BY next_deadline ASC LIMIT $3`,
		string(pnr.StatusCancelled), deadline, limit, s.node)
}

// Purge implements Store. Events and queue items go with their records
// through the foreign keys; what this deletes directly is bounded by node,
// so one system's retention never touches another's history.
func (s *Postgres) Purge(ctx context.Context, before time.Time) (Purged, error) {
	var out Purged
	// Queue items are counted before the cascade removes them.
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM queue_item q JOIN pnr p ON p.id = q.pnr_id
		WHERE p.node=$1 AND p.updated_at < $2`, s.node, before).Scan(&out.QueueItems); err != nil {
		return out, fmt.Errorf("store: purge: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM pnr WHERE node=$1 AND updated_at < $2`, s.node, before)
	if err != nil {
		return out, fmt.Errorf("store: purge records: %w", err)
	}
	out.Records = int(tag.RowsAffected())
	// Events and queue items are no longer tied to their record by a foreign
	// key -- the record lives in a partition -- so they follow it here.
	if _, err := s.pool.Exec(ctx, `DELETE FROM pnr_event e WHERE e.node=$1 AND NOT EXISTS (SELECT 1 FROM pnr p WHERE p.id = e.pnr_id)`, s.node); err != nil {
		return out, fmt.Errorf("store: purge events: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM queue_item q WHERE q.node=$1 AND NOT EXISTS (SELECT 1 FROM pnr p WHERE p.id = q.pnr_id)`, s.node); err != nil {
		return out, fmt.Errorf("store: purge queue: %w", err)
	}
	tag, err = s.pool.Exec(ctx, `DELETE FROM message WHERE node=$1 AND at < $2`, s.node, before)
	if err != nil {
		return out, fmt.Errorf("store: purge messages: %w", err)
	}
	out.Messages = int(tag.RowsAffected())
	return out, nil
}

// pruneBatch is the most records that 1 statement of PruneRecords deletes.
// A test sets it.
var pruneBatch = 5000

// PruneRecords implements Pruner for this system's view: each record that
// keep rejects leaves with its events and its queue items. Messages and
// the records of other systems are not touched.
//
// The store reads each record of the system to ask keep about it, and
// deletes the rejected records row by row. That is the cost of a policy
// that only the caller knows. Where the policy is a day, RetireBefore
// drops the day's partitions and reads no record: on a large book call it
// first, and prune what is left.
//
// A record that another writer changes after keep saw it stays, and the
// next call asks about it again. keep gets its own copy of each record.
func (s *Postgres) PruneRecords(ctx context.Context, keep func(*pnr.PNR) bool) (Purged, error) {
	var out Purged
	var ids []string
	var versions []int64
	// The read gives its connection back when it ends, also when keep
	// does not come back.
	read := func() error {
		rows, err := s.pool.Query(ctx, `SELECT state, version FROM pnr WHERE node=$1`, s.node)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanPNRRow(rows)
			if err != nil {
				return err
			}
			if !keep(p) {
				ids = append(ids, p.ID)
				versions = append(versions, p.Version)
			}
		}
		return rows.Err()
	}
	if err := read(); err != nil {
		return out, fmt.Errorf("store: prune: %w", err)
	}
	// A batch is 1 statement, and so 1 transaction: its records leave with
	// their events and their queue items, or none of them leaves.
	for len(ids) > 0 {
		n := min(len(ids), pruneBatch)
		var records, items int
		err := s.pool.QueryRow(ctx, `
			WITH gone AS (
				DELETE FROM pnr p USING unnest($2::text[], $3::bigint[]) AS d(id, version)
				WHERE p.node=$1 AND p.id=d.id AND p.version=d.version
				RETURNING p.id
			), events AS (
				DELETE FROM pnr_event e USING gone WHERE e.node=$1 AND e.pnr_id=gone.id
			), items AS (
				DELETE FROM queue_item q USING gone WHERE q.node=$1 AND q.pnr_id=gone.id
				RETURNING 1
			)
			SELECT (SELECT count(*) FROM gone), (SELECT count(*) FROM items)`,
			s.node, ids[:n], versions[:n]).Scan(&records, &items)
		if err != nil {
			return out, fmt.Errorf("store: prune records: %w", err)
		}
		out.Records += records
		out.QueueItems += items
		ids, versions = ids[n:], versions[n:]
	}
	return out, nil
}

// queryPNRs runs a query returning (state, version) rows.
func (s *Postgres) queryPNRs(ctx context.Context, sql string, args ...any) ([]*pnr.PNR, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pnr.PNR
	for rows.Next() {
		p, err := scanPNRRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ExportPNRs implements Exporter for this node's view, streaming rows in id
// order rather than loading the book: a carrier's book is millions of
// records and the archive is taken weekly.
func (s *Postgres) ExportPNRs(ctx context.Context, fn func(*pnr.PNR) error) error {
	rows, err := s.pool.Query(ctx, `SELECT state, version FROM pnr WHERE node=$1 ORDER BY id`, s.node)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var state []byte
		var version int64
		if err := rows.Scan(&state, &version); err != nil {
			return err
		}
		var p pnr.PNR
		if err := json.Unmarshal(state, &p); err != nil {
			return err
		}
		p.Version = version
		if err := fn(&p); err != nil {
			return err
		}
	}
	return rows.Err()
}
