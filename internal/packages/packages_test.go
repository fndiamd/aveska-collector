package packages

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/store"
)

var t0 = time.Unix(1_798_105_800, 0)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type env struct {
	t    *testing.T
	root string
	st   *store.Store
	log  bytes.Buffer
	now  time.Time
	runs atomic.Int32
	sim  func(context.Context) ([]byte, error)
	c    *Checker
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, root: t.TempDir(), now: t0}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e.st = st
	e.write(ListsDir+"/noble-security_InRelease", "x")
	e.touchLists(t0.Add(-time.Hour))
	out := fixture(t, "ubuntu-24.04.txt")
	e.sim = func(context.Context) ([]byte, error) { return out, nil }
	e.restart()
	return e
}

func (e *env) restart() {
	e.c = New(Config{
		Root:    e.root,
		Timeout: 50 * time.Millisecond,
		Log:     slog.New(slog.NewTextHandler(&e.log, nil)),
		Simulate: func(ctx context.Context) ([]byte, error) {
			e.runs.Add(1)
			return e.sim(ctx)
		},
	})
}

func (e *env) write(path, body string) {
	e.t.Helper()
	p := filepath.Join(e.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) touchLists(at time.Time) {
	e.t.Helper()
	dir := filepath.Join(e.root, ListsDir)
	for _, p := range []string{filepath.Join(dir, "noble-security_InRelease"), dir} {
		if err := os.Chtimes(p, at, at); err != nil {
			e.t.Fatal(err)
		}
	}
}

// poll moves the clock, polls, and waits for the check that may have begun.
func (e *env) poll(d time.Duration) *contract.Packages {
	e.t.Helper()
	e.now = e.now.Add(d)
	p := e.c.Poll(context.Background(), e.st, e.now)
	e.c.Wait()
	return p
}

func (e *env) expectRuns(want int32) {
	e.t.Helper()
	if got := e.runs.Load(); got != want {
		e.t.Fatalf("simulations = %d, want %d", got, want)
	}
}

// The fixtures are trimmed output of apt-get -s dist-upgrade against the real
// archives, with a made-up set of old installed packages.
func TestParseFixtures(t *testing.T) {
	for _, tc := range []struct {
		file               string
		upgradable, secure int
		names              []string
	}{
		{"ubuntu-24.04.txt", 9, 7, []string{"libc6", "liblzma5", "libssl3t64", "linux-image-6.8.0-163-generic", "linux-image-generic", "openssl", "tzdata"}},
		{"debian-12.txt", 9, 7, []string{"libc6", "liblzma5", "libssl3", "linux-image-6.1.0-61-amd64", "linux-image-amd64", "openssl", "tzdata"}},
		{"none.txt", 0, 0, []string{}},
	} {
		up, sec, names := parse(fixture(t, tc.file))
		if up != tc.upgradable || sec != tc.secure || !slices.Equal(names, tc.names) {
			t.Errorf("%s: %d upgradable, %d security %q", tc.file, up, sec, names)
		}
	}
}

func TestParseIsStrictAboutSources(t *testing.T) {
	up, sec, names := parse([]byte(strings.Join([]string{
		// The package name and version are not a source.
		"Inst foo-security [1] (2-security Ubuntu:24.04/noble-updates [amd64])",
		"Inst libc6:i386 [1] (2 Ubuntu:24.04/noble-security [i386])",
		"Inst bad;name (2 Ubuntu:24.04/noble-security [amd64])",
		"Conf openssl (2 Ubuntu:24.04/noble-security [amd64])",
		"Remv old [1]",
		"Inst truncated",
	}, "\n")))
	if up != 4 || sec != 2 || !slices.Equal(names, []string{"libc6:i386"}) {
		t.Errorf("%d upgradable, %d security %q", up, sec, names)
	}
}

func TestNamesAreCapped(t *testing.T) {
	var b strings.Builder
	for i := range 80 {
		b.WriteString("Inst p" + string(rune('a'+i%26)) + strings.Repeat("x", i) + " (2 U:1/noble-security [amd64])\n")
	}
	up, sec, names := parse([]byte(b.String()))
	if up != 80 || sec != 80 || len(names) != maxNames || !slices.IsSorted(names) {
		t.Errorf("%d, %d, %d names", up, sec, len(names))
	}
}

func TestSchedule(t *testing.T) {
	e := newEnv(t)
	if p := e.poll(0); p != nil {
		t.Errorf("packages before the first check: %+v", p)
	}
	e.poll(time.Minute)
	e.expectRuns(0)
	e.poll(time.Minute)
	e.expectRuns(1)
	checked := e.now.Unix()
	p := e.poll(time.Minute)
	if p == nil || p.CheckedAt != checked || p.Manager != "apt" || p.Upgradable == 0 || *p.ListsUpdatedAt != t0.Add(-time.Hour).Unix() {
		t.Fatalf("packages = %+v", p)
	}
	e.poll(5*time.Hour + 58*time.Minute)
	e.expectRuns(1)
	e.poll(time.Minute)
	e.expectRuns(2)

	// Fresh lists are read at the next sample, once.
	e.touchLists(e.now)
	e.poll(time.Minute)
	e.expectRuns(3)
	e.poll(time.Minute)
	e.expectRuns(3)
}

func TestRestartKeepsResult(t *testing.T) {
	e := newEnv(t)
	e.poll(0)
	e.poll(FirstAfter)
	before := e.poll(time.Minute)
	e.restart()
	after := e.poll(time.Minute)
	if after == nil || after.CheckedAt != before.CheckedAt || !slices.Equal(after.SecurityNames, before.SecurityNames) {
		t.Errorf("after restart = %+v, want %+v", after, before)
	}
	e.expectRuns(1)
}

func TestFailureKeepsLastResultAndLogsOnce(t *testing.T) {
	e := newEnv(t)
	e.poll(0)
	e.poll(FirstAfter)
	good := e.sim
	e.sim = func(ctx context.Context) ([]byte, error) { // hangs
		<-ctx.Done()
		return nil, ctx.Err()
	}
	e.poll(Every)
	if p := e.poll(time.Minute); p == nil || p.Upgradable == 0 {
		t.Errorf("last result lost: %+v", p)
	}
	e.expectRuns(2)
	e.poll(RetryAfter)
	e.expectRuns(3)
	if n := strings.Count(e.log.String(), "package check failed"); n != 1 {
		t.Errorf("failure logged %d times:\n%s", n, &e.log)
	}
	e.sim = good
	e.poll(RetryAfter)
	if !strings.Contains(e.log.String(), "works again") {
		t.Errorf("recovery not logged:\n%s", &e.log)
	}
}

func TestNoAptIsSilentNull(t *testing.T) {
	e := newEnv(t)
	e.sim = func(context.Context) ([]byte, error) { return nil, ErrNoApt }
	e.poll(0)
	for range 4 {
		if p := e.poll(Every); p != nil {
			t.Errorf("packages = %+v, want nil", p)
		}
	}
	if e.log.Len() != 0 {
		t.Errorf("logged:\n%s", &e.log)
	}
}

func TestPollDoesNotWaitForTheCheck(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	e.sim = func(context.Context) ([]byte, error) { <-release; return nil, errors.New("late") }
	e.poll(0)
	start := time.Now()
	for range 3 {
		e.now = e.now.Add(Every)
		e.c.Poll(context.Background(), e.st, e.now)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("poll blocked for %v", d)
	}
	close(release)
	e.c.Wait()
	e.expectRuns(1)
}

func TestRebootSign(t *testing.T) {
	e := newEnv(t)
	e.poll(0)
	e.poll(FirstAfter)
	if p := e.poll(time.Minute); p.RebootRequired || p.RebootPackages == nil || len(p.RebootPackages) != 0 {
		t.Errorf("reboot = %v %v", p.RebootRequired, p.RebootPackages)
	}
	e.write(RebootPath, "*** System restart required ***\n")
	if p := e.poll(time.Minute); !p.RebootRequired || len(p.RebootPackages) != 0 {
		t.Errorf("without .pkgs: %v %v", p.RebootRequired, p.RebootPackages)
	}
	e.write(RebootPkgsPath, "linux-image-6.8.0-51-generic\nlibc6\nlibc6\n<b>x</b>\n")
	if p := e.poll(time.Minute); !slices.Equal(p.RebootPackages, []string{"libc6", "linux-image-6.8.0-51-generic"}) {
		t.Errorf("reboot packages = %q", p.RebootPackages)
	}
}

func TestListsUpdatedAt(t *testing.T) {
	dir := t.TempDir()
	if got := ListsUpdatedAt(filepath.Join(dir, "none")); got != nil {
		t.Errorf("missing folder = %d", *got)
	}
	os.WriteFile(filepath.Join(dir, "lock"), nil, 0o644)
	os.Mkdir(filepath.Join(dir, "partial"), 0o755)
	if got := ListsUpdatedAt(dir); got != nil {
		t.Errorf("no lists = %d", *got)
	}
	// apt dates a file by its publication; the folder shows the fetch.
	f := filepath.Join(dir, "InRelease")
	os.WriteFile(f, nil, 0o644)
	os.Chtimes(f, t0.Add(-30*24*time.Hour), t0.Add(-30*24*time.Hour))
	os.Chtimes(dir, t0, t0)
	if got := ListsUpdatedAt(dir); got == nil || *got != t0.Unix() {
		t.Errorf("lists = %v, want %d", got, t0.Unix())
	}
}

func TestRunBoundsOutputAndReportsErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := run(ctx, "sh", "-c", "yes Inst"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("endless output: %v", err)
	}
	if _, err := run(ctx, "sh", "-c", "echo 'E: broken' >&2; exit 100"); err == nil || !strings.Contains(err.Error(), "E: broken") {
		t.Errorf("failure: %v", err)
	}
	if out, err := run(ctx, "sh", "-c", `echo "$LC_ALL"`); err != nil || string(out) != "C\n" {
		t.Errorf("locale: %q %v", out, err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := run(short, "sleep", "30"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := AptGet(ctx); !errors.Is(err, ErrNoApt) {
		t.Errorf("no apt-get: %v", err)
	}
}
