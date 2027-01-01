package alerting

import (
	"fmt"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Package rules from docs/02-kontrak-data.md.
const (
	RuleUpdatesSecurity = "updates_security"
	RuleRebootRequired  = "reboot_required"

	// PackagesStaleAfter is the age of a check that no longer opens alerts.
	PackagesStaleAfter = 48 * time.Hour
)

// judgePackages fires and resolves the security update and reboot rules. A
// heartbeat without packages, from an older collector or a host without apt,
// keeps them as they are.
func (v eval) judgePackages(srv watchdb.ServerState, sampledAt int64, p *contract.HeartbeatPackages) error {
	if p == nil {
		return nil
	}
	// Both times come from the VPS, so a wrong clock there does not matter.
	stale := time.Duration(sampledAt-p.CheckedAt)*time.Second > PackagesStaleAfter
	rules := []struct {
		rule        string
		on          bool
		title, body string
		recovered   string
	}{
		{
			rule:      RuleUpdatesSecurity,
			on:        p.Security > 0,
			title:     fmt.Sprintf("VPS %s: %d update keamanan menunggu", srv.Name, p.Security),
			body:      fmt.Sprintf("Total %d update, dicek %s.", p.Upgradable, v.clock(p.CheckedAt)),
			recovered: fmt.Sprintf("VPS %s: tidak ada lagi update keamanan yang menunggu.", srv.Name),
		},
		{
			rule:      RuleRebootRequired,
			on:        p.RebootRequired,
			title:     fmt.Sprintf("VPS %s perlu reboot", srv.Name),
			body:      "Update yang sudah terpasang baru berlaku setelah reboot.",
			recovered: fmt.Sprintf("VPS %s tidak perlu reboot lagi.", srv.Name),
		},
	}
	for _, r := range rules {
		a, err := v.active(r.rule, TargetServer, srv.ID, "")
		if err != nil {
			return err
		}
		switch {
		case r.on && a == nil && !stale:
			err = v.fire(watchdb.Alert{Rule: r.rule, Severity: SeverityWarning, TargetType: TargetServer, TargetID: srv.ID, Title: r.title, Body: r.body})
		case r.on && a != nil:
			err = v.retitle(*a, r.title, r.body)
		case !r.on && a != nil:
			err = v.resolve(*a, r.recovered)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// retitle updates the text of an active alert without sending a message.
func (v eval) retitle(a watchdb.Alert, title, body string) error {
	if a.Title == title && a.Body == body {
		return nil
	}
	a.Title, a.Body = title, body
	return v.apply(watchdb.Change{Alert: a})
}
