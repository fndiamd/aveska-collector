package watchdb

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func contractConfig(t *testing.T) (wconfig.Config, []byte) {
	t.Helper()
	raw := contracttest.Load(t, "config.json")
	c, err := wconfig.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c, raw
}

func TestPutConfigRevisions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, _, err := s.Config(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty store config err = %v", err)
	}
	cfg, raw := contractConfig(t) // revision 7 in the file
	if _, _, err := s.PutConfig(ctx, cfg, raw, 7, 100); !errors.Is(err, ErrConflict) {
		t.Errorf("first save with revision 7 err = %v, want conflict", err)
	}
	out, rev, err := s.PutConfig(ctx, cfg, raw, 0, 100)
	if err != nil || rev != 1 {
		t.Fatalf("first save rev = %d err = %v", rev, err)
	}
	got, _ := wconfig.Parse(out)
	if got.Revision != 1 {
		t.Errorf("stored body revision = %d", got.Revision)
	}
	// Two phones start from revision 1; the second one loses.
	if _, rev, err = s.PutConfig(ctx, cfg, raw, 1, 101); err != nil || rev != 2 {
		t.Fatalf("phone A rev = %d err = %v", rev, err)
	}
	if _, _, err := s.PutConfig(ctx, cfg, raw, 1, 102); !errors.Is(err, ErrConflict) {
		t.Errorf("stale save err = %v", err)
	}
	if _, rev, _ := s.Config(ctx); rev != 2 {
		t.Errorf("revision after conflict = %d", rev)
	}
}

func TestPutConfigStopsMonitoringRemovedTargets(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	cfg, raw := contractConfig(t)
	if _, _, err := s.PutConfig(ctx, cfg, raw, 0, 100); err != nil {
		t.Fatal(err)
	}
	s.SetServerToken(ctx, "s1", "lama", []byte("hash-s1"), 100)
	s.SetServerToken(ctx, "cli-only", "", []byte("hash-cli"), 100)
	s.SaveCheck(ctx, "a2", CheckResult{At: 110, OK: false, Error: CheckTimeout})
	if _, err := s.Apply(ctx, Change{Alert: Alert{Rule: "app_down", Severity: "critical", TargetType: "app", TargetID: "a2", Status: StatusFiring, StartedAt: ptr(110)}}); err != nil {
		t.Fatal(err)
	}
	// Saving again renames s1 from the configuration.
	if _, _, err := s.PutConfig(ctx, cfg, raw, 1, 120); err != nil {
		t.Fatal(err)
	}
	if srv, _ := s.ServerByID(ctx, "s1"); srv.Name != "db-prod-1" {
		t.Errorf("name = %q", srv.Name)
	}
	// Remove s1 (and a1, which runs on it) and a2.
	cfg.Servers = nil
	cfg.Apps = nil
	if _, _, err := s.PutConfig(ctx, cfg, raw, 2, 130); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ServerByToken(ctx, []byte("hash-s1")); !errors.Is(err, ErrNotFound) {
		t.Error("token of a removed server still works")
	}
	if _, err := s.ServerByToken(ctx, []byte("hash-cli")); err != nil {
		t.Error("server registered from the CLI was removed")
	}
	if st, _ := s.AppStates(ctx); len(st) != 0 {
		t.Errorf("app state left: %+v", st)
	}
	if a, err := s.ActiveAlert(ctx, "app_down", "app", "a2", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("alert of removed app still active: %+v", a)
	}
}

func ptr(v int64) *int64 { return &v }

