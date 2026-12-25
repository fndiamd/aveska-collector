package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, text string) error
}

// Retry policy: the delay doubles from RetryFirst up to RetryMax, and a
// message older than GiveUpAfter is dropped.
const (
	RetryFirst  = 30 * time.Second
	RetryMax    = 30 * time.Minute
	GiveUpAfter = 24 * time.Hour
	// PollEvery is how often the queue is checked without a wake-up.
	PollEvery = 5 * time.Second
)

// Dispatcher sends queued messages in order, one at a time.
type Dispatcher struct {
	st     *watchdb.Store
	sender Sender
	now    func() time.Time
	log    *slog.Logger
	wake   chan struct{}
}

// NewDispatcher returns a dispatcher. A nil sender drops every message
// with a note, so a watcher without Telegram does not pile up a queue.
func NewDispatcher(st *watchdb.Store, sender Sender, now func() time.Time, log *slog.Logger) *Dispatcher {
	if now == nil {
		now = time.Now
	}
	return &Dispatcher{st: st, sender: sender, now: now, log: log, wake: make(chan struct{}, 1)}
}

// Wake asks Run to look at the queue now. It never blocks.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run delivers messages until ctx ends.
func (d *Dispatcher) Run(ctx context.Context) {
	t := time.NewTicker(PollEvery)
	defer t.Stop()
	for {
		if err := d.Flush(ctx); err != nil && ctx.Err() == nil {
			d.log.Error("notification queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.wake:
		}
	}
}

// Flush sends every message that is due, oldest first, and stops at the
// first one that has to wait, so a recovery never arrives before its alert.
func (d *Dispatcher) Flush(ctx context.Context) error {
	for ctx.Err() == nil {
		m, next, err := d.st.NextMessage(ctx)
		if errors.Is(err, watchdb.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now := d.now()
		if next > now.Unix() {
			return nil
		}
		if m.Telegram == watchdb.TelegramFallback {
			delivered, waiting, err := d.st.PushOutcome(ctx, m.ID)
			if err != nil {
				return err
			}
			if delivered {
				if err := d.st.MarkSkipped(ctx, m.ID, now.Unix()); err != nil {
					return err
				}
				continue
			}
			if waiting && now.Sub(time.Unix(m.CreatedAt, 0)) < FallbackAfter {
				return nil // push may still get through; keep the order
			}
		}
		if d.sender == nil {
			if err := d.st.MarkFailed(ctx, m.ID, now.Unix(), "Telegram belum diatur"); err != nil {
				return err
			}
			d.log.Warn("notification dropped, no channel configured", "message", m.ID)
			continue
		}
		err = d.sender.Send(ctx, m.Text)
		if err == nil {
			if err := d.st.MarkSent(ctx, m.ID, now.Unix()); err != nil {
				return err
			}
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if now.Sub(time.Unix(m.CreatedAt, 0)) >= GiveUpAfter {
			d.log.Error("notification given up", "message", m.ID, "attempts", m.Attempts+1, "err", err)
			if err := d.st.MarkFailed(ctx, m.ID, now.Unix(), err.Error()); err != nil {
				return err
			}
			continue
		}
		delay := backoff(m.Attempts)
		var ra *RetryAfterError
		if errors.As(err, &ra) && ra.After > delay {
			delay = ra.After
		}
		if m.Attempts == 0 {
			d.log.Warn("notification failed, will retry", "message", m.ID, "err", err)
		}
		return d.st.MarkRetry(ctx, m.ID, now.Add(delay).Unix(), err.Error())
	}
	return nil
}

// backoff returns the wait after attempts failed tries (0 = first failure).
func backoff(attempts int) time.Duration {
	d := RetryFirst
	for range attempts {
		d *= 2
		if d >= RetryMax {
			return RetryMax
		}
	}
	return d
}
