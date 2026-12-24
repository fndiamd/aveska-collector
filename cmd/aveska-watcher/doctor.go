package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/alerting"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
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

	if tg := s.telegram(); tg == nil {
		say("GAGAL", "TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID belum diisi; alert hanya tercatat")
	} else if name, err := tg.BotName(ctx); err != nil {
		say("GAGAL", "Telegram: %v", err)
	} else {
		say("OK", "Telegram bot @%s; kirim pesan uji dengan: sudo aveska-watcher test-telegram", name)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	if resp, err := client.Get("http://" + s.Listen + "/healthz"); err != nil {
		say("GAGAL", "watcher tidak menjawab di %s; lihat: journalctl -u aveska-watcher -n 50", s.Listen)
	} else {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			say("OK", "watcher menjawab di %s", s.Listen)
		} else {
			say("GAGAL", "watcher di %s menjawab HTTP %d", s.Listen, resp.StatusCode)
		}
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
	return exitCode(failed)
}

func exitCode(failed bool) int {
	if failed {
		return 1
	}
	return 0
}
