package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/heartbeat"
)

// WatcherStatusPath is where serve records heartbeat delivery for doctor.
var WatcherStatusPath = filepath.Join(StateDir, heartbeat.StatusFile)

// WatcherAdd registers a watcher, or replaces the token of one already
// registered, and restarts the collector when the configuration changed.
func (h *Host) WatcherAdd(ctx context.Context, rawURL, token string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	u, err := config.NormalizeWatcherURL(rawURL)
	if err != nil {
		return err
	}
	if !config.ValidToken(token) {
		return errors.New("token tidak valid; salin token VPS dari watcher apa adanya")
	}
	verb := "Ditambahkan"
	return h.editWatchers(ctx, dryRun, func(ws []config.Watcher) ([]config.Watcher, error) {
		for i, w := range ws {
			if w.URL == u {
				if w.Token == token {
					return ws, nil
				}
				verb = "Token diganti untuk"
				ws[i].Token = token
				return ws, nil
			}
		}
		return append(ws, config.Watcher{URL: u, Token: token}), nil
	}, func(changed bool) {
		switch {
		case !changed:
			h.printf("Watcher %s sudah terdaftar dengan token ini.\n", u)
		case dryRun:
			h.printf("%s (--dry-run): %s\n", verb, u)
		default:
			h.printf("%s: %s\nHeartbeat pertama terkirim dalam sekitar 1 menit. Cek dengan: sudo aveska doctor\n", verb, u)
		}
	})
}

// WatcherRemove deletes a watcher from the configuration.
func (h *Host) WatcherRemove(ctx context.Context, rawURL string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	u, err := config.NormalizeWatcherURL(rawURL)
	if err != nil {
		return err
	}
	return h.editWatchers(ctx, dryRun, func(ws []config.Watcher) ([]config.Watcher, error) {
		out := ws[:0:0]
		for _, w := range ws {
			if w.URL != u {
				out = append(out, w)
			}
		}
		if len(out) == len(ws) {
			return nil, fmt.Errorf("watcher %s tidak terdaftar; lihat: sudo aveska watcher list", u)
		}
		return out, nil
	}, func(bool) {
		if dryRun {
			h.printf("Akan dihapus (--dry-run): %s\n", u)
		} else {
			h.printf("Dihapus: %s\nWatcher itu akan menandai VPS ini mati kalau VPS-nya masih terdaftar di sana.\n", u)
		}
	})
}

// editWatchers rewrites the watcher list in config.json under the lock and
// restarts a running collector so it reads the new list.
func (h *Host) editWatchers(ctx context.Context, dryRun bool, fn func([]config.Watcher) ([]config.Watcher, error), report func(changed bool)) error {
	return h.editConfig(ctx, dryRun, "daftar watcher berubah", func(cur []byte) ([]byte, error) {
		return listContent(cur, "watchers", fn)
	}, report)
}

// editConfig rewrites config.json under the lock and restarts a running
// collector so it reads the change.
func (h *Host) editConfig(ctx context.Context, dryRun bool, why string, content func(cur []byte) ([]byte, error), report func(changed bool)) error {
	if !exists(h.P(ConfigDir)) {
		return errors.New("collector belum terpasang, jalankan: sudo aveska install --key \"...\"")
	}
	if !dryRun {
		unlock, err := h.lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	var cfgChanged bool
	_, active := h.unitState(ctx)
	steps := []step{
		h.fileStep("konfigurasi "+ConfigPath+" root:aveska 640", ConfigPath, 0o640, owner{"root", User}, content, &cfgChanged),
		{
			desc:   "systemctl restart " + UnitName + " (" + why + ")",
			needed: func() (bool, error) { return cfgChanged && active, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "restart", UnitName) },
		},
	}
	if _, err := h.execute(steps, dryRun); err != nil {
		return err
	}
	report(cfgChanged)
	return nil
}

