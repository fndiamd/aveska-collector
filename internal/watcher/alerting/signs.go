package alerting

import (
	"fmt"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Laravel queue and scheduler rules from docs/02-kontrak-data.md.
const (
	RuleSchedulerStopped = "scheduler_stopped"
	RuleQueueStopped     = "queue_stopped"
	// SignMaxAge is how old a sign may be.
	SignMaxAge = 5 * time.Minute
)

type sign struct {
	rule, what string
	seenAt     *int64
}

// judgeSigns fires when the queue or scheduler sign of an app is older than
// SignMaxAge at the time of the sample. A queue that stopped together with
// the scheduler is blamed on the scheduler only.
func (v eval) judgeSigns(srv watchdb.ServerState, sampledAt int64, apps []contract.HeartbeatApp) error {
	seen := map[string]bool{}
	for _, app := range apps {
		t := v.appTarget(srv.ID, srv.Name, app.Name)
		schedulerStale := stale(app.SchedulerSeenAt, sampledAt)
		for _, s := range []sign{
			{RuleSchedulerStopped, "Scheduler", app.SchedulerSeenAt},
			{RuleQueueStopped, "Queue", app.QueueSeenAt},
		} {
			subject := strings.TrimSuffix(t.prefix, ":")
			seen[s.rule+"\x00"+t.typ+"\x00"+t.id+"\x00"+subject] = true
			a, err := v.active(s.rule, t.typ, t.id, subject)
			if err != nil {
				return err
			}
			isStale := stale(s.seenAt, sampledAt)
			switch {
			case isStale && a == nil && !(s.rule == RuleQueueStopped && schedulerStale):
				last := *s.seenAt
				err = v.fire(watchdb.Alert{
					Rule:       s.rule,
					Severity:   SeverityWarning,
					TargetType: t.typ,
					TargetID:   t.id,
					Subject:    subject,
					Title:      fmt.Sprintf("%s %s berhenti", s.what, t.label),
					Body:       fmt.Sprintf("Tanda terakhir %s, %s sebelum sampel.", v.clock(last), duration(time.Duration(sampledAt-last)*time.Second)),
					StartedAt:  ptr(last + int64(SignMaxAge/time.Second)),
				})
			case !isStale && s.seenAt != nil && a != nil:
				err = v.resolve(*a, fmt.Sprintf("%s %s berjalan lagi.", s.what, t.label))
			}
			if err != nil {
				return err
			}
		}
	}
	// An app that left the collector config is no longer watched.
	for _, rule := range []string{RuleSchedulerStopped, RuleQueueStopped} {
		for _, typ := range []string{TargetServer, TargetApp} {
			ids := []string{srv.ID}
			if typ == TargetApp {
				ids = nil
				for _, app := range v.cfg.AppsOn(srv.ID) {
					ids = append(ids, app.ID)
				}
			}
			for _, id := range ids {
				list, err := v.st.ActiveAlertsFor(v.ctx, rule, typ, id)
				if err != nil {
					return err
				}
				for _, a := range list {
					if seen[rule+"\x00"+typ+"\x00"+id+"\x00"+a.Subject] {
						continue
					}
					a.Status = watchdb.StatusResolved
					a.ResolvedAt = ptr(v.now.Unix())
					if err := v.apply(watchdb.Change{Alert: a}); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func stale(seenAt *int64, sampledAt int64) bool {
	return seenAt != nil && time.Duration(sampledAt-*seenAt)*time.Second > SignMaxAge
}
