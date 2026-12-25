package alerting

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Rules judged from collector events. They fire once per event and close
// without a recovery message once sent.
const (
	RuleSSHNewIP       = "ssh_new_ip"
	RuleSSHFailedBurst = "ssh_failed_burst"
	RuleOOMKill        = "oom_kill"
	RuleAppErrorNew    = "app_error_new"

	SeverityHigh = "high"
)

var oneShot = map[string]bool{
	RuleSSHNewIP:       true,
	RuleSSHFailedBurst: true,
	RuleOOMKill:        true,
	RuleAppErrorNew:    true,
}

// str returns a text field of an event on one line, cut to 300 runes, so a
// message stays well inside Telegram's limit.
func str(data map[string]any, key string) string {
	s, _ := data[key].(string)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

func num(data map[string]any, key string) int64 {
	f, _ := data[key].(float64)
	return int64(f)
}

// OnEvent judges one event of a server. Unknown types are ignored.
func (e *Engine) OnEvent(ctx context.Context, serverID string, ev contract.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	v := e.begin(ctx)
	srv, err := e.st.ServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	d := ev.Data
	switch ev.Type {
	case contract.EventSSHLogin:
		if b, _ := d["newIp"].(bool); !b || str(d, "ip") == "" {
			return nil
		}
		return v.fireOnce(watchdb.Alert{
			Rule:       RuleSSHNewIP,
			Severity:   SeverityHigh,
			TargetType: TargetServer,
			TargetID:   srv.ID,
			Subject:    str(d, "ip"),
			Title:      fmt.Sprintf("Login SSH ke %s dari IP baru", srv.Name),
			Body:       fmt.Sprintf("User %s dari %s pukul %s.", str(d, "user"), str(d, "ip"), v.clock(ev.At)),
		})
	case contract.EventSSHFailedBurst:
		if str(d, "ip") == "" {
			return nil
		}
		return v.fireOnce(watchdb.Alert{
			Rule:       RuleSSHFailedBurst,
			Severity:   SeverityWarning,
			TargetType: TargetServer,
			TargetID:   srv.ID,
			Subject:    str(d, "ip"),
			Title:      fmt.Sprintf("Lonjakan login SSH gagal di %s", srv.Name),
			Body:       fmt.Sprintf("%d percobaan gagal dari %s dalam %s.", num(d, "count"), str(d, "ip"), duration(time.Duration(num(d, "windowSec"))*time.Second)),
		})
	case contract.EventOOMKill:
		proc := str(d, "process")
		if proc == "" {
			return nil
		}
		return v.fireOnce(watchdb.Alert{
			Rule:       RuleOOMKill,
			Severity:   SeverityWarning,
			TargetType: TargetServer,
			TargetID:   srv.ID,
			Subject:    fmt.Sprintf("%s:%d", proc, num(d, "pid")),
			Title:      fmt.Sprintf("Proses %s di %s dimatikan karena RAM habis", proc, srv.Name),
			Body:       fmt.Sprintf("Kernel mematikan PID %d pukul %s.", num(d, "pid"), v.clock(ev.At)),
		})
	case contract.EventAppErrorNew:
		name, fp := str(d, "app"), str(d, "fingerprint")
		if name == "" || fp == "" {
			return nil
		}
		t := v.appTarget(srv.ID, srv.Name, name)
		body := str(d, "message")
		if loc := str(d, "location"); loc != "" {
			body += "\nLokasi: " + loc
		}
		return v.fireOnce(watchdb.Alert{
			Rule:       RuleAppErrorNew,
			Severity:   SeverityWarning,
			TargetType: t.typ,
			TargetID:   t.id,
			Subject:    t.subject(fp),
			Title:      fmt.Sprintf("Error baru di %s: %s", t.label, str(d, "type")),
			Body:       body,
		})
	}
	return nil
}

// target is where an alert about a collector app goes.
type target struct {
	typ, id string
	// prefix tells apart apps of one server when the alert targets the
	// server.
	prefix string
	label  string
}

func (t target) subject(s string) string { return t.prefix + s }

// appTarget is the app in the configuration linked to the collector app, or
// else the server with the app name in the subject.
func (v eval) appTarget(serverID, serverName, collectorApp string) target {
	if app, ok := v.cfg.CollectorApp(serverID, collectorApp); ok {
		return target{typ: TargetApp, id: app.ID, label: app.Name}
	}
	return target{typ: TargetServer, id: serverID, prefix: collectorApp + ":", label: fmt.Sprintf("%s (%s)", collectorApp, serverName)}
}

// fireOnce fires a one-shot alert unless the same one is still waiting to
// be sent, and closes it at once when its message went out.
func (v eval) fireOnce(a watchdb.Alert) error {
	cur, err := v.active(a.Rule, a.TargetType, a.TargetID, a.Subject)
	if err != nil || cur != nil {
		return err
	}
	if err := v.fire(a); err != nil {
		return err
	}
	return v.closeSent(a.Rule, a.TargetType, a.TargetID, a.Subject)
}

// closeSent resolves a one-shot alert whose message was sent, silently.
func (v eval) closeSent(rule, targetType, targetID, subject string) error {
	cur, err := v.active(rule, targetType, targetID, subject)
	if err != nil || cur == nil || cur.NotifiedAt == nil {
		return err
	}
	cur.Status = watchdb.StatusResolved
	cur.ResolvedAt = ptr(v.now.Unix())
	return v.apply(watchdb.Change{Alert: *cur})
}

// closeReleased closes one-shot alerts that were held and have been sent.
func (v eval) closeReleased() error {
	alerts, err := v.st.Alerts(v.ctx, true, 1000)
	if err != nil {
		return err
	}
	for _, a := range alerts {
		if oneShot[a.Rule] && a.Status == watchdb.StatusFiring && a.NotifiedAt != nil {
			if err := v.closeSent(a.Rule, a.TargetType, a.TargetID, a.Subject); err != nil {
				return err
			}
		}
	}
	return nil
}
