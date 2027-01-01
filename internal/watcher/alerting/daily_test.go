package alerting

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// runTo keeps the server alive with the given disk usage until end, with a
// heartbeat and a tick every 10 minutes.
func (h *harness) runTo(end time.Duration, disk float64) {
	h.t.Helper()
	for h.clock.t.Before(t0.Add(end)) {
		h.beat(50, disk)
		h.tick()
		h.clock.advance(10 * time.Minute)
	}
	h.clock.set(end)
}

// days returns the offset of a WIB clock time n days after t0's date.
func days(n, hh, mm int) time.Duration {
	return wib(hh, mm, false) + time.Duration(n)*24*time.Hour
}

const firstDisk = "[PERINGATAN] Disk db-prod-1 mencapai 86%"

func TestTwoDayWarningHasTwoReminders(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 10, false))
	h.runTo(days(2, 14, 10), 86)
	h.expect(firstDisk,
		"[PENGINGAT] 1 warning masih aktif\n- Disk db-prod-1 mencapai 86% sejak 24 Des 14.10 (18 jam)",
		"[PENGINGAT] 1 warning masih aktif\n- Disk db-prod-1 mencapai 86% sejak 24 Des 14.10 (2 hari)")
	h.beat(50, 70)
	h.runTo(days(4, 12, 0), 70)
	h.expect("[PULIH] Disk db-prod-1 turun ke 70%.")
}

func TestReminderComesAtItsTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(func(c *wconfig.Config) { c.Remind = &wconfig.Remind{At: "16:30"} })
	h.clock.set(wib(12, 0, false)) // less than 6 hours before: not today
	h.runTo(days(1, 16, 30), 86)
	h.expect(firstDisk)
	h.beat(50, 86)
	h.tick()
	h.expect("[PENGINGAT] 1 warning masih aktif")
}

func TestRemindersShareOneMessage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(nil)
	h.clock.set(wib(14, 0, false))
	beat := func() {
		h.beatServices(svc("mysql", false), svc("redis", false))
	}
	beat()
	h.clock.advance(time.Minute)
	beat()
	h.expect("Service mysql", "Service redis")
	a := h.activeOn(RuleServiceStopped, TargetServer, "s1", "redis")

	h.clock.set(days(1, 9, 0))
	beat()
	h.tick()
	h.expect("[PENGINGAT] 2 warning masih aktif\n- Service mysql di db-prod-1 berhenti sejak 24 Des 14.00 (19 jam)\n- Service redis")
	if got, _ := h.st.AlertByID(h.ctx, a.ID); *got.NotifiedAt != h.clock.t.Unix() {
		t.Errorf("second alert not marked as reminded: %d", *got.NotifiedAt)
	}
}

func TestReminderListIsCut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	var list []contract.Service
	for i := range 25 {
		list = append(list, svc(fmt.Sprintf("unit%02d", i), false))
	}
	h.beatServices(list...)
	h.clock.advance(time.Minute)
	h.beatServices(list...)
	h.seq = int64(len(h.messages()))
	h.clock.set(days(1, 9, 0))
	h.beatServices(list...)
	h.tick()
	h.expect("[PENGINGAT] 25 warning masih aktif")
	ms := h.messages()
	if last := ms[len(ms)-1]; strings.Count(last, "\n") != maxReminderLines+1 || !strings.HasSuffix(last, "- dan 5 lainnya") {
		t.Errorf("message = %q", last)
	}
}

func TestResolvedBeforeReminderIsLeftOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 8, 50), 86)
	h.runTo(days(1, 12, 0), 60)
	h.expect(firstDisk, "[PULIH] Disk db-prod-1 turun ke 60%.")
}

func TestReminderSurvivesRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 9, 2), 86)
	h.expect(firstDisk, "[PENGINGAT]")
	h.restart()
	h.runTo(days(1, 23, 0), 86)
	h.expect()
}

func TestReminderAfterWatcherWasDown(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 8, 0), 86)
	h.expect(firstDisk)

	h.clock.set(days(1, 13, 0))
	h.restart()
	h.beat(50, 86)
	h.tick()
	h.expect() // startup grace
	h.clock.advance(StartupGrace)
	h.runTo(days(2, 8, 0), 86)
	h.expect("[PENGINGAT] 1 warning masih aktif")
}

func TestMissedReminderDoesNotComeAtNight(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 8, 0), 86)
	h.expect(firstDisk)
	h.clock.set(days(2, 1, 0))
	h.restart()
	h.runTo(days(2, 9, 0), 86)
	h.expect()
	h.beat(50, 86)
	h.tick()
	h.expect("[PENGINGAT]")
}

