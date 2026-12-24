// Package alerting judges the watcher rules and runs the alert cycle
// pending -> firing -> resolved from docs/02-kontrak-data.md. Every
// transition and the message it sends are written in one transaction, so a
// restart neither loses nor repeats a notification.
package alerting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Rules and timings from docs/02-kontrak-data.md.
const (
	RuleServerDown = "server_down"
	RuleRAMHigh    = "ram_high"
	RuleDiskHigh   = "disk_high"

	SeverityCritical = "critical"
	SeverityWarning  = "warning"

	TargetServer = "server"

	// DownAfter is how long a server may stay silent.
	DownAfter = 3 * time.Minute
	// StartupGrace delays the down rule after the watcher starts, so
	// collectors have time to report again.
	StartupGrace = 3 * time.Minute
	// RAMFor is how long RAM must stay high before the alert fires.
	RAMFor = 5 * time.Minute
	// Hysteresis is how far below the limit RAM and disk must fall to
	// resolve.
	Hysteresis = 5.0
	// RemindEvery repeats a critical alert that is still firing.
	RemindEvery = 30 * time.Minute
	// PruneEvery is how often old rows are deleted.
	PruneEvery = time.Hour
)

// Limits are the RAM and disk thresholds in percent.
type Limits struct {
	RAM  float64
	Disk float64
}

// DefaultLimits from docs/02-kontrak-data.md.
var DefaultLimits = Limits{RAM: 90, Disk: 80}

// Engine evaluates rules. Its methods are safe for concurrent use.
type Engine struct {
	st        *watchdb.Store
	now       func() time.Time
	startedAt time.Time
	limits    Limits
	loc       *time.Location
	log       *slog.Logger
	// Wake is called after a message is queued. It must not block.
	wake func()

	mu         sync.Mutex
	lastPruned time.Time
}

// Config builds an Engine.
type Config struct {
	Store    *watchdb.Store
	Now      func() time.Time
	Limits   Limits
	Location *time.Location
	Log      *slog.Logger
	Wake     func()
}

// New returns an engine. The startup grace starts now.
func New(c Config) *Engine {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Limits == (Limits{}) {
		c.Limits = DefaultLimits
	}
	if c.Location == nil {
		c.Location = time.UTC
	}
	if c.Wake == nil {
		c.Wake = func() {}
	}
	return &Engine{st: c.Store, now: c.Now, startedAt: c.Now(), limits: c.Limits, loc: c.Location, log: c.Log, wake: c.Wake}
}

// OnHeartbeat is called after a heartbeat was stored. applied tells whether
// its values were newer than the stored ones.
func (e *Engine) OnHeartbeat(ctx context.Context, serverID string, applied bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	srv, err := e.st.ServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	now := e.now()
	if err := e.resolveDown(ctx, srv, now); err != nil {
		return err
	}
	if !applied {
		return nil
	}
	if srv.RAM != nil {
		if err := e.judgeRAM(ctx, srv, *srv.RAM, now); err != nil {
			return err
		}
	}
	if srv.Disk != nil {
		if err := e.judgeDisk(ctx, srv, *srv.Disk, now); err != nil {
			return err
		}
	}
	return nil
}

