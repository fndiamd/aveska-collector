// Package watchdb is the watcher's SQLite storage: servers, token hashes,
// the last heartbeat of every server, alerts, and the notification outbox.
package watchdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

// DefaultPath is the database location on the watcher VPS.
const DefaultPath = "/var/lib/aveska-watcher/watcher.db"

// Retention from docs/04-watcher.md.
const (
	AlertRetention   = 90 * 24 * time.Hour
	CheckRetention   = 30 * 24 * time.Hour
	MessageRetention = 7 * 24 * time.Hour
)

// Errors returned by the store.
var (
	// ErrNotFound means the row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrResolved means the alert is no longer firing.
	ErrResolved = errors.New("alert already resolved")
	// ErrConflict means the configuration revision is not the latest.
	ErrConflict = errors.New("revision conflict")
)

// Store wraps the database handle.
type Store struct {
	db *sql.DB
}

const schemaVersion = 4

var migrations = []string{
	`CREATE TABLE servers (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE tokens (
		hash BLOB PRIMARY KEY,
		kind TEXT NOT NULL,
		subject TEXT NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE INDEX tokens_subject ON tokens (kind, subject);
	CREATE TABLE server_state (
		server_id TEXT PRIMARY KEY REFERENCES servers (id) ON DELETE CASCADE,
		last_heartbeat_at INTEGER NOT NULL,
		sampled_at INTEGER NOT NULL,
		collector TEXT NOT NULL,
		cpu REAL,
		ram REAL,
		disk REAL,
		heartbeat TEXT NOT NULL
	);
	CREATE TABLE alerts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		rule TEXT NOT NULL,
		severity TEXT NOT NULL,
		target_type TEXT NOT NULL,
		target_id TEXT NOT NULL,
		status TEXT NOT NULL,
		title TEXT NOT NULL,
		body TEXT NOT NULL,
		pending_since INTEGER,
		started_at INTEGER,
		resolved_at INTEGER,
		notified_at INTEGER,
		muted_until INTEGER
	);
	CREATE UNIQUE INDEX alerts_active ON alerts (rule, target_type, target_id)
		WHERE status IN ('pending', 'firing');
	CREATE TABLE outbox (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		alert_id INTEGER,
		text TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		next_at INTEGER NOT NULL,
		sent_at INTEGER,
		failed_at INTEGER,
		last_error TEXT
	);
	CREATE INDEX outbox_due ON outbox (next_at) WHERE sent_at IS NULL AND failed_at IS NULL;`,

	// Tahap 4: phone API, URL checks, and one alert per service.
	`ALTER TABLE alerts ADD COLUMN subject TEXT NOT NULL DEFAULT '';
	DROP INDEX alerts_active;
	CREATE UNIQUE INDEX alerts_active ON alerts (rule, target_type, target_id, subject)
		WHERE status IN ('pending', 'firing');
	CREATE TABLE config (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		revision INTEGER NOT NULL,
		body TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE devices (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_seen_at INTEGER,
		push_token TEXT
	);
	CREATE TABLE pair_code (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		hash BLOB NOT NULL,
		expires_at INTEGER NOT NULL,
		failures INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE app_state (
		app_id TEXT PRIMARY KEY,
		checked_at INTEGER NOT NULL,
		ok INTEGER NOT NULL,
		fails INTEGER NOT NULL,
		first_fail_at INTEGER,
		http_status INTEGER,
		latency_ms INTEGER,
		error TEXT,
		ssl_expires_at INTEGER
	);
	CREATE TABLE checks (
		app_id TEXT NOT NULL,
		t INTEGER NOT NULL,
		ok INTEGER NOT NULL,
		http_status INTEGER,
		latency_ms INTEGER,
		error TEXT
	);
	CREATE INDEX checks_app_t ON checks (app_id, t);`,

	// Tahap 8: push to phones through FCM, Telegram as the other channel.
	`ALTER TABLE outbox ADD COLUMN level TEXT NOT NULL DEFAULT '';
	ALTER TABLE outbox ADD COLUMN telegram TEXT NOT NULL DEFAULT 'send';
	CREATE TABLE push_deliveries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		message_id INTEGER NOT NULL REFERENCES outbox (id) ON DELETE CASCADE,
		device_id INTEGER NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		next_at INTEGER NOT NULL,
		sent_at INTEGER,
		failed_at INTEGER,
		last_error TEXT
	);
	CREATE INDEX push_deliveries_message ON push_deliveries (message_id);
	CREATE INDEX push_deliveries_due ON push_deliveries (next_at) WHERE sent_at IS NULL AND failed_at IS NULL;`,

	// Tahap 9: events from the log readers, kept to drop repeats.
	`CREATE TABLE events_seen (
		server_id TEXT NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
		id TEXT NOT NULL,
		received_at INTEGER NOT NULL,
		PRIMARY KEY (server_id, id)
	) WITHOUT ROWID;
	CREATE INDEX events_seen_received ON events_seen (received_at);`,
}

