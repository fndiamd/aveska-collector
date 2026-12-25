package watchdb

import (
	"context"
	"database/sql"
	"errors"
)

// Message levels besides the alert severities.
const (
	LevelResolved = "resolved"
	LevelSummary  = "summary"
	LevelTest     = "test"
)

// PushDelivery is one queued message for one phone, with what the push
// needs: the phone's current token and the alert the message is about.
type PushDelivery struct {
	ID        int64
	MessageID int64
	DeviceID  int64
	// Token is nil when the phone turned push off or was revoked.
	Token     *string
	Text      string
	Level     string
	CreatedAt int64
	Attempts  int
	NextAt    int64
	// Alert fields are empty for a message without an alert.
	AlertID    *int64
	TargetType string
	TargetID   string
}

// PendingPushes returns every unsent delivery, oldest first, due or not, so
// the dispatcher can keep the order per phone.
func (s *Store) PendingPushes(ctx context.Context) ([]PushDelivery, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.id, p.message_id, p.device_id, d.push_token, o.text, o.level, o.created_at, p.attempts, p.next_at,
			o.alert_id, COALESCE(a.target_type, ''), COALESCE(a.target_id, '')
		 FROM push_deliveries p
		 JOIN outbox o ON o.id = p.message_id
		 LEFT JOIN devices d ON d.id = p.device_id
		 LEFT JOIN alerts a ON a.id = o.alert_id
		 WHERE p.sent_at IS NULL AND p.failed_at IS NULL
		 ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushDelivery
	for rows.Next() {
		var p PushDelivery
		if err := rows.Scan(&p.ID, &p.MessageID, &p.DeviceID, &p.Token, &p.Text, &p.Level, &p.CreatedAt, &p.Attempts, &p.NextAt,
			&p.AlertID, &p.TargetType, &p.TargetID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MarkPushSent records a delivery FCM accepted.
func (s *Store) MarkPushSent(ctx context.Context, id, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_deliveries SET sent_at = ?, attempts = attempts + 1, last_error = NULL WHERE id = ?`, now, id)
	return err
}

// MarkPushRetry records a failed attempt and when to try again.
func (s *Store) MarkPushRetry(ctx context.Context, id, nextAt int64, errText string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_deliveries SET attempts = attempts + 1, next_at = ?, last_error = ? WHERE id = ?`, nextAt, errText, id)
	return err
}

// MarkPushFailed gives up on a delivery.
func (s *Store) MarkPushFailed(ctx context.Context, id, now int64, errText string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_deliveries SET attempts = attempts + 1, failed_at = ?, last_error = ? WHERE id = ?`, now, errText, id)
	return err
}

// DropPushToken clears a token FCM no longer knows, unless the phone has
// sent a new one meanwhile, and gives up the phone's other deliveries.
func (s *Store) DropPushToken(ctx context.Context, deviceID int64, token string, now int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE devices SET push_token = NULL WHERE id = ? AND push_token = ?`, deviceID, token)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE push_deliveries SET failed_at = ?, last_error = 'token FCM tidak terdaftar'
			 WHERE device_id = ? AND sent_at IS NULL AND failed_at IS NULL`, now, deviceID)
		return err
	})
}

// PushOutcome tells how the push deliveries of a message went: delivered
// when FCM accepted at least one, waiting when none was accepted yet and
// some are still being tried.
func (s *Store) PushOutcome(ctx context.Context, messageID int64) (delivered, waiting bool, err error) {
	var sent, open int
	err = s.db.QueryRowContext(ctx,
		`SELECT
			COUNT(*) FILTER (WHERE sent_at IS NOT NULL),
			COUNT(*) FILTER (WHERE sent_at IS NULL AND failed_at IS NULL)
		 FROM push_deliveries WHERE message_id = ?`, messageID).Scan(&sent, &open)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	return sent > 0, sent == 0 && open > 0, err
}

// MarkSkipped closes a fallback message that push already delivered.
func (s *Store) MarkSkipped(ctx context.Context, id, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET sent_at = ?, last_error = 'terkirim lewat push' WHERE id = ?`, now, id)
	return err
}

// PushStats summarises push deliveries for doctor.
type PushStats struct {
	Waiting   int
	Failed    int
	LastError string
}

// Pushes summarises push deliveries since a time.
func (s *Store) Pushes(ctx context.Context, since int64) (PushStats, error) {
	var st PushStats
	var lastErr sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT
			(SELECT COUNT(*) FROM push_deliveries WHERE sent_at IS NULL AND failed_at IS NULL),
			(SELECT COUNT(*) FROM push_deliveries WHERE failed_at >= ?),
			(SELECT last_error FROM push_deliveries WHERE last_error IS NOT NULL AND (failed_at >= ? OR (sent_at IS NULL AND failed_at IS NULL)) ORDER BY id DESC LIMIT 1)`,
		since, since).Scan(&st.Waiting, &st.Failed, &lastErr)
	st.LastError = lastErr.String
	return st, err
}
