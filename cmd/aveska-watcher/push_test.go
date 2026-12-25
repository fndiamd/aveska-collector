package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/heartbeat"
)

// fakeGoogle answers the OAuth token endpoint and FCM sends.
type fakeGoogle struct {
	mu    sync.Mutex
	sends []map[string]any
}

func (f *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/token" {
		io.WriteString(w, `{"access_token":"ya29.test","expires_in":3600}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer ya29.test" || r.URL.Path != "/v1/projects/aveska-test/messages:send" {
		w.WriteHeader(401)
		return
	}
	var body struct {
		Message map[string]any `json:"message"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	f.sends = append(f.sends, body.Message)
	io.WriteString(w, `{"name":"projects/aveska-test/messages/1"}`)
}

func (f *fakeGoogle) sent() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sends...)
}

func writeServiceAccount(t *testing.T, path, tokenURI string) {
	t.Helper()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	raw, _ := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "watcher@aveska-test.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"token_uri":    tokenURI,
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServePushEndToEnd(t *testing.T) {
	dir := t.TempDir()
	g := &fakeGoogle{}
	gSrv := httptest.NewServer(g)
	defer gSrv.Close()
	creds := filepath.Join(dir, "fcm.json")
	writeServiceAccount(t, creds, gSrv.URL+"/token")
	db := filepath.Join(dir, "watcher.db")

	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan string, 1)
	done := make(chan error, 1)
	// No Telegram: push is the only channel.
	s := settings{Listen: "127.0.0.1:0", DB: db, Timezone: "Asia/Jakarta",
		FCMProjectID: "aveska-test", FCMCredentials: creds, FCMAPI: gSrv.URL}
	go func() { done <- serve(ctx, s, quiet, func(a string) { addrCh <- a }) }()
	addr := <-addrCh
	base := "http://" + addr
	env := filepath.Join(dir, "env")
	os.WriteFile(env, []byte(fmt.Sprintf("NET_CHECK=off\nLISTEN=%s\nDB=%s\nFCM_PROJECT_ID=aveska-test\nFCM_CREDENTIALS=%s\nFCM_API_URL=%s\n", addr, db, creds, gSrv.URL)), 0o600)

	_, out, _ := cli(t, env, "pair")
	code := regexp.MustCompile(`Kode pairing: (\d{6})`).FindStringSubmatch(out)[1]
	status, body := httpDo(t, "POST", base+"/v1/pair", "", `{"v":1,"code":"`+code+`","deviceName":"HP Uji"}`)
	if status != 200 {
		t.Fatalf("pair: %d %s", status, body)
	}
	var paired struct{ Token string }
	json.Unmarshal([]byte(body), &paired)

	// Without a push token and without Telegram, a test has nowhere to go.
	if status, _ := httpDo(t, "POST", base+"/v1/test-notification", paired.Token, ""); status != 503 {
		t.Errorf("test without channel = %d", status)
	}
	if status, body := httpDo(t, "PUT", base+"/v1/device/push", paired.Token, `{"v":1,"token":"fcm-phone-1"}`); status != 204 {
		t.Fatalf("push token: %d %s", status, body)
	}
	if status, _ := httpDo(t, "POST", base+"/v1/test-notification", paired.Token, ""); status != 202 {
		t.Errorf("test with push = %d", status)
	}

	cfg := strings.Replace(string(contracttest.Load(t, "config.json")), `"revision": 7`, `"revision": 0`, 1)
	if status, body := httpDo(t, "PUT", base+"/v1/config", paired.Token, cfg); status != 200 {
		t.Fatalf("config: %d %s", status, body)
	}
	_, body = httpDo(t, "POST", base+"/v1/servers/s1/token", paired.Token, "")
	var vps struct{ Token string }
	json.Unmarshal([]byte(body), &vps)

	// Disk 91% fires at once and reaches the phone.
	var snap contract.Snapshot
	json.Unmarshal(contracttest.Load(t, "snapshot.json"), &snap)
	shiftSample(&snap, time.Now().Unix())
	sender := heartbeat.New([]config.Watcher{{URL: base, Token: vps.Token}}, nil, quiet)
	sender.Send(ctx, contract.HeartbeatFrom(snap))
	sender.Wait()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(g.sent()) < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	got := g.sent()
	if len(got) != 2 {
		t.Fatalf("pushes = %+v", got)
	}
	if n := got[0]["notification"].(map[string]any); !strings.HasPrefix(n["title"].(string), "[TES]") {
		t.Errorf("first push = %+v", got[0])
	}
	alert := got[1]
	data := alert["data"].(map[string]any)
	if alert["fid"] != "fcm-phone-1" || data["targetType"] != "server" || data["targetId"] != "s1" || data["level"] != "warning" ||
		!strings.Contains(alert["notification"].(map[string]any)["title"].(string), "Disk") {
		t.Errorf("alert push = %+v", alert)
	}

	_, out, _ = cli(t, env, "doctor")
	for _, want := range []string{"[OK] push lewat FCM proyek aveska-test", "[PERINGATAN] Telegram belum diatur", "1 HP terhubung, 1 dengan push"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pesan gagal") {
		t.Errorf("push-only setup reports failed Telegram messages:\n%s", out)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDoctorReportsBadFCMCredentials(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, "env")
	creds := filepath.Join(dir, "fcm.json")
	os.WriteFile(creds, []byte(`{"client_email":"x"}`), 0o600)
	os.Chmod(creds, 0o644) // WriteFile is subject to the umask
	os.WriteFile(env, []byte("NET_CHECK=off\nLISTEN=127.0.0.1:1\nFCM_PROJECT_ID=aveska-test\nFCM_CREDENTIALS="+creds+"\nDB="+filepath.Join(dir, "none.db")+"\n"), 0o600)
	_, out, _ := cli(t, env, "doctor")
	for _, want := range []string{"terbaca semua user", "[GAGAL] push: FCM_CREDENTIALS", "push belum aktif"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}
}