// Open opens or creates the database (mode 0600, WAL) and migrates it.
func Open(ctx context.Context, path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	q := url.Values{
		"_journal_mode": {"WAL"},
		"_synchronous":  {"NORMAL"},
		"_busy_timeout": {"5000"},
		"_foreign_keys": {"1"},
		// Write transactions take the lock up front, so the CLI and serve
		// wait for each other instead of failing with SQLITE_BUSY.
		"_txlock": {"immediate"},
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenReadOnly opens an existing database for doctor. It never creates or
// migrates the file.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	q := url.Values{"_query_only": {"1"}, "_busy_timeout": {"5000"}}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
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

// Ping runs a trivial query, for the health check.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}

// Backup writes a consistent copy of the database to path, which must not
// exist yet.
func (s *Store) Backup(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if v > schemaVersion {
		return fmt.Errorf("database schema %d is newer than this binary (%d)", v, schemaVersion)
	}
	for ; v < schemaVersion; v++ {
		err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
				return fmt.Errorf("migration %d: %w", v+1, err)
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1))
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Token kinds.
const (
	KindVPS    = "vps"
	KindDevice = "device"
)

// Server is a monitored VPS known to the watcher.
type Server struct {
	ID        string
	Name      string
	CreatedAt int64
}

// SetServerToken creates the server when needed, sets its name when name is
// not empty, and replaces its token with hash. It reports whether the server
// is new.
func (s *Store) SetServerToken(ctx context.Context, id, name string, hash []byte, now int64) (bool, error) {
	created := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var cur string
		err := tx.QueryRowContext(ctx, `SELECT name FROM servers WHERE id = ?`, id).Scan(&cur)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			created = true
			if name == "" {
				name = id
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO servers (id, name, created_at) VALUES (?, ?, ?)`, id, name, now); err != nil {
				return err
			}
		case err != nil:
			return err
		case name != "" && name != cur:
			if _, err := tx.ExecContext(ctx, `UPDATE servers SET name = ? WHERE id = ?`, name, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE kind = ? AND subject = ?`, KindVPS, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tokens (hash, kind, subject, created_at) VALUES (?, ?, ?, ?)`, hash, KindVPS, id, now)
		return err
	})
	return created, err
}

// ServerByToken returns the server id owning a VPS token hash.
func (s *Store) ServerByToken(ctx context.Context, hash []byte) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT subject FROM tokens WHERE hash = ? AND kind = ?`, hash, KindVPS).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// RemoveServer deletes a server, its token and state, and closes its active
// alerts without a notification.
func (s *Store) RemoveServer(ctx context.Context, id string, now int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		ok, err := removeServer(ctx, tx, id, now)
		if err == nil && !ok {
			return ErrNotFound
		}
		return err
	})
}

func removeServer(ctx context.Context, tx *sql.Tx, id string, now int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE kind = ? AND subject = ?`, KindVPS, id); err != nil {
		return false, err
	}
	return n > 0, closeAlerts(ctx, tx, "server", id, now)
}

// closeAlerts drops pending alerts of a target and resolves firing ones
// without a message, for a target that is no longer monitored.
func closeAlerts(ctx context.Context, tx *sql.Tx, targetType, id string, now int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE target_type = ? AND target_id = ? AND status = 'pending'`, targetType, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE alerts SET status = 'resolved', resolved_at = ? WHERE target_type = ? AND target_id = ? AND status = 'firing'`, now, targetType, id)
	return err
}

// ServerState is a server with its last heartbeat. LastHeartbeatAt is nil
// until the first heartbeat arrives.
type ServerState struct {
	Server
	LastHeartbeatAt *int64
	SampledAt       int64
	Collector       string
	CPU, RAM, Disk  *float64
}

// Heartbeat is what SaveHeartbeat stores.
type Heartbeat struct {
	ReceivedAt     int64
	SampledAt      int64
	Collector      string
	CPU, RAM, Disk *float64
	Raw            []byte
}

// SaveHeartbeat records that a server was heard from at ReceivedAt. The
// values are kept only when SampledAt is newer than the stored sample, so a
// late or repeated heartbeat cannot replace fresher data. It reports whether
// the values were applied.
func (s *Store) SaveHeartbeat(ctx context.Context, serverID string, hb Heartbeat) (bool, error) {
	applied := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var last, sampled int64
		err := tx.QueryRowContext(ctx, `SELECT last_heartbeat_at, sampled_at FROM server_state WHERE server_id = ?`, serverID).Scan(&last, &sampled)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			applied = true
			_, err = tx.ExecContext(ctx,
				`INSERT INTO server_state (server_id, last_heartbeat_at, sampled_at, collector, cpu, ram, disk, heartbeat)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				serverID, hb.ReceivedAt, hb.SampledAt, hb.Collector, hb.CPU, hb.RAM, hb.Disk, string(hb.Raw))
			return err
		case err != nil:
			return err
		}
		last = max(last, hb.ReceivedAt)
		if hb.SampledAt <= sampled {
			_, err = tx.ExecContext(ctx, `UPDATE server_state SET last_heartbeat_at = ? WHERE server_id = ?`, last, serverID)
			return err
		}
		applied = true
		_, err = tx.ExecContext(ctx,
			`UPDATE server_state SET last_heartbeat_at = ?, sampled_at = ?, collector = ?, cpu = ?, ram = ?, disk = ?, heartbeat = ?
			 WHERE server_id = ?`,
			last, hb.SampledAt, hb.Collector, hb.CPU, hb.RAM, hb.Disk, string(hb.Raw), serverID)
		return err
	})
	return applied, err
}

