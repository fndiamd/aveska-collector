package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newWatcherFake(t *testing.T) *fakeHost {
	f := newFake(t)
	f.setFile("build/aveska", "watcher-binary-v1")
	return f
}

func TestWatcherInstallDryRunChangesNothing(t *testing.T) {
	f := newWatcherFake(t)
	if err := f.WatcherInstall(context.Background(), "watcher.example.com", true); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || f.file(WatcherEnvPath) != "" || f.file(WatcherUnitPath) != "" {
		t.Errorf("dry run changed the system: %v", f.calls)
	}
	if !strings.Contains(f.out.String(), "[rencana]") {
		t.Errorf("output:\n%s", f.out)
	}
}

func TestWatcherInstallAndRepeat(t *testing.T) {
	f := newWatcherFake(t)
	ctx := context.Background()
	if err := f.WatcherInstall(ctx, "watcher.example.com", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.file("etc/passwd"), "aveska-watcher:") {
		t.Error("user not created")
	}
	env := f.file(WatcherEnvPath)
	if !strings.Contains(env, "PUBLIC_URL=https://watcher.example.com\n") || !strings.Contains(env, "TELEGRAM_BOT_TOKEN=\n") {
		t.Errorf("env:\n%s", env)
	}
	if st, _ := os.Stat(f.P(WatcherEnvPath)); st.Mode().Perm() != 0o600 {
		t.Errorf("env mode %o", st.Mode().Perm())
	}
	if f.file(WatcherUnitPath) != WatcherUnit || f.file(WatcherBinPath) != "watcher-binary-v1" {
		t.Error("unit or binary not written")
	}
	joined := strings.Join(f.calls, "\n")
	for _, want := range []string{"useradd --system --home-dir /var/lib/aveska-watcher", "systemctl daemon-reload", "systemctl enable --now aveska-watcher.service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, f.calls)
		}
	}
	if !strings.Contains(f.out.String(), "reverse_proxy 127.0.0.1:8080") {
		t.Errorf("no Caddy hint:\n%s", f.out)
	}

	// The admin fills in Telegram; a repeat keeps it and changes nothing.
	os.WriteFile(f.P(WatcherEnvPath), []byte(strings.Replace(env, "TELEGRAM_BOT_TOKEN=", "TELEGRAM_BOT_TOKEN=123:abc", 1)), 0o600)
	f.calls = nil
	f.out.Reset()
	if err := f.WatcherInstall(ctx, "watcher.example.com", false); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || !strings.Contains(f.out.String(), "Tidak ada yang berubah") {
		t.Errorf("repeat ran %v\n%s", f.calls, f.out)
	}

	// A new domain only changes PUBLIC_URL and restarts.
	if err := f.WatcherInstall(ctx, "mon.example.net", false); err != nil {
		t.Fatal(err)
	}
	env = f.file(WatcherEnvPath)
	if !strings.Contains(env, "PUBLIC_URL=https://mon.example.net\n") || !strings.Contains(env, "TELEGRAM_BOT_TOKEN=123:abc") || strings.Count(env, "PUBLIC_URL=") != 1 {
		t.Errorf("env after domain change:\n%s", env)
	}
	if f.calls[len(f.calls)-1] != "systemctl restart aveska-watcher.service" {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestWatcherInstallChecks(t *testing.T) {
	f := newWatcherFake(t)
	for _, d := range []string{"", "https://watcher.example.com", "Watcher.Example.com", "watcher", "a..b.com", "x.example.com/path"} {
		if err := f.WatcherInstall(context.Background(), d, true); err == nil {
			t.Errorf("domain %q accepted", d)
		}
	}
	f.Euid = 1000
	if err := f.WatcherInstall(context.Background(), "watcher.example.com", false); err == nil {
		t.Error("ran without root")
	}
}

func TestSetEnvLine(t *testing.T) {
	got := string(setEnvLine([]byte("A=1\n# PUBLIC_URL=old\nB=2\n"), "PUBLIC_URL", "https://x"))
	if got != "A=1\n# PUBLIC_URL=old\nB=2\nPUBLIC_URL=https://x\n" {
		t.Errorf("append: %q", got)
	}
	got = string(setEnvLine([]byte("PUBLIC_URL=a\nB=2"), "PUBLIC_URL", "b"))
	if got != "PUBLIC_URL=b\nB=2\n" {
		t.Errorf("replace: %q", got)
	}
}

// The files in deploy/ are what install writes, so the manual guide and
// install agree.
func TestDeployFilesMatchInstall(t *testing.T) {
	for path, want := range map[string]string{
		"../../deploy/aveska-watcher.service": WatcherUnit,
		"../../deploy/watcher.env.example":    WatcherEnv,
	} {
		b, err := os.ReadFile(filepath.FromSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != want {
			t.Errorf("%s differs from the constant in watcher.go", path)
		}
	}
}
