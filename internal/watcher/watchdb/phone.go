package watchdb

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"

	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// Config returns the stored configuration body and revision, or
// ErrNotFound before the phone saved one.
func (s *Store) Config(ctx context.Context) ([]byte, int64, error) {
	var body string
	var rev int64
	err := s.db.QueryRowContext(ctx, `SELECT body, revision FROM config WHERE id = 1`).Scan(&body, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, ErrNotFound
	}
	return []byte(body), rev, err
}

// PutConfig stores a validated configuration when base is the current
// revision (0 when none is stored) and returns the stored body with the new
// revision. Otherwise it returns ErrConflict and changes nothing.
//
// Servers and apps that were in the previous configuration and are missing
// from the new one stop being monitored: their tokens, state, and checks are
// deleted and their alerts closed without a message. Names of registered
// servers follow the configuration.
func (s *Store) PutConfig(ctx context.Context, cfg wconfig.Config, raw []byte, base, now int64) ([]byte, int64, error) {
	var out []byte
	var rev int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var oldBody string
		var cur int64
		err := tx.QueryRowContext(ctx, `SELECT body, revision FROM config WHERE id = 1`).Scan(&oldBody, &cur)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if base != cur {
			return ErrConflict
		}
		rev = cur + 1
		if out, err = wconfig.WithRevision(raw, rev); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO config (id, revision, body, updated_at) VALUES (1, ?, ?, ?)
			 ON CONFLICT (id) DO UPDATE SET revision = excluded.revision, body = excluded.body, updated_at = excluded.updated_at`,
			rev, string(out), now); err != nil {
			return err
		}
		if oldBody != "" {
			old, err := wconfig.Parse([]byte(oldBody))
			if err == nil {
				for _, srv := range old.Servers {
					if _, ok := cfg.Server(srv.ID); !ok {
						if _, err := removeServer(ctx, tx, srv.ID, now); err != nil {
							return err
						}
					}
				}
				for _, a := range old.Apps {
					if _, ok := cfg.App(a.ID); !ok {
						if err := removeApp(ctx, tx, a.ID, now); err != nil {
							return err
						}
					}
				}
			}
		}
		for _, srv := range cfg.Servers {
			if _, err := tx.ExecContext(ctx, `UPDATE servers SET name = ? WHERE id = ?`, srv.Name, srv.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, rev, err
}

func removeApp(ctx context.Context, tx *sql.Tx, id string, now int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_state WHERE app_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM checks WHERE app_id = ?`, id); err != nil {
		return err
	}
	return closeAlerts(ctx, tx, "app", id, now)
}

// SetPairCode stores the hash of a new pairing code, replacing any other.
func (s *Store) SetPairCode(ctx context.Context, hash []byte, expiresAt int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO pair_code (id, hash, expires_at, failures) VALUES (1, ?, ?, 0)
		 ON CONFLICT (id) DO UPDATE SET hash = excluded.hash, expires_at = excluded.expires_at, failures = 0`,
		hash, expiresAt)
	return err
}

// Device is a paired phone.
type Device struct {
	ID         int64
	Name       string
	CreatedAt  int64
	LastSeenAt *int64
	PushToken  *string
}

// Pair redeems a pairing code. On a match the code is used up and a device
// with tokenHash is created. A wrong code counts as a failure; after
// maxFailures the code is deleted, so guessing a 6-digit code has a few
// chances in a million. A missing, expired, or wrong code gives ErrNotFound.
func (s *Store) Pair(ctx context.Context, codeHash []byte, name string, tokenHash []byte, now int64, maxFailures int) (int64, error) {
	var id int64
	matched := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var stored []byte
		var expires int64
		var failures int
		err := tx.QueryRowContext(ctx, `SELECT hash, expires_at, failures FROM pair_code WHERE id = 1`).Scan(&stored, &expires, &failures)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if expires <= now {
			_, err := tx.ExecContext(ctx, `DELETE FROM pair_code WHERE id = 1`)
			return err
		}
		if subtle.ConstantTimeCompare(stored, codeHash) != 1 {
			if failures+1 >= maxFailures {
				_, err = tx.ExecContext(ctx, `DELETE FROM pair_code WHERE id = 1`)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE pair_code SET failures = failures + 1 WHERE id = 1`)
			}
			return err
		}
		matched = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM pair_code WHERE id = 1`); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO devices (name, created_at, last_seen_at) VALUES (?, ?, ?)`, name, now, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tokens (hash, kind, subject, created_at) VALUES (?, ?, ?, ?)`, tokenHash, KindDevice, id, now)
		return err
	})
	if err == nil && !matched {
		err = ErrNotFound
	}
	return id, err
}

// DeviceByToken returns the device owning a phone token hash and records
// that it was seen, at most once a minute.
func (s *Store) DeviceByToken(ctx context.Context, hash []byte, now int64) (Device, error) {
	var d Device
	err := s.db.QueryRowContext(ctx,
		`SELECT d.id, d.name, d.created_at, d.last_seen_at, d.push_token FROM tokens t JOIN devices d ON d.id = CAST(t.subject AS INTEGER)
		 WHERE t.hash = ? AND t.kind = ?`, hash, KindDevice).
		Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastSeenAt, &d.PushToken)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, err
	}
	if d.LastSeenAt == nil || now-*d.LastSeenAt >= 60 {
		if _, err := s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at = ? WHERE id = ?`, now, d.ID); err != nil {
			return Device{}, err
		}
		d.LastSeenAt = &now
	}
	return d, nil
}

// Devices lists paired phones, oldest first.
func (s *Store) Devices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, last_seen_at, push_token FROM devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastSeenAt, &d.PushToken); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeDevice deletes a phone and its token. The next request with that
// token is rejected.
func (s *Store) RevokeDevice(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM tokens WHERE kind = ? AND CAST(subject AS INTEGER) = ?`, KindDevice, id)
		return err
	})
}

// SetPushToken stores or, with nil, clears the FCM token of a phone.
func (s *Store) SetPushToken(ctx context.Context, id int64, tok *string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET push_token = ? WHERE id = ?`, tok, id)
	return err
}
