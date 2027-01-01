package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

type phoneEnv struct {
	t         *testing.T
	srv       *httptest.Server
	st        *watchdb.Store
	now       time.Time
	mu        sync.Mutex
	queued    []string
	woke      int
	health    error
	noChannel bool
}

func newPhoneEnv(t *testing.T) *phoneEnv {
	t.Helper()
	st, err := watchdb.Open(context.Background(), filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &phoneEnv{t: t, st: st, now: time.Unix(1798109400, 0)}
	h := New(Deps{
		Store:    st,
		OnConfig: func() { e.mu.Lock(); e.woke++; e.mu.Unlock() },
		Health:   func() error { e.mu.Lock(); defer e.mu.Unlock(); return e.health },
		Notify: func(_ context.Context, text string, dev watchdb.Device) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.noChannel {
				return ErrNoChannel
			}
			e.queued = append(e.queued, text)
			return nil
		},
		Timezone: "Asia/Jakarta",
		Now:      e.clock,
		Log:      quiet,
	})
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	return e
}

// The handler runs in other goroutines, so every shared field is read and
// written under mu.
func (e *phoneEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *phoneEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func (e *phoneEnv) snapshot() (woke int, queued []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.woke, append([]string(nil), e.queued...)
}

func (e *phoneEnv) do(method, path, tok string, body any) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// pair creates a code with the CLI path and redeems it.
func (e *phoneEnv) pair(code, name string) string {
	e.t.Helper()
	if err := e.st.SetPairCode(context.Background(), token.Hash(code), e.now.Add(10*time.Minute).Unix()); err != nil {
		e.t.Fatal(err)
	}
	status, body := e.do("POST", "/v1/pair", "", map[string]any{"v": 1, "code": code, "deviceName": name})
	if status != 200 {
		e.t.Fatalf("pair: %d %s", status, body)
	}
	var res struct {
		DeviceID string `json:"deviceId"`
		Token    string `json:"token"`
	}
	json.Unmarshal(body, &res)
	if !strings.HasPrefix(res.Token, token.PrefixDevice) || res.DeviceID == "" {
		e.t.Fatalf("pair response = %s", body)
	}
	return res.Token
}

func errCode(b []byte) string {
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	json.Unmarshal(b, &e)
	return e.Error.Code
}

func TestPairMatchesContractAndIsSingleUse(t *testing.T) {
	e := newPhoneEnv(t)
	e.st.SetPairCode(context.Background(), token.Hash("482913"), e.now.Add(10*time.Minute).Unix())
	req := contracttest.Load(t, "pair.json")
	var full struct{ Request json.RawMessage }
	json.Unmarshal(req, &full)
	status, body := e.do("POST", "/v1/pair", "", []byte(full.Request))
	if status != 200 {
		t.Fatalf("pair: %d %s", status, body)
	}
	var wrapped struct{ Response json.RawMessage }
	json.Unmarshal(req, &wrapped)
	var want, got map[string]any
	json.Unmarshal(wrapped.Response, &want)
	json.Unmarshal(body, &got)
	for _, d := range contracttest.Diff("$", want, got) {
		t.Errorf("pair response: %s", d)
	}
	status, body = e.do("POST", "/v1/pair", "", []byte(full.Request))
	if status != 401 || errCode(body) != CodeUnauthorized {
		t.Errorf("second use: %d %s", status, body)
	}
	for name, b := range map[string]string{
		"short code": `{"v":1,"code":"123","deviceName":"HP"}`,
		"no name":    `{"v":1,"code":"123456","deviceName":""}`,
		"version":    `{"v":2,"code":"123456","deviceName":"HP"}`,
	} {
		if status, body := e.do("POST", "/v1/pair", "", b); status != 400 {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

func TestPairIsRateLimited(t *testing.T) {
	e := newPhoneEnv(t)
	for range PairPerMinute {
		e.do("POST", "/v1/pair", "", `{"v":1,"code":"000000","deviceName":"HP"}`)
	}
	status, body := e.do("POST", "/v1/pair", "", `{"v":1,"code":"000000","deviceName":"HP"}`)
	if status != http.StatusTooManyRequests || errCode(body) != CodeTooMany {
		t.Errorf("over the limit: %d %s", status, body)
	}
	e.advance(time.Minute)
	if status, _ := e.do("POST", "/v1/pair", "", `{"v":1,"code":"000000","deviceName":"HP"}`); status != 401 {
		t.Errorf("after a minute: %d", status)
	}
}

var phoneEndpoints = []struct{ method, path, body string }{
	{"GET", "/v1/config", ""},
	{"PUT", "/v1/config", `{"v":1}`},
	{"POST", "/v1/servers/s1/token", ""},
	{"GET", "/v1/state", ""},
	{"GET", "/v1/apps/a1/history?range=24h", ""},
	{"GET", "/v1/alerts?limit=50", ""},
	{"POST", "/v1/alerts/al1/mute", `{"v":1,"minutes":30}`},
	{"PUT", "/v1/device/push", `{"v":1,"token":"x"}`},
	{"POST", "/v1/test-notification", ""},
}

func TestTokensOfOneSideAreRejectedByTheOther(t *testing.T) {
	e := newPhoneEnv(t)
	phone := e.pair("111111", "HP")
	vps := token.New(token.PrefixVPS)
	e.st.SetServerToken(context.Background(), "s1", "db", token.Hash(vps), 1)

	for _, ep := range phoneEndpoints {
		for name, tok := range map[string]string{"vps token": vps, "none": "", "unknown": token.New(token.PrefixDevice)} {
			status, body := e.do(ep.method, ep.path, tok, ep.body)
			if status != 401 || errCode(body) != CodeUnauthorized {
				t.Errorf("%s %s with %s: %d %s", ep.method, ep.path, name, status, body)
			}
		}
	}
	hb := contracttest.Load(t, "heartbeat.json")
	for _, path := range []string{"/v1/heartbeat", "/v1/events"} {
		status, body := e.do("POST", path, phone, hb)
		if status != 401 || errCode(body) != CodeUnauthorized {
			t.Errorf("%s with phone token: %d %s", path, status, body)
		}
	}
	// A phone token that matches the hash of a VPS token row is still
	// refused by its prefix; and the real VPS token works on its side.
	if status, _ := e.do("POST", "/v1/heartbeat", vps, hb); status != 204 {
		t.Errorf("vps token on heartbeat = %d", status)
	}
	if status, _ := e.do("POST", "/v1/events", vps, contracttest.Load(t, "events.json")); status != 204 {
		t.Errorf("vps token on events = %d", status)
	}
	if status, _ := e.do("GET", "/v1/state", phone, nil); status != 200 {
		t.Errorf("phone token on state = %d", status)
	}
}

func TestRevokedPhoneTokenIsRejectedAtOnce(t *testing.T) {
	e := newPhoneEnv(t)
	a := e.pair("111111", "HP A")
	b := e.pair("222222", "HP B")
	if status, _ := e.do("GET", "/v1/config", a, nil); status != 200 {
		t.Fatalf("before revoke = %d", status)
	}
	if err := e.st.RevokeDevice(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if status, body := e.do("GET", "/v1/config", a, nil); status != 401 {
		t.Errorf("revoked token = %d %s", status, body)
	}
	if status, _ := e.do("GET", "/v1/config", b, nil); status != 200 {
		t.Errorf("other phone = %d", status)
	}
}

func TestConfigRevisionConflict(t *testing.T) {
	e := newPhoneEnv(t)
	a := e.pair("111111", "HP A")
	b := e.pair("222222", "HP B")

	status, body := e.do("GET", "/v1/config", a, nil)
	if status != 200 {
		t.Fatalf("get default: %d %s", status, body)
	}
	contracttest.AssertShape(t, body, "config.json")
	var def wconfig.Config
	json.Unmarshal(body, &def)
	if def.Revision != 0 || def.Quiet.Enabled || def.Timezone != "Asia/Jakarta" {
		t.Errorf("default = %+v", def)
	}

	cfg, _ := wconfig.Parse(contracttest.Load(t, "config.json"))
	cfg.Revision = 0
	status, body = e.do("PUT", "/v1/config", a, cfg)
	if status != 200 {
		t.Fatalf("first put: %d %s", status, body)
	}
	var saved wconfig.Config
	json.Unmarshal(body, &saved)
	if saved.Revision != 1 || len(saved.Apps) != 2 {
		t.Errorf("saved = %+v", saved)
	}
	if woke, _ := e.snapshot(); woke != 1 {
		t.Errorf("OnConfig called %d times", woke)
	}

	// Phone A saves revision 1 -> 2. Phone B still holds revision 1.
	cfg.Revision = 1
	cfg.Limits.Disk = 85
	if status, body := e.do("PUT", "/v1/config", a, cfg); status != 200 {
		t.Fatalf("phone A: %d %s", status, body)
	}
	cfg.Limits.Disk = 70
	status, body = e.do("PUT", "/v1/config", b, cfg)
	if status != http.StatusConflict {
		t.Fatalf("stale put: %d %s", status, body)
	}
	var latest wconfig.Config
	json.Unmarshal(body, &latest)
	if latest.Revision != 2 || latest.Limits.Disk != 85 {
		t.Errorf("409 body = %s", body)
	}
	contracttest.AssertShape(t, body, "config.json")
	_, body = e.do("GET", "/v1/config", b, nil)
	json.Unmarshal(body, &latest)
	if latest.Limits.Disk != 85 {
		t.Error("stale save overwrote the newer configuration")
	}

	for name, b := range map[string]string{
		"not json":   `{`,
		"bad remind": strings.Replace(string(body), `"at":"09:00"`, `"at":"9.00"`, 1),
		"bad limits": strings.Replace(string(body), `"disk":85`, `"disk":200`, 1),
	} {
		if status, resp := e.do("PUT", "/v1/config", a, b); status != 400 || errCode(resp) != CodeInvalidArgument {
			t.Errorf("%s: %d %s", name, status, resp)
		}
	}
}

func saveConfig(t *testing.T, e *phoneEnv, tok string) wconfig.Config {
	t.Helper()
	cfg, _ := wconfig.Parse(contracttest.Load(t, "config.json"))
	cfg.Revision = 0
	if status, body := e.do("PUT", "/v1/config", tok, cfg); status != 200 {
		t.Fatalf("put config: %d %s", status, body)
	}
	return cfg
}

func TestServerTokenFromPhone(t *testing.T) {
	e := newPhoneEnv(t)
	tok := e.pair("111111", "HP")
	if status, body := e.do("POST", "/v1/servers/s1/token", tok, nil); status != 404 {
		t.Errorf("before config: %d %s", status, body)
	}
	saveConfig(t, e, tok)
	status, body := e.do("POST", "/v1/servers/s1/token", tok, nil)
	if status != 200 {
		t.Fatalf("token: %d %s", status, body)
	}
	contracttest.AssertShape(t, body, "server-token.json")
	var res struct{ Token string }
	json.Unmarshal(body, &res)
	if !strings.HasPrefix(res.Token, token.PrefixVPS) {
		t.Fatalf("token = %q", res.Token)
	}
	srv, err := e.st.ServerByID(context.Background(), "s1")
	if err != nil || srv.Name != "db-prod-1" {
		t.Errorf("server = %+v err = %v", srv, err)
	}
	if code, _ := e.do("POST", "/v1/heartbeat", res.Token, contracttest.Load(t, "heartbeat.json")); code != 204 {
		t.Errorf("heartbeat with new token = %d", code)
	}
	// A new token replaces the old one.
	_, body = e.do("POST", "/v1/servers/s1/token", tok, nil)
	if code, _ := e.do("POST", "/v1/heartbeat", res.Token, contracttest.Load(t, "heartbeat.json")); code != 401 {
		t.Errorf("old token after replace = %d", code)
	}
}

func TestStateAlertsHistoryAndMute(t *testing.T) {
	e := newPhoneEnv(t)
	ctx := context.Background()
	tok := e.pair("111111", "HP")

	status, body := e.do("GET", "/v1/state", tok, nil)
	if status != 200 || !strings.Contains(string(body), `"servers":[]`) || !strings.Contains(string(body), `"apps":[]`) {
		t.Errorf("empty state: %d %s", status, body)
	}
	saveConfig(t, e, tok)
	e.st.SetServerToken(ctx, "s1", "db-prod-1", []byte("h"), 1)
	cpu, ram, disk := 48.2, 71.4, 91.0
	e.st.SaveHeartbeat(ctx, "s1", watchdb.Heartbeat{ReceivedAt: e.now.Unix() - 30, SampledAt: e.now.Unix() - 30, Collector: "0.4.0", CPU: &cpu, RAM: &ram, Disk: &disk, Raw: []byte("{}")})
	code, ms := 200, 182
	exp := e.now.Add(60 * 24 * time.Hour).Unix()
	for i := range 3 {
		at := e.now.Add(time.Duration(i-3) * time.Hour).Unix()
		e.st.SaveCheck(ctx, "a1", watchdb.CheckResult{At: at, OK: true, HTTPStatus: &code, LatencyMs: &ms, SSLExpiresAt: &exp})
	}
	e.st.SaveCheck(ctx, "a2", watchdb.CheckResult{At: e.now.Unix() - 10, Error: watchdb.CheckTimeout})
	disk1, _ := e.st.Apply(ctx, watchdb.Change{Alert: watchdb.Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: "s1",
		Status: watchdb.StatusFiring, Title: "Disk db-prod-1 mencapai 91%", Body: "Melewati batas 80%.", StartedAt: ptr(e.now.Unix() - 600)}})
	e.st.Apply(ctx, watchdb.Change{Alert: watchdb.Alert{Rule: "ram_high", Severity: "warning", TargetType: "server", TargetID: "s1",
		Status: watchdb.StatusPending, Title: "RAM", PendingSince: ptr(e.now.Unix())}})

	status, body = e.do("GET", "/v1/state", tok, nil)
	if status != 200 {
		t.Fatalf("state: %d %s", status, body)
	}
	contracttest.AssertShape(t, body, "state.json")
	var st struct {
		Servers []serverJSON
		Apps    []appJSON
	}
	json.Unmarshal(body, &st)
	if len(st.Servers) != 1 || st.Servers[0].Status != StatusWarning || *st.Servers[0].Last.Disk != 91 {
		t.Errorf("servers = %s", body)
	}
	if len(st.Apps) != 2 || st.Apps[0].ID != "a1" || st.Apps[0].Status != StatusOK || *st.Apps[0].Uptime24h != 100 || *st.Apps[0].SSLExpiresAt != exp {
		t.Errorf("app a1 = %+v", st.Apps[0])
	}
	if st.Apps[1].Status != StatusWarning || *st.Apps[1].Error != "timeout" || st.Apps[1].HTTPStatus != nil {
		t.Errorf("app a2 (one failure, not down yet) = %+v", st.Apps[1])
	}

	status, body = e.do("GET", "/v1/apps/a1/history?range=24h", tok, nil)
	if status != 200 {
		t.Fatalf("history: %d %s", status, body)
	}
	contracttest.AssertShape(t, body, "app-history.json")
	if !strings.Contains(string(body), `"stepSec":3600`) || strings.Count(string(body), `"t":`) != 3 {
		t.Errorf("history = %s", body)
	}
	for path, want := range map[string]int{"/v1/apps/a1/history?range=1y": 400, "/v1/apps/a9/history": 404, "/v1/apps/a1/history?range=7d": 200} {
		if status, body := e.do("GET", path, tok, nil); status != want {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}

	status, body = e.do("GET", "/v1/alerts?limit=50", tok, nil)
	if status != 200 {
		t.Fatalf("alerts: %d %s", status, body)
	}
	contracttest.AssertShape(t, body, "alerts.json")
	if strings.Count(string(body), `"rule":`) != 1 || !strings.Contains(string(body), `"id":"al1"`) || !strings.Contains(string(body), `"nextBefore":null`) {
		t.Errorf("alerts (pending hidden) = %s", body)
	}

	// Mute and unmute.
	status, body = e.do("POST", "/v1/alerts/"+AlertID(disk1)+"/mute", tok, `{"v":1,"minutes":30}`)
	if status != 200 || !strings.Contains(string(body), `"mutedUntil":1798111200`) {
		t.Errorf("mute: %d %s", status, body)
	}
	status, body = e.do("POST", "/v1/alerts/"+AlertID(disk1)+"/mute", tok, `{"v":1,"minutes":0}`)
	if status != 200 || !strings.Contains(string(body), `"mutedUntil":null`) {
		t.Errorf("unmute: %d %s", status, body)
	}
	for path, b := range map[string]string{
		"/v1/alerts/al1/mute":  `{"v":1,"minutes":-1}`,
		"/v1/alerts/al1/mute ": `{"v":1}`,
	} {
		if status, _ := e.do("POST", strings.TrimSpace(path), tok, b); status != 400 {
			t.Errorf("%s %s: %d", path, b, status)
		}
	}
	if status, _ := e.do("POST", "/v1/alerts/al99/mute", tok, `{"v":1,"minutes":5}`); status != 404 {
		t.Errorf("missing alert: %d", status)
	}
	if status, _ := e.do("POST", "/v1/alerts/al2/mute", tok, `{"v":1,"minutes":5}`); status != 404 {
		t.Errorf("pending alert: %d", status)
	}
}

func TestAlertPagination(t *testing.T) {
	e := newPhoneEnv(t)
	tok := e.pair("111111", "HP")
	for i := range 5 {
		e.st.Apply(context.Background(), watchdb.Change{Alert: watchdb.Alert{Rule: "disk_high", Severity: "warning", TargetType: "server",
			TargetID: "s" + string(rune('0'+i)), Status: watchdb.StatusResolved, StartedAt: ptr(1), ResolvedAt: ptr(2)}})
	}
	var page struct {
		Alerts     []alertJSON
		NextBefore *string
	}
	_, body := e.do("GET", "/v1/alerts?limit=2", tok, nil)
	json.Unmarshal(body, &page)
	if len(page.Alerts) != 2 || page.Alerts[0].ID != "al5" || page.NextBefore == nil || *page.NextBefore != "al4" {
		t.Fatalf("page 1 = %s", body)
	}
	_, body = e.do("GET", "/v1/alerts?limit=2&before=al4", tok, nil)
	json.Unmarshal(body, &page)
	if len(page.Alerts) != 2 || page.Alerts[0].ID != "al3" || *page.NextBefore != "al2" {
		t.Fatalf("page 2 = %s", body)
	}
	_, body = e.do("GET", "/v1/alerts?limit=2&before=al2", tok, nil)
	page.NextBefore = nil
	json.Unmarshal(body, &page)
	if len(page.Alerts) != 1 || page.NextBefore != nil {
		t.Fatalf("last page = %s", body)
	}
	for _, q := range []string{"limit=0", "limit=101", "before=x1", "before=al0"} {
		if status, _ := e.do("GET", "/v1/alerts?"+q, tok, nil); status != 400 {
			t.Errorf("%s: %d", q, status)
		}
	}
}

func TestDevicePushAndTestNotification(t *testing.T) {
	e := newPhoneEnv(t)
	tok := e.pair("111111", "HP Fandi")
	if status, body := e.do("PUT", "/v1/device/push", tok, `{"v":1,"token":"fcm-abc"}`); status != 204 {
		t.Fatalf("push: %d %s", status, body)
	}
	list, _ := e.st.Devices(context.Background())
	if *list[0].PushToken != "fcm-abc" {
		t.Errorf("devices = %+v", list)
	}
	e.do("PUT", "/v1/device/push", tok, `{"v":1,"token":null}`)
	list, _ = e.st.Devices(context.Background())
	if list[0].PushToken != nil {
		t.Error("push token not cleared")
	}
	if status, _ := e.do("PUT", "/v1/device/push", tok, `{"v":1,"token":"a b"}`); status != 400 {
		t.Errorf("bad push token = %d", status)
	}
	if status, body := e.do("POST", "/v1/test-notification", tok, nil); status != 202 {
		t.Fatalf("test notification: %d %s", status, body)
	}
	if _, queued := e.snapshot(); len(queued) != 1 || !strings.Contains(queued[0], "HP Fandi") {
		t.Errorf("queued = %q", queued)
	}
	e.mu.Lock()
	e.noChannel = true
	e.mu.Unlock()
	if status, body := e.do("POST", "/v1/test-notification", tok, nil); status != 503 || !strings.Contains(string(body), "unavailable") {
		t.Errorf("no channel: %d %s", status, body)
	}
}

func TestHealthzReportsStuckWatcher(t *testing.T) {
	e := newPhoneEnv(t)
	if status, body := e.do("GET", "/healthz", "", nil); status != 200 || string(body) != "ok" {
		t.Errorf("healthy: %d %s", status, body)
	}
	e.mu.Lock()
	e.health = errors.New("aturan terakhir dinilai 5m0s lalu")
	e.mu.Unlock()
	if status, body := e.do("GET", "/healthz", "", nil); status != 503 || !strings.Contains(string(body), "5m0s") {
		t.Errorf("stuck: %d %s", status, body)
	}
}

func ptr(v int64) *int64 { return &v }
