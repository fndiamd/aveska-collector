package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/heartbeat"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// The tests never read the real environment.
func init() { getenv = func(string) string { return "" } }

func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var v buildinfo.WatcherVersion
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if v.V != 1 || v.Watcher != buildinfo.Version {
		t.Fatalf("got %+v", v)
	}
}

func TestRunRejectsOtherArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"serve", "x"}, {"version", "extra"}, {"version;id"},
		{"server"}, {"server", "token"}, {"server", "list", "x"}, {"server", "remove"}, {"server", "remove", "s1", "--name", "x"},
		{"server", "rotate", "s1"}, {"doctor", "x"}, {"test-telegram", "x"}} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code == 0 {
			t.Errorf("run(%q) exit = 0, want non-zero", args)
		}
		if out.Len() != 0 {
			t.Errorf("run(%q) wrote stdout %q", args, out.String())
		}
	}
}

func TestLoadEnvFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "env")
	os.WriteFile(p, []byte("# komentar\nLISTEN=127.0.0.1:9090\n\nTELEGRAM_BOT_TOKEN=\"123:abc\"\nTELEGRAM_CHAT_ID = '42'\nrusak\n"), 0o600)
	m, err := loadEnvFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if m["LISTEN"] != "127.0.0.1:9090" || m["TELEGRAM_BOT_TOKEN"] != "123:abc" || m["TELEGRAM_CHAT_ID"] != "42" || len(m) != 3 {
		t.Errorf("m = %v", m)
	}
	s := settingsFrom(func(k string) string { return m[k] })
	if s.DB != "/var/lib/aveska-watcher/watcher.db" || s.Timezone != "Asia/Jakarta" || s.telegram() == nil {
		t.Errorf("settings = %+v", s)
	}
}

type fakeTelegram struct {
	mu    sync.Mutex
	texts []string
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct{ Text string }
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/getMe") {
		io.WriteString(w, `{"ok":true,"result":{"username":"aveska_bot"}}`)
		return
	}
	f.texts = append(f.texts, req.Text)
	io.WriteString(w, `{"ok":true,"result":{}}`)
}

