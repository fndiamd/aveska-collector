package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type recorder struct {
	mu     sync.Mutex
	bodies [][]byte
	auth   []string
}

func (r *recorder) handler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies = append(r.bodies, b)
		r.auth = append(r.auth, req.Header.Get("Authorization"))
		r.mu.Unlock()
		if req.URL.Path != Path || req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
	}
}

func (r *recorder) get(i int) (body []byte, auth string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[i], r.auth[i]
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

func sampleHeartbeat(t *testing.T) contract.Heartbeat {
	var snap contract.Snapshot
	if err := json.Unmarshal(contracttest.Load(t, "snapshot.json"), &snap); err != nil {
		t.Fatal(err)
	}
	return contract.HeartbeatFrom(snap)
}

func TestHeartbeatMatchesContract(t *testing.T) {
	b, err := json.Marshal(sampleHeartbeat(t))
	if err != nil {
		t.Fatal(err)
	}
	contracttest.AssertShape(t, b, "heartbeat.json")
}

func TestHeartbeatPackagesHaveNoNames(t *testing.T) {
	b, _ := json.Marshal(sampleHeartbeat(t).Packages)
	if want := `{"checkedAt":1798105800,"upgradable":12,"security":3,"rebootRequired":true}`; string(b) != want {
		t.Errorf("packages = %s, want %s", b, want)
	}
	if b, _ := json.Marshal(contract.HeartbeatFrom(contract.Snapshot{V: 1})); !bytes.Contains(b, []byte(`"packages":null`)) {
		t.Errorf("unknown packages must be null, got %s", b)
	}
}

func TestHeartbeatFromEmptySnapshot(t *testing.T) {
	b, _ := json.Marshal(contract.HeartbeatFrom(contract.Snapshot{V: 1}))
	if !bytes.Contains(b, []byte(`"services":[]`)) || !bytes.Contains(b, []byte(`"apps":[]`)) {
		t.Errorf("lists must be empty arrays, got %s", b)
	}
}

func TestSendToTwoWatchers(t *testing.T) {
	var a, b recorder
	sa := httptest.NewServer(a.handler(http.StatusNoContent))
	defer sa.Close()
	sb := httptest.NewServer(b.handler(http.StatusNoContent))
	defer sb.Close()
	s := New([]config.Watcher{
		{URL: sa.URL, Token: "vps_token_for_watcher_a"},
		{URL: sb.URL, Token: "vps_token_for_watcher_b"},
	}, nil, quiet)
	s.Send(context.Background(), sampleHeartbeat(t))
	s.Wait()
	if a.count() != 1 || b.count() != 1 {
		t.Fatalf("deliveries a=%d b=%d", a.count(), b.count())
	}
	bodyA, authA := a.get(0)
	_, authB := b.get(0)
	if authA != "Bearer vps_token_for_watcher_a" || authB != "Bearer vps_token_for_watcher_b" {
		t.Errorf("auth a=%q b=%q", authA, authB)
	}
	contracttest.AssertShape(t, bodyA, "heartbeat.json")
}

func TestHangingWatcherDoesNotBlockOthers(t *testing.T) {
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer hang.Close()
	defer close(release)
	var ok recorder
	so := httptest.NewServer(ok.handler(http.StatusNoContent))
	defer so.Close()

	var logs bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	s := New([]config.Watcher{{URL: hang.URL, Token: "vps_token_hanging_one"}, {URL: so.URL, Token: "vps_token_working_one"}}, nil, log)
	s.timeout = 200 * time.Millisecond

	start := time.Now()
	s.Send(context.Background(), sampleHeartbeat(t))
	if time.Since(start) > 100*time.Millisecond {
		t.Error("Send must not wait for watchers")
	}
	// A second send while the first is still hanging skips only that watcher.
	deadline := time.Now().Add(2 * time.Second)
	for ok.count() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s.Send(context.Background(), sampleHeartbeat(t))
	s.Wait()
	if ok.count() != 2 {
		t.Errorf("working watcher got %d heartbeats, want 2", ok.count())
	}
	logMu.Lock()
	out := logs.String()
	logMu.Unlock()
	if !strings.Contains(out, "heartbeat failed") || !strings.Contains(out, "skipped") {
		t.Errorf("logs = %s", out)
	}
	if strings.Contains(out, "vps_token") {
		t.Error("token must never be logged")
	}
}

func TestFailuresLoggedOnlyOnChange(t *testing.T) {
	status := http.StatusServiceUnavailable
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	s := New([]config.Watcher{{URL: srv.URL, Token: "vps_token_flaky_watcher"}}, nil, log)
	for range 3 {
		s.Send(context.Background(), sampleHeartbeat(t))
		s.Wait()
	}
	mu.Lock()
	status = http.StatusNoContent
	mu.Unlock()
	s.Send(context.Background(), sampleHeartbeat(t))
	s.Wait()
	logMu.Lock()
	out := logs.String()
	logMu.Unlock()
	if n := strings.Count(out, "heartbeat failed"); n != 1 {
		t.Errorf("failure logged %d times, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "HTTP 503") || !strings.Contains(out, "delivered again") {
		t.Errorf("logs = %s", out)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var other recorder
	so := httptest.NewServer(other.handler(http.StatusNoContent))
	defer so.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, so.URL+Path, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	s := New([]config.Watcher{{URL: redir.URL, Token: "vps_token_must_stay_home"}}, nil, quiet)
	s.Send(context.Background(), sampleHeartbeat(t))
	s.Wait()
	if other.count() != 0 {
		t.Error("token was sent to the redirect target")
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestStatusFile(t *testing.T) {
	var ok recorder
	so := httptest.NewServer(ok.handler(http.StatusNoContent))
	defer so.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"v":1,"error":{"code":"unauthorized"}}`, http.StatusUnauthorized)
	}))
	defer bad.Close()
	s := New([]config.Watcher{{URL: so.URL, Token: "vps_token_good_watcher"}, {URL: bad.URL, Token: "vps_token_wrong_watcher"}}, nil, quiet)
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	s.Send(context.Background(), sampleHeartbeat(t))
	s.Wait()

	p := t.TempDir() + "/" + StatusFile
	if err := WriteStatus(p, s.Status()); err != nil {
		t.Fatal(err)
	}
	r, err := ReadStatus(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Watchers) != 2 || r.UpdatedAt != 1_800_000_000 {
		t.Fatalf("report = %+v", r)
	}
	if w := r.Watchers[0]; w.URL != so.URL || w.LastOKAt != 1_800_000_000 || w.LastError != "" {
		t.Errorf("good = %+v", w)
	}
	if w := r.Watchers[1]; w.URL != bad.URL || w.LastOKAt != 0 || !strings.Contains(w.LastError, "HTTP 401") {
		t.Errorf("bad = %+v", w)
	}
	b, _ := os.ReadFile(p)
	if bytes.Contains(b, []byte("vps_token")) {
		t.Error("status file must not hold tokens")
	}
}
