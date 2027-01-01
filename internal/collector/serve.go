package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/events"
	"github.com/fndiamd/aveska-collector/internal/logread"
	"github.com/fndiamd/aveska-collector/internal/packages"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Saver is the part of the store the serve loop writes to.
type Saver interface {
	Save(ctx context.Context, smp store.Sample, snapshot []byte) error
	Prune(ctx context.Context, before int64) (int64, error)
	Close() error
}

// Config controls the serve loop.
type Config struct {
	Interval      time.Duration
	PruneInterval time.Duration
	WriteTimeout  time.Duration
	// Open opens the store. It is retried on every tick until it works, so a
	// full disk or a bad permission at start does not stop sampling.
	Open func(ctx context.Context) (Saver, error)
	Now  func() time.Time
	Log  *slog.Logger
	// Heartbeat, when set, receives every snapshot before it is written,
	// so watchers still hear from a VPS whose disk is full. It must not
	// block.
	Heartbeat func(ctx context.Context, snap contract.Snapshot)
	// Readers are the log sources. They need the SQLite store and are
	// skipped while it cannot be opened.
	Readers []logread.Reader
	// ReaderTimeout bounds one reader per sample.
	ReaderTimeout time.Duration
	// ReaderStatus, when set, receives the outcome of the readers after
	// every sample, for doctor.
	ReaderStatus func(logread.Status)
	// Packages, when set, reports pending package updates.
	Packages PackageSource
	// Events, when set, delivers queued events every EventInterval.
	Events        EventSender
	EventInterval time.Duration
}

// PackageSource returns the last known package state every sample without
// blocking on the package manager. Wait blocks until background work that
// uses the store has ended.
type PackageSource interface {
	Poll(ctx context.Context, st packages.Store, now time.Time) *contract.Packages
	Wait()
}

// EventSender delivers the event queue to the watchers.
type EventSender interface {
	Flush(ctx context.Context, st events.Store)
	URLs() []string
}

// Server runs the sampling loop and keeps the newest snapshot in memory, so
// it survives database write failures.
type Server struct {
	cfg     Config
	sampler *Sampler
	st      Saver

	mu         sync.Mutex
	latest     *contract.Snapshot
	lastPruned time.Time
	// failing remembers which readers failed, so a broken source is logged
	// when it breaks and when it recovers, not every minute.
	failing map[string]bool
	busy    map[string]bool
}

// NewServer returns a server; call Run to start it.
func NewServer(cfg Config, sampler *Sampler) *Server {
	if cfg.Interval <= 0 {
		cfg.Interval = 60 * time.Second
	}
	if cfg.PruneInterval <= 0 {
		cfg.PruneInterval = time.Hour
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 10 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ReaderTimeout <= 0 {
		cfg.ReaderTimeout = 20 * time.Second
	}
	if cfg.EventInterval <= 0 {
		cfg.EventInterval = 5 * time.Second
	}
	return &Server{cfg: cfg, sampler: sampler, failing: map[string]bool{}, busy: map[string]bool{}}
}

// Latest returns the newest snapshot taken, stored or not.
func (s *Server) Latest() *contract.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest
}

// Run samples immediately and then every Interval until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		if s.cfg.Packages != nil {
			s.cfg.Packages.Wait()
		}
		s.mu.Lock()
		if s.st != nil {
			s.st.Close()
		}
		s.mu.Unlock()
	}()
	s.Tick(ctx)
	if s.cfg.Events != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.deliverEvents(ctx)
		}()
	}
	t := time.NewTicker(s.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			s.Tick(ctx)
		}
	}
}

func (s *Server) logStore() *store.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _ := s.st.(*store.Store)
	return st
}

