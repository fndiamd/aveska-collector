// Package packages reports pending package updates and the reboot sign of
// Debian and Ubuntu. It only reads: updates come from a simulated apt-get run,
// so nothing is downloaded, installed, or restarted.
package packages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Paths on the host.
const (
	ListsDir       = "/var/lib/apt/lists"
	RebootPath     = "/run/reboot-required"
	RebootPkgsPath = "/run/reboot-required.pkgs"
)

const (
	// FirstAfter keeps the first check away from a busy boot.
	FirstAfter = 2 * time.Minute
	// Every is how often updates are checked when the lists do not change.
	Every = 6 * time.Hour
	// RetryAfter is the wait after a failed check.
	RetryAfter = time.Hour
)

// Store keeps the last result across restarts.
type Store interface {
	SavePackages(ctx context.Context, checkedAt int64, body []byte) error
	Packages(ctx context.Context) ([]byte, error)
}

// Result is the outcome of one check, stored as JSON.
type Result struct {
	CheckedAt     int64    `json:"checkedAt"`
	Upgradable    int      `json:"upgradable"`
	Security      int      `json:"security"`
	SecurityNames []string `json:"securityNames"`
}

// ParseResult reads a stored result.
func ParseResult(b []byte) (Result, error) {
	var r Result
	err := json.Unmarshal(b, &r)
	if r.SecurityNames == nil {
		r.SecurityNames = []string{}
	}
	return r, err
}

// Config builds a Checker. Zero fields get the real host's values.
type Config struct {
	// Root is prepended to the host paths; tests point it at a folder.
	Root string
	// Simulate returns the output of a simulated upgrade, or ErrNoApt.
	Simulate func(ctx context.Context) ([]byte, error)
	Timeout  time.Duration
	Log      *slog.Logger
}

// Checker runs the simulation in the background, apart from the samples.
type Checker struct {
	cfg Config
	wg  sync.WaitGroup

	// Used only by Poll, which the serve loop calls one at a time.
	started time.Time
	loaded  bool

	mu      sync.Mutex
	last    *Result
	noApt   bool
	running bool
	failing bool
	nextAt  time.Time
	// seenLists is the time of the lists when the last check began. A
	// change during a check therefore starts another one.
	seenLists int64
}

// New returns a checker.
func New(cfg Config) *Checker {
	if cfg.Simulate == nil {
		cfg.Simulate = AptGet
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = Timeout
	}
	return &Checker{cfg: cfg}
}

// Poll returns the last known state and starts a check when one is due. Call
// it every sample; st may be nil while the database cannot be opened.
func (c *Checker) Poll(ctx context.Context, st Store, now time.Time) *contract.Packages {
	if c.started.IsZero() {
		c.started = now
	}
	if !c.loaded && st != nil {
		c.load(ctx, st)
	}
	lists := ListsUpdatedAt(filepath.Join(c.cfg.Root, ListsDir))
	var listsAt int64
	if lists != nil {
		listsAt = *lists
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	due := now.Sub(c.started) >= FirstAfter && (!now.Before(c.nextAt) || listsAt != c.seenLists)
	if due && !c.running {
		c.running = true
		c.seenLists = listsAt
		c.nextAt = now.Add(Every)
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.check(ctx, st, now)
		}()
	}
	if c.last == nil || c.noApt {
		return nil
	}
	required, pkgs := c.reboot()
	return &contract.Packages{
		Manager:        "apt",
		CheckedAt:      c.last.CheckedAt,
		ListsUpdatedAt: lists,
		Upgradable:     c.last.Upgradable,
		Security:       c.last.Security,
		SecurityNames:  c.last.SecurityNames,
		RebootRequired: required,
		RebootPackages: pkgs,
	}
}

// Wait blocks until the check in progress has ended.
func (c *Checker) Wait() { c.wg.Wait() }

func (c *Checker) load(ctx context.Context, st Store) {
	c.loaded = true
	b, err := st.Packages(ctx)
	if errors.Is(err, store.ErrNoData) {
		return
	}
	var r Result
	if err == nil {
		r, err = ParseResult(b)
	}
	if err != nil {
		c.cfg.Log.Warn("read last package check", "err", err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = &r
	}
}

func (c *Checker) check(ctx context.Context, st Store, now time.Time) {
	out, err := c.simulate(ctx)
	if ctx.Err() != nil {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		return // shutting down, not a failure
	}
	var r Result
	if err == nil {
		r.CheckedAt = now.Unix()
		r.Upgradable, r.Security, r.SecurityNames = parse(out)
	}

	c.mu.Lock()
	wasFailing := c.failing
	c.running = false
	c.noApt = errors.Is(err, ErrNoApt)
	c.failing = err != nil && !c.noApt
	if c.failing {
		c.nextAt = now.Add(RetryAfter)
	}
	if err == nil {
		c.last = &r
	}
	failing := c.failing
	c.mu.Unlock()

	switch {
	case failing && !wasFailing:
		c.cfg.Log.Warn("package check failed", "err", err)
	case !failing && wasFailing:
		c.cfg.Log.Info("package check works again")
	}
	if err != nil || st == nil {
		return
	}
	body, err := json.Marshal(r)
	if err == nil {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err = st.SavePackages(sctx, r.CheckedAt, body)
	}
	if err != nil {
		c.cfg.Log.Error("save package check", "err", err)
	}
}

func (c *Checker) simulate(ctx context.Context) (out []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	return c.cfg.Simulate(ctx)
}

// reboot reads the sign that installed updates wait for a reboot.
func (c *Checker) reboot() (bool, []string) {
	if _, err := os.Stat(filepath.Join(c.cfg.Root, RebootPath)); err != nil {
		return false, []string{}
	}
	f, err := os.Open(filepath.Join(c.cfg.Root, RebootPkgsPath))
	if err != nil {
		return true, []string{}
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	return true, cleanNames(strings.Split(string(b), "\n"))
}

// ListsUpdatedAt returns when the package lists in dir last changed, or nil
// when there are none. The folder counts too, because apt gives each file the
// time it was published, not the time it was fetched.
func ListsUpdatedAt(dir string) *int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var newest int64
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == "lock" {
			continue
		}
		if fi, err := e.Info(); err == nil {
			newest = max(newest, fi.ModTime().Unix())
		}
	}
	if newest == 0 {
		return nil
	}
	if fi, err := os.Stat(dir); err == nil {
		newest = max(newest, fi.ModTime().Unix())
	}
	return &newest
}