// cli runs the watcher command with an env file and returns stdout.
func cli(t *testing.T, env string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append(args, "--env", env), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestServeEndToEnd(t *testing.T) {
	dir := t.TempDir()
	tg := &fakeTelegram{}
	tgSrv := httptest.NewServer(tg)
	defer tgSrv.Close()
	db := filepath.Join(dir, "watcher.db")

	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan string, 1)
	done := make(chan error, 1)
	s := settings{Listen: "127.0.0.1:0", DB: db, TelegramToken: "1:x", TelegramChat: "42", TelegramAPI: tgSrv.URL, Timezone: "Asia/Jakarta"}
	go func() { done <- serve(ctx, s, quiet, func(a string) { addrCh <- a }) }()
	addr := <-addrCh

	env := filepath.Join(dir, "env")
	os.WriteFile(env, []byte(fmt.Sprintf("NET_CHECK=off\nLISTEN=%s\nDB=%s\nTELEGRAM_BOT_TOKEN=1:x\nTELEGRAM_CHAT_ID=42\nTELEGRAM_API_URL=%s\n", addr, db, tgSrv.URL)), 0o600)

	code, out, errOut := cli(t, env, "server", "token", "s1", "--name", "db-prod-1")
	if code != 0 {
		t.Fatalf("server token: %d %s", code, errOut)
	}
	tok := regexp.MustCompile(`(?m)^vps_[A-Za-z0-9_-]{43}$`).FindString(out)
	if tok == "" {
		t.Fatalf("no token in output:\n%s", out)
	}
	code, out, _ = cli(t, env, "server", "list")
	if code != 0 || !strings.Contains(out, "db-prod-1") || !strings.Contains(out, "belum pernah") {
		t.Fatalf("list before heartbeat: %s", out)
	}

	// The collector's sender delivers to this watcher.
	var snap contract.Snapshot
	json.Unmarshal(contracttest.Load(t, "snapshot.json"), &snap)
	shiftSample(&snap, time.Now().Unix())
	sender := heartbeat.New([]config.Watcher{{URL: "http://" + addr, Token: tok}}, nil, quiet)
	sender.Send(ctx, contract.HeartbeatFrom(snap))
	sender.Wait()
	if st := sender.Status().Watchers[0]; st.LastOKAt == 0 {
		t.Fatalf("heartbeat not delivered: %+v", st)
	}
	code, out, _ = cli(t, env, "server", "list")
	// The age may cross a second boundary between send and list.
	if !regexp.MustCompile(`heartbeat [01]s lalu, RAM 71\.4%, disk 91\.0%, collector 0\.1\.0`).MatchString(out) {
		t.Fatalf("list after heartbeat: %s", out)
	}

	// Disk 91% fires at once and reaches Telegram.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tg.mu.Lock()
		n := len(tg.texts)
		tg.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	tg.mu.Lock()
	texts := append([]string(nil), tg.texts...)
	tg.mu.Unlock()
	if len(texts) != 1 || !strings.Contains(texts[0], "Disk db-prod-1 mencapai 91%") {
		t.Fatalf("telegram got %q", texts)
	}

	code, out, _ = cli(t, env, "doctor")
	for _, want := range []string{"[OK] Telegram bot @aveska_bot", "[OK] watcher menjawab di " + addr, "[OK] VPS s1 (db-prod-1)", "[OK] antrean pesan kosong"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}

	// A new token replaces the old one.
	cli(t, env, "server", "token", "s1")
	sender.Send(ctx, contract.HeartbeatFrom(snap))
	sender.Wait()
	if st := sender.Status().Watchers[0]; !strings.Contains(st.LastError, "HTTP 401") {
		t.Errorf("old token still accepted: %+v", st)
	}
	code, out, _ = cli(t, env, "server", "remove", "s1")
	if code != 0 || !strings.Contains(out, "dihapus") {
		t.Errorf("remove: %d %s", code, out)
	}
	if code, _, errOut := cli(t, env, "server", "remove", "s1"); code != 1 || !strings.Contains(errOut, "tidak terdaftar") {
		t.Errorf("second remove: %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, env, "server", "token", "bad id;x"); code != 1 || !strings.Contains(errOut, "tidak valid") {
		t.Errorf("bad id: %d %s", code, errOut)
	}

	code, out, _ = cli(t, env, "test-telegram")
	if code != 0 || !strings.Contains(out, "terkirim") {
		t.Errorf("test-telegram: %d %s", code, out)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDoctorFindsProblems(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, "env")
	os.WriteFile(env, []byte("NET_CHECK=off\nLISTEN=127.0.0.1:1\nDB="+filepath.Join(dir, "none.db")+"\n"), 0o644)
	code, out, _ := cli(t, env, "doctor")
	if code != 1 {
		t.Errorf("code = %d", code)
	}
	for _, want := range []string{"izin 600", "TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID belum diisi", "watcher tidak menjawab", "[GAGAL] database"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}
	if code, _, errOut := cli(t, env, "test-telegram"); code != 1 || !strings.Contains(errOut, "TELEGRAM_BOT_TOKEN") {
		t.Errorf("test-telegram: %d %s", code, errOut)
	}
}

func TestServeFailsOnBadSettings(t *testing.T) {
	err := serve(context.Background(), settings{Listen: "127.0.0.1:0", DB: filepath.Join(t.TempDir(), "w.db"), Timezone: "Mars/Olympus"}, quiet, nil)
	if err == nil || !strings.Contains(err.Error(), "TIMEZONE") {
		t.Errorf("err = %v", err)
	}
}

// shiftSample moves the contract snapshot to sampledAt with fresh queue and
// scheduler signs. The example shows a stopped queue for the app screens;
// these tests are about other alerts.
func shiftSample(snap *contract.Snapshot, sampledAt int64) {
	snap.SampledAt = sampledAt
	fresh := sampledAt - 20
	for i := range snap.Apps {
		snap.Apps[i].QueueSeenAt = &fresh
		snap.Apps[i].SchedulerSeenAt = &fresh
	}
}
