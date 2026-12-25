// Package events delivers queued log events (logins, OOM kills, new
// application errors) to every watcher through POST /v1/events. Each
// watcher has its own cursor in SQLite, so events go out in order, survive
// restarts, and a dead watcher does not hold back the others.
package events

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Path is appended to the watcher base URL.
const Path = "/v1/events"

// Delivery limits from docs/02-kontrak-data.md.
const (
	BatchSize    = 100
	Timeout      = 10 * time.Second
	FirstBackoff = 30 * time.Second
	MaxBackoff   = 30 * time.Minute
	// maxBatches bounds one Flush per watcher.
	maxBatches = 10
)

// Store is the part of the database the sender uses.
type Store interface {
	EventCursor(ctx context.Context, url string) (store.EventCursor, error)
	SetEventCursor(ctx context.Context, url string, c store.EventCursor) error
	EventsAfter(ctx context.Context, seq int64, limit int) ([]json.RawMessage, int64, error)
}

// Sender posts queued events. Flush is not safe for concurrent use.
type Sender struct {
	watchers []config.Watcher
	client   *http.Client
	log      *slog.Logger
	now      func() time.Time
	failing  map[string]bool
}

// New returns a sender. client may be nil.
func New(watchers []config.Watcher, client *http.Client, log *slog.Logger) *Sender {
	if client == nil {
		client = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Sender{watchers: watchers, client: client, log: log, now: time.Now, failing: map[string]bool{}}
}

// URLs returns the watcher addresses, for pruning stale cursors.
func (s *Sender) URLs() []string {
	out := make([]string, len(s.watchers))
	for i, w := range s.watchers {
		out[i] = w.URL
	}
	return out
}

// Backoff is the wait after attempts failed deliveries in a row.
func Backoff(attempts int) time.Duration {
	d := FirstBackoff
	for i := 1; i < attempts && d < MaxBackoff; i++ {
		d *= 2
	}
	return min(d, MaxBackoff)
}

// Flush sends every due watcher the events after its cursor.
func (s *Sender) Flush(ctx context.Context, st Store) {
	for _, w := range s.watchers {
		if err := s.flushOne(ctx, st, w); err != nil {
			s.log.Error("event queue", "watcher", w.URL, "err", err)
		}
	}
}

func (s *Sender) flushOne(ctx context.Context, st Store, w config.Watcher) error {
	c, err := st.EventCursor(ctx, w.URL)
	if err != nil {
		return err
	}
	if c.NextAt > s.now().Unix() {
		return nil
	}
	for range maxBatches {
		batch, last, err := st.EventsAfter(ctx, c.Seq, BatchSize)
		if err != nil || len(batch) == 0 {
			return err
		}
		status, err := s.post(ctx, w, batch)
		switch {
		case err == nil && status == http.StatusNoContent:
			if s.failing[w.URL] {
				s.log.Info("events delivered again", "watcher", w.URL)
			}
			s.failing[w.URL] = false
			c = store.EventCursor{Seq: last}
		case err == nil && (status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge):
			// The watcher will never take this batch; retrying would block
			// every later event.
			s.log.Warn("events rejected, skipped", "watcher", w.URL, "status", status, "count", len(batch))
			c = store.EventCursor{Seq: last}
		default:
			if err == nil {
				err = fmt.Errorf("HTTP %d", status)
			}
			if !s.failing[w.URL] {
				s.log.Warn("events not delivered", "watcher", w.URL, "err", err)
			}
			s.failing[w.URL] = true
			c.Attempts++
			c.NextAt = s.now().Add(Backoff(c.Attempts)).Unix()
			return st.SetEventCursor(ctx, w.URL, c)
		}
		if err := st.SetEventCursor(ctx, w.URL, c); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sender) post(ctx context.Context, w config.Watcher, batch []json.RawMessage) (int, error) {
	body, err := json.Marshal(struct {
		V      int               `json:"v"`
		Events []json.RawMessage `json:"events"`
	}{buildinfo.ContractVersion, batch})
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL+Path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+w.Token)
	req.Header.Set("User-Agent", "aveska/"+buildinfo.Version)
	resp, err := s.client.Do(req)
	if err != nil {
		// The URL in a transport error is safe; the token is in a header.
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewID returns a unique event id: the time in milliseconds, so ids sort by
// creation, followed by 10 random bytes.
func NewID(now time.Time) string {
	var b [16]byte
	ms := uint64(now.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	rand.Read(b[6:])
	return strings.ToUpper(idEncoding.EncodeToString(b[:]))
}
