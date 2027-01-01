package alerting

import (
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// beatPackages sends a heartbeat sampled now; nil packages is an older
// collector or a host without apt.
func (h *harness) beatPackages(p *contract.HeartbeatPackages) {
	h.t.Helper()
	ram, disk := 50.0, 40.0
	now := h.clock.t.Unix()
	applied, err := h.st.SaveHeartbeat(h.ctx, "s1", watchdb.Heartbeat{ReceivedAt: now, SampledAt: now, Collector: "0.4.0", RAM: &ram, Disk: &disk, Raw: []byte("{}")})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.eng.OnHeartbeat(h.ctx, "s1", &contract.Heartbeat{V: 1, SampledAt: now, Packages: p}, applied); err != nil {
		h.t.Fatal(err)
	}
	h.clock.advance(time.Minute)
}

func (h *harness) pkgs(security, total int, reboot bool, age time.Duration) *contract.HeartbeatPackages {
	return &contract.HeartbeatPackages{CheckedAt: h.clock.t.Add(-age).Unix(), Security: security, Upgradable: total, RebootRequired: reboot}
}

func TestSecurityUpdates(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatPackages(h.pkgs(0, 9, false, 0)) // ordinary updates are no alert
	h.expect()
	h.beatPackages(h.pkgs(3, 12, false, time.Hour))
	h.expect("[PERINGATAN] VPS db-prod-1: 3 update keamanan menunggu\nTotal 12 update, dicek 09:01 WIB.")
	id := h.active(RuleUpdatesSecurity).ID

	h.beatPackages(h.pkgs(5, 14, false, 0))
	h.expect()
	if a := h.active(RuleUpdatesSecurity); a == nil || a.ID != id || a.Title != "VPS db-prod-1: 5 update keamanan menunggu" {
		t.Errorf("alert = %+v", a)
	}

	h.beatPackages(nil)
	h.expect()
	if h.active(RuleUpdatesSecurity) == nil {
		t.Error("heartbeat without packages closed the alert")
	}

	h.beatPackages(h.pkgs(0, 2, false, 0))
	h.expect("[PULIH] VPS db-prod-1: tidak ada lagi update keamanan yang menunggu.")
}

func TestRebootRequired(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	for range 2 {
		h.beatPackages(h.pkgs(0, 0, true, 0))
	}
	h.expect("[PERINGATAN] VPS db-prod-1 perlu reboot")
	h.beatPackages(h.pkgs(0, 0, false, 0))
	h.expect("[PULIH] VPS db-prod-1 tidak perlu reboot lagi.")
}

func TestStalePackagesOpenNothing(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatPackages(h.pkgs(3, 12, true, PackagesStaleAfter+time.Minute))
	h.expect()
	h.beatPackages(h.pkgs(3, 12, false, PackagesStaleAfter))
	h.expect("3 update keamanan")
	// An open alert stays open when the data goes stale.
	h.beatPackages(h.pkgs(3, 12, false, 5*24*time.Hour))
	h.expect()
	if h.active(RuleUpdatesSecurity) == nil {
		t.Error("stale data closed the alert")
	}
}

func TestPackageAlertsSurviveServerDown(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatPackages(h.pkgs(3, 12, true, 0))
	h.expect("3 update keamanan", "perlu reboot")
	h.clock.advance(5 * time.Minute)
	h.tick()
	h.expect("[KRITIS] VPS db-prod-1 tidak mengirim kabar")
	if h.active(RuleUpdatesSecurity) == nil || h.active(RuleRebootRequired) == nil {
		t.Error("package alerts changed while the VPS was down")
	}
}

func TestPackageAlertsFollowQuietHours(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.withConfig(func(c *wconfig.Config) {
		c.Quiet = wconfig.Quiet{Enabled: true, From: "22:00", To: "07:00", WorkspaceIDs: []string{"w1"}}
	})
	h.clock.set(wib(23, 0, false))
	h.beatPackages(h.pkgs(3, 12, false, 0))
	h.expect()
	h.beatPackages(h.pkgs(4, 12, false, 0)) // the held text is updated too
	h.clock.set(wib(7, 0, true))
	h.beatPackages(h.pkgs(4, 12, false, 0))
	h.tick()
	h.expect("4 update keamanan menunggu")
}