// Tick judges the down rule for every server, sends reminders, and prunes
// old rows. Call it every few seconds.
func (e *Engine) Tick(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	servers, err := e.st.Servers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	inGrace := now.Sub(e.startedAt) < StartupGrace
	for _, srv := range servers {
		if srv.LastHeartbeatAt == nil {
			continue // never heard from: nothing to judge yet
		}
		silent := now.Sub(time.Unix(*srv.LastHeartbeatAt, 0))
		switch {
		case silent >= DownAfter && !inGrace:
			errs = append(errs, e.fireDown(ctx, srv, now))
		case silent < DownAfter:
			errs = append(errs, e.resolveDown(ctx, srv, now))
		}
	}
	if !inGrace {
		errs = append(errs, e.remind(ctx, servers, now))
	}
	if now.Sub(e.lastPruned) >= PruneEvery {
		if err := e.st.Prune(ctx, now); err != nil {
			errs = append(errs, err)
		} else {
			e.lastPruned = now
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) apply(ctx context.Context, c watchdb.Change) error {
	if _, err := e.st.Apply(ctx, c); err != nil {
		return err
	}
	if c.Message != "" {
		e.log.Info("alert", "rule", c.Alert.Rule, "target", c.Alert.TargetID, "status", c.Alert.Status)
		e.wake()
	}
	return nil
}

func (e *Engine) active(ctx context.Context, rule, serverID string) (*watchdb.Alert, error) {
	a, err := e.st.ActiveAlert(ctx, rule, TargetServer, serverID)
	if errors.Is(err, watchdb.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (e *Engine) clock(t int64) string {
	return time.Unix(t, 0).In(e.loc).Format("15:04 MST")
}

func ptr(v int64) *int64 { return &v }

// duration writes d in Indonesian, rounded to minutes: "3 menit",
// "1 jam 5 menit".
func duration(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 1 {
		return "kurang dari 1 menit"
	}
	h, m := m/60, m%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d menit", m)
	case m == 0:
		return fmt.Sprintf("%d jam", h)
	}
	return fmt.Sprintf("%d jam %d menit", h, m)
}

func pct(v float64) string {
	s := fmt.Sprintf("%.1f", math.Round(v*10)/10)
	return strings.TrimSuffix(s, ".0") + "%"
}

func message(severity, title, body string) string {
	label := map[string]string{SeverityCritical: "KRITIS", SeverityWarning: "PERINGATAN", watchdb.StatusResolved: "PULIH"}[severity]
	if body == "" {
		return fmt.Sprintf("[%s] %s", label, title)
	}
	return fmt.Sprintf("[%s] %s\n%s", label, title, body)
}

func (e *Engine) fireDown(ctx context.Context, srv watchdb.ServerState, now time.Time) error {
	a, err := e.active(ctx, RuleServerDown, srv.ID)
	if err != nil || a != nil {
		return err
	}
	// Nothing is known about RAM while the server is silent, so a pending
	// RAM alert starts over when it reports again.
	if ram, err := e.active(ctx, RuleRAMHigh, srv.ID); err != nil {
		return err
	} else if ram != nil && ram.Status == watchdb.StatusPending {
		if err := e.apply(ctx, watchdb.Change{Alert: *ram, Delete: true}); err != nil {
			return err
		}
	}
	last := *srv.LastHeartbeatAt
	al := watchdb.Alert{
		Rule:       RuleServerDown,
		Severity:   SeverityCritical,
		TargetType: TargetServer,
		TargetID:   srv.ID,
		Status:     watchdb.StatusFiring,
		Title:      fmt.Sprintf("VPS %s tidak mengirim kabar", srv.Name),
		Body:       fmt.Sprintf("Heartbeat terakhir %s, %s lalu.", e.clock(last), duration(now.Sub(time.Unix(last, 0)))),
		StartedAt:  ptr(last),
		NotifiedAt: ptr(now.Unix()),
	}
	return e.apply(ctx, watchdb.Change{Alert: al, Message: message(al.Severity, al.Title, al.Body), Now: now.Unix()})
}

func (e *Engine) resolveDown(ctx context.Context, srv watchdb.ServerState, now time.Time) error {
	a, err := e.active(ctx, RuleServerDown, srv.ID)
	if err != nil || a == nil {
		return err
	}
	a.Status = watchdb.StatusResolved
	a.ResolvedAt = ptr(now.Unix())
	text := fmt.Sprintf("VPS %s mengirim kabar lagi", srv.Name)
	if a.StartedAt != nil {
		text += fmt.Sprintf(" setelah %s", duration(now.Sub(time.Unix(*a.StartedAt, 0))))
	}
	return e.apply(ctx, watchdb.Change{Alert: *a, Message: message(watchdb.StatusResolved, text+".", ""), Now: now.Unix()})
}

func (e *Engine) judgeRAM(ctx context.Context, srv watchdb.ServerState, v float64, now time.Time) error {
	a, err := e.active(ctx, RuleRAMHigh, srv.ID)
	if err != nil {
		return err
	}
	limit := e.limits.RAM
	switch {
	case a == nil && v >= limit:
		return e.apply(ctx, watchdb.Change{Alert: watchdb.Alert{
			Rule:         RuleRAMHigh,
			Severity:     SeverityWarning,
			TargetType:   TargetServer,
			TargetID:     srv.ID,
			Status:       watchdb.StatusPending,
			Title:        fmt.Sprintf("RAM %s mencapai %s", srv.Name, pct(v)),
			Body:         fmt.Sprintf("Di atas batas %s.", pct(limit)),
			PendingSince: ptr(now.Unix()),
		}})
	case a == nil:
		return nil
	case a.Status == watchdb.StatusPending && v < limit:
		return e.apply(ctx, watchdb.Change{Alert: *a, Delete: true})
	case a.Status == watchdb.StatusPending && now.Sub(time.Unix(*a.PendingSince, 0)) >= RAMFor:
		a.Status = watchdb.StatusFiring
		a.StartedAt = ptr(now.Unix())
		a.NotifiedAt = ptr(now.Unix())
		a.Title = fmt.Sprintf("RAM %s mencapai %s", srv.Name, pct(v))
		a.Body = fmt.Sprintf("Di atas batas %s selama %s.", pct(limit), duration(now.Sub(time.Unix(*a.PendingSince, 0))))
		return e.apply(ctx, watchdb.Change{Alert: *a, Message: message(a.Severity, a.Title, a.Body), Now: now.Unix()})
	case a.Status == watchdb.StatusFiring && v < limit-Hysteresis:
		a.Status = watchdb.StatusResolved
		a.ResolvedAt = ptr(now.Unix())
		return e.apply(ctx, watchdb.Change{Alert: *a, Message: message(watchdb.StatusResolved, fmt.Sprintf("RAM %s turun ke %s.", srv.Name, pct(v)), ""), Now: now.Unix()})
	}
	return nil
}

func (e *Engine) judgeDisk(ctx context.Context, srv watchdb.ServerState, v float64, now time.Time) error {
	a, err := e.active(ctx, RuleDiskHigh, srv.ID)
	if err != nil {
		return err
	}
	limit := e.limits.Disk
	switch {
	case a == nil && v >= limit:
		al := watchdb.Alert{
			Rule:       RuleDiskHigh,
			Severity:   SeverityWarning,
			TargetType: TargetServer,
			TargetID:   srv.ID,
			Status:     watchdb.StatusFiring,
			Title:      fmt.Sprintf("Disk %s mencapai %s", srv.Name, pct(v)),
			Body:       fmt.Sprintf("Melewati batas %s.", pct(limit)),
			StartedAt:  ptr(now.Unix()),
			NotifiedAt: ptr(now.Unix()),
		}
		return e.apply(ctx, watchdb.Change{Alert: al, Message: message(al.Severity, al.Title, al.Body), Now: now.Unix()})
	case a != nil && v < limit-Hysteresis:
		a.Status = watchdb.StatusResolved
		a.ResolvedAt = ptr(now.Unix())
		return e.apply(ctx, watchdb.Change{Alert: *a, Message: message(watchdb.StatusResolved, fmt.Sprintf("Disk %s turun ke %s.", srv.Name, pct(v)), ""), Now: now.Unix()})
	}
	return nil
}

// remind repeats critical alerts that are still firing and not muted.
func (e *Engine) remind(ctx context.Context, servers []watchdb.ServerState, now time.Time) error {
	alerts, err := e.st.Alerts(ctx, true, 1000)
	if err != nil {
		return err
	}
	names := map[string]watchdb.ServerState{}
	for _, s := range servers {
		names[s.ID] = s
	}
	for _, a := range alerts {
		if a.Status != watchdb.StatusFiring || a.Severity != SeverityCritical || a.NotifiedAt == nil {
			continue
		}
		if a.MutedUntil != nil && *a.MutedUntil > now.Unix() {
			continue
		}
		if now.Sub(time.Unix(*a.NotifiedAt, 0)) < RemindEvery {
			continue
		}
		text := a.Title
		if srv, ok := names[a.TargetID]; ok && a.Rule == RuleServerDown && srv.LastHeartbeatAt != nil {
			last := *srv.LastHeartbeatAt
			text = fmt.Sprintf("Masih: VPS %s tidak mengirim kabar sejak %s (%s).", srv.Name, e.clock(last), duration(now.Sub(time.Unix(last, 0))))
		}
		a.NotifiedAt = ptr(now.Unix())
		if err := e.apply(ctx, watchdb.Change{Alert: a, Message: message(a.Severity, text, ""), Now: now.Unix()}); err != nil {
			return err
		}
	}
	return nil
}
