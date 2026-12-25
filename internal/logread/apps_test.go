package logread

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
)

func write(t *testing.T, path, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(s)
}

func laravelErr(n int, msg string) string {
	return fmt.Sprintf("[2026-12-25 10:00:%02d] production.ERROR: %s {\"exception\":\"[object] (RuntimeException(code: 0): %s at /app/app/Jobs/Sync.php:%d)\n[stacktrace]\n#0 {main}\n\"}\n", n%60, msg, msg, n)
}

func appByName(t *testing.T, snap contract.Snapshot, name string) contract.App {
	t.Helper()
	for _, a := range snap.Apps {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("app %s missing from %+v", name, snap.Apps)
	return contract.App{}
}

func TestAppsLaravel(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	logs := filepath.Join(dir, "storage", "logs")
	os.MkdirAll(logs, 0o755)
	write(t, filepath.Join(logs, "laravel.log"), laravelErr(1, "old error before install"))
	now := time.Date(2026, 12, 25, 3, 1, 0, 0, time.UTC)
	r := &Apps{Apps: []config.App{{Name: "portal", Type: config.AppLaravel, Path: dir}}, Loc: time.FixedZone("WIB", 7*3600)}

	evs, snap := read(t, r, st, now)
	a := appByName(t, snap, "portal")
	if len(evs) != 0 || a.Errors24h == nil || *a.Errors24h != 0 || a.Type != "laravel" {
		t.Fatalf("first read: events %v app %+v", evs, a)
	}
	if a.QueueSeenAt != nil || a.SchedulerSeenAt != nil {
		t.Errorf("signs before the files exist: %+v", a)
	}

	write(t, filepath.Join(logs, "laravel.log"), laravelErr(2, "Sync failed for order 12")+laravelErr(3, "Sync failed for order 13"))
	write(t, filepath.Join(dir, QueueSign), "")
	sched := filepath.Join(dir, SchedulerSign)
	write(t, sched, "")
	os.Chtimes(sched, now, now.Add(-30*time.Second))
	evs, snap = read(t, r, st, now.Add(time.Minute))
	a = appByName(t, snap, "portal")
	if len(evs) != 1 || evs[0].Type != contract.EventAppErrorNew || evs[0].Data["type"] != "RuntimeException" || evs[0].Data["location"] != "Sync" {
		t.Fatalf("events %+v", evs)
	}
	if *a.Errors24h != 2 || a.QueueSeenAt == nil || *a.SchedulerSeenAt != now.Add(-30*time.Second).Unix() {
		t.Errorf("app %+v", a)
	}
	groups, _ := st.ErrorGroups(t.Context(), "portal", 0, 100)
	if len(groups) != 1 || groups[0].Count != 2 {
		t.Errorf("groups %+v", groups)
	}

	// Daily channel: a new file takes over after the old one is finished.
	write(t, filepath.Join(logs, "laravel.log"), laravelErr(4, "Sync failed for order 14"))
	next := filepath.Join(logs, "laravel-2026-12-26.log")
	write(t, next, laravelErr(5, "Disk quota exceeded"))
	// Newest by the real clock, which the resolver compares.
	later := time.Now().Add(time.Hour)
	os.Chtimes(next, later, later)
	evs, snap = read(t, r, st, now.Add(2*time.Minute))
	if len(evs) != 1 || *appByName(t, snap, "portal").Errors24h != 4 {
		t.Errorf("after switch: events %+v app %+v", evs, appByName(t, snap, "portal"))
	}
}

func TestAppsRestartResumes(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "storage", "logs", "laravel.log")
	write(t, log, "")
	apps := []config.App{{Name: "portal", Type: config.AppLaravel, Path: dir}}
	now := time.Date(2026, 12, 25, 3, 1, 0, 0, time.UTC)
	read(t, &Apps{Apps: apps}, st, now)
	write(t, log, laravelErr(1, "while the collector was down"))
	evs, _ := read(t, &Apps{Apps: apps}, st, now.Add(time.Minute))
	if len(evs) != 1 {
		t.Fatalf("error written between runs: %+v", evs)
	}
}

func TestAppsLaravelWithoutLogYet(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "storage", "logs"), 0o755)
	r := &Apps{Apps: []config.App{{Name: "fresh", Type: config.AppLaravel, Path: dir}}}
	now := time.Date(2026, 12, 25, 3, 1, 0, 0, time.UTC)
	_, snap := read(t, r, st, now)
	if a := appByName(t, snap, "fresh"); a.Errors24h == nil || *a.Errors24h != 0 {
		t.Fatalf("app %+v", a)
	}
	write(t, filepath.Join(dir, "storage", "logs", "laravel.log"), laravelErr(1, "first ever"))
	if evs, _ := read(t, r, st, now.Add(time.Minute)); len(evs) != 1 {
		t.Fatalf("first log file not read from the start: %+v", evs)
	}
}

func TestAppsWordPressAndPHPLog(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	phpLog := filepath.Join(t.TempDir(), "fpm-blog.log")
	r := &Apps{Apps: []config.App{{Name: "blog", Type: config.AppWordPress, Path: dir, PHPLog: phpLog}}}
	now := time.Date(2026, 12, 25, 3, 1, 0, 0, time.UTC)
	var snap contract.Snapshot
	if _, err := r.Read(t.Context(), st, now, &snap); err == nil {
		t.Error("missing debug.log not reported")
	}
	if a := appByName(t, snap, "blog"); a.Errors24h != nil || a.QueueSeenAt != nil {
		t.Errorf("WordPress without logs: %+v", a)
	}
	write(t, phpLog, "[25-Dec-2026 03:00:30 UTC] PHP Fatal error:  Uncaught Error: Call to undefined function x() in /srv/blog/wp-content/plugins/shop/a.php:3\n")
	snap = contract.Snapshot{}
	evs, err := r.Read(t.Context(), st, now.Add(time.Minute), &snap)
	if err == nil {
		t.Error("missing debug.log no longer reported")
	}
	if len(evs) != 1 || evs[0].Data["location"] != "plugin:shop" {
		t.Fatalf("php log events %+v", evs)
	}
	if a := appByName(t, snap, "blog"); a.Errors24h == nil || *a.Errors24h != 1 {
		t.Errorf("errors from the PHP log: %+v", a)
	}
}

func TestAppsNewErrorEventsAreCapped(t *testing.T) {
	st := openStore(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "storage", "logs", "laravel.log")
	write(t, log, "")
	r := &Apps{Apps: []config.App{{Name: "portal", Type: config.AppLaravel, Path: dir}}}
	now := time.Date(2026, 12, 25, 3, 1, 0, 0, time.UTC)
	read(t, r, st, now)
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf"}
	for i, w := range words {
		write(t, log, laravelErr(i, "Broken "+w))
	}
	evs, snap := read(t, r, st, now.Add(time.Minute))
	if len(evs) != NewErrorsPerApp || *appByName(t, snap, "portal").Errors24h != 7 {
		t.Fatalf("%d events, app %+v", len(evs), appByName(t, snap, "portal"))
	}
}

func TestLaravelLogSkipsSymlink(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "storage", "logs")
	real := filepath.Join(logs, "laravel.log")
	write(t, real, laravelErr(1, "real"))
	secret := filepath.Join(dir, "secret")
	write(t, secret, "root:x:0:0\n")
	link := filepath.Join(logs, "laravel-2099-01-01.log")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	os.Chtimes(secret, future, future)
	got, err := LaravelLog(dir)
	if err != nil || got != real {
		t.Fatalf("LaravelLog = %q, %v; want %q", got, err, real)
	}
}