// Servers returns every server with its state, ordered by id.
func (s *Store) Servers(ctx context.Context) ([]ServerState, error) {
	return s.servers(ctx, "")
}

// ServerByID returns one server with its state.
func (s *Store) ServerByID(ctx context.Context, id string) (ServerState, error) {
	list, err := s.servers(ctx, id)
	if err != nil {
		return ServerState{}, err
	}
	if len(list) == 0 {
		return ServerState{}, ErrNotFound
	}
	return list[0], nil
}

func (s *Store) servers(ctx context.Context, id string) ([]ServerState, error) {
	q := `SELECT s.id, s.name, s.created_at, st.last_heartbeat_at, COALESCE(st.sampled_at, 0), COALESCE(st.collector, ''), st.cpu, st.ram, st.disk
		FROM servers s LEFT JOIN server_state st ON st.server_id = s.id`
	var args []any
	if id != "" {
		q += ` WHERE s.id = ?`
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY s.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ServerState
	for rows.Next() {
		var st ServerState
		if err := rows.Scan(&st.ID, &st.Name, &st.CreatedAt, &st.LastHeartbeatAt, &st.SampledAt, &st.Collector, &st.CPU, &st.RAM, &st.Disk); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// Alert statuses.
const (
	StatusPending  = "pending"
	StatusFiring   = "firing"
	StatusResolved = "resolved"
)

// Alert is one row of the alert history. Only one pending or firing alert
// exists per rule and target.
type Alert struct {
	ID         int64
	Rule       string
	Severity   string
	TargetType string
	TargetID   string
	// Subject tells apart alerts of one rule on one target, such as the
	// systemd unit of a stopped service. Empty for most rules.
	Subject      string
	Status       string
	Title        string
	Body         string
	PendingSince *int64
	StartedAt    *int64
	ResolvedAt   *int64
	NotifiedAt   *int64
	MutedUntil   *int64
}

const alertCols = `id, rule, severity, target_type, target_id, subject, status, title, body, pending_since, started_at, resolved_at, notified_at, muted_until`

func scanAlert(r interface{ Scan(...any) error }) (Alert, error) {
	var a Alert
	err := r.Scan(&a.ID, &a.Rule, &a.Severity, &a.TargetType, &a.TargetID, &a.Subject, &a.Status, &a.Title, &a.Body,
		&a.PendingSince, &a.StartedAt, &a.ResolvedAt, &a.NotifiedAt, &a.MutedUntil)
	return a, err
}

// ActiveAlert returns the pending or firing alert for a rule, target, and
// subject.
func (s *Store) ActiveAlert(ctx context.Context, rule, targetType, targetID, subject string) (Alert, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx,
		`SELECT `+alertCols+` FROM alerts WHERE rule = ? AND target_type = ? AND target_id = ? AND subject = ? AND status IN ('pending', 'firing')`,
		rule, targetType, targetID, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	return a, err
}

// ActiveAlertsFor returns the pending and firing alerts of a rule on a
// target, whatever their subject.
func (s *Store) ActiveAlertsFor(ctx context.Context, rule, targetType, targetID string) ([]Alert, error) {
	return s.queryAlerts(ctx,
		`SELECT `+alertCols+` FROM alerts WHERE rule = ? AND target_type = ? AND target_id = ? AND status IN ('pending', 'firing') ORDER BY id`,
		rule, targetType, targetID)
}

// AlertByID returns one alert.
func (s *Store) AlertByID(ctx context.Context, id int64) (Alert, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx, `SELECT `+alertCols+` FROM alerts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	return a, err
}

// AlertPage returns firing and resolved alerts with an id below before
// (0 = newest), newest first. Pending alerts are not shown: they vanish
// without a trace when the value drops in time.
func (s *Store) AlertPage(ctx context.Context, before int64, limit int) ([]Alert, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	return s.queryAlerts(ctx,
		`SELECT `+alertCols+` FROM alerts WHERE id < ? AND status IN ('firing', 'resolved') ORDER BY id DESC LIMIT ?`,
		before, limit)
}

// Mute sets or clears (until nil) the mute of a firing alert.
func (s *Store) Mute(ctx context.Context, id int64, until *int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM alerts WHERE id = ?`, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && status == StatusPending) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != StatusFiring {
			return ErrResolved
		}
		_, err = tx.ExecContext(ctx, `UPDATE alerts SET muted_until = ? WHERE id = ?`, until, id)
		return err
	})
}

