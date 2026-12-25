package api

import (
	"bytes"
	"context"
	"fmt"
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

func eventsEnv(t *testing.T) (string, map[string]string, func() []string) {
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
		st.SetServerToken(ctx, id, "", token.Hash(tok), 1)
		toks[id] = tok
	}
	var mu sync.Mutex
	var seen []string
	h := New(Deps{Store: st, OnEvent: func(_ context.Context, server string, ev contract.Event) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, server+":"+ev.ID+":"+ev.Type)
		return nil
	}, Now: func() time.Time { return time.Unix(1798109430, 0) }, Log: quiet})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL, toks, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func postEvents(t *testing.T, url, tok, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/events", bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestEventsAreJudgedOncePerServer(t *testing.T) {
	url, toks, seen := eventsEnv(t)
	body := string(contracttest.Load(t, "events.json"))
	if s := postEvents(t, url, toks["s1"], body); s != 204 {
		t.Fatalf("status %d", s)
	}
	if s := postEvents(t, url, toks["s1"], body); s != 204 {
		t.Fatalf("repeat status %d", s)
	}
	if got := seen(); len(got) != 4 || got[0] != "s1:01JFX2ABCDEF:ssh_login" {
		t.Fatalf("judged %v", got)
	}
	// The same id from another server is another event.
	postEvents(t, url, toks["s2"], body)
	if got := seen(); len(got) != 8 || !strings.HasPrefix(got[4], "s2:") {
		t.Fatalf("judged %v", got)
	}
}

func TestEventsValidation(t *testing.T) {
	url, toks, seen := eventsEnv(t)
	bad := []string{
		`{"v":2,"events":[]}`,
		`not json`,
		`{"v":1,"events":[{"id":"has space","type":"oom_kill","at":1,"data":{}}]}`,
		`{"v":1,"events":[{"id":"a","type":"","at":1,"data":{}}]}`,
		`{"v":1,"events":[{"id":"a","type":"oom_kill","at":0,"data":{}}]}`,
		`{"v":1,"events":[{"id":"a","type":"oom_kill","at":1}]}`,
	}
	for _, b := range bad {
		if s := postEvents(t, url, toks["s1"], b); s != 400 {
			t.Errorf("%s: status %d", b, s)
		}
	}
	var many []string
	for i := 0; i <= MaxEvents; i++ {
		many = append(many, fmt.Sprintf(`{"id":"e%d","type":"x","at":1,"data":{}}`, i))
	}
	if s := postEvents(t, url, toks["s1"], `{"v":1,"events":[`+strings.Join(many, ",")+`]}`); s != 400 {
		t.Errorf("101 events: status %d", s)
	}
	if len(seen()) != 0 {
		t.Errorf("invalid batches judged: %v", seen())
	}
	if s := postEvents(t, url, toks["s1"], `{"v":1,"events":[{"id":"a","type":"from_the_future","at":1,"data":{"k":[1]}}]}`); s != 204 {
		t.Errorf("unknown type: status %d", s)
	}
}
