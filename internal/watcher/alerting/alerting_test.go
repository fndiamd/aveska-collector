package alerting

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// t0 is 2026-12-24 10:00:00 WIB.
var t0 = time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) set(d time.Duration)     { c.t = t0.Add(d) }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

type harness struct {
	t     *testing.T
	ctx   context.Context
	path  string
	st    *watchdb.Store
	clock *fakeClock
	eng   *Engine
	wakes int
	seq   int64
}

func jakarta(t *testing.T) *time.Location {
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// newHarness starts a watcher at start (relative to t0) with a fresh
// database and one server "s1" named db-prod-1.
func newHarness(t *testing.T, start time.Duration) *harness {
	t.Helper()
	h := &harness{t: t, ctx: context.Background(), path: filepath.Join(t.TempDir(), "watcher.db"), clock: &fakeClock{}}
	h.clock.set(start)
	h.open()
	if _, err := h.st.SetServerToken(h.ctx, "s1", "db-prod-1", token.Hash("vps_s1"), h.clock.t.Unix()); err != nil {
		t.Fatal(err)
	}
	return h
}

// open (re)starts the watcher on the same database, as a restart would.
func (h *harness) open() {
	h.t.Helper()
	st, err := watchdb.Open(h.ctx, h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { st.Close() })
	h.st = st
	h.eng = New(Config{Store: st, Now: h.clock.now, Location: jakarta(h.t), Log: quiet, Wake: func() { h.wakes++ }})
}

func (h *harness) restart() {
	h.t.Helper()
	h.st.Close()
	h.open()
}

// beat delivers a heartbeat sampled now with the given RAM and disk.
func (h *harness) beat(ram, disk float64) {
	h.t.Helper()
	h.beatSampled(h.clock.t.Unix(), ram, disk)
}

func (h *harness) beatSampled(sampledAt int64, ram, disk float64) bool {
	h.t.Helper()
	applied, err := h.st.SaveHeartbeat(h.ctx, "s1", watchdb.Heartbeat{
		ReceivedAt: h.clock.t.Unix(), SampledAt: sampledAt, Collector: "0.3.0", RAM: &ram, Disk: &disk, Raw: []byte("{}"),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.eng.OnHeartbeat(h.ctx, "s1", applied); err != nil {
		h.t.Fatal(err)
	}
	return applied
}

func (h *harness) tick() {
	h.t.Helper()
	if err := h.eng.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) messages() []string {
	h.t.Helper()
	ms, err := h.st.Messages(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		out = append(out, m.Text)
	}
	return out
}

// expect checks the messages queued since the last call.
func (h *harness) expect(want ...string) {
	h.t.Helper()
	all := h.messages()
	got := all[min(int(h.seq), len(all)):]
	h.seq = int64(len(all))
	if len(got) != len(want) {
		h.t.Fatalf("new messages = %q, want %d matching %q", got, len(want), want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			h.t.Errorf("message %d = %q, want it to contain %q", i, got[i], want[i])
		}
	}
}

func (h *harness) active(rule string) *watchdb.Alert {
	h.t.Helper()
	a, err := h.st.ActiveAlert(h.ctx, rule, TargetServer, "s1")
	if err == watchdb.ErrNotFound {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return &a
}

// beatEveryMinute sends heartbeats each minute from the current time up to
// and including end, ticking every 15 seconds in between.
func (h *harness) beatEveryMinute(end time.Duration, ram, disk float64) {
	h.t.Helper()
	for h.clock.t.Before(t0.Add(end)) || h.clock.t.Equal(t0.Add(end)) {
		h.beat(ram, disk)
		for range 4 {
			h.tick()
			h.clock.advance(15 * time.Second)
		}
	}
}

func TestServerDownCycle(t *testing.T) {
	h := newHarness(t, -time.Hour) // started long ago: no grace
	h.clock.set(0)
	h.beatEveryMinute(10*time.Minute, 50, 40)
	h.expect()

	// Last heartbeat at 10:10. Silent for 2:59 is fine.
	h.clock.set(10*time.Minute + 2*time.Minute + 59*time.Second)
	h.tick()
	h.expect()
	h.clock.set(13 * time.Minute)
	h.tick()
	h.expect("[KRITIS] VPS db-prod-1 tidak mengirim kabar\nHeartbeat terakhir 10:10 WIB, 3 menit lalu.")
	if h.wakes == 0 {
		t.Error("dispatcher was not woken")
	}

	// Ticking on does not repeat the alert before a reminder is due.
	for d := 13 * time.Minute; d < 43*time.Minute; d += 15 * time.Second {
		h.clock.set(d)
		h.tick()
	}
	h.expect()
	h.clock.set(43 * time.Minute)
	h.tick()
	h.expect("[KRITIS] Masih: VPS db-prod-1 tidak mengirim kabar sejak 10:10 WIB (33 menit).")
	h.clock.set(50 * time.Minute)
	h.tick()
	h.expect()

	// One message when it comes back.
	h.beat(50, 40)
	h.expect("[PULIH] VPS db-prod-1 mengirim kabar lagi setelah 40 menit.")
	h.clock.advance(time.Minute)
	h.beat(50, 40)
	h.tick()
	h.expect()
	if a := h.active(RuleServerDown); a != nil {
		t.Errorf("alert still active: %+v", a)
	}
	all, _ := h.st.Alerts(h.ctx, false, 10)
	if len(all) != 1 || all[0].Status != watchdb.StatusResolved || *all[0].StartedAt != t0.Add(10*time.Minute).Unix() {
		t.Errorf("history = %+v", all)
	}
}

func TestNeverHeardServerIsNotJudged(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(time.Hour)
	h.tick()
	h.expect()
}

func TestStartupGrace(t *testing.T) {
	// The server was last heard 10 minutes before this watcher started.
	h := newHarness(t, 0)
	h.clock.set(-10 * time.Minute)
	h.beat(50, 40)
	h.clock.set(0)
	h.restart()

	h.clock.set(2*time.Minute + 59*time.Second)
	h.tick()
	h.expect()
	h.clock.set(3 * time.Minute)
	h.tick()
	h.expect("tidak mengirim kabar\nHeartbeat terakhir 09:50 WIB, 13 menit lalu.")
}

func TestRestartDoesNotRaiseFalseAlerts(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatEveryMinute(5*time.Minute, 50, 40)

	// The watcher is down for 20 minutes while the collector keeps running.
	h.clock.set(25 * time.Minute)
	h.restart()
	for d := 25 * time.Minute; d < 28*time.Minute; d += 15 * time.Second {
		h.clock.set(d)
		h.tick()
		if d == 25*time.Minute+40*time.Second {
			h.beat(50, 40) // first heartbeat after the restart
		}
	}
	h.beatEveryMinute(40*time.Minute, 50, 40)
	h.expect()
}

func TestRestartKeepsFiringAlertWithoutRepeating(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(50, 91)
	h.clock.set(3 * time.Minute)
	h.tick()
	h.expect("Disk db-prod-1 mencapai 91%", "tidak mengirim kabar")

	h.clock.set(10 * time.Minute)
	h.restart()
	for d := 10 * time.Minute; d < 20*time.Minute; d += 15 * time.Second {
		h.clock.set(d)
		h.tick()
	}
	h.expect() // no repeat during grace, no reminder before 30 minutes
	h.beat(50, 91)
	h.expect("[PULIH] VPS db-prod-1 mengirim kabar lagi setelah 20 menit.")
	if h.active(RuleDiskHigh) == nil {
		t.Error("disk alert lost across restart")
	}
}

func TestRAMNeedsFiveMinutes(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatEveryMinute(4*time.Minute, 95, 40)
	h.expect()
	if a := h.active(RuleRAMHigh); a == nil || a.Status != watchdb.StatusPending {
		t.Fatalf("want pending alert, got %+v", a)
	}
	h.clock.set(5 * time.Minute)
	h.beat(93.25, 40)
	h.expect("[PERINGATAN] RAM db-prod-1 mencapai 93.3%\nDi atas batas 90% selama 5 menit.")
	h.clock.set(6 * time.Minute)
	h.beat(87, 40) // under the limit but not 5 points under
	h.expect()
	h.clock.set(7 * time.Minute)
	h.beat(84.9, 40)
	h.expect("[PULIH] RAM db-prod-1 turun ke 84.9%.")
}

func TestRAMDipResetsPending(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatEveryMinute(3*time.Minute, 95, 40)
	h.clock.set(4 * time.Minute)
	h.beat(89, 40)
	if h.active(RuleRAMHigh) != nil {
		t.Fatal("pending alert must be dropped when RAM falls under the limit")
	}
	// Pending starts again at 10:05, so 10:09 is too early and 10:10 fires.
	h.clock.set(5 * time.Minute)
	h.beatEveryMinute(9*time.Minute, 95, 40)
	h.expect()
	h.clock.set(10 * time.Minute)
	h.beat(95, 40)
	h.expect("RAM db-prod-1 mencapai 95%")
	all, _ := h.st.Alerts(h.ctx, false, 10)
	if len(all) != 1 {
		t.Errorf("dropped pending alerts must not stay in history: %+v", all)
	}
}

func TestDiskFiresAtOnceWithHysteresis(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(50, 80)
	h.expect("[PERINGATAN] Disk db-prod-1 mencapai 80%\nMelewati batas 80%.")
	for i, v := range []float64{91, 79, 75.5} {
		h.clock.set(time.Duration(i+1) * time.Minute)
		h.beat(50, v)
	}
	h.expect()
	h.clock.set(5 * time.Minute)
	h.beat(50, 74.9)
	h.expect("[PULIH] Disk db-prod-1 turun ke 74.9%.")
	h.clock.set(6 * time.Minute)
	h.beat(50, 82)
	h.expect("Disk db-prod-1 mencapai 82%")
}

func TestWarningsAreNotRepeated(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatEveryMinute(3*time.Hour, 50, 91)
	h.expect("Disk db-prod-1 mencapai 91%")
}

func TestMutedCriticalIsNotRepeated(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(50, 40)
	h.clock.set(3 * time.Minute)
	h.tick()
	h.expect("tidak mengirim kabar")
	a := h.active(RuleServerDown)
	a.MutedUntil = ptr(t0.Add(2 * time.Hour).Unix())
	if _, err := h.st.Apply(h.ctx, watchdb.Change{Alert: *a}); err != nil {
		t.Fatal(err)
	}
	h.clock.set(90 * time.Minute)
	h.tick()
	h.expect()
	h.clock.set(2 * time.Hour)
	h.tick()
	h.expect("Masih: VPS db-prod-1")
}

func TestLateAndDuplicateHeartbeats(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatSampled(t0.Unix(), 50, 40)
	h.clock.set(time.Minute)
	if !h.beatSampled(t0.Unix()+60, 50, 85) {
		t.Fatal("newer heartbeat not applied")
	}
	h.expect("Disk db-prod-1 mencapai 85%")

	// A late heartbeat sampled earlier, with a disk value that would
	// resolve the alert, still proves the server is alive but does not
	// change values.
	h.clock.set(10 * time.Minute)
	if h.beatSampled(t0.Unix()+30, 50, 10) {
		t.Fatal("older heartbeat applied")
	}
	h.beatSampled(t0.Unix()+60, 50, 10) // duplicate
	h.expect()
	srv, _ := h.st.ServerByID(h.ctx, "s1")
	if *srv.Disk != 85 || *srv.LastHeartbeatAt != t0.Add(10*time.Minute).Unix() {
		t.Errorf("state = disk %v last %v", *srv.Disk, *srv.LastHeartbeatAt)
	}
	h.clock.set(12 * time.Minute)
	h.tick()
	h.expect()
}

func TestWrongVPSClockUsesReceiveTime(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	// The VPS clock is a day behind, yet it is reporting.
	h.beatSampled(t0.Add(-24*time.Hour).Unix(), 50, 40)
	h.clock.set(2 * time.Minute)
	h.beatSampled(t0.Add(-24*time.Hour+2*time.Minute).Unix(), 50, 40)
	h.clock.set(4 * time.Minute)
	h.tick()
	h.expect()
}

func TestRAMPendingDroppedWhenServerGoesDown(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(95, 40)
	h.clock.set(3 * time.Minute)
	h.tick()
	h.expect("tidak mengirim kabar")
	h.clock.set(10 * time.Minute)
	h.beat(95, 40)
	h.expect("mengirim kabar lagi")
	if a := h.active(RuleRAMHigh); a == nil || *a.PendingSince != t0.Add(10*time.Minute).Unix() {
		t.Errorf("RAM pending must restart, got %+v", a)
	}
}

func TestRemovedServerIsResolvedSilently(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beat(50, 91)
	h.expect("Disk")
	if err := h.st.RemoveServer(h.ctx, "s1", h.clock.t.Unix()); err != nil {
		t.Fatal(err)
	}
	h.clock.set(time.Hour)
	h.tick()
	h.expect()
	if act, _ := h.st.Alerts(h.ctx, true, 10); len(act) != 0 {
		t.Errorf("active alerts left: %+v", act)
	}
	if _, err := h.st.ServerByToken(h.ctx, token.Hash("vps_s1")); err != watchdb.ErrNotFound {
		t.Errorf("token still valid: %v", err)
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Second:                "kurang dari 1 menit",
		3 * time.Minute:                 "3 menit",
		60 * time.Minute:                "1 jam",
		65*time.Minute + 20*time.Second: "1 jam 5 menit",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%s) = %q, want %q", d, got, want)
		}
	}
}
