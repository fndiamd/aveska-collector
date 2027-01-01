package alerting

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// withConfig saves contracts/config.json after edit: workspace w1 holds
// server s1 (db-prod-1) and app a1 "Portal data" on it; workspace w2 holds
// app a2 "Landing page" without a server.
func (h *harness) withConfig(edit func(*wconfig.Config)) {
	h.t.Helper()
	cfg, err := wconfig.Parse(contracttest.Load(h.t, "config.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	if edit != nil {
		edit(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		h.t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	_, rev, _ := h.st.Config(h.ctx)
	if _, _, err := h.st.PutConfig(h.ctx, cfg, raw, rev, h.clock.t.Unix()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) fail(app string) {
	h.t.Helper()
	h.checkResult(app, watchdb.CheckResult{At: h.clock.t.Unix(), Error: watchdb.CheckTimeout})
}

func (h *harness) ok(app string) {
	h.t.Helper()
	code, ms := 200, 150
	h.checkResult(app, watchdb.CheckResult{At: h.clock.t.Unix(), OK: true, HTTPStatus: &code, LatencyMs: &ms})
}

func (h *harness) checkResult(app string, r watchdb.CheckResult) {
	h.t.Helper()
	if err := h.eng.OnCheck(h.ctx, app, r); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) beatServices(services ...contract.Service) {
	h.t.Helper()
	ram, disk := 50.0, 40.0
	applied, err := h.st.SaveHeartbeat(h.ctx, "s1", watchdb.Heartbeat{
		ReceivedAt: h.clock.t.Unix(), SampledAt: h.clock.t.Unix(), Collector: "0.3.0", RAM: &ram, Disk: &disk, Raw: []byte("{}"),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	hb := &contract.Heartbeat{V: 1, SampledAt: h.clock.t.Unix(), Services: services}
	if err := h.eng.OnHeartbeat(h.ctx, "s1", hb, applied); err != nil {
		h.t.Fatal(err)
	}
}

func svc(name string, active bool) contract.Service {
	return contract.Service{Name: name, Active: &active}
}

func (h *harness) activeOn(rule, targetType, id, subject string) *watchdb.Alert {
	h.t.Helper()
	a, err := h.st.ActiveAlert(h.ctx, rule, targetType, id, subject)
	if err == watchdb.ErrNotFound {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return &a
}

func TestAppDownAfterThreeFailuresNotOne(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)

	h.fail("a2")
	h.clock.advance(time.Minute)
	h.fail("a2")
	h.expect()
	if h.activeOn(RuleAppDown, TargetApp, "a2", "") != nil {
		t.Fatal("app down after 2 failures")
	}
	// A success in between starts the count again.
	h.clock.advance(time.Minute)
	h.ok("a2")
	h.clock.advance(time.Minute)
	h.fail("a2")
	h.clock.advance(time.Minute)
	h.fail("a2")
	h.expect()
	h.clock.advance(time.Minute)
	h.fail("a2")
	h.expect("[KRITIS] App Landing page tidak bisa diakses\n3 cek terakhir gagal sejak 10:03 WIB: tidak menjawab dalam 10 detik.")
	h.clock.advance(time.Minute)
	h.fail("a2")
	h.tick()
	h.expect()

	// Reminder after 30 minutes, then recovery.
	h.clock.set(36 * time.Minute)
	h.tick()
	h.expect("[KRITIS] Masih: App Landing page tidak bisa diakses sejak 10:03 WIB (33 menit).")
	h.clock.set(40 * time.Minute)
	h.ok("a2")
	h.expect("[PULIH] App Landing page bisa diakses lagi setelah 37 menit.")
	h.clock.advance(time.Minute)
	h.ok("a2")
	h.tick()
	h.expect()
}

func TestAppOnSilentServerJoinsServerAlert(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)
	h.beatEveryMinute(10*time.Minute, 50, 40) // last heartbeat 10:10

	// The app fails faster than the server rule: its alert waits once the
	// server has missed heartbeats.
	for _, at := range []time.Duration{10*time.Minute + 30*time.Second, 11 * time.Minute, 11*time.Minute + 40*time.Second} {
		h.clock.set(at)
		h.fail("a1")
		h.tick()
	}
	h.expect()
	if a := h.activeOn(RuleAppDown, TargetApp, "a1", ""); a == nil || a.Status != watchdb.StatusFiring || a.NotifiedAt != nil {
		t.Fatalf("app alert should be firing and held: %+v", a)
	}
	h.clock.set(13 * time.Minute)
	h.tick()
	h.expect("[KRITIS] VPS db-prod-1 tidak mengirim kabar\nHeartbeat terakhir 10:10 WIB, 3 menit lalu.\nApp di VPS ini: Portal data.")
	for d := 13 * time.Minute; d <= 50*time.Minute; d += 30 * time.Second {
		h.clock.set(d)
		h.fail("a1")
		h.tick()
	}
	h.expect("[KRITIS] Masih: VPS db-prod-1 tidak mengirim kabar") // only the server reminds

	// The server is back but the app is still down: now its alert goes out.
	h.clock.set(51 * time.Minute)
	h.beat(50, 40)
	h.expect("[PULIH] VPS db-prod-1 mengirim kabar lagi")
	h.tick()
	h.expect("[KRITIS] App Portal data tidak bisa diakses")
	h.ok("a1")
	h.expect("[PULIH] App Portal data bisa diakses lagi")
}

func TestAppRecoveringWithServerSendsNothing(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)
	h.beatEveryMinute(10*time.Minute, 50, 40)
	for d := 10*time.Minute + 30*time.Second; d <= 15*time.Minute; d += 30 * time.Second {
		h.clock.set(d)
		h.fail("a1")
		h.tick()
	}
	h.expect("[KRITIS] VPS db-prod-1 tidak mengirim kabar")
	h.clock.set(16 * time.Minute)
	h.beat(50, 40)
	h.ok("a1")
	h.tick()
	h.expect("[PULIH] VPS db-prod-1 mengirim kabar lagi")
	all, _ := h.st.Alerts(h.ctx, false, 10)
	for _, a := range all {
		if a.Status != watchdb.StatusResolved {
			t.Errorf("alert left open: %+v", a)
		}
	}
}

// wib returns the offset from t0 (10:00 WIB on 24 Dec) for a WIB clock time,
// on 24 Dec or, with nextDay, on 25 Dec.
func wib(hh, mm int, nextDay bool) time.Duration {
	d := time.Duration(hh-10)*time.Hour + time.Duration(mm)*time.Minute
	if nextDay {
		d += 24 * time.Hour
	}
	return d
}

func TestQuietHoursPassOnlyCritical(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(21, 0, false))
	h.withConfig(func(c *wconfig.Config) {
		c.Quiet = wconfig.Quiet{Enabled: true, From: "22:00", To: "07:00", WorkspaceIDs: []string{"w1", "w2"}}
	})
	h.beat(50, 40)

	h.clock.set(wib(22, 30, false))
	h.beat(50, 85) // disk warning on s1 (w1): held
	h.expect()
	if a := h.activeOn(RuleDiskHigh, TargetServer, "s1", ""); a == nil || a.Status != watchdb.StatusFiring {
		t.Fatalf("disk alert not recorded: %+v", a)
	}
	for range 6 { // RAM high for 5 minutes: held too
		h.clock.advance(time.Minute)
		h.beat(95, 85)
		h.tick()
	}
	h.expect()

	// A critical alert passes.
	for range 3 {
		h.clock.advance(time.Minute)
		h.fail("a2")
	}
	h.expect("[KRITIS] App Landing page tidak bisa diakses")
	h.clock.advance(time.Minute)
	h.ok("a2")
	h.expect("[PULIH] App Landing page bisa diakses lagi")

	// A warning that comes and goes inside quiet hours leaves no message.
	h.clock.set(wib(23, 0, false))
	h.beatServices(svc("mysql", false))
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", false))
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", true))
	h.expect()

	// Past midnight still quiet; RAM and disk stay high.
	h.clock.set(wib(3, 0, true))
	h.beat(95, 85)
	h.tick()
	h.expect()

	// At 07:00 the alerts still active arrive as one summary.
	h.clock.set(wib(6, 59, true))
	h.beat(95, 85)
	h.tick()
	h.expect()
	h.clock.set(wib(7, 0, true))
	h.beat(95, 85)
	h.tick()
	// The service heartbeats above reported low RAM and disk, which closed
	// the first alerts silently; these two were opened again at 03:00.
	h.expect("[RINGKASAN] 2 alert masih aktif:\n- [PERINGATAN] RAM db-prod-1 mencapai 95%\n- [PERINGATAN] Disk db-prod-1 mencapai 85%")
	h.clock.advance(time.Minute)
	h.beat(95, 85)
	h.tick()
	h.expect()
	h.clock.advance(time.Minute)
	h.beat(50, 40)
	h.expect("[PULIH] RAM db-prod-1 turun ke 50%.", "[PULIH] Disk db-prod-1 turun ke 40%.")
}

func TestQuietHoursOnlyForChosenWorkspaces(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(23, 0, false))
	h.withConfig(func(c *wconfig.Config) {
		c.Quiet = wconfig.Quiet{Enabled: true, From: "22:00", To: "07:00", WorkspaceIDs: []string{"w2"}}
	})
	h.beat(50, 85) // s1 is in w1, which is not quiet
	h.expect("[PERINGATAN] Disk db-prod-1 mencapai 85%")
}

func TestQuietHoursOffByDefault(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(23, 0, false))
	h.beat(50, 85)
	h.expect("[PERINGATAN] Disk db-prod-1 mencapai 85%")
}

func TestLimitsFromConfig(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(func(c *wconfig.Config) { c.Limits = wconfig.Limits{RAM: 80, Disk: 95} })
	h.beat(50, 91)
	h.expect()
	h.clock.advance(time.Minute)
	h.beat(50, 95)
	h.expect("[PERINGATAN] Disk db-prod-1 mencapai 95%\nMelewati batas 95%.")
	for range 6 {
		h.clock.advance(time.Minute)
		h.beat(82, 95)
	}
	h.expect("[PERINGATAN] RAM db-prod-1 mencapai 82%\nDi atas batas 80% selama 5 menit.")
}

func TestServiceStoppedAfterTwoSamples(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)
	h.beatServices(svc("mysql", true), svc("nginx", true))

	// One sample down is not enough.
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", false), svc("nginx", true))
	h.expect()
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", true), svc("nginx", true))
	h.expect()
	if a := h.activeOn(RuleServiceStopped, TargetServer, "s1", "mysql"); a != nil {
		t.Errorf("pending alert left: %+v", a)
	}

	// Two in a row fire, one alert per unit.
	for range 2 {
		h.clock.advance(time.Minute)
		h.beatServices(svc("mysql", false), svc("nginx", false))
	}
	h.expect(
		"[PERINGATAN] Service mysql di db-prod-1 berhenti\nTidak aktif di 2 sampel berturut-turut.",
		"[PERINGATAN] Service nginx di db-prod-1 berhenti",
	)
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", false), svc("nginx", false))
	h.expect()

	// A null state changes nothing; recovery sends one message; a unit
	// removed from the collector is closed without a message.
	h.clock.advance(time.Minute)
	h.beatServices(contract.Service{Name: "mysql"}, svc("nginx", false))
	h.expect()
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", true), svc("nginx", false))
	h.expect("[PULIH] Service mysql di db-prod-1 aktif lagi.")
	h.clock.advance(time.Minute)
	h.beatServices(svc("mysql", true))
	h.expect()
	if a := h.activeOn(RuleServiceStopped, TargetServer, "s1", "nginx"); a != nil {
		t.Errorf("alert of removed unit still active: %+v", a)
	}
}