func TestPairIsSingleUseAndLimitsAttempts(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.Pair(ctx, []byte("code"), "HP", []byte("tok"), 100, 5); !errors.Is(err, ErrNotFound) {
		t.Errorf("pair without code err = %v", err)
	}
	s.SetPairCode(ctx, []byte("code-1"), 700)
	id, err := s.Pair(ctx, []byte("code-1"), "HP Fandi", []byte("tok-1"), 100, 5)
	if err != nil || id != 1 {
		t.Fatalf("pair id = %d err = %v", id, err)
	}
	if _, err := s.Pair(ctx, []byte("code-1"), "HP lain", []byte("tok-2"), 101, 5); !errors.Is(err, ErrNotFound) {
		t.Error("code worked twice")
	}
	d, err := s.DeviceByToken(ctx, []byte("tok-1"), 200)
	if err != nil || d.Name != "HP Fandi" || *d.LastSeenAt != 200 {
		t.Errorf("device = %+v err = %v", d, err)
	}

	// Expired.
	s.SetPairCode(ctx, []byte("code-2"), 300)
	if _, err := s.Pair(ctx, []byte("code-2"), "HP", []byte("tok-3"), 300, 5); !errors.Is(err, ErrNotFound) {
		t.Error("expired code accepted")
	}

	// Four wrong guesses leave the code; the fifth deletes it, so even the
	// right code fails afterwards.
	s.SetPairCode(ctx, []byte("code-3"), 900)
	for i := range 4 {
		if _, err := s.Pair(ctx, []byte("wrong"), "HP", []byte("x"), 400, 5); !errors.Is(err, ErrNotFound) {
			t.Fatalf("guess %d err = %v", i, err)
		}
	}
	if _, err := s.Pair(ctx, []byte("code-3"), "HP", []byte("tok-4"), 400, 5); err != nil {
		t.Errorf("right code after 4 wrong ones: %v", err)
	}
	s.SetPairCode(ctx, []byte("code-4"), 900)
	for range 5 {
		s.Pair(ctx, []byte("wrong"), "HP", []byte("x"), 400, 5)
	}
	if _, err := s.Pair(ctx, []byte("code-4"), "HP", []byte("tok-5"), 400, 5); !errors.Is(err, ErrNotFound) {
		t.Error("code still works after 5 wrong guesses")
	}
}

