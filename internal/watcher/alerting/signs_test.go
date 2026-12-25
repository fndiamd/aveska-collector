package alerting

import (
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// beatApps sends a heartbeat sampled now with the queue and scheduler signs
// given as ages; a negative age means the sign does not exist.
func (h *harness) beatApps(apps ...contract.HeartbeatApp) {
	h.t.Helper()
	ram, disk := 50.0, 40.0
	now := h.clock.t.Unix()
	applied, err := h.st.SaveHeartbeat(h.ctx, "s1", watchdb.Heartbeat{ReceivedAt: now, SampledAt: now, Collector: "0.3.0", RAM: &ram, Disk: &disk, Raw: []byte("{}")})
	if err != nil {
		h.t.Fatal(err)
	}
	hb := &contract.Heartbeat{V: 1, SampledAt: now, Services: []contract.Service{}, Apps: apps}
	if err := h.eng.OnHeartbeat(h.ctx, "s1", hb, applied); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) signs(name string, queueAge, schedulerAge time.Duration) contract.HeartbeatApp {
	a := contract.HeartbeatApp{Name: name}
	if queueAge >= 0 {
		a.QueueSeenAt = ptr(h.clock.t.Add(-queueAge).Unix())
	}
	if schedulerAge >= 0 {
		a.SchedulerSeenAt = ptr(h.clock.t.Add(-schedulerAge).Unix())
	}
	return a
}

func TestQueueStopped(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)
	h.beatApps(h.signs("portal-data", 30*time.Second, 20*time.Second))
	h.beatApps(h.signs("portal-data", 5*time.Minute, 20*time.Second))
	h.expect()
	h.clock.advance(time.Minute)
	h.beatApps(h.signs("portal-data", 6*time.Minute, 20*time.Second))
	h.expect("[PERINGATAN] Queue Portal data berhenti\nTanda terakhir 09:55 WIB, 6 menit sebelum sampel.")
	if a := h.activeOn(RuleQueueStopped, TargetApp, "a1", ""); a == nil {
		t.Fatal("no app alert")
	}
	h.clock.advance(time.Minute)
	h.beatApps(h.signs("portal-data", 7*time.Minute, 20*time.Second))
	h.expect()
	h.clock.advance(time.Minute)
	h.beatApps(h.signs("portal-data", 10*time.Second, 20*time.Second))
	h.expect("[PULIH] Queue Portal data berjalan lagi.")
}

func TestSchedulerBlamedBeforeQueue(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatApps(h.signs("shop", 10*time.Minute, 10*time.Minute))
	h.expect("[PERINGATAN] Scheduler shop (db-prod-1) berhenti")
	if a := h.activeOn(RuleQueueStopped, TargetServer, "s1", "shop"); a != nil {
		t.Fatalf("queue alert while the scheduler is down: %+v", a)
	}
	// The scheduler comes back but the queue worker stays dead.
	h.clock.advance(time.Minute)
	h.beatApps(h.signs("shop", 11*time.Minute, 5*time.Second))
	h.expect("[PULIH] Scheduler shop (db-prod-1) berjalan lagi.", "[PERINGATAN] Queue shop (db-prod-1) berhenti")
}

func TestSignsNeverSeenAreNotJudged(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatApps(h.signs("blog", -1, -1))
	h.expect()
}

func TestAppRemovedFromCollectorClosesSilently(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatApps(h.signs("shop", 30*time.Second, 10*time.Minute))
	h.expect("[PERINGATAN] Scheduler shop")
	h.clock.advance(time.Minute)
	h.beatApps()
	h.expect()
	if a := h.activeOn(RuleSchedulerStopped, TargetServer, "s1", "shop"); a != nil {
		t.Fatalf("alert of a removed app still active: %+v", a)
	}
}
