package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type judged struct {
	server  string
	applied bool
}

type calls struct {
	mu   sync.Mutex
	list []judged
}

func (c *calls) get() []judged {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]judged(nil), c.list...)
}

func setup(t *testing.T) (*httptest.Server, *watchdb.Store, map[string]string, *calls) {
	t.Helper()
	ctx := context.Background()
	st, err := watchdb.Open(ctx, filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	toks := map[string]string{}
	for _, id := range []string{"s1", "s2"} {
		tok := token.New(token.PrefixVPS)
		if _, err := st.SetServerToken(ctx, id, "", token.Hash(tok), 1); err != nil {
			t.Fatal(err)
		}
		toks[id] = tok
	}
	c := &calls{}
	now := time.Unix(1798109430, 0)
	h := New(Deps{Store: st, OnHeartbeat: func(_ context.Context, id string, _ *contract.Heartbeat, applied bool) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.list = append(c.list, judged{id, applied})
		return nil
	}, Now: func() time.Time { return now }, Log: quiet})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, st, toks, c
}

func post(t *testing.T, url, tok string, body []byte) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/heartbeat", bytes.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHeartbeatStoredForTokenOwner(t *testing.T) {
	srv, st, toks, calls := setup(t)
	body := contracttest.Load(t, "heartbeat.json")
	if code, msg := post(t, srv.URL, toks["s2"], body); code != http.StatusNoContent {
		t.Fatalf("code = %d %s", code, msg)
	}
	s2, _ := st.ServerByID(context.Background(), "s2")
	if s2.LastHeartbeatAt == nil || *s2.LastHeartbeatAt != 1798109430 || s2.SampledAt != 1798109400 || *s2.Disk != 91 || s2.Collector != "0.1.0" {
		t.Errorf("s2 = %+v", s2)
	}
	s1, _ := st.ServerByID(context.Background(), "s1")
	if s1.LastHeartbeatAt != nil {
		t.Error("token of s2 changed s1")
	}
	if len(calls.get()) != 1 || calls.get()[0] != (judged{"s2", true}) {
		t.Errorf("calls = %+v", calls.get())
	}
	// The same heartbeat again is accepted but not applied.
	post(t, srv.URL, toks["s2"], body)
	if calls.get()[1] != (judged{"s2", false}) {
		t.Errorf("calls = %+v", calls.get())
	}
}

func TestHeartbeatRejectsBadTokens(t *testing.T) {
	srv, st, toks, calls := setup(t)
	body := contracttest.Load(t, "heartbeat.json")
	for _, tok := range []string{"", "vps_unknown_token_value_xxxxxxxxxxxxxxxxxxx", toks["s1"] + "x"} {
		code, msg := post(t, srv.URL, tok, body)
		if code != http.StatusUnauthorized || !strings.Contains(msg, `"code":"unauthorized"`) {
			t.Errorf("token %q: %d %s", tok, code, msg)
		}
	}
	// A replaced token stops working at once.
	if _, err := st.SetServerToken(context.Background(), "s1", "", token.Hash("vps_new_token_for_s1_xxxxxxxx"), 2); err != nil {
		t.Fatal(err)
	}
	if code, _ := post(t, srv.URL, toks["s1"], body); code != http.StatusUnauthorized {
		t.Errorf("old token code = %d", code)
	}
	if code, _ := post(t, srv.URL, "vps_new_token_for_s1_xxxxxxxx", body); code != http.StatusNoContent {
		t.Errorf("new token code = %d", code)
	}
	if len(calls.get()) != 1 {
		t.Errorf("calls = %+v", calls.get())
	}
}

func TestHeartbeatRejectsBadBodies(t *testing.T) {
	srv, _, toks, calls := setup(t)
	for name, body := range map[string]string{
		"not json":         `{"v":1,`,
		"version 2":        `{"v":2,"collector":"x","sampledAt":1798109400,"resources":{}}`,
		"no time":          `{"v":1,"collector":"x","resources":{}}`,
		"bad percent":      `{"v":1,"collector":"x","sampledAt":1798109400,"resources":{"ram":250}}`,
		"negative updates": `{"v":1,"collector":"x","sampledAt":1798109400,"resources":{},"packages":{"checkedAt":1,"upgradable":0,"security":-1}}`,
		"huge updates":     `{"v":1,"collector":"x","sampledAt":1798109400,"resources":{},"packages":{"checkedAt":1,"upgradable":100001,"security":0}}`,
		"no check time":    `{"v":1,"collector":"x","sampledAt":1798109400,"resources":{},"packages":{"upgradable":1,"security":0}}`,
		"wrong type":       `{"v":1,"collector":"x","sampledAt":"now","resources":{}}`,
	} {
		code, msg := post(t, srv.URL, toks["s1"], []byte(body))
		if code != http.StatusBadRequest || !strings.Contains(msg, `"invalid_argument"`) {
			t.Errorf("%s: %d %s", name, code, msg)
		}
	}
	big := bytes.Repeat([]byte(" "), MaxBody+1)
	if code, msg := post(t, srv.URL, toks["s1"], big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("big: %d %s", code, msg)
	}
	if len(calls.get()) != 0 {
		t.Errorf("calls = %+v", calls.get())
	}
}

func TestHealthzAndUnknownPaths(t *testing.T) {
	srv, _, _, _ := setup(t)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "ok" {
		t.Errorf("healthz = %d %q", resp.StatusCode, b)
	}
	resp, _ = http.Get(srv.URL + "/v1/heartbeat")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET heartbeat = %d", resp.StatusCode)
	}
	resp, _ = http.Get(srv.URL + "/v1/nope")
	var e struct {
		V     int `json:"v"`
		Error struct{ Code string }
	}
	json.NewDecoder(resp.Body).Decode(&e)
	resp.Body.Close()
	if resp.StatusCode != 404 || e.V != 1 || e.Error.Code != "not_found" {
		t.Errorf("unknown = %d %+v", resp.StatusCode, e)
	}
}