func TestSSLExpiring(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.withConfig(nil)
	at := func(days int) watchdb.CheckResult {
		code, ms := 200, 90
		exp := h.clock.t.Add(time.Duration(days)*24*time.Hour + time.Hour).Unix()
		return watchdb.CheckResult{At: h.clock.t.Unix(), OK: true, HTTPStatus: &code, LatencyMs: &ms, SSLExpiresAt: &exp}
	}
	h.checkResult("a1", at(30))
	h.expect()
	h.checkResult("a1", at(10))
	h.expect("[PERINGATAN] Sertifikat SSL Portal data habis dalam 10 hari\nBerlaku sampai 3 Jan 2027 11:00 WIB.")
	h.clock.advance(time.Minute)
	h.checkResult("a1", at(9))
	h.fail("a1") // no certificate read: no change
	h.expect()
	if a := h.activeOn(RuleSSLExpiring, TargetApp, "a1", ""); a.Title != "Sertifikat SSL Portal data habis dalam 9 hari" {
		t.Errorf("title = %q, want the days left now", a.Title)
	}
	h.checkResult("a1", at(89))
	h.expect("[PULIH] Sertifikat SSL Portal data sudah diperbarui")
}

func TestMuteStopsReminders(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(50, 40)
	h.clock.set(3 * time.Minute)
	h.tick()
	h.expect("[KRITIS] VPS db-prod-1 tidak mengirim kabar")
	a := h.active(RuleServerDown)
	if err := h.st.Mute(h.ctx, a.ID, ptr(t0.Add(63*time.Minute).Unix())); err != nil {
		t.Fatal(err)
	}
	for d := 3 * time.Minute; d < 63*time.Minute; d += 15 * time.Second {
		h.clock.set(d)
		h.tick()
	}
	h.expect()
	h.clock.set(63 * time.Minute)
	h.tick()
	h.expect("[KRITIS] Masih: VPS db-prod-1 tidak mengirim kabar")
}

