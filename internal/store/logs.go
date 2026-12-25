package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
)

// Retention of the log-derived tables.
const (
	// EventLimit caps the event queue; the oldest events go first.
	EventLimit = 1000
	// EventMaxAge drops events no watcher took within a day.
	EventMaxAge = 24 * time.Hour
	// FailedLoginRetention keeps enough for failedLogins24h.
	FailedLoginRetention = 25 * time.Hour
	// KnownIPRetention is how long an address stays known after its last
	// successful login.
	KnownIPRetention = 90 * 24 * time.Hour
	// ErrorGroupRetention is how long a fingerprint is remembered, so it is
	// not reported as new again.
	ErrorGroupRetention = 30 * 24 * time.Hour
	// HTTPRetention keeps a week of request counts plus a day of margin for
	// the traffic baseline.
	HTTPRetention = 8 * 24 * time.Hour
)

// LogPosition is where a log reader stopped: inode and offset for files,
// cursor for journald.
type LogPosition struct {
	Inode   uint64
	Offset  int64
	HeadLen int64
	HeadSum uint32
	Cursor  string
}

// Position returns the stored position of a reader, or ok false when the
// reader never ran.
func (s *Store) Position(ctx context.Context, key string) (LogPosition, bool, error) {
	var p LogPosition
	var ino, sum int64
	err := s.db.QueryRowContext(ctx, `SELECT inode, offset, head_len, head_sum, cursor FROM log_positions WHERE key = ?`, key).Scan(&ino, &p.Offset, &p.HeadLen, &sum, &p.Cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return LogPosition{}, false, nil
	}
	p.Inode, p.HeadSum = uint64(ino), uint32(sum)
	return p, err == nil, err
}

// SetPosition stores a reader position.
func (s *Store) SetPosition(ctx context.Context, key string, p LogPosition) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO log_positions (key, inode, offset, head_len, head_sum, cursor) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET inode = excluded.inode, offset = excluded.offset,
		 head_len = excluded.head_len, head_sum = excluded.head_sum, cursor = excluded.cursor`,
		key, int64(p.Inode), p.Offset, p.HeadLen, int64(p.HeadSum), p.Cursor)
	return err
}

// AddEvents queues events for the watchers and trims the queue to
// EventLimit. An id already queued is ignored.
func (s *Store) AddEvents(ctx context.Context, evs []contract.Event) error {
	if len(evs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range evs {
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO events (id, at, body) VALUES (?, ?, ?)`, e.ID, e.At, string(body)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM events WHERE seq <= (SELECT MAX(seq) FROM events) - ?`, EventLimit); err != nil {
		return err
	}
	return tx.Commit()
}

// EventCursor is the delivery state of one watcher.
type EventCursor struct {
	Seq      int64
	Attempts int
	NextAt   int64
}

// EventCursor returns the cursor of url. A watcher seen for the first time
// starts after the newest queued event, so it is not sent old events.
func (s *Store) EventCursor(ctx context.Context, url string) (EventCursor, error) {
	var c EventCursor
	err := s.db.QueryRowContext(ctx, `SELECT seq, attempts, next_at FROM event_cursors WHERE url = ?`, url).Scan(&c.Seq, &c.Attempts, &c.NextAt)
	if !errors.Is(err, sql.ErrNoRows) {
		return c, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&c.Seq); err != nil {
		return c, err
	}
	return c, s.SetEventCursor(ctx, url, c)
}

// SetEventCursor stores the delivery state of url.
func (s *Store) SetEventCursor(ctx context.Context, url string, c EventCursor) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO event_cursors (url, seq, attempts, next_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (url) DO UPDATE SET seq = excluded.seq, attempts = excluded.attempts, next_at = excluded.next_at`,
		url, c.Seq, c.Attempts, c.NextAt)
	return err
}

