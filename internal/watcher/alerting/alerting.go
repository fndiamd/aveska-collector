// Package alerting judges the watcher rules and runs the alert cycle
// pending -> firing -> resolved from docs/02-kontrak-data.md. Every
// transition and the message it sends are written in one transaction, so a
// restart neither loses nor repeats a notification.
//
// An alert that fires while its message may not go out yet is held: it is
// stored as firing with NotifiedAt nil. Quiet hours hold non-critical
// alerts, and an app on a silent server is held so it joins the server
// alert. Tick sends held alerts once nothing holds them, several at once as
// one summary.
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

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// Rules and timings from docs/02-kontrak-data.md.
const (
	RuleServerDown     = "server_down"
	RuleRAMHigh        = "ram_high"
	RuleDiskHigh       = "disk_high"
	RuleServiceStopped = "service_stopped"
	RuleAppDown        = "app_down"
	RuleSSLExpiring    = "ssl_expiring"

	SeverityCritical = "critical"
	SeverityWarning  = "warning"

	TargetServer = "server"
	TargetApp    = "app"

	// DownAfter is how long a server may stay silent.
	DownAfter = 3 * time.Minute
	// SuspectAfter is how long a server may miss heartbeats before alerts
	// of its apps wait for the server rule, so a dead VPS sends one alert
	// instead of one per app.
	SuspectAfter = 90 * time.Second
	// StartupGrace delays the down rule after the watcher starts, so
	// collectors have time to report again.
	StartupGrace = 3 * time.Minute
	// RAMFor is how long RAM must stay high before the alert fires.
	RAMFor = 5 * time.Minute
	// Hysteresis is how far below the limit RAM and disk must fall to
	// resolve.
	Hysteresis = 5.0
	// AppDownAfter is the number of failed checks in a row that make an app
	// down.
	AppDownAfter = 3
	// SSLWarnBefore is how long before expiry a certificate raises an alert.
	SSLWarnBefore = 14 * 24 * time.Hour
	// RemindEvery repeats a critical alert that is still firing.
	RemindEvery = 30 * time.Minute
	// PruneEvery is how often old rows are deleted.
	PruneEvery = time.Hour
)

// Engine evaluates rules. Its methods are safe for concurrent use.
type Engine struct {
	st        *watchdb.Store
	now       func() time.Time
	startedAt time.Time
	timezone  string
	log       *slog.Logger
	// wake is called after a message is queued. It must not block.
	wake func()
	// push queues every message for the phones too.
	push bool
	// noTelegram is set when only push can deliver.
	noTelegram bool

	mu         sync.Mutex
	lastPruned time.Time
}

// Config builds an Engine.
type Config struct {
	Store *watchdb.Store
	Now   func() time.Time
	// Timezone is used until the phone saves a configuration.
	Timezone string
	Log      *slog.Logger
	Wake     func()
	// Push is true when FCM is set up, so messages also go to phones.
	Push bool
	// NoTelegram is true when Telegram is not set up. With Push, messages
	// then skip Telegram instead of failing there.
	NoTelegram bool
}

// New returns an engine. The startup grace starts now.
func New(c Config) *Engine {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if c.Wake == nil {
		c.Wake = func() {}
	}
	return &Engine{st: c.Store, now: c.Now, startedAt: c.Now(), timezone: c.Timezone, log: c.Log, wake: c.Wake, push: c.Push, noTelegram: c.NoTelegram}
}

// eval is one evaluation: the configuration and the time it runs with.
type eval struct {
	*Engine
	ctx context.Context
	cfg wconfig.Config
	now time.Time
}

func (e *Engine) begin(ctx context.Context) eval {
	cfg := wconfig.Default(e.timezone)
	raw, _, err := e.st.Config(ctx)
	switch {
	case err == nil:
		if c, perr := wconfig.Parse(raw); perr == nil {
			cfg = c
		} else {
			e.log.Error("stored configuration is invalid, using defaults", "err", perr)
		}
	case !errors.Is(err, watchdb.ErrNotFound):
		e.log.Error("read configuration, using defaults", "err", err)
	}
	return eval{Engine: e, ctx: ctx, cfg: cfg, now: e.now()}
}