func TestCheckOfUnknownAppIsDropped(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	for range 5 {
		h.fail("a9")
	}
	h.expect()
	if st, _ := h.st.AppStates(h.ctx); len(st) != 0 {
		t.Errorf("state stored for an unknown app: %+v", st)
	}
}

func TestTelegramModeFollowsConfigAndPush(t *testing.T) {
	for _, tc := range []struct {
		push, telegram, noTelegram bool
		want                       string
	}{
		{false, false, false, watchdb.TelegramSend}, // no push: Telegram is the only channel
		{true, true, false, watchdb.TelegramSend},
		{true, false, false, watchdb.TelegramFallback},
		{true, true, true, watchdb.TelegramNone}, // push only
		{false, true, true, watchdb.TelegramSend},
	} {
		h := newHarness(t, 0)
		h.eng.push, h.eng.noTelegram = tc.push, tc.noTelegram
		h.withConfig(func(c *wconfig.Config) { c.Notify = &wconfig.Notify{Telegram: new(tc.telegram)} })
		h.beat(10, 10)
		h.clock.advance(4 * time.Minute)
		h.tick()
		msgs, err := h.st.Messages(h.ctx)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("messages = %+v, %v", msgs, err)
		}
		if msgs[0].Telegram != tc.want {
			t.Errorf("push=%v telegram=%v: mode %q, want %q", tc.push, tc.telegram, msgs[0].Telegram, tc.want)
		}
	}
}