// EventsAfter returns up to limit queued events after seq, oldest first, and
// the seq of the last one.
func (s *Store) EventsAfter(ctx context.Context, seq int64, limit int) ([]json.RawMessage, int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body FROM events WHERE seq > ? ORDER BY seq LIMIT ?`, seq, limit)
	if err != nil {
		return nil, seq, err
	}
	defer rows.Close()
	var out []json.RawMessage
	last := seq
	for rows.Next() {
		var body string
		if err := rows.Scan(&last, &body); err != nil {
			return nil, seq, err
		}
		out = append(out, json.RawMessage(body))
	}
	return out, last, rows.Err()
}

// RemoveEventCursors drops cursors of watchers no longer configured.
func (s *Store) RemoveEventCursors(ctx context.Context, keep []string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT url FROM event_cursors`)
	if err != nil {
		return err
	}
	var drop []string
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[k] = true
	}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		if !keepSet[u] {
			drop = append(drop, u)
		}
	}
	rows.Close()
	for _, u := range drop {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM event_cursors WHERE url = ?`, u); err != nil {
			return err
		}
	}
	return nil
}

// MinuteIP counts failed SSH logins of one address in one minute.
type MinuteIP struct {
	Minute int64
	IP     string
}

// AddFailedLogins adds counts of failed SSH logins.
func (s *Store) AddFailedLogins(ctx context.Context, counts map[MinuteIP]int) error {
	if len(counts) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, n := range counts {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO ssh_failed (minute, ip, n) VALUES (?, ?, ?)
			 ON CONFLICT (minute, ip) DO UPDATE SET n = n + excluded.n`, k.Minute, k.IP, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FailedLogins returns the failed logins since a time and the address with
// the most of them ("" when there are none).
func (s *Store) FailedLogins(ctx context.Context, since int64) (int, string, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(n), 0) FROM ssh_failed WHERE minute >= ?`, since).Scan(&total); err != nil {
		return 0, "", err
	}
	var ip string
	err := s.db.QueryRowContext(ctx,
		`SELECT ip FROM ssh_failed WHERE minute >= ? GROUP BY ip ORDER BY SUM(n) DESC, ip LIMIT 1`, since).Scan(&ip)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return total, ip, err
}

// FailedByIP returns failed logins per address since a time.
func (s *Store) FailedByIP(ctx context.Context, since int64) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ip, SUM(n) FROM ssh_failed WHERE minute >= ? GROUP BY ip`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var ip string
		var n int
		if err := rows.Scan(&ip, &n); err != nil {
			return nil, err
		}
		out[ip] = n
	}
	return out, rows.Err()
}

// RecordLogin stores a successful login as the last one and marks its
// address known. It reports whether the address was new.
func (s *Store) RecordLogin(ctx context.Context, at int64, user, ip string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var last int64
	err = tx.QueryRowContext(ctx, `SELECT last_at FROM ssh_known_ips WHERE ip = ?`, ip).Scan(&last)
	isNew := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isNew {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ssh_known_ips (ip, last_at) VALUES (?, ?)
		 ON CONFLICT (ip) DO UPDATE SET last_at = MAX(last_at, excluded.last_at)`, ip, at); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ssh_last_login (id, at, user, ip) VALUES (1, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET at = excluded.at, user = excluded.user, ip = excluded.ip
		 WHERE excluded.at >= ssh_last_login.at`, at, user, ip); err != nil {
		return false, err
	}
	return isNew, tx.Commit()
}