// OnHeartbeat is called after a heartbeat was stored. applied tells whether
// its values were newer than the stored ones.
func (e *Engine) OnHeartbeat(ctx context.Context, serverID string, hb *contract.Heartbeat, applied bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	v := e.begin(ctx)
	srv, err := e.st.ServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	if err := v.resolveDown(srv); err != nil {
		return err
	}
	if !applied {
		return nil
	}
	if srv.RAM != nil {
		if err := v.judgeRAM(srv, *srv.RAM); err != nil {
			return err
		}
	}
	if srv.Disk != nil {
		if err := v.judgeDisk(srv, *srv.Disk); err != nil {
			return err
		}
	}
	if hb != nil {
		if err := v.judgeServices(srv, hb.Services); err != nil {
			return err
		}
		if err := v.judgeSigns(srv, hb.SampledAt, hb.Apps); err != nil {
			return err
		}
		if err := v.judgeTraffic(srv, hb.Traffic); err != nil {
			return err
		}
		return v.judgePackages(srv, hb.SampledAt, hb.Packages)
	}
	return nil
}

// OnCheck records a URL check of an app and judges the app and certificate
// rules. Checks of apps no longer in the configuration are dropped.
func (e *Engine) OnCheck(ctx context.Context, appID string, r watchdb.CheckResult) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	v := e.begin(ctx)
	app, ok := v.cfg.App(appID)
	if !ok {
		return nil
	}
	st, err := e.st.SaveCheck(ctx, appID, r)
	if err != nil {
		return err
	}
	if err := v.judgeApp(app, st, r); err != nil {
		return err
	}
	return v.judgeSSL(app, r)
}