func TestMuteHoldsReminder(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.clock.set(wib(14, 0, false))
	h.runTo(wib(15, 0, false), 86)
	h.expect(firstDisk)
	if err := h.st.Mute(h.ctx, h.active(RuleDiskHigh).ID, ptr(t0.Add(days(1, 12, 0)).Unix())); err != nil {
		t.Fatal(err)
	}
	h.runTo(days(2, 9, 0), 86)
	h.expect() // muted at 09:00; the day is skipped, not postponed
	h.beat(50, 86)
	h.tick()
	h.expect("[PENGINGAT]")
}

func quietHours(from, to, at string) func(*wconfig.Config) {
	return func(c *wconfig.Config) {
		c.Quiet = wconfig.Quiet{Enabled: true, From: from, To: to, WorkspaceIDs: []string{"w1"}}
		c.Remind = &wconfig.Remind{At: at}
	}
}

func TestQuietHoursMoveReminderToTheirEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(quietHours("22:00", "10:00", "09:00"))
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 10, 0), 86)
	h.expect(firstDisk)
	h.beat(50, 86)
	h.tick()
	h.expect("[PENGINGAT]")
}

// A reminder time before midnight inside quiet hours is caught up the next
// morning, every day.
func TestQuietHoursPastMidnightStillRemindDaily(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(quietHours("22:00", "07:00", "22:30"))
	h.clock.set(wib(14, 0, false))
	h.runTo(days(3, 6, 58), 86)
	h.expect(firstDisk, "sejak 24 Des 14.00 (17 jam)", "sejak 24 Des 14.00 (2 hari)")
}

func TestReminderJoinsQuietSummary(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(quietHours("22:00", "10:00", "09:00"))
	h.clock.set(wib(14, 0, false))
	h.runTo(wib(23, 0, false), 86)
	h.expect(firstDisk)
	for end := t0.Add(days(1, 10, 2)); h.clock.t.Before(end); h.clock.advance(10 * time.Minute) {
		h.beat(95, 86) // RAM goes up during quiet hours
		h.tick()
	}
	h.expect("[RINGKASAN] 2 alert masih aktif:\n- [PERINGATAN] RAM db-prod-1 mencapai 95%\n- [PERINGATAN] Disk db-prod-1 mencapai 86%")
}

func TestReminderCanBeTurnedOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(func(c *wconfig.Config) { c.Remind = &wconfig.Remind{Daily: new(false), At: "09:00"} })
	h.clock.set(wib(14, 0, false))
	h.runTo(days(2, 12, 0), 86)
	h.expect(firstDisk)
}

func TestReminderIsOnForOldConfig(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(func(c *wconfig.Config) { c.Remind = nil })
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 12, 0), 86)
	h.expect(firstDisk, "[PENGINGAT]")
}

// Critical alerts keep their own 30-minute reminder and one-shot events have
// none.
func TestReminderIsForLastingWarningsOnly(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.withConfig(nil)
	h.clock.set(wib(14, 0, false))
	h.beat(50, 40)
	h.event(contract.EventOOMKill, `{"process":"mysqld","pid":1}`)
	h.expect("mysqld")
	for range 3 {
		h.fail("a2")
	}
	h.expect("[KRITIS] App Landing page")
	a := h.activeOn(RuleAppDown, TargetApp, "a2", "")
	h.clock.set(days(1, 9, 0))
	a.NotifiedAt = ptr(h.clock.t.Unix() - 60)
	if _, err := h.st.Apply(h.ctx, watchdb.Change{Alert: *a}); err != nil {
		t.Fatal(err)
	}
	h.beat(50, 40)
	h.tick()
	h.expect()
}

func TestReminderPushOpensAlertList(t *testing.T) {
	t.Parallel()
	h := newHarness(t, -time.Hour)
	h.eng = New(Config{Store: h.st, Now: h.clock.now, Timezone: "Asia/Jakarta", Log: quiet, Push: true})
	if err := h.st.SetPairCode(h.ctx, []byte("x"), h.clock.t.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	id, err := h.st.Pair(h.ctx, []byte("x"), "HP", []byte("tok"), h.clock.t.Unix(), 5)
	if err != nil {
		t.Fatal(err)
	}
	fid := "FID"
	if err := h.st.SetPushToken(h.ctx, id, &fid); err != nil {
		t.Fatal(err)
	}
	h.clock.set(wib(14, 0, false))
	h.runTo(days(1, 9, 2), 86)
	ps, err := h.st.PendingPushes(h.ctx)
	if err != nil || len(ps) != 2 {
		t.Fatalf("pushes = %+v, %v", ps, err)
	}
	if ps[1].Level != watchdb.LevelSummary {
		t.Errorf("reminder level = %q, want summary", ps[1].Level)
	}
}

func TestAge(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		10 * time.Minute: "1 jam", 18*time.Hour + 50*time.Minute: "18 jam", 24 * time.Hour: "1 hari",
		42*time.Hour + 50*time.Minute: "2 hari", 10 * 24 * time.Hour: "10 hari",
	} {
		if got := age(d); got != want {
			t.Errorf("age(%v) = %q, want %q", d, got, want)
		}
	}
}
