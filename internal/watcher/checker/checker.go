// Package checker requests the URL of every app in the configuration about
// once a minute and reports each result. It follows docs/04-watcher.md:
// 10 second timeout, at most 3 redirects, a bounded body, no caching, and an
// error kind for every failure.
package checker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// Limits from docs/04-watcher.md.
const (
	Timeout      = 10 * time.Second
	MaxRedirects = 3
	MaxBody      = 64 << 10
)

// Client checks one URL at a time.
type Client struct {
	HTTP *http.Client
	Now  func() time.Time
}

// NewClient returns a client that opens a fresh connection for every check,
// so DNS, TCP, and TLS are measured each time.
func NewClient() *Client {
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: Timeout}).DialContext,
		TLSHandshakeTimeout:    Timeout,
		ResponseHeaderTimeout:  Timeout,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      true,
	}
	return &Client{HTTP: &http.Client{Transport: tr, Timeout: Timeout, CheckRedirect: checkRedirect}, Now: time.Now}
}

// checkRedirect follows up to MaxRedirects; after that the last response is
// judged as it is, so a 3xx still counts as up.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > MaxRedirects {
		return http.ErrUseLastResponse
	}
	return nil
}

// Check requests url and describes the result. Status 200-399 is success.
// The certificate expiry is the one of the first TLS handshake, that is of
// the configured host.
func (c *Client) Check(ctx context.Context, url string) watchdb.CheckResult {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	res := watchdb.CheckResult{At: now().Unix()}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var certOnce sync.Once
	trace := &httptrace.ClientTrace{
		TLSHandshakeDone: func(st tls.ConnectionState, err error) {
			if err != nil || len(st.PeerCertificates) == 0 {
				return
			}
			certOnce.Do(func() {
				exp := st.PeerCertificates[0].NotAfter.Unix()
				res.SSLExpiresAt = &exp
			})
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, url, nil)
	if err != nil {
		res.Error = watchdb.CheckConnect
		return res
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Pragma", "no-cache")
	req.Header.Set("User-Agent", "aveska-watcher/"+buildinfo.Version+" (uptime check)")
	start := time.Now()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		res.Error = classify(err)
		return res
	}
	ms := int(time.Since(start).Milliseconds())
	io.Copy(io.Discard, io.LimitReader(resp.Body, MaxBody))
	resp.Body.Close()
	code := resp.StatusCode
	res.HTTPStatus = &code
	res.LatencyMs = &ms
	res.OK = code >= 200 && code < 400
	if !res.OK {
		res.Error = watchdb.CheckHTTP
	}
	return res
}

// classify maps a transport error to an error kind.
func classify(err error) string {
	var dnsErr *net.DNSError
	var certInvalid x509.CertificateInvalidError
	var unknownAuth x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var recordErr tls.RecordHeaderError
	var alert tls.AlertError
	var verifyErr *tls.CertificateVerificationError
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return watchdb.CheckTimeout
	case errors.As(err, &dnsErr):
		return watchdb.CheckDNS
	case errors.As(err, &verifyErr), errors.As(err, &certInvalid), errors.As(err, &unknownAuth),
		errors.As(err, &hostname), errors.As(err, &recordErr), errors.As(err, &alert):
		return watchdb.CheckTLS
	case errors.As(err, &netErr) && netErr.Timeout():
		return watchdb.CheckTimeout
	case strings.Contains(err.Error(), "tls:"):
		return watchdb.CheckTLS
	}
	return watchdb.CheckConnect
}

// Prober tells whether the watcher itself can reach the internet, by
// opening a TCP connection to any of Addrs. The answer is cached, so many
// failing checks cost one probe.
type Prober struct {
	Addrs []string
	Cache time.Duration
	Dial  func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	at     time.Time
	online bool
}

// DefaultProbeAddrs are well-known anycast resolvers reachable on 443.
var DefaultProbeAddrs = []string{"1.1.1.1:443", "8.8.8.8:443"}

