package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/logread"
)

// ReaderStatusPath is where serve records what the log readers could read.
var ReaderStatusPath = filepath.Join(StateDir, logread.StatusFile)

// AppAdd registers a web application, or updates the one with that name,
// and restarts the collector when the configuration changed.
func (h *Host) AppAdd(ctx context.Context, app config.App, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	if err := config.ValidateApp(app); err != nil {
		return err
	}
	if err := h.checkAppFolder(app); err != nil {
		return err
	}
	verb := "Ditambahkan"
	return h.editConfig(ctx, dryRun, "daftar app berubah", func(cur []byte) ([]byte, error) {
		return listContent(cur, "apps", func(apps []config.App) ([]config.App, error) {
			for i, a := range apps {
				if a.Name == app.Name {
					if a == app {
						return apps, nil
					}
					verb = "Diperbarui"
					apps[i] = app
					return apps, nil
				}
			}
			if len(apps) >= config.MaxApps {
				return nil, fmt.Errorf("maksimal %d app", config.MaxApps)
			}
			return append(apps, app), nil
		})
	}, func(changed bool) {
		switch {
		case !changed:
			h.printf("App %s sudah terdaftar dengan pengaturan ini.\n", app.Name)
			return
		case dryRun:
			h.printf("%s (--dry-run): %s\n", verb, app.Name)
			return
		}
		h.printf("%s: %s (%s, %s)\n", verb, app.Name, app.Type, app.Path)
		h.printf("Log yang dibaca:\n")
		for _, l := range appLogs(app) {
			h.printf("  %s\n", l)
		}
		if app.Type == config.AppLaravel {
			h.printf("Tanda queue dan scheduler: %s dan %s (lihat docs/03-collector.md).\n",
				filepath.Join(app.Path, logread.QueueSign), filepath.Join(app.Path, logread.SchedulerSign))
		}
		h.printf("Cek izin baca dalam sekitar 1 menit dengan: sudo aveska doctor\n")
	})
}

// AppRemove deletes an app from the configuration.
func (h *Host) AppRemove(ctx context.Context, name string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	if !config.ValidAppName(name) {
		return fmt.Errorf("nama app %q tidak valid", name)
	}
	return h.editConfig(ctx, dryRun, "daftar app berubah", func(cur []byte) ([]byte, error) {
		return listContent(cur, "apps", func(apps []config.App) ([]config.App, error) {
			out := apps[:0:0]
			for _, a := range apps {
				if a.Name != name {
					out = append(out, a)
				}
			}
			if len(out) == len(apps) {
				return nil, fmt.Errorf("app %s tidak terdaftar; lihat: aveska app list", name)
			}
			return out, nil
		})
	}, func(bool) {
		if dryRun {
			h.printf("Akan dihapus (--dry-run): %s\n", name)
		} else {
			h.printf("Dihapus: %s\nRiwayat error app ini terhapus sendiri setelah 30 hari.\n", name)
		}
	})
}

// AppList prints the registered apps.
func (h *Host) AppList() error {
	cfg, err := config.Load(h.P(ConfigPath))
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%s hanya terbaca oleh root dan grup %s; jalankan dengan sudo", ConfigPath, User)
	}
	if err != nil {
		return err
	}
	if len(cfg.Apps) == 0 {
		h.printf("Belum ada app. Tambahkan dengan: sudo aveska app add <nama> --path <folder> --type laravel|wordpress\n")
		return nil
	}
	for _, a := range cfg.Apps {
		h.printf("%s  %s  %s\n", a.Name, a.Type, a.Path)
		if a.PHPLog != "" {
			h.printf("  log PHP: %s\n", a.PHPLog)
		}
	}
	return nil
}

func (h *Host) checkAppFolder(app config.App) error {
	fi, err := os.Stat(h.P(app.Path))
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("folder %s tidak ada", app.Path)
	}
	switch app.Type {
	case config.AppLaravel:
		if _, err := os.Stat(h.P(filepath.Join(app.Path, "artisan"))); err != nil {
			return fmt.Errorf("%s bukan folder Laravel: tidak ada file artisan", app.Path)
		}
	case config.AppWordPress:
		if fi, err := os.Stat(h.P(filepath.Join(app.Path, "wp-content"))); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s bukan folder WordPress: tidak ada folder wp-content", app.Path)
		}
	}
	return nil
}

