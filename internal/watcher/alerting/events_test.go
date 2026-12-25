package alerting

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// event decodes like the API does, so numbers are float64.
func (h *harness) event(typ string, data string) {
	h.t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		h.t.Fatal(err)
	}
	if err := h.eng.OnEvent(h.ctx, "s1", contract.Event{ID: "e", Type: typ, At: h.clock.t.Unix(), Data: d}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) alertsOf(rule string) []watchdb.Alert {
	h.t.Helper()
	all, err := h.st.Alerts(h.ctx, false, 100)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []watchdb.Alert
	for _, a := range all {
		if a.Rule == rule {
			out = append(out, a)
		}
	}
	return out
}

func TestSSHLoginFromNewIP(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.event(contract.EventSSHLogin, `{"user":"deploy","ip":"192.0.2.10","newIp":false}`)
	h.expect()
	h.event(contract.EventSSHLogin, `{"user":"deploy","ip":"192.0.2.10","newIp":true}`)
	h.expect("[PENTING] Login SSH ke db-prod-1 dari IP baru\nUser deploy dari 192.0.2.10 pukul 10:00 WIB.")
	as := h.alertsOf(RuleSSHNewIP)
	if len(as) != 1 || as[0].Status != watchdb.StatusResolved || as[0].Severity != SeverityHigh || as[0].Subject != "192.0.2.10" {
		t.Fatalf("alert %+v", as)
	}
	// Closed without a recovery message, and not repeated.
	h.clock.advance(time.Hour)
	h.tick()
	h.expect()
	// Another new address is another alert.
	h.event(contract.EventSSHLogin, `{"user":"root","ip":"198.51.100.4","newIp":true}`)
	h.expect("[PENTING] Login SSH ke db-prod-1 dari IP baru")
}

func TestFailedBurst(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.event(contract.EventSSHFailedBurst, `{"ip":"192.0.2.44","count":37,"windowSec":300}`)
	h.expect("[PERINGATAN] Lonjakan login SSH gagal di db-prod-1\n37 percobaan gagal dari 192.0.2.44 dalam 5 menit.")
}

func TestOneShotHeldByQuietHoursIsSentAndClosed(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(23, 0, false))
	h.withConfig(func(c *wconfig.Config) {
		c.Quiet = wconfig.Quiet{Enabled: true, From: "22:00", To: "07:00", WorkspaceIDs: []string{"w1"}}
	})
	h.event(contract.EventSSHLogin, `{"user":"deploy","ip":"192.0.2.10","newIp":true}`)
	h.expect()
	if a := h.activeOn(RuleSSHNewIP, TargetServer, "s1", "192.0.2.10"); a == nil || a.NotifiedAt != nil {
		t.Fatalf("held alert %+v", a)
	}
	// The same event again while held does not add a second alert.
	h.event(contract.EventSSHLogin, `{"user":"deploy","ip":"192.0.2.10","newIp":true}`)
	if n := len(h.alertsOf(RuleSSHNewIP)); n != 1 {
		t.Fatalf("%d alerts", n)
	}
	h.clock.set(wib(7, 0, true))
	h.tick()
	h.expect("[PENTING] Login SSH ke db-prod-1 dari IP baru")
	if a := h.activeOn(RuleSSHNewIP, TargetServer, "s1", "192.0.2.10"); a != nil {
		t.Fatalf("released one-shot alert still active: %+v", a)
	}
	h.clock.advance(time.Hour)
	h.tick()
	h.expect()
}

func TestUnknownEventIgnored(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.event("something_new", `{"x":1}`)
	h.expect()
}

func TestOOMKill(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.event(contract.EventOOMKill, `{"process":"php-fpm8.3","pid":48211}`)
	h.expect("[PERINGATAN] Proses php-fpm8.3 di db-prod-1 dimatikan karena RAM habis\nKernel mematikan PID 48211 pukul 10:00 WIB.")
	h.event(contract.EventOOMKill, `{"process":"php-fpm8.3","pid":48300}`)
	h.expect("[PERINGATAN] Proses php-fpm8.3")
}

func TestAppErrorNewTargetsLinkedApp(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil) // a1 "Portal data" on s1 is collector app portal-data
	h.event(contract.EventAppErrorNew, `{"app":"portal-data","fingerprint":"a1b2c3d4e5f6","type":"QueryException","message":"SQLSTATE[HY000] [2002] Connection refused","location":"UserController"}`)
	h.expect("[PERINGATAN] Error baru di Portal data: QueryException\nSQLSTATE[HY000] [2002] Connection refused\nLokasi: UserController")
	as := h.alertsOf(RuleAppErrorNew)
	if len(as) != 1 || as[0].TargetType != TargetApp || as[0].TargetID != "a1" || as[0].Subject != "a1b2c3d4e5f6" || as[0].Status != watchdb.StatusResolved {
		t.Fatalf("alert %+v", as)
	}
	// An app the phone does not know goes to the server.
	h.event(contract.EventAppErrorNew, `{"app":"worker","fingerprint":"ffffffffffff","type":"Error","message":"x","location":""}`)
	h.expect("[PERINGATAN] Error baru di worker (db-prod-1): Error\nx")
	if as := h.alertsOf(RuleAppErrorNew); as[0].TargetType != TargetServer || as[0].Subject != "worker:ffffffffffff" {
		t.Fatalf("server alert %+v", as[0])
	}
}

func TestEventTextIsCut(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	long := strings.Repeat("x", 5000)
	h.event(contract.EventAppErrorNew, `{"app":"shop","fingerprint":"f1","type":"Error","message":"line one\nline two `+long+`"}`)
	msgs := h.messages()
	if len(msgs) != 1 || len(msgs[0]) > 600 || strings.Contains(msgs[0], "one\nline") {
		t.Fatalf("message %d bytes: %.80q", len(msgs[0]), msgs[0])
	}
}
