// Package store keeps samples in SQLite (pure Go driver, WAL mode). The serve
// process writes; query processes open the same file read-only.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	_ "modernc.org/sqlite"
)

// DefaultPath is the database location on a VPS.
const DefaultPath = "/var/lib/aveska/metrics.db"

// Retention is how long samples are kept.
const Retention = 7 * 24 * time.Hour

// busyTimeoutMS bounds how long a statement waits on a locked database.
const busyTimeoutMS = 5000

// ErrNoData means the collector has not stored a snapshot yet.
var ErrNoData = errors.New("no data yet")

// Sample is one row of chart data. Nil means the value could not be read.
type Sample struct {
	T              int64
	CPU, RAM, Disk *float64
	NetRx, NetTx   *float64
}

// Store wraps the database handle.
type Store struct {
	db *sql.DB
}

const schemaVersion = 3

var migrations = []string{
	`CREATE TABLE samples (
		t INTEGER PRIMARY KEY,
		cpu REAL,
		ram REAL,
		disk REAL,
		net_rx REAL,
		net_tx REAL
	);
	CREATE TABLE latest (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		t INTEGER NOT NULL,
		snapshot TEXT NOT NULL
	);`,

	// Tahap 9: log readers and the event queue.
	`CREATE TABLE log_positions (
		key TEXT PRIMARY KEY,
		inode INTEGER NOT NULL DEFAULT 0,
		offset INTEGER NOT NULL DEFAULT 0,
		head_len INTEGER NOT NULL DEFAULT 0,
		head_sum INTEGER NOT NULL DEFAULT 0,
		cursor TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE events (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		at INTEGER NOT NULL,
		body TEXT NOT NULL
	);
	CREATE TABLE event_cursors (
		url TEXT PRIMARY KEY,
		seq INTEGER NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		next_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE ssh_failed (
		minute INTEGER NOT NULL,
		ip TEXT NOT NULL,
		n INTEGER NOT NULL,
		PRIMARY KEY (minute, ip)
	) WITHOUT ROWID;
	CREATE TABLE ssh_known_ips (
		ip TEXT PRIMARY KEY,
		last_at INTEGER NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE ssh_last_login (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		at INTEGER NOT NULL,
		user TEXT NOT NULL,
		ip TEXT NOT NULL
	);
	CREATE TABLE error_groups (
		app TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		type TEXT NOT NULL,
		message TEXT NOT NULL,
		location TEXT NOT NULL,
		first_at INTEGER NOT NULL,
		last_at INTEGER NOT NULL,
		PRIMARY KEY (app, fingerprint)
	) WITHOUT ROWID;
	CREATE TABLE error_hits (
		app TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		minute INTEGER NOT NULL,
		n INTEGER NOT NULL,
		PRIMARY KEY (app, fingerprint, minute)
	) WITHOUT ROWID;
	CREATE INDEX error_hits_minute ON error_hits (minute);
	CREATE TABLE http_minutes (
		t INTEGER PRIMARY KEY,
		total INTEGER NOT NULL,
		s2 INTEGER NOT NULL,
		s3 INTEGER NOT NULL,
		s4 INTEGER NOT NULL,
		s5 INTEGER NOT NULL
	);`,

	// Tahap 11: the last package check.
	`CREATE TABLE packages (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		checked_at INTEGER NOT NULL,
		body TEXT NOT NULL
	);`,
}

func dsn(path string, params url.Values) string {
	params.Set("_busy_timeout", fmt.Sprint(busyTimeoutMS))
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + params.Encode()
}

// Open opens the database for writing, creating it with mode 0600 and
// applying migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", dsn(path, url.Values{
		"_journal_mode": {"WAL"},
		"_synchronous":  {"NORMAL"},
	}))
	if err != nil {
		return nil, err
	}
	// One writer connection avoids lock contention inside the process.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenReadOnly opens an existing database for queries. It never creates the
// file.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, url.Values{"_query_only": {"1"}}))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if v > schemaVersion {
		return fmt.Errorf("database schema %d is newer than this binary (%d)", v, schemaVersion)
	}
	for ; v < schemaVersion; v++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Save stores a chart sample and the full snapshot JSON in one transaction.
func (s *Store) Save(ctx context.Context, smp Sample, snapshot []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO samples (t, cpu, ram, disk, net_rx, net_tx) VALUES (?, ?, ?, ?, ?, ?)`,
		smp.T, smp.CPU, smp.RAM, smp.Disk, smp.NetRx, smp.NetTx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO latest (id, t, snapshot) VALUES (1, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET t = excluded.t, snapshot = excluded.snapshot`,
		smp.T, string(snapshot)); err != nil {
		return err
	}
	return tx.Commit()
}

// Latest returns the most recent snapshot JSON.
func (s *Store) Latest(ctx context.Context) ([]byte, error) {
	var snap string
	err := s.db.QueryRowContext(ctx, `SELECT snapshot FROM latest WHERE id = 1`).Scan(&snap)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoData
	}
	if err != nil {
		return nil, err
	}
	return []byte(snap), nil
}

// SavePackages replaces the last package check.
func (s *Store) SavePackages(ctx context.Context, checkedAt int64, body []byte) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO packages (id, checked_at, body) VALUES (1, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET checked_at = excluded.checked_at, body = excluded.body`,
		checkedAt, string(body))
	return err
}

// Packages returns the last package check, or ErrNoData before the first.
func (s *Store) Packages(ctx context.Context) ([]byte, error) {
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body FROM packages WHERE id = 1`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoData
	}
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

// Prune deletes samples older than before and returns how many were removed.
func (s *Store) Prune(ctx context.Context, before int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM samples WHERE t < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// metricExpr maps a history metric to a fixed SQL expression. Only these keys
// reach SQL; the metric name itself is never interpolated.
var metricExpr = map[string]string{
	"cpu":  "cpu",
	"ram":  "ram",
	"disk": "disk",
	"net":  "net_rx + net_tx",
}

// History returns buckets of width step starting at start, with the average
// and maximum of metric in each. Buckets without readable values are omitted.
func (s *Store) History(ctx context.Context, metric string, start, step int64) ([]contract.Point, error) {
	expr, ok := metricExpr[metric]
	if !ok || step <= 0 {
		return nil, fmt.Errorf("unknown metric %q", metric)
	}
	q := `SELECT (t - ?1) / ?2 AS b, AVG(v), MAX(v) FROM (
			SELECT t, ` + expr + ` AS v FROM samples WHERE t >= ?1
		) WHERE v IS NOT NULL GROUP BY b ORDER BY b`
	rows, err := s.db.QueryContext(ctx, q, start, step)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []contract.Point{}
	for rows.Next() {
		var b int64
		var avg, max float64
		if err := rows.Scan(&b, &avg, &max); err != nil {
			return nil, err
		}
		points = append(points, contract.Point{T: start + b*step, Avg: avg, Max: max})
	}
	return points, rows.Err()
}
