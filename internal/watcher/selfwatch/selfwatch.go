// Package selfwatch lets something outside the watcher notice when the
// watcher stops working. Health tracks whether the rule loop still runs;
// Pinger calls a heartbeat URL, such as a Healthchecks.io check, only while
// the watcher is healthy, so the outside service alerts when pings stop.
package selfwatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
)

// Health remembers when the rule loop last finished a tick.
type Health struct {
	// StaleAfter is how old the last good tick may be.
	StaleAfter time.Duration
	Now        func() time.Time
	// Ping checks the database. Optional.
	Ping func(ctx context.Context) error

	last atomic.Int64
}

// Beat records a finished tick.
func (h *Health) Beat() { h.last.Store(h.now().Unix()) }

func (h *Health) now() time.Time {
	if h.Now == nil {
		return time.Now()
	}
	return h.Now()
}

// Err reports why the watcher is unhealthy, nil when it is fine.
func (h *Health) Err() error {
	last := h.last.Load()
	if last == 0 {
		return errors.New("aturan belum pernah dinilai")
	}
	if age := h.now().Sub(time.Unix(last, 0)); age > h.StaleAfter {
		return fmt.Errorf("aturan terakhir dinilai %s lalu", age.Truncate(time.Second))
	}
	if h.Ping != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := h.Ping(ctx); err != nil {
			return errors.New("database tidak menjawab")
		}
	}
	return nil
}

// Pinger requests URL every Every while Health reports no error.
type Pinger struct {
	URL    string
	Every  time.Duration
	Health func() error
	Client *http.Client
	Log    *slog.Logger
}

// Run pings until ctx ends. It logs only when the result changes.
func (p *Pinger) Run(ctx context.Context) {
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	every := p.Every
	if every == 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var lastErr string
	for {
		var msg string
		if err := p.Health(); err != nil {
			msg = "not pinging, watcher is unhealthy: " + err.Error()
		} else if err := p.ping(ctx, client); err != nil {
			msg = "ping failed: " + err.Error()
		}
		if msg != lastErr && ctx.Err() == nil {
			if msg == "" {
				p.Log.Info("health ping ok")
			} else {
				p.Log.Warn(msg)
			}
			lastErr = msg
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (p *Pinger) ping(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "aveska-watcher/"+buildinfo.Version)
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err // drop the URL, which may hold a secret id
		}
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
