package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

func httpDo(t *testing.T, method, url, tok, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPhoneCommandsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "watcher.db")
	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan string, 1)
	done := make(chan error, 1)
	s := settings{Listen: "127.0.0.1:0", DB: db, Timezone: "Asia/Jakarta"}
	go func() { done <- serve(ctx, s, quiet, func(a string) { addrCh <- a }) }()
	addr := <-addrCh
	base := "http://" + addr
	env := filepath.Join(dir, "env")
	os.WriteFile(env, []byte(fmt.Sprintf("NET_CHECK=off\nLISTEN=%s\nDB=%s\nPUBLIC_URL=https://watcher.example.com/\n", addr, db)), 0o600)

	code, out, _ := cli(t, env, "devices")
	if code != 0 || !strings.Contains(out, "Belum ada HP") {
		t.Errorf("devices before: %d %s", code, out)
	}
	code, out, errOut := cli(t, env, "pair")
	if code != 0 {
		t.Fatalf("pair: %d %s", code, errOut)
	}
	pc := regexp.MustCompile(`Kode pairing: (\d{6})`).FindStringSubmatch(out)
	if pc == nil || !strings.Contains(out, "https://watcher.example.com dan kode") || !strings.Contains(out, "WIB") {
		t.Fatalf("pair output:\n%s", out)
	}
	// A new code replaces the previous one.
	_, out2, _ := cli(t, env, "pair")
	pc2 := regexp.MustCompile(`Kode pairing: (\d{6})`).FindStringSubmatch(out2)
	if pc[1] != pc2[1] {
		if status, _ := httpDo(t, "POST", base+"/v1/pair", "", `{"v":1,"code":"`+pc[1]+`","deviceName":"HP"}`); status != 401 {
			t.Errorf("replaced code still works: %d", status)
		}
	}
	status, body := httpDo(t, "POST", base+"/v1/pair", "", `{"v":1,"code":"`+pc2[1]+`","deviceName":"HP Uji"}`)
	if status != 200 {
		t.Fatalf("pair over HTTP: %d %s", status, body)
	}
	var paired struct{ DeviceID, Token string }
	json.Unmarshal([]byte(body), &paired)

	// The phone saves a configuration and gets a VPS token.
	cfg := string(contracttest.Load(t, "config.json"))
	cfg = strings.Replace(cfg, `"revision": 7`, `"revision": 0`, 1)
	if status, body := httpDo(t, "PUT", base+"/v1/config", paired.Token, cfg); status != 200 {
		t.Fatalf("put config: %d %s", status, body)
	}
	if status, body := httpDo(t, "POST", base+"/v1/servers/s1/token", paired.Token, ""); status != 200 || !strings.Contains(body, `"token":"vps_`) {
		t.Fatalf("server token: %d %s", status, body)
	}

	code, out, _ = cli(t, env, "devices")
	if code != 0 || !strings.Contains(out, "d1") || !strings.Contains(out, "HP Uji") || !strings.Contains(out, "tanpa push") {
		t.Errorf("devices: %d %s", code, out)
	}
	// doctor requests PUBLIC_URL/healthz: point it at this test watcher.
	os.WriteFile(env, []byte(fmt.Sprintf("NET_CHECK=off\nLISTEN=%s\nDB=%s\nPUBLIC_URL=%s\n", addr, db, base)), 0o600)
	code, out, _ = cli(t, env, "doctor")
	for _, want := range []string{"[OK] 1 HP terhubung", "[OK] " + base + " terjangkau lewat HTTPS", "[OK] konfigurasi dari aplikasi revisi 1: 1 VPS, 2 app", "belum ada yang mengawasi watcher"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}

	backup := filepath.Join(dir, "cadangan.db")
	code, out, errOut = cli(t, env, "backup", backup)
	if code != 0 || !strings.Contains(out, "izin 600") {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	if st, err := os.Stat(backup); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("backup file: %v %v", st, err)
	}
	copyDB, err := watchdb.Open(context.Background(), backup)
	if err != nil {
		t.Fatal(err)
	}
	if devs, _ := copyDB.Devices(context.Background()); len(devs) != 1 {
		t.Errorf("backup devices = %+v", devs)
	}
	copyDB.Close()
	if code, _, errOut := cli(t, env, "backup", backup); code != 1 || !strings.Contains(errOut, "sudah ada") {
		t.Errorf("backup over existing: %d %s", code, errOut)
	}

	code, out, _ = cli(t, env, "revoke", "d1")
	if code != 0 || !strings.Contains(out, "dicabut") {
		t.Errorf("revoke: %d %s", code, out)
	}
	if status, _ := httpDo(t, "GET", base+"/v1/state", paired.Token, ""); status != 401 {
		t.Errorf("revoked token: %d", status)
	}
	if code, _, errOut := cli(t, env, "revoke", "d1"); code != 1 || !strings.Contains(errOut, "tidak terdaftar") {
		t.Errorf("second revoke: %d %s", code, errOut)
	}
	if code, _, _ := cli(t, env, "revoke", "xyz"); code != 1 {
		t.Errorf("bad id code = %d", code)
	}

	// /healthz is fine right after start: the first tick ran at once.
	if status, body := httpDo(t, "GET", base+"/healthz", "", ""); status != 200 || body != "ok" {
		t.Errorf("healthz: %d %s", status, body)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInstallNeedsDomain(t *testing.T) {
	var out, errOut strings.Builder
	if code := run([]string{"install"}, &out, &errOut); code != 2 {
		t.Errorf("install without domain = %d", code)
	}
	if code := run([]string{"install", "--domain", "https://x.example.com", "--dry-run"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "tidak valid") {
		t.Errorf("install with URL as domain = %d %s", code, errOut.String())
	}
}

func TestSettingsNetCheck(t *testing.T) {
	for in, want := range map[string]string{"": "1.1.1.1:443,8.8.8.8:443", "off": "", " a:1 , b:2 ": "a:1,b:2"} {
		s := settingsFrom(func(k string) string {
			if k == "NET_CHECK" {
				return in
			}
			return ""
		})
		if got := strings.Join(s.NetCheck, ","); got != want {
			t.Errorf("NET_CHECK=%q: %q", in, got)
		}
	}
}
