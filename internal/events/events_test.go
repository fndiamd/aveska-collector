package events

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/store"
)

type fakeWatcher struct {
	mu     sync.Mutex
	status int
	got    []contract.Event
	auth   []string
}

func (f *fakeWatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	if f.status != 0 && f.status != 204 {
		w.WriteHeader(f.status)
		return
	}
	var body contract.Events
	b, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(b, &body); err != nil || body.V != 1 || r.URL.Path != Path {
		w.WriteHeader(400)
		return
	}
	f.got = append(f.got, body.Events...)
	w.WriteHeader(204)
}

func setup(t *testing.T) (*store.Store, *fakeWatcher, *Sender, *time.Time) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fw := &fakeWatcher{}
	srv := httptest.NewServer(fw)
	t.Cleanup(srv.Close)
	s := New([]config.Watcher{{URL: srv.URL, Token: "vps_token_1234567890"}}, nil, slog.New(slog.DiscardHandler))
	now := time.Unix(1798109400, 0)
	s.now = func() time.Time { return now }
	return st, fw, s, &now
}

func add(t *testing.T, st *store.Store, ids ...int) {
	t.Helper()
	var evs []contract.Event
	for _, i := range ids {
		evs = append(evs, contract.Event{ID: fmt.Sprintf("e%03d", i), Type: contract.EventOOMKill, At: int64(i), Data: map[string]any{"process": "php", "pid": i}})
	}
	if err := st.AddEvents(context.Background(), evs); err != nil {
		t.Fatal(err)
	}
}

func TestDeliversInOrderInBatches(t *testing.T) {
	ctx := context.Background()
	st, fw, s, _ := setup(t)
	s.Flush(ctx, st) // registers the watcher's cursor
	var ids []int
	for i := 1; i <= 250; i++ {
		ids = append(ids, i)
	}
	add(t, st, ids...)
	s.Flush(ctx, st)
	if len(fw.got) != 250 || fw.got[0].ID != "e001" || fw.got[249].ID != "e250" {
		t.Fatalf("got %d events", len(fw.got))
	}
	if len(fw.auth) != 3 || fw.auth[0] != "Bearer vps_token_1234567890" {
		t.Errorf("requests %v", fw.auth)
	}
	s.Flush(ctx, st)
	if len(fw.got) != 250 {
		t.Error("events sent twice")
	}
}

func TestBodyMatchesContract(t *testing.T) {
	ctx := context.Background()
	st, fw, s, _ := setup(t)
	s.Flush(ctx, st)
	st.AddEvents(ctx, []contract.Event{{ID: "x1", Type: contract.EventSSHLogin, At: 5, Data: map[string]any{"user": "deploy", "ip": "192.0.2.1", "newIp": true}}})
	s.Flush(ctx, st)
	b, _ := json.Marshal(contract.Events{V: 1, Events: fw.got})
	contracttest.AssertShape(t, b, "events.json")
}

func TestFailureBacksOffAndRetries(t *testing.T) {
	ctx := context.Background()
	st, fw, s, now := setup(t)
	s.Flush(ctx, st)
	add(t, st, 1)
	fw.status = 503
	s.Flush(ctx, st)
	c, _ := st.EventCursor(ctx, s.watchers[0].URL)
	if c.Attempts != 1 || c.NextAt != now.Add(30*time.Second).Unix() {
		t.Fatalf("cursor %+v", c)
	}
	fw.status = 204
	s.Flush(ctx, st) // not due yet
	if len(fw.got) != 0 {
		t.Fatal("retried before the backoff")
	}
	*now = now.Add(31 * time.Second)
	s.Flush(ctx, st)
	if len(fw.got) != 1 {
		t.Fatal("not retried after the backoff")
	}
	if c, _ := st.EventCursor(ctx, s.watchers[0].URL); c.Attempts != 0 {
		t.Errorf("attempts not reset: %+v", c)
	}
}

func TestRejectedBatchIsSkipped(t *testing.T) {
	ctx := context.Background()
	st, fw, s, _ := setup(t)
	s.Flush(ctx, st)
	add(t, st, 1)
	fw.status = 400
	s.Flush(ctx, st)
	fw.status = 204
	add(t, st, 2)
	s.Flush(ctx, st)
	if len(fw.got) != 1 || fw.got[0].ID != "e002" {
		t.Fatalf("got %+v", fw.got)
	}
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %v", i+1, got)
		}
	}
	if Backoff(50) != MaxBackoff {
		t.Error("backoff not capped")
	}
}

func TestNewID(t *testing.T) {
	now := time.Unix(1798109400, 0)
	a, b := NewID(now), NewID(now.Add(time.Millisecond))
	if a == b || a >= b {
		t.Errorf("ids not unique or not sorted: %s %s", a, b)
	}
	if !regexp.MustCompile(`^[A-Z2-7]{26}$`).MatchString(a) {
		t.Errorf("id %q", a)
	}
}
