package install

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/logread"
)

func TestAppCommands(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	portal := config.App{Name: "portal", Type: config.AppLaravel, Path: "/var/www/portal"}
	if err := f.AppAdd(ctx, portal, false); err == nil {
		t.Fatal("add before install must fail")
	}
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	f.calls = nil

	if err := f.AppAdd(ctx, portal, false); err == nil || !strings.Contains(err.Error(), "tidak ada") {
		t.Fatalf("missing folder: %v", err)
	}
	os.MkdirAll(f.P("/var/www/portal"), 0o755)
	if err := f.AppAdd(ctx, portal, false); err == nil || !strings.Contains(err.Error(), "artisan") {
		t.Fatalf("folder without artisan: %v", err)
	}
	f.setFile("/var/www/portal/artisan", "#!/usr/bin/env php")

	before := f.file(ConfigPath)
	if err := f.AppAdd(ctx, portal, true); err != nil || f.file(ConfigPath) != before || len(f.calls) != 0 {
		t.Fatalf("dry run: err %v calls %v", err, f.calls)
	}
	if err := f.AppAdd(ctx, portal, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "storage/logs/laravel*.log") {
		t.Errorf("output:\n%s", f.out)
	}
	os.MkdirAll(f.P("/srv/blog/wp-content"), 0o755)
	blog := config.App{Name: "blog", Type: config.AppWordPress, Path: "/srv/blog", PHPLog: "/var/log/php/blog.log"}
	if err := f.AppAdd(ctx, blog, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.P(ConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Apps) != 2 || cfg.Apps[1] != blog || len(cfg.Services) != 1 {
		t.Fatalf("config %+v", cfg)
	}
	if len(f.calls) != 2 || f.calls[0] != "systemctl restart aveska.service" {
		t.Fatalf("calls %v", f.calls)
	}

	// The same app again changes nothing; another path updates it.
	f.calls = nil
	if err := f.AppAdd(ctx, portal, false); err != nil || len(f.calls) != 0 {
		t.Fatalf("repeat: err %v calls %v", err, f.calls)
	}
	f.out.Reset()
	if err := f.AppList(); err != nil || !strings.Contains(f.out.String(), "blog  wordpress  /srv/blog") || !strings.Contains(f.out.String(), "log PHP: /var/log/php/blog.log") {
		t.Fatalf("list: %v\n%s", err, f.out)
	}

	for _, bad := range []config.App{
		{Name: "Portal", Type: config.AppLaravel, Path: "/var/www/portal"},
		{Name: "x", Type: "django", Path: "/var/www/portal"},
		{Name: "x", Type: config.AppLaravel, Path: "relative"},
		{Name: "x", Type: config.AppWordPress, Path: "/var/www/portal"},
	} {
		if err := f.AppAdd(ctx, bad, false); err == nil {
			t.Errorf("AppAdd(%+v) accepted", bad)
		}
	}

	if err := f.AppRemove(ctx, "nope", false); err == nil {
		t.Error("removing an unknown app worked")
	}
	if err := f.AppRemove(ctx, "portal", false); err != nil {
		t.Fatal(err)
	}
	cfg, _ = config.Load(f.P(ConfigPath))
	if len(cfg.Apps) != 1 || cfg.Apps[0].Name != "blog" {
		t.Fatalf("after remove %+v", cfg.Apps)
	}
}

func TestDoctorReportsUnreadableLogs(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	f.setFile(ConfigPath, `{"services":[],"apps":[{"name":"portal","type":"laravel","path":"/var/www/portal"},{"name":"blog","type":"wordpress","path":"/srv/blog"}]}`)
	os.MkdirAll(f.P(StateDir), 0o700)
	logread.WriteStatus(f.P(ReaderStatusPath), logread.Status{
		At: time.Now().Unix(),
		Readers: []logread.ReaderStatus{
			{Name: "ssh", Error: "journalctl: exit status 1: No journal files were opened due to insufficient permissions."},
			{Name: "apps", Error: "open /var/www/portal/storage/logs/laravel.log: permission denied\nstat /srv/blog/wp-content/debug.log: no such file or directory"},
		},
		Notes: []string{"access log nginx: banyak request dari IP Cloudflare"},
	})
	var out strings.Builder
	for _, c := range f.Checks(context.Background()) {
		out.WriteString(c.Level.String() + " " + c.Text + "\n")
	}
	got := out.String()
	if strings.Contains(got, "beri izin baca untuk blog") {
		t.Errorf("a missing debug.log is not a permission problem:\n%s", got)
	}
	for _, want := range []string{
		"login SSH (journald): journalctl",
		"grup systemd-journal",
		"beri izin baca untuk portal: sudo setfacl -R -m u:aveska:rX /var/www/portal/storage/logs && sudo setfacl -d -m u:aveska:rX /var/www/portal/storage/logs",
		"blog: aktifkan define('WP_DEBUG_LOG', true)",
		"banyak request dari IP Cloudflare",
		"app: portal, blog",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor lacks %q:\n%s", want, got)
		}
	}
}