func (s *Store) queryAlerts(ctx context.Context, q string, args ...any) ([]Alert, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Alerts returns alerts newest first. With activeOnly, only pending and
// firing ones.
func (s *Store) Alerts(ctx context.Context, activeOnly bool, limit int) ([]Alert, error) {
	q := `SELECT ` + alertCols + ` FROM alerts`
	if activeOnly {
		q += ` WHERE status IN ('pending', 'firing')`
	}
	return s.queryAlerts(ctx, q+` ORDER BY id DESC LIMIT ?`, limit)
}

// Change is one alert transition: the alert row to write and, optionally,
// a message to queue in the same transaction.
type Change struct {
	Alert   Alert
	Delete  bool
	Message string
	Now     int64
	// Level is what the message says: a severity, "resolved", or "summary".
	Level string
	// Push queues the message for every phone with a push token.
	Push bool
	// Telegram is TelegramSend, TelegramFallback, or TelegramNone. Empty
	// means TelegramSend.
	Telegram string
}

// How a queued message uses Telegram.
const (
	// TelegramSend always sends it.
	TelegramSend = "send"
	// TelegramFallback sends it only when no phone got it by push.
	TelegramFallback = "fallback"
	// TelegramNone never sends it; the row exists for push only.
	TelegramNone = "none"
)

// Apply writes an alert change. A new alert (ID 0) is inserted and its id
// is returned.
func (s *Store) Apply(ctx context.Context, c Change) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) (err error) {
		id, err = applyChange(ctx, tx, c)
		return err
	})
	return id, err
}