// listContent applies fn to the list under key in cur and keeps every
// other field.
func listContent[T any](cur []byte, key string, fn func([]T) ([]T, error)) ([]byte, error) {
	fields := map[string]json.RawMessage{}
	var list []T
	if cur != nil {
		if _, err := config.Parse(bytes.NewReader(cur)); err != nil {
			return nil, fmt.Errorf("%s tidak valid, perbaiki dulu: %w", ConfigPath, err)
		}
		if err := json.Unmarshal(cur, &fields); err != nil {
			return nil, err
		}
		if raw, ok := fields[key]; ok {
			if err := json.Unmarshal(raw, &list); err != nil {
				return nil, err
			}
		}
	}
	before, _ := json.Marshal(list)
	list, err := fn(append([]T(nil), list...))
	if err != nil {
		return nil, err
	}
	if after, _ := json.Marshal(list); cur != nil && bytes.Equal(before, after) {
		return cur, nil
	}
	if list == nil {
		list = []T{}
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	fields[key] = raw
	if _, ok := fields["services"]; !ok {
		fields["services"] = json.RawMessage("[]")
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	if _, err := config.Parse(bytes.NewReader(out)); err != nil {
		return nil, err
	}
	return out, nil
}

// WatcherList prints the registered watchers and their delivery state.
// Tokens are never printed.
func (h *Host) WatcherList() error {
	cfg, err := config.Load(h.P(ConfigPath))
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%s hanya terbaca oleh root; jalankan dengan sudo", ConfigPath)
	}
	if err != nil {
		return err
	}
	if len(cfg.Watchers) == 0 {
		h.printf("Belum ada watcher. Tambahkan dengan: sudo aveska watcher add <url> --token-stdin\n")
		return nil
	}
	status := h.watcherStatus()
	for _, w := range cfg.Watchers {
		h.printf("%s  %s\n", w.URL, h.describeDelivery(status[w.URL]))
	}
	return nil
}

func (h *Host) watcherStatus() map[string]heartbeat.Status {
	out := map[string]heartbeat.Status{}
	r, err := heartbeat.ReadStatus(h.P(WatcherStatusPath))
	if err != nil {
		return out
	}
	for _, s := range r.Watchers {
		out[s.URL] = s
	}
	return out
}

// deliveryFresh is how old the last delivered heartbeat may be.
const deliveryFresh = 3 * time.Minute

func (h *Host) describeDelivery(s heartbeat.Status) string {
	now := h.Now()
	ago := func(t int64) time.Duration { return now.Sub(time.Unix(t, 0)).Truncate(time.Second) }
	switch {
	case s.LastOKAt == 0 && s.LastErrorAt == 0:
		return "belum ada heartbeat"
	case s.LastErrorAt > s.LastOKAt:
		return fmt.Sprintf("gagal %s lalu: %s", ago(s.LastErrorAt), s.LastError)
	default:
		return fmt.Sprintf("heartbeat terakhir diterima %s lalu", ago(s.LastOKAt))
	}
}

func (h *Host) checkWatchers(add addFunc) {
	cfg, err := config.Load(h.P(ConfigPath))
	if err != nil {
		return // reported by checkConfig
	}
	if len(cfg.Watchers) == 0 {
		add(OK, "belum ada watcher; alert hanya dinilai saat aplikasi dibuka")
		return
	}
	status := h.watcherStatus()
	if _, err := os.Stat(h.P(WatcherStatusPath)); errors.Is(err, fs.ErrPermission) {
		add(Warn, "%s tidak terbaca sebagai user ini; jalankan dengan sudo", WatcherStatusPath)
		return
	}
	for _, w := range cfg.Watchers {
		s, ok := status[w.URL]
		switch {
		case !ok || s.LastOKAt == 0 && s.LastErrorAt == 0:
			add(Warn, "watcher %s: belum ada heartbeat; tunggu sekitar 1 menit setelah collector berjalan", w.URL)
		case s.LastErrorAt > s.LastOKAt:
			add(Fail, "watcher %s: %s", w.URL, h.describeDelivery(s))
		case h.Now().Sub(time.Unix(s.LastOKAt, 0)) > deliveryFresh:
			add(Fail, "watcher %s: %s", w.URL, h.describeDelivery(s))
		default:
			add(OK, "watcher %s: %s", w.URL, h.describeDelivery(s))
		}
	}
}