func TestRevokeDevice(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	s.SetPairCode(ctx, []byte("c"), 700)
	id, _ := s.Pair(ctx, []byte("c"), "HP", []byte("tok"), 100, 5)
	tok := "fcm-token"
	if err := s.SetPushToken(ctx, id, &tok); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Devices(ctx)
	if len(list) != 1 || list[0].PushToken == nil || *list[0].PushToken != tok {
		t.Errorf("devices = %+v", list)
	}
	if err := s.RevokeDevice(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceByToken(ctx, []byte("tok"), 200); !errors.Is(err, ErrNotFound) {
		t.Error("revoked token still works")
	}
	if err := s.RevokeDevice(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("second revoke err = %v", err)
	}
	// A VPS token hash is never a phone token.
	s.SetServerToken(ctx, "s1", "", []byte("vps-hash"), 100)
	if _, err := s.DeviceByToken(ctx, []byte("vps-hash"), 200); !errors.Is(err, ErrNotFound) {
		t.Error("VPS token accepted as phone token")
	}
}

func TestSaveCheckCountsFailuresAndKeepsCertificate(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	code, ms := 200, 120
	exp := int64(5000)
	st, _ := s.SaveCheck(ctx, "a1", CheckResult{At: 60, OK: true, HTTPStatus: &code, LatencyMs: &ms, SSLExpiresAt: &exp})
	if st.Fails != 0 || st.FirstFailAt != nil {
		t.Errorf("ok state = %+v", st)
	}
	st, _ = s.SaveCheck(ctx, "a1", CheckResult{At: 120, Error: CheckTimeout})
	st, _ = s.SaveCheck(ctx, "a1", CheckResult{At: 180, Error: CheckTimeout})
	if st.Fails != 2 || *st.FirstFailAt != 120 || st.SSLExpiresAt == nil || *st.SSLExpiresAt != 5000 || *st.Error != "timeout" {
		t.Errorf("failing state = %+v", st)
	}
	st, _ = s.SaveCheck(ctx, "a1", CheckResult{At: 240, OK: true, HTTPStatus: &code, LatencyMs: &ms})
	if st.Fails != 0 || st.FirstFailAt != nil || st.Error != nil {
		t.Errorf("recovered state = %+v", st)
	}
	st, _ = s.SaveCheck(ctx, "a1", CheckResult{At: 300, Error: CheckDNS})
	if st.Fails != 1 || *st.FirstFailAt != 300 {
		t.Errorf("new failure run = %+v", st)
	}
	up, _ := s.Uptime(ctx, 0)
	if up["a1"] != 40 { // 2 of 5 checks succeeded
		t.Errorf("uptime = %v", up)
	}
}

func TestAppHistoryBuckets(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ok := func(at int64, ms int) {
		c := 200
		s.SaveCheck(ctx, "a1", CheckResult{At: at, OK: true, HTTPStatus: &c, LatencyMs: &ms})
	}
	ok(3600, 100)
	ok(3660, 200)
	s.SaveCheck(ctx, "a1", CheckResult{At: 3720, Error: CheckTimeout})
	ok(7300, 300)
	s.SaveCheck(ctx, "a1", CheckResult{At: 11000, Error: CheckHTTP})
	s.SaveCheck(ctx, "a2", CheckResult{At: 3600, Error: CheckHTTP})
	pts, err := s.AppHistory(ctx, "a1", 3600, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 3 {
		t.Fatalf("points = %+v", pts)
	}
	if pts[0].T != 3600 || pts[0].Uptime != 66.7 || *pts[0].LatencyMs != 150 {
		t.Errorf("bucket 1 = %+v", pts[0])
	}
	if pts[1].T != 7200 || pts[1].Uptime != 100 || *pts[1].LatencyMs != 300 {
		t.Errorf("bucket 2 = %+v", pts[1])
	}
	if pts[2].T != 10800 || pts[2].Uptime != 0 || pts[2].LatencyMs != nil {
		t.Errorf("bucket 3 = %+v", pts[2])
	}
}

func TestAlertPageAndMute(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	add := func(status string) int64 {
		id, err := s.Apply(ctx, Change{Alert: Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: "s1", Subject: status + string(rune('a'+len(status))), Status: status, StartedAt: ptr(1)}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	res := add(StatusResolved)
	add(StatusPending)
	fir := add(StatusFiring)
	page, _ := s.AlertPage(ctx, 0, 10)
	if len(page) != 2 || page[0].ID != fir || page[1].ID != res {
		t.Errorf("page = %+v", page)
	}
	page, _ = s.AlertPage(ctx, fir, 10)
	if len(page) != 1 || page[0].ID != res {
		t.Errorf("page before = %+v", page)
	}
	if err := s.Mute(ctx, fir, ptr(999)); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.AlertByID(ctx, fir); a.MutedUntil == nil || *a.MutedUntil != 999 {
		t.Errorf("muted = %+v", a)
	}
	if err := s.Mute(ctx, fir, nil); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.AlertByID(ctx, fir); a.MutedUntil != nil {
		t.Error("unmute kept the mute")
	}
	if err := s.Mute(ctx, res, ptr(999)); !errors.Is(err, ErrResolved) {
		t.Errorf("mute resolved err = %v", err)
	}
	if err := s.Mute(ctx, 999, ptr(999)); !errors.Is(err, ErrNotFound) {
		t.Errorf("mute missing err = %v", err)
	}
}

// A database made by Tahap 3 (schema 1) opens and keeps its data.
func TestMigrateFromSchema1(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "w.db")
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: p}).EscapedPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1;
		INSERT INTO servers VALUES ('s1', 'db', 1);
		INSERT INTO alerts (rule, severity, target_type, target_id, status, title, body, started_at)
		VALUES ('disk_high', 'warning', 'server', 's1', 'firing', 'Disk', '', 5);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := s.ActiveAlert(ctx, "disk_high", "server", "s1", "")
	if err != nil || a.Title != "Disk" {
		t.Errorf("old alert = %+v err = %v", a, err)
	}
	// Two services on one server can now each have an alert.
	for _, unit := range []string{"mysql", "nginx"} {
		if _, err := s.Apply(ctx, Change{Alert: Alert{Rule: "service_stopped", Severity: "warning", TargetType: "server", TargetID: "s1", Subject: unit, Status: StatusFiring}}); err != nil {
			t.Errorf("%s: %v", unit, err)
		}
	}
	if _, err := s.Apply(ctx, Change{Alert: Alert{Rule: "service_stopped", Severity: "warning", TargetType: "server", TargetID: "s1", Subject: "mysql", Status: StatusFiring}}); err == nil {
		t.Error("two active alerts for the same service")
	}
}

func TestBackup(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	s.SetServerToken(ctx, "s1", "db", []byte("h"), 1)
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Backup(ctx, dst); err != nil {
		t.Fatal(err)
	}
	c, err := Open(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if id, err := c.ServerByToken(ctx, []byte("h")); err != nil || id != "s1" {
		t.Errorf("copy id = %q err = %v", id, err)
	}
	if err := s.Backup(ctx, dst); err == nil {
		t.Error("backup overwrote an existing file")
	}
}
