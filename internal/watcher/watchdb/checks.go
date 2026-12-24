package watchdb

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

// Check error kinds from docs/04-watcher.md.
const (
	CheckDNS     = "dns"
	CheckTLS     = "tls"
	CheckTimeout = "timeout"
	CheckConnect = "connect"
	CheckHTTP    = "http"
)

// CheckResult is one URL check.
type CheckResult struct {
	At           int64
	OK           bool
	HTTPStatus   *int
	LatencyMs    *int
	Error        string // empty when OK
	SSLExpiresAt *int64
}

// AppState is the latest check of an app. Fails counts failed checks in a
// row and FirstFailAt is when that run started.
type AppState struct {
	AppID        string
	CheckedAt    int64
	OK           bool
	Fails        int
	FirstFailAt  *int64
	HTTPStatus   *int
	LatencyMs    *int
	Error        *string
	SSLExpiresAt *int64
}

// SaveCheck records a check and returns the new state of the app. The last
// known certificate expiry is kept when a check could not read one.
func (s *Store) SaveCheck(ctx context.Context, appID string, r CheckResult) (AppState, error) {
	var st AppState
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var errText *string
		if r.Error != "" {
			errText = &r.Error
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO checks (app_id, t, ok, http_status, latency_ms, error) VALUES (?, ?, ?, ?, ?, ?)`,
			appID, r.At, r.OK, r.HTTPStatus, r.LatencyMs, errText); err != nil {
			return err
		}
		prev, err := appState(ctx, tx, appID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		st = AppState{AppID: appID, CheckedAt: r.At, OK: r.OK, HTTPStatus: r.HTTPStatus, LatencyMs: r.LatencyMs, Error: errText, SSLExpiresAt: r.SSLExpiresAt}
		if st.SSLExpiresAt == nil {
			st.SSLExpiresAt = prev.SSLExpiresAt
		}
		if !r.OK {
			st.Fails = prev.Fails + 1
			st.FirstFailAt = prev.FirstFailAt
			if st.FirstFailAt == nil || prev.Fails == 0 {
				st.FirstFailAt = &r.At
			}
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO app_state (app_id, checked_at, ok, fails, first_fail_at, http_status, latency_ms, error, ssl_expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (app_id) DO UPDATE SET checked_at = excluded.checked_at, ok = excluded.ok, fails = excluded.fails,
			 first_fail_at = excluded.first_fail_at, http_status = excluded.http_status, latency_ms = excluded.latency_ms,
			 error = excluded.error, ssl_expires_at = excluded.ssl_expires_at`,
			appID, st.CheckedAt, st.OK, st.Fails, st.FirstFailAt, st.HTTPStatus, st.LatencyMs, st.Error, st.SSLExpiresAt)
		return err
	})
	return st, err
}

const appStateCols = `app_id, checked_at, ok, fails, first_fail_at, http_status, latency_ms, error, ssl_expires_at`

func scanAppState(r interface{ Scan(...any) error }) (AppState, error) {
	var st AppState
	err := r.Scan(&st.AppID, &st.CheckedAt, &st.OK, &st.Fails, &st.FirstFailAt, &st.HTTPStatus, &st.LatencyMs, &st.Error, &st.SSLExpiresAt)
	return st, err
}

func appState(ctx context.Context, tx *sql.Tx, appID string) (AppState, error) {
	st, err := scanAppState(tx.QueryRowContext(ctx, `SELECT `+appStateCols+` FROM app_state WHERE app_id = ?`, appID))
	if errors.Is(err, sql.ErrNoRows) {
		return AppState{}, ErrNotFound
	}
	return st, err
}

// AppStates returns the latest check of every app, by app id.
func (s *Store) AppStates(ctx context.Context) (map[string]AppState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+appStateCols+` FROM app_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AppState{}
	for rows.Next() {
		st, err := scanAppState(rows)
		if err != nil {
			return nil, err
		}
		out[st.AppID] = st
	}
	return out, rows.Err()
}

// Uptime returns the percentage of successful checks since a time, by app
// id, rounded to one decimal. Apps without checks are missing.
func (s *Store) Uptime(ctx context.Context, since int64) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT app_id, AVG(ok) FROM checks WHERE t >= ? GROUP BY app_id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var id string
		var avg float64
		if err := rows.Scan(&id, &avg); err != nil {
			return nil, err
		}
		out[id] = round1(avg * 100)
	}
	return out, rows.Err()
}

// HistoryPoint is one bucket of an app's uptime history. LatencyMs is the
// mean of successful checks, nil when none succeeded.
type HistoryPoint struct {
	T         int64
	Uptime    float64
	LatencyMs *int
}

// AppHistory groups the checks of an app since a time into buckets of step
// seconds aligned to multiples of step. Buckets without checks are left out.
func (s *Store) AppHistory(ctx context.Context, appID string, since, step int64) ([]HistoryPoint, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT (t / ?) * ? AS b, AVG(ok), AVG(CASE WHEN ok THEN latency_ms END)
		 FROM checks WHERE app_id = ? AND t >= ? GROUP BY b ORDER BY b`,
		step, step, appID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryPoint
	for rows.Next() {
		var p HistoryPoint
		var up float64
		var lat sql.NullFloat64
		if err := rows.Scan(&p.T, &up, &lat); err != nil {
			return nil, err
		}
		p.Uptime = round1(up * 100)
		if lat.Valid {
			v := int(math.Round(lat.Float64))
			p.LatencyMs = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