// Online reports whether one of the addresses accepts a connection. With no
// addresses it always reports true.
func (p *Prober) Online(ctx context.Context) bool {
	if len(p.Addrs) == 0 {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cache := p.Cache
	if cache == 0 {
		cache = 30 * time.Second
	}
	if !p.at.IsZero() && time.Since(p.at) < cache {
		return p.online
	}
	dial := p.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	p.online = false
	for _, a := range p.Addrs {
		dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := dial(dctx, "tcp", a)
		cancel()
		if err == nil {
			conn.Close()
			p.online = true
			break
		}
	}
	p.at = time.Now()
	return p.online
}

// Scheduler checks every app about once per Every with random jitter and
// at most Parallel checks at a time.
type Scheduler struct {
	// Apps returns the apps of the current configuration.
	Apps func(ctx context.Context) ([]wconfig.App, error)
	// Check requests one URL.
	Check func(ctx context.Context, url string) watchdb.CheckResult
	// Online, when set, is asked before a failure is reported. A failure
	// while the watcher itself is offline is dropped.
	Online func(ctx context.Context) bool
	// Report receives every result that counts.
	Report func(ctx context.Context, appID string, r watchdb.CheckResult) error

	Every    time.Duration
	Jitter   time.Duration
	Parallel int
	Log      *slog.Logger

	wake chan struct{}
	once sync.Once
}

func (s *Scheduler) init() {
	s.once.Do(func() {
		s.wake = make(chan struct{}, 1)
		if s.Every == 0 {
			s.Every = time.Minute
		}
		if s.Jitter == 0 {
			s.Jitter = s.Every / 6
		}
		if s.Parallel == 0 {
			s.Parallel = 8
		}
	})
}

// Wake makes Run read the configuration again now, for example after the
// phone saved a new one. It never blocks.
func (s *Scheduler) Wake() {
	s.init()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) jitter() time.Duration {
	if s.Jitter <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(s.Jitter)))
}

// Run checks apps until ctx ends.
func (s *Scheduler) Run(ctx context.Context) {
	s.init()
	type entry struct {
		url     string
		next    time.Time
		running bool
	}
	var mu sync.Mutex
	entries := map[string]*entry{}
	sem := make(chan struct{}, s.Parallel)
	var wg sync.WaitGroup
	defer wg.Wait()

	refreshEvery := 10 * s.Every
	if refreshEvery > 30*time.Second {
		refreshEvery = 30 * time.Second
	}
	lastRefresh := time.Time{}
	tickEvery := s.Every / 60
	if tickEvery < 10*time.Millisecond {
		tickEvery = 10 * time.Millisecond
	}
	if tickEvery > time.Second {
		tickEvery = time.Second
	}
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	offline := false
	for {
		now := time.Now()
		if now.Sub(lastRefresh) >= refreshEvery {
			apps, err := s.Apps(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.Log.Error("read apps to check", "err", err)
				}
			} else {
				lastRefresh = now
				mu.Lock()
				seen := map[string]bool{}
				for _, a := range apps {
					seen[a.ID] = true
					u := a.CheckURL()
					if e, ok := entries[a.ID]; ok {
						if e.url != u {
							e.url, e.next = u, now.Add(s.jitter())
						}
						continue
					}
					entries[a.ID] = &entry{url: u, next: now.Add(s.jitter())}
				}
				for id := range entries {
					if !seen[id] {
						delete(entries, id)
					}
				}
				mu.Unlock()
			}
		}
		mu.Lock()
		for id, e := range entries {
			if e.running || now.Before(e.next) {
				continue
			}
			select {
			case sem <- struct{}{}:
			default:
				continue // all slots busy: try on the next tick
			}
			e.running = true
			e.next = now.Add(s.Every - s.Jitter/2 + s.jitter())
			wg.Add(1)
			go func(id, url string) {
				defer wg.Done()
				defer func() { <-sem }()
				r := s.Check(ctx, url)
				mu.Lock()
				if cur, ok := entries[id]; ok {
					cur.running = false
				}
				mu.Unlock()
				if ctx.Err() != nil {
					return
				}
				if !r.OK && s.Online != nil && !s.Online(ctx) {
					mu.Lock()
					if !offline {
						offline = true
						s.Log.Warn("watcher has no internet connection; failed checks are not counted")
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				if offline {
					offline = false
					s.Log.Info("watcher is online again")
				}
				mu.Unlock()
				if err := s.Report(ctx, id, r); err != nil && ctx.Err() == nil {
					s.Log.Error("record check", "app", id, "err", err)
				}
			}(id, e.url)
		}
		mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
			lastRefresh = time.Time{}
		}
	}
}
