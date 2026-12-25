package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/install"
	"github.com/fndiamd/aveska-collector/internal/watcher/alerting"
	"github.com/fndiamd/aveska-collector/internal/watcher/checker"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// runDoctor checks the settings, Telegram, the database, the running
// service, and every server. It changes nothing.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envPath := fs.String("env", EnvPath, "file pengaturan")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	failed := false
	say := func(level, format string, a ...any) {
		fmt.Fprintf(stdout, "[%s] %s\n", level, fmt.Sprintf(format, a...))
		if level == "GAGAL" {
			failed = true
		}
	}

	st, err := os.Stat(*envPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		say("PERINGATAN", "%s tidak ada; dipakai nilai bawaan dan environment", *envPath)
	case err != nil:
		say("GAGAL", "%s: %v", *envPath, err)
	default:
		uid, _, oerr := statOwner(*envPath)
		if oerr == nil && uid != 0 || st.Mode().Perm()&0o077 != 0 {
			say("GAGAL", "%s berisi token; buat milik root dengan izin 600: sudo chown root:root %s && sudo chmod 600 %s", *envPath, *envPath, *envPath)
		} else {
			say("OK", "%s root 600", *envPath)
		}
	}
	s, err := adminSettings(*envPath)
	if err != nil {
		say("GAGAL", "%v", err)
		return 1
	}

	pushOK := checkFCM(ctx, s, say)
	if tg := s.telegram(); tg == nil {
		if pushOK {
			say("PERINGATAN", "Telegram belum diatur; alert hanya lewat push ke HP. Isi TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID sebagai cadangan")
		} else {
			say("GAGAL", "TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID belum diisi dan push belum aktif; alert hanya tercatat")
		}
	} else if name, err := tg.BotName(ctx); err != nil {
		say("GAGAL", "Telegram: %v", err)
	} else {
		say("OK", "Telegram bot @%s; kirim pesan uji dengan: sudo aveska-watcher test-telegram", name)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	if resp, err := client.Get("http://" + s.Listen + "/healthz"); err != nil {
		say("GAGAL", "watcher tidak menjawab di %s; lihat: journalctl -u aveska-watcher -n 50", s.Listen)
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			say("OK", "watcher menjawab di %s", s.Listen)
		} else {
			say("GAGAL", "watcher di %s menjawab HTTP %d: %s", s.Listen, resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}

	if s.PublicURL == "" {
		say("PERINGATAN", "PUBLIC_URL kosong; isi dengan alamat https watcher, atau jalankan: sudo aveska-watcher install --domain <subdomain>")
	} else if resp, err := client.Get(s.PublicURL + "/healthz"); err != nil {
		say("PERINGATAN", "%s/healthz tidak terjangkau dari VPS ini: periksa DNS, port 443, dan Caddy", s.PublicURL)
	} else {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			say("OK", "%s terjangkau lewat HTTPS", s.PublicURL)
		} else {
			say("PERINGATAN", "%s/healthz menjawab HTTP %d", s.PublicURL, resp.StatusCode)
		}
	}
	if s.HealthcheckURL == "" {
		say("PERINGATAN", "belum ada yang mengawasi watcher ini; isi HEALTHCHECK_URL atau cek /healthz dari VPS lain (lihat panduan)")
	} else {
		say("OK", "watcher mengirim ping pengawas tiap menit selama sehat")
	}
	if len(s.NetCheck) == 0 {
		say("OK", "cek koneksi watcher sendiri dimatikan (NET_CHECK=off)")
	} else if !(&checker.Prober{Addrs: s.NetCheck}).Online(ctx) {
		say("PERINGATAN", "watcher tidak bisa membuka koneksi ke %s; cek URL yang gagal tidak dihitung. Ganti NET_CHECK atau isi off", strings.Join(s.NetCheck, ", "))
	}

	db, err := watchdb.OpenReadOnly(ctx, s.DB)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			say("PERINGATAN", "%s tidak terbaca sebagai user ini; jalankan dengan sudo", s.DB)
		} else {
			say("GAGAL", "database %s: %v", s.DB, err)
		}
		return exitCode(failed)
	}
	defer fixOwner(s.DB)
	defer db.Close()
	now := time.Now()
	servers, err := db.Servers(ctx)
	if err != nil {
		say("GAGAL", "database %s: %v", s.DB, err)
		return 1
	}
	if len(servers) == 0 {
		say("PERINGATAN", "belum ada VPS; daftarkan dengan: sudo aveska-watcher server token <id> --name <nama>")
	}
	for _, srv := range servers {
		level := "OK"
		if srv.LastHeartbeatAt == nil || now.Sub(time.Unix(*srv.LastHeartbeatAt, 0)) >= alerting.DownAfter {
			level = "PERINGATAN"
		}
		say(level, "VPS %s (%s): %s", srv.ID, srv.Name, describeServer(srv, now))
	}
	if devs, err := db.Devices(ctx); err == nil {
		push := 0
		for _, d := range devs {
			if d.PushToken != nil {
				push++
			}
		}
		switch {
		case len(devs) == 0:
			say("PERINGATAN", "belum ada HP terhubung; jalankan: sudo aveska-watcher pair")
		case pushOK && push == 0:
			say("PERINGATAN", "%d HP terhubung, belum ada yang menyalakan push di aplikasi", len(devs))
		default:
			say("OK", "%d HP terhubung, %d dengan push; lihat: sudo aveska-watcher devices", len(devs), push)
		}
	}
	if raw, rev, err := db.Config(ctx); err == nil {
		if cfg, err := wconfig.Parse(raw); err == nil {
			say("OK", "konfigurasi dari aplikasi revisi %d: %d VPS, %d app", rev, len(cfg.Servers), len(cfg.Apps))
			states, _ := db.AppStates(ctx)
			for _, a := range cfg.Apps {
				st, ok := states[a.ID]
				switch {
				case !ok:
					say("PERINGATAN", "app %s (%s): belum dicek", a.ID, a.Name)
				case st.OK:
					say("OK", "app %s (%s): HTTP %d, %d ms", a.ID, a.Name, deref(st.HTTPStatus), deref(st.LatencyMs))
				default:
					say("PERINGATAN", "app %s (%s): gagal %d kali berturut-turut (%s)", a.ID, a.Name, st.Fails, derefStr(st.Error))
				}
			}
		}
	}
	if ob, err := db.Outbox(ctx, now.Add(-24*time.Hour).Unix()); err == nil {
		switch {
		case ob.Failed > 0:
			say("GAGAL", "%d pesan gagal dikirim dalam 24 jam terakhir: %s", ob.Failed, ob.LastError)
		case ob.Waiting > 0:
			say("PERINGATAN", "%d pesan menunggu dikirim ulang: %s", ob.Waiting, strings.TrimSpace(ob.LastError))
		default:
			say("OK", "antrean pesan kosong")
		}
	}
	if ps, err := db.Pushes(ctx, now.Add(-24*time.Hour).Unix()); err == nil {
		switch {
		case ps.Failed > 0:
			say("PERINGATAN", "%d push gagal dalam 24 jam terakhir: %s", ps.Failed, ps.LastError)
		case ps.Waiting > 0:
			say("PERINGATAN", "%d push menunggu dikirim ulang: %s", ps.Waiting, strings.TrimSpace(ps.LastError))
		}
	}
	return exitCode(failed)
}

