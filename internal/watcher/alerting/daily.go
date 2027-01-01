package alerting

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

const (
	// RemindDailyGap is how long before the reminder time an alert must have
	// been sent to be in it, so a fresh alert does not repeat at once.
	RemindDailyGap = 6 * time.Hour
	// maxReminderLines keeps a reminder inside Telegram's message limit.
	maxReminderLines = 20
)

// lastReminderAt returns the latest reminder time that counts for a
// workspace. Before today's time that is yesterday's, but only when quiet
// hours held it back; a watcher that was down all evening does not catch up
// at night.
func (v eval) lastReminderAt(workspace string) (time.Time, bool) {
	hour, minute, on := v.cfg.DailyReminder()
	if !on {
		return time.Time{}, false
	}
	lt := v.now.In(v.cfg.Location())
	at := time.Date(lt.Year(), lt.Month(), lt.Day(), hour, minute, 0, 0, lt.Location())
	if !lt.Before(at) {
		return at, true
	}
	at = time.Date(lt.Year(), lt.Month(), lt.Day()-1, hour, minute, 0, 0, lt.Location())
	return at, v.cfg.InQuiet(workspace, at)
}

// dueReminders returns the warnings to repeat now, oldest first. NotifiedAt
// is what marks a reminder as sent, so a restart does not repeat it.
func (v eval) dueReminders() ([]watchdb.Alert, error) {
	alerts, err := v.st.Alerts(v.ctx, true, 1000)
	if err != nil {
		return nil, err
	}
	var due []watchdb.Alert
	for i := len(alerts) - 1; i >= 0; i-- {
		a := alerts[i]
		if a.Status != watchdb.StatusFiring || a.Severity != SeverityWarning || a.NotifiedAt == nil || oneShot[a.Rule] {
			continue
		}
		at, ok := v.lastReminderAt(v.workspace(a))
		if !ok || at.Sub(time.Unix(*a.NotifiedAt, 0)) < RemindDailyGap {
			continue
		}
		if a.MutedUntil != nil && *a.MutedUntil > at.Unix() {
			continue
		}
		held, err := v.held(a)
		if err != nil {
			return nil, err
		}
		if !held {
			due = append(due, a)
		}
	}
	return due, nil
}

// remindDaily repeats warnings that are still active, once a day and in one
// message.
func (v eval) remindDaily() error {
	due, err := v.dueReminders()
	if err != nil || len(due) == 0 {
		return err
	}
	lines := []string{fmt.Sprintf("[PENGINGAT] %d warning masih aktif", len(due))}
	for i, a := range due {
		if i == maxReminderLines {
			lines = append(lines, fmt.Sprintf("- dan %d lainnya", len(due)-i))
			break
		}
		line := "- " + a.Title
		if a.StartedAt != nil {
			line += fmt.Sprintf(" sejak %s (%s)", v.day(*a.StartedAt), age(v.now.Sub(time.Unix(*a.StartedAt, 0))))
		}
		lines = append(lines, line)
	}
	return v.notifyAll(due, strings.Join(lines, "\n"), watchdb.LevelSummary)
}

// notifyAll marks the alerts as sent now and queues one message for all of
// them, in one transaction.
func (v eval) notifyAll(alerts []watchdb.Alert, text, level string) error {
	changes := make([]watchdb.Change, len(alerts))
	for i, a := range alerts {
		a.NotifiedAt = ptr(v.now.Unix())
		changes[i] = watchdb.Change{Alert: a}
	}
	changes[0].Message, changes[0].Level, changes[0].Now = text, level, v.now.Unix()
	return v.apply(changes...)
}

var months = [...]string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

// day writes a time as "30 Des 14.10".
func (v eval) day(t int64) string {
	lt := time.Unix(t, 0).In(v.cfg.Location())
	return fmt.Sprintf("%d %s %s", lt.Day(), months[lt.Month()-1], lt.Format("15.04"))
}

// age writes how long an alert has lasted: hours on the first day, then days
// rounded to the nearest.
func age(d time.Duration) string {
	if d < 24*time.Hour {
		return fmt.Sprintf("%d jam", max(1, int(d.Hours())))
	}
	return fmt.Sprintf("%d hari", int(math.Round(d.Hours()/24)))
}
