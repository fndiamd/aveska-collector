package checker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestCheckSuccessAndHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(strings.Repeat("x", 1<<20))) // more than MaxBody
	}))
	defer srv.Close()
	r := NewClient().Check(context.Background(), srv.URL+"/up")
	if !r.OK || *r.HTTPStatus != 200 || r.LatencyMs == nil || r.Error != "" || r.SSLExpiresAt != nil {
		t.Errorf("result = %+v", r)
	}
	if got.Get("Cache-Control") != "no-cache" || !strings.HasPrefix(got.Get("User-Agent"), "aveska-watcher/") {
		t.Errorf("headers = %v", got)
	}
}

func TestCheckHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	r := NewClient().Check(context.Background(), srv.URL)
	if r.OK || r.Error != watchdb.CheckHTTP || *r.HTTPStatus != 502 {
		t.Errorf("result = %+v", r)
	}
}

func TestCheckRedirects(t *testing.T) {
	var hops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		switch r.URL.Path {
		case "/two":
			http.Redirect(w, r, "/one", http.StatusFound)
		case "/one":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			w.WriteHeader(204)
		default: // endless loop
			http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
		}
	}))
	defer srv.Close()
	c := NewClient()
	if r := c.Check(context.Background(), srv.URL+"/two"); !r.OK || *r.HTTPStatus != 204 {
		t.Errorf("two redirects: %+v", r)
	}
	hops.Store(0)
	r := c.Check(context.Background(), srv.URL+"/loop")
	// The first request and 3 redirects, then the last 302 is judged.
	if hops.Load() != 1+MaxRedirects || *r.HTTPStatus != 302 || !r.OK {
		t.Errorf("loop: %d requests, result %+v", hops.Load(), r)
	}
}

func TestCheckTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := NewClient()
	c.HTTP.Timeout = 200 * time.Millisecond
	r := c.Check(context.Background(), srv.URL)
	if r.OK || r.Error != watchdb.CheckTimeout || r.HTTPStatus != nil {
		t.Errorf("result = %+v", r)
	}
}

func TestCheckTLSAndCertificateExpiry(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	// The test certificate is not trusted by default: a TLS error.
	if r := NewClient().Check(context.Background(), srv.URL); r.OK || r.Error != watchdb.CheckTLS {
		t.Errorf("untrusted: %+v", r)
	}
	c := NewClient()
	tr := c.HTTP.Transport.(*http.Transport)
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	r := c.Check(context.Background(), srv.URL)
	want := srv.Certificate().NotAfter.Unix()
	if !r.OK || r.SSLExpiresAt == nil || *r.SSLExpiresAt != want {
		t.Errorf("trusted: %+v, want expiry %d", r, want)
	}
}

func TestCheckConnectionErrors(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if r := NewClient().Check(context.Background(), "http://"+addr); r.Error != watchdb.CheckConnect {
		t.Errorf("refused: %+v", r)
	}
	if got := classify(&net.DNSError{Err: "no such host", Name: "x.invalid", IsNotFound: true}); got != watchdb.CheckDNS {
		t.Errorf("dns = %s", got)
	}
	if got := classify(context.DeadlineExceeded); got != watchdb.CheckTimeout {
		t.Errorf("deadline = %s", got)
	}
}

func TestProberCachesAnswer(t *testing.T) {
	var dials atomic.Int32
	up := false
	p := &Prober{Addrs: []string{"a:1", "b:2"}, Cache: time.Hour, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		if up && addr == "b:2" {
			c1, c2 := net.Pipe()
			c2.Close()
			return c1, nil
		}
		return nil, errors.New("unreachable")
	}}
	if p.Online(context.Background()) || dials.Load() != 2 {
		t.Errorf("offline probe: dials %d", dials.Load())
	}
	up = true
	if p.Online(context.Background()) || dials.Load() != 2 {
		t.Error("answer was not cached")
	}
	p.Cache = time.Nanosecond
	time.Sleep(time.Millisecond)
	if !p.Online(context.Background()) {
		t.Error("second address not tried")
	}
	if !(&Prober{}).Online(context.Background()) {
		t.Error("prober without addresses must report online")
	}
}