// ApplyAll writes several alert changes in one transaction: all or none.
func (s *Store) ApplyAll(ctx context.Context, changes []Change) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, c := range changes {
			if _, err := applyChange(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyChange(ctx context.Context, tx *sql.Tx, c Change) (int64, error) {
	a := c.Alert
	id := a.ID
	switch {
	case c.Delete:
		_, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE id = ?`, a.ID)
		return id, err
	case a.ID == 0:
		res, err := tx.ExecContext(ctx,
			`INSERT INTO alerts (rule, severity, target_type, target_id, subject, status, title, body, pending_since, started_at, resolved_at, notified_at, muted_until)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Rule, a.Severity, a.TargetType, a.TargetID, a.Subject, a.Status, a.Title, a.Body, a.PendingSince, a.StartedAt, a.ResolvedAt, a.NotifiedAt, a.MutedUntil)
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	default:
		_, err := tx.ExecContext(ctx,
			`UPDATE alerts SET severity = ?, status = ?, title = ?, body = ?, pending_since = ?, started_at = ?, resolved_at = ?, notified_at = ?, muted_until = ?
			 WHERE id = ?`,
			a.Severity, a.Status, a.Title, a.Body, a.PendingSince, a.StartedAt, a.ResolvedAt, a.NotifiedAt, a.MutedUntil, a.ID)
		if err != nil {
			return id, err
		}
	}
	if c.Message == "" {
		return id, nil
	}
	return id, enqueue(ctx, tx, &id, c.Message, c.Level, c.Telegram, c.Now, c.Push, nil)
}

// enqueue inserts a message and its push deliveries: one per phone with a
// push token when allDevices, otherwise one per id in devices.
func enqueue(ctx context.Context, tx *sql.Tx, alertID *int64, text, level, telegram string, now int64, allDevices bool, devices []int64) error {
	if telegram == "" {
		telegram = TelegramSend
	}
	var sentAt *int64
	if telegram == TelegramNone {
		sentAt = &now // nothing to send to Telegram; pruned like a sent row
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO outbox (alert_id, text, level, telegram, created_at, next_at, sent_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		alertID, text, level, telegram, now, now, sentAt)
	if err != nil {
		return err
	}
	msgID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if allDevices {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO push_deliveries (message_id, device_id, next_at) SELECT ?, id, ? FROM devices WHERE push_token IS NOT NULL ORDER BY id`,
			msgID, now)
		return err
	}
	for _, d := range devices {
		if _, err := tx.ExecContext(ctx, `INSERT INTO push_deliveries (message_id, device_id, next_at) VALUES (?, ?, ?)`, msgID, d, now); err != nil {
			return err
		}
	}
	return nil
}

// Message is a queued notification.
type Message struct {
	ID        int64
	AlertID   *int64
	Text      string
	CreatedAt int64
	Attempts  int
	// Telegram is TelegramSend or TelegramFallback.
	Telegram string
}

// Enqueue queues a Telegram message that belongs to no alert.
func (s *Store) Enqueue(ctx context.Context, text string, now int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return enqueue(ctx, tx, nil, text, "", TelegramSend, now, false, nil)
	})
}

// EnqueueTest queues a test notification for Telegram when telegram is
// set and for push to the given phones.
func (s *Store) EnqueueTest(ctx context.Context, text string, now int64, telegram bool, devices []int64) error {
	mode := TelegramNone
	if telegram {
		mode = TelegramSend
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		return enqueue(ctx, tx, nil, text, LevelTest, mode, now, false, devices)
	})
}

// NextMessage returns the oldest unsent message, due or not, so messages
// leave in the order they were queued.
func (s *Store) NextMessage(ctx context.Context) (Message, int64, error) {
	var m Message
	var next int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, alert_id, text, created_at, attempts, next_at, telegram FROM outbox
		 WHERE sent_at IS NULL AND failed_at IS NULL ORDER BY id LIMIT 1`).
		Scan(&m.ID, &m.AlertID, &m.Text, &m.CreatedAt, &m.Attempts, &next, &m.Telegram)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, 0, ErrNotFound
	}
	return m, next, err
}

// Messages returns every queued message, sent or not, oldest first.
func (s *Store) Messages(ctx context.Context) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, alert_id, text, created_at, attempts, telegram FROM outbox ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.AlertID, &m.Text, &m.CreatedAt, &m.Attempts, &m.Telegram); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkSent records a delivered message.
func (s *Store) MarkSent(ctx context.Context, id, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET sent_at = ?, attempts = attempts + 1, last_error = NULL WHERE id = ?`, now, id)
	return err
}

// MarkRetry records a failed attempt and when to try again.
func (s *Store) MarkRetry(ctx context.Context, id, nextAt int64, errText string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET attempts = attempts + 1, next_at = ?, last_error = ? WHERE id = ?`, nextAt, errText, id)
	return err
}