// Tick judges the down rule for every server, sends held alerts and
// reminders, and prunes old rows. Call it every few seconds.
func (e *Engine) Tick(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	v := e.begin(ctx)
	now := v.now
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
			errs = append(errs, v.fireDown(srv))
		case silent < DownAfter:
			errs = append(errs, v.resolveDown(srv))
		}
	}
	if !inGrace {
		errs = append(errs, v.releaseHeld(), v.closeReleased(), v.remind(servers), v.remindDaily())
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

// apply writes changes, and the messages they carry, in one transaction.
func (v eval) apply(changes ...watchdb.Change) error {
	for i := range changes {
		c := &changes[i]
		if c.Message == "" {
			continue
		}
		c.Push = v.push
		switch {
		case v.push && v.noTelegram:
			c.Telegram = watchdb.TelegramNone
		case v.push && !v.cfg.TelegramAlways():
			c.Telegram = watchdb.TelegramFallback
		default:
			c.Telegram = watchdb.TelegramSend
		}
	}
	if err := v.st.ApplyAll(v.ctx, changes); err != nil {
		return err
	}
	for _, c := range changes {
		if c.Message != "" {
			v.log.Info("alert", "rule", c.Alert.Rule, "target", c.Alert.TargetID, "subject", c.Alert.Subject, "status", c.Alert.Status, "level", c.Level)
			v.wake()
		}
	}
	return nil
}

func (v eval) active(rule, targetType, targetID, subject string) (*watchdb.Alert, error) {
	a, err := v.st.ActiveAlert(v.ctx, rule, targetType, targetID, subject)
	if errors.Is(err, watchdb.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (v eval) workspace(a watchdb.Alert) string {
	switch a.TargetType {
	case TargetServer:
		if s, ok := v.cfg.Server(a.TargetID); ok {
			return s.WorkspaceID
		}
	case TargetApp:
		if app, ok := v.cfg.App(a.TargetID); ok {
			return app.WorkspaceID
		}
	}
	return ""
}

// quiet reports whether quiet hours hold a's messages back.
func (v eval) quiet(a watchdb.Alert) bool {
	return a.Severity != SeverityCritical && v.cfg.InQuiet(v.workspace(a), v.now)
}

// merged reports whether a is an app alert that waits for its server: the
// server is down or has missed heartbeats.
func (v eval) merged(a watchdb.Alert) (bool, error) {
	if a.TargetType != TargetApp || a.Rule != RuleAppDown {
		return false, nil
	}
	app, ok := v.cfg.App(a.TargetID)
	if !ok || app.ServerID == nil {
		return false, nil
	}
	down, err := v.active(RuleServerDown, TargetServer, *app.ServerID, "")
	if err != nil || down != nil {
		return down != nil, err
	}
	srv, err := v.st.ServerByID(v.ctx, *app.ServerID)
	if errors.Is(err, watchdb.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return srv.LastHeartbeatAt != nil && v.now.Sub(time.Unix(*srv.LastHeartbeatAt, 0)) >= SuspectAfter, nil
}

func (v eval) held(a watchdb.Alert) (bool, error) {
	if v.quiet(a) {
		return true, nil
	}
	return v.merged(a)
}

// fire stores a as firing and sends its message unless it is held.
func (v eval) fire(a watchdb.Alert) error {
	a.Status = watchdb.StatusFiring
	if a.StartedAt == nil {
		a.StartedAt = ptr(v.now.Unix())
	}
	held, err := v.held(a)
	if err != nil {
		return err
	}
	if held {
		a.NotifiedAt = nil
		return v.apply(watchdb.Change{Alert: a})
	}
	a.NotifiedAt = ptr(v.now.Unix())
	return v.apply(watchdb.Change{Alert: a, Message: message(a.Severity, a.Title, a.Body), Level: a.Severity, Now: v.now.Unix()})
}

// resolve closes a. A recovery message goes out only for an alert that was
// sent and only outside quiet hours.
func (v eval) resolve(a watchdb.Alert, text string) error {
	a.Status = watchdb.StatusResolved
	a.ResolvedAt = ptr(v.now.Unix())
	c := watchdb.Change{Alert: a}
	if a.NotifiedAt != nil && !v.quiet(a) {
		c.Message = message(watchdb.StatusResolved, text, "")
		c.Level = watchdb.LevelResolved
		c.Now = v.now.Unix()
	}
	return v.apply(c)
}

func (v eval) clock(t int64) string {
	return time.Unix(t, 0).In(v.cfg.Location()).Format("15:04 MST")
}

func (v eval) date(t int64) string {
	return time.Unix(t, 0).In(v.cfg.Location()).Format("2 Jan 2006 15:04 MST")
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

var labels = map[string]string{SeverityCritical: "KRITIS", SeverityHigh: "PENTING", SeverityWarning: "PERINGATAN", watchdb.StatusResolved: "PULIH"}

func message(severity, title, body string) string {
	if body == "" {
		return fmt.Sprintf("[%s] %s", labels[severity], title)
	}
	return fmt.Sprintf("[%s] %s\n%s", labels[severity], title, body)
}

func (v eval) fireDown(srv watchdb.ServerState) error {
	a, err := v.active(RuleServerDown, TargetServer, srv.ID, "")
	if err != nil || a != nil {
		return err
	}
	// Nothing is known about RAM while the server is silent, so a pending
	// RAM alert starts over when it reports again.
	if ram, err := v.active(RuleRAMHigh, TargetServer, srv.ID, ""); err != nil {
		return err
	} else if ram != nil && ram.Status == watchdb.StatusPending {
		if err := v.apply(watchdb.Change{Alert: *ram, Delete: true}); err != nil {
			return err
		}
	}
	last := *srv.LastHeartbeatAt
	body := fmt.Sprintf("Heartbeat terakhir %s, %s lalu.", v.clock(last), duration(v.now.Sub(time.Unix(last, 0))))
	if apps := v.cfg.AppsOn(srv.ID); len(apps) > 0 {
		names := make([]string, len(apps))
		for i, app := range apps {
			names[i] = app.Name
		}
		body += "\nApp di VPS ini: " + strings.Join(names, ", ") + "."
	}
	return v.fire(watchdb.Alert{
		Rule:       RuleServerDown,
		Severity:   SeverityCritical,
		TargetType: TargetServer,
		TargetID:   srv.ID,
		Title:      fmt.Sprintf("VPS %s tidak mengirim kabar", srv.Name),
		Body:       body,
		StartedAt:  ptr(last),
	})
}

func (v eval) resolveDown(srv watchdb.ServerState) error {
	a, err := v.active(RuleServerDown, TargetServer, srv.ID, "")
	if err != nil || a == nil {
		return err
	}
	text := fmt.Sprintf("VPS %s mengirim kabar lagi", srv.Name)
	if a.StartedAt != nil {
		text += fmt.Sprintf(" setelah %s", duration(v.now.Sub(time.Unix(*a.StartedAt, 0))))
	}
	return v.resolve(*a, text+".")
}

func (v eval) judgeRAM(srv watchdb.ServerState, val float64) error {
	a, err := v.active(RuleRAMHigh, TargetServer, srv.ID, "")
	if err != nil {
		return err
	}
	limit := v.cfg.Limits.RAM
	now := v.now
	switch {
	case a == nil && val >= limit:
		return v.apply(watchdb.Change{Alert: watchdb.Alert{
			Rule:         RuleRAMHigh,
			Severity:     SeverityWarning,
			TargetType:   TargetServer,
			TargetID:     srv.ID,
			Status:       watchdb.StatusPending,
			Title:        fmt.Sprintf("RAM %s mencapai %s", srv.Name, pct(val)),
			Body:         fmt.Sprintf("Di atas batas %s.", pct(limit)),
			PendingSince: ptr(now.Unix()),
		}})
	case a == nil:
		return nil
	case a.Status == watchdb.StatusPending && val < limit:
		return v.apply(watchdb.Change{Alert: *a, Delete: true})
	case a.Status == watchdb.StatusPending && now.Sub(time.Unix(*a.PendingSince, 0)) >= RAMFor:
		a.Title = fmt.Sprintf("RAM %s mencapai %s", srv.Name, pct(val))
		a.Body = fmt.Sprintf("Di atas batas %s selama %s.", pct(limit), duration(now.Sub(time.Unix(*a.PendingSince, 0))))
		a.StartedAt = ptr(now.Unix())
		return v.fire(*a)
	case a.Status == watchdb.StatusFiring && val < limit-Hysteresis:
		return v.resolve(*a, fmt.Sprintf("RAM %s turun ke %s.", srv.Name, pct(val)))
	}
	return nil
}

func (v eval) judgeDisk(srv watchdb.ServerState, val float64) error {
	a, err := v.active(RuleDiskHigh, TargetServer, srv.ID, "")
	if err != nil {
		return err
	}
	limit := v.cfg.Limits.Disk
	switch {
	case a == nil && val >= limit:
		return v.fire(watchdb.Alert{
			Rule:       RuleDiskHigh,
			Severity:   SeverityWarning,
			TargetType: TargetServer,
			TargetID:   srv.ID,
			Title:      fmt.Sprintf("Disk %s mencapai %s", srv.Name, pct(val)),
			Body:       fmt.Sprintf("Melewati batas %s.", pct(limit)),
		})
	case a != nil && val < limit-Hysteresis:
		return v.resolve(*a, fmt.Sprintf("Disk %s turun ke %s.", srv.Name, pct(val)))
	}
	return nil
}

// judgeServices fires when a unit is inactive in two samples in a row: the
// first sample opens a pending alert, the second fires it.
func (v eval) judgeServices(srv watchdb.ServerState, services []contract.Service) error {
	seen := map[string]bool{}
	for _, svc := range services {
		seen[svc.Name] = true
		if svc.Active == nil {
			continue // unknown: keep whatever state the alert has
		}
		a, err := v.active(RuleServiceStopped, TargetServer, srv.ID, svc.Name)
		if err != nil {
			return err
		}
		switch {
		case !*svc.Active && a == nil:
			err = v.apply(watchdb.Change{Alert: watchdb.Alert{
				Rule:         RuleServiceStopped,
				Severity:     SeverityWarning,
				TargetType:   TargetServer,
				TargetID:     srv.ID,
				Subject:      svc.Name,
				Status:       watchdb.StatusPending,
				Title:        fmt.Sprintf("Service %s di %s berhenti", svc.Name, srv.Name),
				Body:         "Tidak aktif di 2 sampel berturut-turut.",
				PendingSince: ptr(v.now.Unix()),
			}})
		case !*svc.Active && a.Status == watchdb.StatusPending:
			a.StartedAt = a.PendingSince
			err = v.fire(*a)
		case *svc.Active && a != nil && a.Status == watchdb.StatusPending:
			err = v.apply(watchdb.Change{Alert: *a, Delete: true})
		case *svc.Active && a != nil:
			err = v.resolve(*a, fmt.Sprintf("Service %s di %s aktif lagi.", svc.Name, srv.Name))
		}
		if err != nil {
			return err
		}
	}
	// A unit removed from the collector config is no longer watched.
	list, err := v.st.ActiveAlertsFor(v.ctx, RuleServiceStopped, TargetServer, srv.ID)
	if err != nil {
		return err
	}
	for _, a := range list {
		if seen[a.Subject] {
			continue
		}
		c := watchdb.Change{Alert: a, Delete: a.Status == watchdb.StatusPending}
		c.Alert.Status = watchdb.StatusResolved
		c.Alert.ResolvedAt = ptr(v.now.Unix())
		if err := v.apply(c); err != nil {
			return err
		}
	}
	return nil
}

// describeCheck explains a failed check in a few words.
func describeCheck(r watchdb.CheckResult) string {
	switch r.Error {
	case watchdb.CheckHTTP:
		if r.HTTPStatus != nil {
			return fmt.Sprintf("HTTP %d", *r.HTTPStatus)
		}
		return "jawaban HTTP salah"
	case watchdb.CheckTimeout:
		return "tidak menjawab dalam 10 detik"
	case watchdb.CheckDNS:
		return "nama domain tidak ditemukan"
	case watchdb.CheckTLS:
		return "sertifikat atau TLS bermasalah"
	case watchdb.CheckConnect:
		return "koneksi ditolak"
	}
	return "gagal"
}

func (v eval) judgeApp(app wconfig.App, st watchdb.AppState, r watchdb.CheckResult) error {
	a, err := v.active(RuleAppDown, TargetApp, app.ID, "")
	if err != nil {
		return err
	}
	switch {
	case !r.OK && a == nil && st.Fails >= AppDownAfter:
		since := r.At
		if st.FirstFailAt != nil {
			since = *st.FirstFailAt
		}
		return v.fire(watchdb.Alert{
			Rule:       RuleAppDown,
			Severity:   SeverityCritical,
			TargetType: TargetApp,
			TargetID:   app.ID,
			Title:      fmt.Sprintf("App %s tidak bisa diakses", app.Name),
			Body:       fmt.Sprintf("%d cek terakhir gagal sejak %s: %s.", st.Fails, v.clock(since), describeCheck(r)),
			StartedAt:  ptr(since),
		})
	case r.OK && a != nil:
		text := fmt.Sprintf("App %s bisa diakses lagi", app.Name)
		if a.StartedAt != nil {
			text += fmt.Sprintf(" setelah %s", duration(v.now.Sub(time.Unix(*a.StartedAt, 0))))
		}
		return v.resolve(*a, text+".")
	}
	return nil
}

func (v eval) judgeSSL(app wconfig.App, r watchdb.CheckResult) error {
	if r.SSLExpiresAt == nil {
		return nil // no certificate read: nothing new to judge
	}
	a, err := v.active(RuleSSLExpiring, TargetApp, app.ID, "")
	if err != nil {
		return err
	}
	exp := *r.SSLExpiresAt
	left := time.Unix(exp, 0).Sub(v.now)
	switch {
	case left < SSLWarnBefore:
		when := fmt.Sprintf("habis dalam %d hari", int(left/(24*time.Hour)))
		switch {
		case left <= 0:
			when = "sudah habis"
		case left < 24*time.Hour:
			when = "habis kurang dari 1 hari lagi"
		}
		title := fmt.Sprintf("Sertifikat SSL %s %s", app.Name, when)
		body := fmt.Sprintf("Berlaku sampai %s.", v.date(exp))
		if a != nil {
			// The daily reminder repeats the title, so the days must be right.
			return v.retitle(*a, title, body)
		}
		return v.fire(watchdb.Alert{
			Rule:       RuleSSLExpiring,
			Severity:   SeverityWarning,
			TargetType: TargetApp,
			TargetID:   app.ID,
			Title:      title,
			Body:       body,
		})
	case left >= SSLWarnBefore && a != nil:
		return v.resolve(*a, fmt.Sprintf("Sertifikat SSL %s sudah diperbarui, berlaku sampai %s.", app.Name, v.date(exp)))
	}
	return nil
}

// releaseHeld sends firing alerts that were held back and no longer are:
// quiet hours ended or the server of an app reports again. Several alerts
// go out as one summary.
func (v eval) releaseHeld() error {
	alerts, err := v.st.Alerts(v.ctx, true, 1000)
	if err != nil {
		return err
	}
	var due []watchdb.Alert
	for i := len(alerts) - 1; i >= 0; i-- { // oldest first
		a := alerts[i]
		if a.Status != watchdb.StatusFiring || a.NotifiedAt != nil {
			continue
		}
		held, err := v.held(a)
		if err != nil {
			return err
		}
		if !held {
			due = append(due, a)
		}
	}
	if len(due) == 0 {
		return nil
	}
	// A reminder due at the same moment, such as one quiet hours held back,
	// joins the summary instead of following as a second message.
	reminders, err := v.dueReminders()
	if err != nil {
		return err
	}
	due = append(due, reminders...)
	text := message(due[0].Severity, due[0].Title, due[0].Body)
	level := due[0].Severity
	if len(due) > 1 {
		level = watchdb.LevelSummary
		lines := []string{fmt.Sprintf("[RINGKASAN] %d alert masih aktif:", len(due))}
		for _, a := range due {
			lines = append(lines, fmt.Sprintf("- [%s] %s", labels[a.Severity], a.Title))
		}
		text = strings.Join(lines, "\n")
	}
	return v.notifyAll(due, text, level)
}

// remind repeats critical alerts that were sent, are still firing, and are
// neither muted nor held.
func (v eval) remind(servers []watchdb.ServerState) error {
	alerts, err := v.st.Alerts(v.ctx, true, 1000)
	if err != nil {
		return err
	}
	byID := map[string]watchdb.ServerState{}
	for _, s := range servers {
		byID[s.ID] = s
	}
	now := v.now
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
		held, err := v.held(a)
		if err != nil {
			return err
		}
		if held {
			continue
		}
		text := a.Title
		switch {
		case a.Rule == RuleServerDown:
			if srv, ok := byID[a.TargetID]; ok && srv.LastHeartbeatAt != nil {
				last := *srv.LastHeartbeatAt
				text = fmt.Sprintf("Masih: VPS %s tidak mengirim kabar sejak %s (%s).", srv.Name, v.clock(last), duration(now.Sub(time.Unix(last, 0))))
			}
		case a.Rule == RuleAppDown && a.StartedAt != nil:
			if app, ok := v.cfg.App(a.TargetID); ok {
				text = fmt.Sprintf("Masih: App %s tidak bisa diakses sejak %s (%s).", app.Name, v.clock(*a.StartedAt), duration(now.Sub(time.Unix(*a.StartedAt, 0))))
			}
		}
		a.NotifiedAt = ptr(now.Unix())
		if err := v.apply(watchdb.Change{Alert: a, Message: message(a.Severity, text, ""), Level: a.Severity, Now: now.Unix()}); err != nil {
			return err
		}
	}
	return nil
}
