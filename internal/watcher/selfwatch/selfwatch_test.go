package selfwatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestHealth(t *testing.T) {
	now := time.Unix(1000, 0)
	pingErr := error(nil)
	h := &Health{StaleAfter: 90 * time.Second, Now: func() time.Time { return now }, Ping: func(context.Context) error { return pingErr }}
	if err := h.Err(); err == nil {
		t.Error("healthy before the first tick")
	}
	h.Beat()
	if err := h.Err(); err != nil {
		t.Errorf("after a tick: %v", err)
	}
	now = now.Add(91 * time.Second)
	if err := h.Err(); err == nil || !strings.Contains(err.Error(), "1m31s") {
		t.Errorf("stale: %v", err)
	}
	h.Beat()
	pingErr = errors.New("database is locked")
	if err := h.Err(); err == nil || strings.Contains(err.Error(), "locked") {
		t.Errorf("db down: %v", err)
	}
}

func TestPingerPingsOnlyWhileHealthy(t *testing.T) {
	var pings atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "aveska-watcher/") {
			t.Errorf("user agent %q", r.UserAgent())
		}
		pings.Add(1)
	}))
	defer srv.Close()
	var healthy atomic.Bool
	healthy.Store(true)
	p := &Pinger{URL: srv.URL + "/ping/secret-id", Every: 10 * time.Millisecond, Log: quiet, Health: func() error {
		if healthy.Load() {
			return nil
		}
		return errors.New("stuck")
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	p.Run(ctx)
	cancel()
	if pings.Load() < 3 {
		t.Errorf("healthy watcher pinged %d times", pings.Load())
	}
	healthy.Store(false)
	before := pings.Load()
	ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	p.Run(ctx)
	if pings.Load() != before {
		t.Error("unhealthy watcher still pinged")
	}
}

func TestPingErrorHidesURL(t *testing.T) {
	p := &Pinger{URL: "http://127.0.0.1:1/ping/secret-id"}
	err := p.ping(context.Background(), &http.Client{Timeout: time.Second})
	if err == nil || strings.Contains(err.Error(), "secret-id") {
		t.Errorf("err = %v", err)
	}
}