// deliverEvents flushes the event queue until ctx ends.
func (s *Server) deliverEvents(ctx context.Context) {
	if st := s.logStore(); st != nil {
		if err := st.RemoveEventCursors(ctx, s.cfg.Events.URLs()); err != nil {
			s.cfg.Log.Warn("remove event cursors", "err", err)
		}
	}
	t := time.NewTicker(s.cfg.EventInterval)
	defer t.Stop()
	for {
		if st := s.logStore(); st != nil {
			s.cfg.Events.Flush(ctx, st)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// readLogs runs every reader and queues their events. Each reader fills a
// snapshot of its own that is merged only when it finished in time; a reader
// that overruns keeps running in the background and is skipped until it
// returns, so it never races with itself or with the snapshot.
func (s *Server) readLogs(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) {
	var evs []contract.Event
	status := logread.Status{At: now.Unix()}
	defer func() {
		if s.cfg.ReaderStatus != nil {
			s.cfg.ReaderStatus(status)
		}
	}()
	for _, r := range s.cfg.Readers {
		name := r.Name()
		s.mu.Lock()
		busy := s.busy[name]
		s.busy[name] = true
		s.mu.Unlock()
		if busy {
			s.cfg.Log.Warn("log reader still busy, skipped", "reader", name)
			status.Readers = append(status.Readers, logread.NewReaderStatus(name, errors.New("masih membaca dari sampel sebelumnya")))
			continue
		}
		type result struct {
			part contract.Snapshot
			evs  []contract.Event
			err  error
		}
		done := make(chan result, 1)
		go func() {
			var res result
			defer func() {
				if p := recover(); p != nil {
					res.err = fmt.Errorf("panic: %v", p)
				}
				s.mu.Lock()
				s.busy[name] = false
				s.mu.Unlock()
				done <- res
			}()
			res.evs, res.err = r.Read(ctx, st, now, &res.part)
		}()
		var res result
		select {
		case res = <-done:
		case <-time.After(s.cfg.ReaderTimeout):
			res.err = fmt.Errorf("timeout after %s", s.cfg.ReaderTimeout)
		case <-ctx.Done():
			return
		}
		merge(snap, &res.part)
		evs = append(evs, res.evs...)
		status.Readers = append(status.Readers, logread.NewReaderStatus(name, res.err))
		if n, ok := r.(logread.Noter); ok && res.err == nil {
			status.Notes = append(status.Notes, n.Notes()...)
		}
		switch {
		case res.err != nil && !s.failing[name]:
			s.cfg.Log.Warn("log reader failed", "reader", name, "err", res.err)
		case res.err == nil && s.failing[name]:
			s.cfg.Log.Info("log reader works again", "reader", name)
		}
		s.failing[name] = res.err != nil
	}
	if err := st.AddEvents(ctx, evs); err != nil {
		s.cfg.Log.Error("queue events", "err", err, "count", len(evs))
	}
}

// merge copies the sections a reader filled into snap.
func merge(snap, part *contract.Snapshot) {
	sec := part.Security
	if sec.FailedLogins24h != nil || sec.TopFailedIP != nil || sec.LastLogin != nil {
		snap.Security = sec
	}
	if part.Traffic != nil {
		snap.Traffic = part.Traffic
	}
	if part.HeartbeatTraffic != nil {
		snap.HeartbeatTraffic = part.HeartbeatTraffic
	}
	if part.Apps != nil {
		snap.Apps = part.Apps
	}
}

// Tick takes one sample, stores it and prunes old rows when due. It never
// fails: errors are logged and the next tick tries again.
func (s *Server) Tick(ctx context.Context) {
	now := s.cfg.Now()
	snap, smp := s.sampler.Sample(ctx, now)

	s.mu.Lock()
	if s.st == nil {
		if st, err := s.cfg.Open(ctx); err != nil {
			s.cfg.Log.Error("open database", "err", err)
		} else {
			s.st = st
		}
	}
	st := s.st
	s.mu.Unlock()
	if ls, ok := st.(*store.Store); ok && len(s.cfg.Readers) > 0 {
		s.readLogs(ctx, ls, now, &snap)
	}

	if s.cfg.Packages != nil {
		var ps packages.Store
		if ls, ok := st.(*store.Store); ok {
			ps = ls
		}
		snap.Packages = s.cfg.Packages.Poll(ctx, ps, now)
	}

	s.mu.Lock()
	s.latest = &snap
	s.mu.Unlock()
	if s.cfg.Heartbeat != nil {
		s.cfg.Heartbeat(ctx, snap)
	}
	if st == nil {
		return
	}
	body, err := json.Marshal(snap)
	if err != nil {
		s.cfg.Log.Error("encode snapshot", "err", err)
		return
	}
	wctx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
	defer cancel()
	if err := st.Save(wctx, smp, body); err != nil {
		s.cfg.Log.Error("save sample", "err", err)
		return
	}
	if now.Sub(s.lastPruned) >= s.cfg.PruneInterval {
		n, err := st.Prune(wctx, now.Add(-store.Retention).Unix())
		if err != nil {
			s.cfg.Log.Error("prune samples", "err", err)
			return
		}
		if ls, ok := st.(*store.Store); ok {
			if err := ls.PruneLogs(wctx, now); err != nil {
				s.cfg.Log.Error("prune log data", "err", err)
				return
			}
		}
		s.lastPruned = now
		if n > 0 {
			s.cfg.Log.Info("pruned samples", "rows", n)
		}
	}
}