// appLogs lists the logs read for an app.
func appLogs(a config.App) []string {
	var out []string
	switch a.Type {
	case config.AppLaravel:
		out = append(out, filepath.Join(a.Path, "storage", "logs", "laravel*.log")+" (file terbaru)")
	case config.AppWordPress:
		out = append(out, logread.WordPressLog(a.Path)+" (aktifkan WP_DEBUG_LOG)")
	}
	if a.PHPLog != "" {
		out = append(out, a.PHPLog)
	}
	return out
}

// aclHint is the command that lets the collector read an app's logs
// without changing their owner. Default ACLs keep new files readable.
func aclHint(a config.App) string {
	var cmds []string
	switch a.Type {
	case config.AppLaravel:
		dir := filepath.Join(a.Path, "storage", "logs")
		cmds = append(cmds, fmt.Sprintf("sudo setfacl -R -m u:%s:rX %s", User, dir), fmt.Sprintf("sudo setfacl -d -m u:%s:rX %s", User, dir))
	case config.AppWordPress:
		dir := filepath.Join(a.Path, "wp-content")
		cmds = append(cmds, fmt.Sprintf("sudo setfacl -m u:%s:x %s", User, dir), fmt.Sprintf("sudo setfacl -m u:%s:r %s", User, logread.WordPressLog(a.Path)))
	}
	if a.PHPLog != "" {
		cmds = append(cmds, fmt.Sprintf("sudo setfacl -m u:%s:r %s", User, a.PHPLog))
	}
	return strings.Join(cmds, " && ")
}

// readerFresh is how old the reader status may be.
const readerFresh = 3 * time.Minute

// checkReaders reports what the log readers of the running collector could
// read, with the command that fixes a permission problem.
func (h *Host) checkReaders(add addFunc) {
	cfg, _ := config.Load(h.P(ConfigPath))
	st, err := logread.ReadStatus(h.P(ReaderStatusPath))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		add(Warn, "status pembaca log belum ada; tunggu sekitar 1 menit setelah collector berjalan")
		return
	case errors.Is(err, fs.ErrPermission):
		add(Warn, "%s tidak terbaca sebagai user ini; jalankan dengan sudo", ReaderStatusPath)
		return
	case err != nil:
		add(Warn, "status pembaca log tidak terbaca: %v", err)
		return
	}
	if age := h.Now().Sub(time.Unix(st.At, 0)); age > readerFresh {
		add(Warn, "status pembaca log sudah %s; apakah collector berjalan?", age.Truncate(time.Second))
	}
	labels := map[string]string{"ssh": "login SSH (journald)", "oom": "OOM (journald kernel)", "apps": "log app", "nginx": "access log nginx"}
	for _, r := range st.Readers {
		label := labels[r.Name]
		if label == "" {
			label = r.Name
		}
		switch {
		case r.OK:
			add(OK, "%s terbaca", label)
		case r.Name == "apps":
			for _, line := range strings.Split(r.Error, "\n") {
				add(Warn, "%s: %s", label, line)
				for _, a := range cfg.Apps {
					if !strings.Contains(line, a.Path+"/") && (a.PHPLog == "" || !strings.Contains(line, a.PHPLog)) {
						continue
					}
					switch {
					case strings.Contains(line, "permission denied"):
						add(Warn, "beri izin baca untuk %s: %s", a.Name, aclHint(a))
					case a.Type == config.AppWordPress && strings.Contains(line, "debug.log"):
						add(Warn, "%s: aktifkan define('WP_DEBUG_LOG', true) dan define('WP_DEBUG_DISPLAY', false) di wp-config.php", a.Name)
					}
				}
			}
		case r.Name == "ssh" || r.Name == "oom":
			add(Warn, "%s: %s; pastikan user %s ada di grup systemd-journal atau adm", label, r.Error, User)
		default:
			add(Warn, "%s: %s", label, r.Error)
		}
	}
	for _, n := range st.Notes {
		add(Warn, "%s", n)
	}
}