// LastLogin returns the newest successful login, or nil.
func (s *Store) LastLogin(ctx context.Context) (*contract.LastLogin, error) {
	var l contract.LastLogin
	err := s.db.QueryRowContext(ctx, `SELECT at, user, ip FROM ssh_last_login WHERE id = 1`).Scan(&l.At, &l.User, &l.IP)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// ErrorHit is one occurrence of an application error.
type ErrorHit struct {
	App         string
	Fingerprint string
	Type        string
	Message     string
	Location    string
	At          int64
}

// RecordErrors stores error occurrences and returns the hits whose
// fingerprint was not known yet (one per fingerprint).
func (s *Store) RecordErrors(ctx context.Context, hits []ErrorHit) ([]ErrorHit, error) {
	if len(hits) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var fresh []ErrorHit
	for _, h := range hits {
		var first int64
		err := tx.QueryRowContext(ctx, `SELECT first_at FROM error_groups WHERE app = ? AND fingerprint = ?`, h.App, h.Fingerprint).Scan(&first)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO error_groups (app, fingerprint, type, message, location, first_at, last_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				h.App, h.Fingerprint, h.Type, h.Message, h.Location, h.At, h.At); err != nil {
				return nil, err
			}
			fresh = append(fresh, h)
		case err != nil:
			return nil, err
		default:
			if _, err := tx.ExecContext(ctx,
				`UPDATE error_groups SET message = ?, last_at = MAX(last_at, ?), first_at = MIN(first_at, ?) WHERE app = ? AND fingerprint = ?`,
				h.Message, h.At, h.At, h.App, h.Fingerprint); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO error_hits (app, fingerprint, minute, n) VALUES (?, ?, ?, 1)
			 ON CONFLICT (app, fingerprint, minute) DO UPDATE SET n = n + 1`,
			h.App, h.Fingerprint, h.At/60*60); err != nil {
			return nil, err
		}
	}
	return fresh, tx.Commit()
}

// ErrorCount returns the errors of app since a time.
func (s *Store) ErrorCount(ctx context.Context, app string, since int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(n), 0) FROM error_hits WHERE app = ? AND minute >= ?`, app, since/60*60).Scan(&n)
	return n, err
}

// ErrorGroups returns the groups of app seen since a time, most frequent
// first.
func (s *Store) ErrorGroups(ctx context.Context, app string, since int64, limit int) ([]contract.ErrorGroup, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT g.fingerprint, g.type, g.message, g.location, SUM(h.n) AS c, g.first_at, g.last_at
		 FROM error_groups g JOIN error_hits h ON h.app = g.app AND h.fingerprint = g.fingerprint
		 WHERE g.app = ? AND h.minute >= ?
		 GROUP BY g.fingerprint ORDER BY c DESC, g.last_at DESC LIMIT ?`, app, since/60*60, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.ErrorGroup{}
	for rows.Next() {
		var g contract.ErrorGroup
		if err := rows.Scan(&g.Fingerprint, &g.Type, &g.Message, &g.Location, &g.Count, &g.FirstAt, &g.LastAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// HTTPCounts are request counts of one minute or window.
type HTTPCounts struct {
	Total, S2, S3, S4, S5 int64
}

// Add adds o to c.
func (c *HTTPCounts) Add(o HTTPCounts) {
	c.Total += o.Total
	c.S2 += o.S2
	c.S3 += o.S3
	c.S4 += o.S4
	c.S5 += o.S5
}

// AddHTTP adds request counts per minute start.
func (s *Store) AddHTTP(ctx context.Context, minutes map[int64]HTTPCounts) error {
	if len(minutes) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for t, c := range minutes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO http_minutes (t, total, s2, s3, s4, s5) VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT (t) DO UPDATE SET total = total + excluded.total, s2 = s2 + excluded.s2,
			 s3 = s3 + excluded.s3, s4 = s4 + excluded.s4, s5 = s5 + excluded.s5`,
			t, c.Total, c.S2, c.S3, c.S4, c.S5); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// HTTPSince sums request counts of minutes starting at or after since.
func (s *Store) HTTPSince(ctx context.Context, since int64) (HTTPCounts, error) {
	return s.HTTPBetween(ctx, since, math.MaxInt64)
}

// HTTPBetween sums request counts of minutes starting in [from, to).
func (s *Store) HTTPBetween(ctx context.Context, from, to int64) (HTTPCounts, error) {
	var c HTTPCounts
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(total), 0), COALESCE(SUM(s2), 0), COALESCE(SUM(s3), 0), COALESCE(SUM(s4), 0), COALESCE(SUM(s5), 0)
		 FROM http_minutes WHERE t >= ? AND t < ?`, from, to).Scan(&c.Total, &c.S2, &c.S3, &c.S4, &c.S5)
	return c, err
}

// HTTPBaseline returns the average requests per minute in the UTC hour of
// now over the 7 days before it, counting minutes without requests as zero.
// It returns nil until the oldest stored minute is at least 7 days before
// now.
func (s *Store) HTTPBaseline(ctx context.Context, now int64) (*float64, error) {
	var oldest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(t) FROM http_minutes`).Scan(&oldest); err != nil {
		return nil, err
	}
	hourStart := now / 3600 * 3600
	if !oldest.Valid || oldest.Int64 > now-7*86400 {
		return nil, nil
	}
	var sum int64
	for d := int64(1); d <= 7; d++ {
		from := hourStart - d*86400
		var n int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT COALESCE(SUM(total), 0) FROM http_minutes WHERE t >= ? AND t < ?`, from, from+3600).Scan(&n); err != nil {
			return nil, err
		}
		sum += n
	}
	avg := float64(sum) / (7 * 60)
	return &avg, nil
}

// PruneLogs deletes log-derived rows past their retention.
func (s *Store) PruneLogs(ctx context.Context, now time.Time) error {
	t := now.Unix()
	stmts := []struct {
		q   string
		arg int64
	}{
		{`DELETE FROM events WHERE at < ?`, t - int64(EventMaxAge/time.Second)},
		{`DELETE FROM ssh_failed WHERE minute < ?`, t - int64(FailedLoginRetention/time.Second)},
		{`DELETE FROM ssh_known_ips WHERE last_at < ?`, t - int64(KnownIPRetention/time.Second)},
		{`DELETE FROM error_hits WHERE minute < ?`, t - int64(25*time.Hour/time.Second)},
		{`DELETE FROM error_groups WHERE last_at < ?`, t - int64(ErrorGroupRetention/time.Second)},
		{`DELETE FROM http_minutes WHERE t < ?`, t - int64(HTTPRetention/time.Second)},
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, st.q, st.arg); err != nil {
			return err
		}
	}
	return nil
}