// MarkFailed gives up on a message.
func (s *Store) MarkFailed(ctx context.Context, id, now int64, errText string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET attempts = attempts + 1, failed_at = ?, last_error = ? WHERE id = ?`, now, errText, id)
	return err
}

// OutboxStats counts messages waiting and messages given up since a time.
type OutboxStats struct {
	Waiting   int
	Failed    int
	LastError string
}

// Outbox summarises the queue for doctor.
func (s *Store) Outbox(ctx context.Context, since int64) (OutboxStats, error) {
	var st OutboxStats
	var lastErr sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT
			(SELECT COUNT(*) FROM outbox WHERE sent_at IS NULL AND failed_at IS NULL),
			(SELECT COUNT(*) FROM outbox WHERE failed_at >= ?),
			(SELECT last_error FROM outbox WHERE last_error IS NOT NULL AND (failed_at >= ? OR (sent_at IS NULL AND failed_at IS NULL)) ORDER BY id DESC LIMIT 1)`,
		since, since).Scan(&st.Waiting, &st.Failed, &lastErr)
	st.LastError = lastErr.String
	return st, err
}

// Prune deletes resolved alerts, URL checks, and finished messages past
// retention, and an expired pairing code.
func (s *Store) Prune(ctx context.Context, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE status = 'resolved' AND resolved_at < ?`, now.Add(-AlertRetention).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM checks WHERE t < ?`, now.Add(-CheckRetention).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM pair_code WHERE expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM events_seen WHERE received_at < ?`, now.Add(-EventRetention).Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE COALESCE(sent_at, failed_at) < ?`, now.Add(-MessageRetention).Unix())
		return err
	})
}

// EventRetention is how long event ids are remembered. Collectors drop
// events after a day, so a repeat is never older than that.
const EventRetention = 7 * 24 * time.Hour

// MarkEvent records an event id of a server and reports whether it is new.
func (s *Store) MarkEvent(ctx context.Context, serverID, id string, now int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO events_seen (server_id, id, received_at) VALUES (?, ?, ?)`, serverID, id, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
