// Package heartbeat posts the collector's summary to every configured
// watcher. Each watcher is sent to on its own goroutine with a timeout, so a
// slow or dead watcher never delays sampling or the other watchers.
package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
)

// Path is appended to the watcher base URL.
const Path = "/v1/heartbeat"

// Timeout bounds one request, connection included.
const Timeout = 10 * time.Second

type target struct {
	url   string
	token string

	mu        sync.Mutex
	inFlight  bool
	failing   bool
	lastOK    int64
	lastErrAt int64
	lastErr   string
}

// Sender posts heartbeats. The zero value is not usable; call New.
type Sender struct {
	targets []*target
	client  *http.Client
	log     *slog.Logger
	timeout time.Duration
	now     func() time.Time
	wg      sync.WaitGroup
}

// New returns a sender for the watchers. client may be nil.
func New(watchers []config.Watcher, client *http.Client, log *slog.Logger) *Sender {
	if client == nil {
		client = &http.Client{
			// Redirects could carry the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	s := &Sender{client: client, log: log, timeout: Timeout, now: time.Now}
	for _, w := range watchers {
		s.targets = append(s.targets, &target{url: w.URL + Path, token: w.Token})
	}
	return s
}

// Send posts hb to every watcher in the background. A watcher still busy
// with the previous heartbeat is skipped this round.
func (s *Sender) Send(ctx context.Context, hb contract.Heartbeat) {
	if len(s.targets) == 0 {
		return
	}
	body, err := json.Marshal(hb)
	if err != nil {
		s.log.Error("encode heartbeat", "err", err)
		return
	}
	for _, t := range s.targets {
		t.mu.Lock()
		busy := t.inFlight
		t.inFlight = true
		t.mu.Unlock()
		if busy {
			s.log.Warn("heartbeat skipped, previous one still running", "watcher", t.url)
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			err := s.post(ctx, t, body)
			t.mu.Lock()
			t.inFlight = false
			wasFailing := t.failing
			t.failing = err != nil
			if err != nil {
				t.lastErrAt, t.lastErr = s.now().Unix(), err.Error()
			} else {
				t.lastOK = s.now().Unix()
			}
			t.mu.Unlock()
			// Only changes are logged, so a dead watcher does not fill the
			// journal with one line a minute.
			switch {
			case err != nil && !wasFailing:
				s.log.Warn("heartbeat failed", "watcher", t.url, "err", err)
			case err == nil && wasFailing:
				s.log.Info("heartbeat delivered again", "watcher", t.url)
			}
		}()
	}
}

// Status is the delivery state of one watcher, written to StatusFile so
// doctor can report it without the token.
type Status struct {
	URL         string `json:"url"`
	LastOKAt    int64  `json:"lastOkAt,omitempty"`
	LastErrorAt int64  `json:"lastErrorAt,omitempty"`
	LastError   string `json:"lastError,omitempty"`
}

// StatusReport is the content of StatusFile.
type StatusReport struct {
	UpdatedAt int64    `json:"updatedAt"`
	Watchers  []Status `json:"watchers"`
}

// StatusFile is the name of the status file in the collector state folder.
const StatusFile = "watchers.json"

// Status returns the delivery state of every watcher.
func (s *Sender) Status() StatusReport {
	r := StatusReport{UpdatedAt: s.now().Unix(), Watchers: []Status{}}
	for _, t := range s.targets {
		t.mu.Lock()
		r.Watchers = append(r.Watchers, Status{
			URL:         strings.TrimSuffix(t.url, Path),
			LastOKAt:    t.lastOK,
			LastErrorAt: t.lastErrAt,
			LastError:   t.lastErr,
		})
		t.mu.Unlock()
	}
	return r
}

// WriteStatus writes the report atomically to path.
func WriteStatus(path string, r StatusReport) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// ReadStatus reads a report written by WriteStatus.
func ReadStatus(path string) (StatusReport, error) {
	var r StatusReport
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(b, &r)
	return r, err
}

// Wait blocks until every heartbeat in flight has finished.
func (s *Sender) Wait() { s.wg.Wait() }

func (s *Sender) post(ctx context.Context, t *target, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "aveska/"+buildinfo.Version)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}