type recorder struct {
	mu      sync.Mutex
	results map[string][]watchdb.CheckResult
}

func (r *recorder) report(_ context.Context, id string, res watchdb.CheckResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results[id] = append(r.results[id], res)
	return nil
}

func (r *recorder) count(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.results[id])
}

func TestSchedulerChecksEveryAppWithLimit(t *testing.T) {
	apps := []wconfig.App{
		{ID: "a1", URL: "https://one.example", HealthPath: "/up"},
		{ID: "a2", URL: "https://two.example"},
		{ID: "a3", URL: "https://three.example"},
	}
	var running, peak atomic.Int32
	var mu sync.Mutex
	urls := map[string]bool{}
	rec := &recorder{results: map[string][]watchdb.CheckResult{}}
	s := &Scheduler{
		Apps: func(context.Context) ([]wconfig.App, error) { return apps, nil },
		Check: func(ctx context.Context, url string) watchdb.CheckResult {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			mu.Lock()
			urls[url] = true
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			running.Add(-1)
			return watchdb.CheckResult{OK: true}
		},
		Report:   rec.report,
		Every:    50 * time.Millisecond,
		Jitter:   10 * time.Millisecond,
		Parallel: 2,
		Log:      quiet,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	for _, id := range []string{"a1", "a2", "a3"} {
		if n := rec.count(id); n < 4 {
			t.Errorf("%s checked %d times", id, n)
		}
	}
	if peak.Load() > 2 {
		t.Errorf("%d checks ran at once, limit 2", peak.Load())
	}
	if !urls["https://one.example/up"] {
		t.Errorf("urls = %v", urls)
	}
}

func TestSchedulerDropsFailuresWhileOffline(t *testing.T) {
	var online atomic.Bool
	rec := &recorder{results: map[string][]watchdb.CheckResult{}}
	s := &Scheduler{
		Apps: func(context.Context) ([]wconfig.App, error) {
			return []wconfig.App{{ID: "a1", URL: "https://x.example"}}, nil
		},
		Check: func(context.Context, string) watchdb.CheckResult {
			return watchdb.CheckResult{Error: watchdb.CheckTimeout}
		},
		Online: func(context.Context) bool { return online.Load() },
		Report: rec.report,
		Every:  20 * time.Millisecond,
		Log:    quiet,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	s.Run(ctx)
	cancel()
	if n := rec.count("a1"); n != 0 {
		t.Errorf("%d failures reported while offline", n)
	}
	online.Store(true)
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	if rec.count("a1") == 0 {
		t.Error("failures not reported once online")
	}
}

func TestSchedulerFollowsConfigChanges(t *testing.T) {
	var mu sync.Mutex
	apps := []wconfig.App{{ID: "a1", URL: "https://x.example"}}
	rec := &recorder{results: map[string][]watchdb.CheckResult{}}
	s := &Scheduler{
		Apps: func(context.Context) ([]wconfig.App, error) {
			mu.Lock()
			defer mu.Unlock()
			return append([]wconfig.App(nil), apps...), nil
		},
		Check:  func(context.Context, string) watchdb.CheckResult { return watchdb.CheckResult{OK: true} },
		Report: rec.report,
		Every:  20 * time.Millisecond,
		Log:    quiet,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	apps = []wconfig.App{{ID: "a2", URL: "https://y.example"}}
	mu.Unlock()
	s.Wake()
	time.Sleep(50 * time.Millisecond)
	before := rec.count("a1")
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	if rec.count("a1") != before {
		t.Error("removed app is still checked")
	}
	if rec.count("a2") == 0 {
		t.Error("new app not checked after Wake")
	}
}
