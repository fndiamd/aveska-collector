package notify

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// PushSender delivers one notification to one phone.
type PushSender interface {
	Send(ctx context.Context, token string, m PushMessage) error
}

// FallbackAfter is how long a message for Telegram-as-fallback waits for
// push before it goes to Telegram anyway.
const FallbackAfter = 2 * time.Minute

// PushDispatcher sends queued push deliveries, in order per phone.
type PushDispatcher struct {
	st     *watchdb.Store
	sender PushSender
	now    func() time.Time
	log    *slog.Logger
	wake   chan struct{}
	// onDone is called after a delivery finished, so Telegram can look at
	// fallback messages again.
	onDone func()
}

// NewPushDispatcher returns a dispatcher. onDone may be nil.
func NewPushDispatcher(st *watchdb.Store, sender PushSender, now func() time.Time, log *slog.Logger, onDone func()) *PushDispatcher {
	if now == nil {
		now = time.Now
	}
	if onDone == nil {
		onDone = func() {}
	}
	return &PushDispatcher{st: st, sender: sender, now: now, log: log, wake: make(chan struct{}, 1), onDone: onDone}
}

// Wake asks Run to look at the queue now. It never blocks.
func (d *PushDispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run delivers until ctx ends.
func (d *PushDispatcher) Run(ctx context.Context) {
	t := time.NewTicker(PollEvery)
	defer t.Stop()
	for {
		if err := d.Flush(ctx); err != nil && ctx.Err() == nil {
			d.log.Error("push queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.wake:
		}
	}
}

// Flush sends every due delivery. A phone whose oldest delivery has to
// wait gets nothing newer meanwhile, so a recovery never arrives before its
// alert.
func (d *PushDispatcher) Flush(ctx context.Context) error {
	list, err := d.st.PendingPushes(ctx)
	if err != nil {
		return err
	}
	blocked := map[int64]bool{}
	finished := false
	defer func() {
		if finished {
			d.onDone()
		}
	}()
	for _, p := range list {
		if ctx.Err() != nil {
			return nil
		}
		if blocked[p.DeviceID] {
			continue
		}
		now := d.now()
		if p.NextAt > now.Unix() {
			blocked[p.DeviceID] = true
			continue
		}
		if p.Token == nil {
			finished = true
			if err := d.st.MarkPushFailed(ctx, p.ID, now.Unix(), "push dimatikan di HP"); err != nil {
				return err
			}
			continue
		}
		if d.sender == nil {
			finished = true
			if err := d.st.MarkPushFailed(ctx, p.ID, now.Unix(), "FCM belum diatur"); err != nil {
				return err
			}
			continue
		}
		err := d.sender.Send(ctx, *p.Token, Push(p))
		var perm *PermanentError
		switch {
		case err == nil:
			finished = true
			if err := d.st.MarkPushSent(ctx, p.ID, now.Unix()); err != nil {
				return err
			}
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, ErrUnregistered):
			finished = true
			d.log.Warn("push token unregistered, dropped", "device", p.DeviceID)
			if err := d.st.MarkPushFailed(ctx, p.ID, now.Unix(), err.Error()); err != nil {
				return err
			}
			if err := d.st.DropPushToken(ctx, p.DeviceID, *p.Token, now.Unix()); err != nil {
				return err
			}
			blocked[p.DeviceID] = true // its other deliveries were closed
		case errors.As(err, &perm), now.Sub(time.Unix(p.CreatedAt, 0)) >= GiveUpAfter:
			finished = true
			d.log.Error("push given up", "delivery", p.ID, "device", p.DeviceID, "attempts", p.Attempts+1, "err", err)
			if err := d.st.MarkPushFailed(ctx, p.ID, now.Unix(), err.Error()); err != nil {
				return err
			}
		default:
			delay := backoff(p.Attempts)
			var ra *RetryAfterError
			if errors.As(err, &ra) && ra.After > delay {
				delay = ra.After
			}
			if p.Attempts == 0 {
				d.log.Warn("push failed, will retry", "delivery", p.ID, "device", p.DeviceID, "err", err)
				finished = true // a fallback may be waiting for the first try
			}
			if err := d.st.MarkPushRetry(ctx, p.ID, now.Add(delay).Unix(), err.Error()); err != nil {
				return err
			}
			blocked[p.DeviceID] = true
		}
	}
	return nil
}

// Push turns a queued message into a notification. The first line is the
// title and the rest the body. The data lets the app open the right
// screen: the alert's target, or the alert list for a summary.
func Push(p watchdb.PushDelivery) PushMessage {
	title, body, _ := strings.Cut(p.Text, "\n")
	m := PushMessage{
		Title:    title,
		Body:     body,
		Critical: p.Level == "critical",
		Data:     map[string]string{"level": p.Level},
	}
	if p.AlertID != nil && p.Level != watchdb.LevelSummary {
		id := "al" + strconv.FormatInt(*p.AlertID, 10)
		m.Tag = id
		m.Data["alertId"] = id
		m.Data["targetType"] = p.TargetType
		m.Data["targetId"] = p.TargetID
	}
	return m
}