// checkFCM reports the push setup and whether push can work.
func checkFCM(ctx context.Context, s settings, say func(level, format string, a ...any)) bool {
	if s.FCMProjectID == "" {
		say("OK", "push ke HP mati (FCM_PROJECT_ID kosong); lihat docs/09-panduan-firebase.md untuk menyalakannya")
		return false
	}
	if st, err := os.Stat(s.FCMCredentials); err == nil {
		perm := st.Mode().Perm()
		_, gid, oerr := statOwner(s.FCMCredentials)
		group, gerr := user.LookupGroup(install.WatcherUser)
		fix := fmt.Sprintf("sudo chown root:%s %s && sudo chmod 640 %s", install.WatcherUser, s.FCMCredentials, s.FCMCredentials)
		switch {
		case perm&0o007 != 0:
			say("GAGAL", "%s berisi kunci service account dan terbaca semua user: %s", s.FCMCredentials, fix)
		case oerr == nil && gerr == nil && (strconv.Itoa(gid) != group.Gid || perm&0o040 == 0):
			say("GAGAL", "service %s tidak bisa membaca %s: %s", install.WatcherUser, s.FCMCredentials, fix)
		}
	}
	fcm, err := s.fcm()
	if err != nil {
		say("GAGAL", "push: %v", err)
		return false
	}
	if _, err := fcm.AccessToken(ctx); err != nil {
		say("GAGAL", "push: %v; periksa file kredensial dan role Firebase Cloud Messaging API Admin", err)
		return false
	}
	say("OK", "push lewat FCM proyek %s sebagai %s", s.FCMProjectID, fcm.Account.ClientEmail)
	return true
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func exitCode(failed bool) int {
	if failed {
		return 1
	}
	return 0
}
