package collector

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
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
	return &Server{cfg: cfg, sampler: sampler}
}

// Latest returns the newest snapshot taken, stored or not.
func (s *Server) Latest() *contract.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest
}

// Run samples immediately and then every Interval until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	defer func() {
		if s.st != nil {
			s.st.Close()
		}
	}()
	s.Tick(ctx)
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

// Tick takes one sample, stores it and prunes old rows when due. It never
// fails: errors are logged and the next tick tries again.
func (s *Server) Tick(ctx context.Context) {
	now := s.cfg.Now()
	snap, smp := s.sampler.Sample(ctx, now)
	s.mu.Lock()
	s.latest = &snap
	s.mu.Unlock()
	if s.cfg.Heartbeat != nil {
		s.cfg.Heartbeat(ctx, snap)
	}

	if s.st == nil {
		st, err := s.cfg.Open(ctx)
		if err != nil {
			s.cfg.Log.Error("open database", "err", err)
			return
		}
		s.st = st
	}
	body, err := json.Marshal(snap)
	if err != nil {
		s.cfg.Log.Error("encode snapshot", "err", err)
		return
	}
	wctx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
	defer cancel()
	if err := s.st.Save(wctx, smp, body); err != nil {
		s.cfg.Log.Error("save sample", "err", err)
		return
	}
	if now.Sub(s.lastPruned) >= s.cfg.PruneInterval {
		n, err := s.st.Prune(wctx, now.Add(-store.Retention).Unix())
		if err != nil {
			s.cfg.Log.Error("prune samples", "err", err)
			return
		}
		s.lastPruned = now
		if n > 0 {
			s.cfg.Log.Info("pruned samples", "rows", n)
		}
	}
}
