package collector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/packages"
	"github.com/fndiamd/aveska-collector/internal/procfs"
	"github.com/fndiamd/aveska-collector/internal/store"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const show = "Id=mysql.service\nLoadState=loaded\nActiveState=active\n\nId=laravel-worker.service\nLoadState=loaded\nActiveState=failed\n"

func fixtureSources(t *testing.T) Sources {
	return Sources{
		FS:       procfs.FS{Root: "../procfs/testdata"},
		DiskPath: t.TempDir(),
		Services: []string{"mysql", "laravel-worker"},
		Systemctl: func(context.Context, ...string) ([]byte, error) {
			return []byte(show), nil
		},
		Hostname:      func() (string, error) { return "db-prod-1", nil },
		ReaderTimeout: time.Second,
	}
}

func TestSampleFromFixtures(t *testing.T) {
	src := fixtureSources(t)
	s := NewSampler(src, quiet)
	t0 := time.Unix(1798109340, 0)
	first, firstRow := s.Sample(context.Background(), t0)
	if first.Resources.CPU != nil || first.Resources.NetRx != nil {
		t.Error("first sample must not have rates")
	}
	if firstRow.RAM == nil || *firstRow.RAM != 71.4 {
		t.Errorf("ram = %v", firstRow.RAM)
	}

	// Second sample reads the later counters.
	s.src.FS = procfs.FS{Root: "../procfs/testdata/proc2-root"}
	snap, row := s.Sample(context.Background(), t0.Add(60*time.Second))
	r := snap.Resources
	if r.CPU == nil || *r.CPU != 32 || *r.IOWait != 4 || *r.Steal != 4 {
		t.Errorf("cpu = %v iowait = %v steal = %v", r.CPU, r.IOWait, r.Steal)
	}
	if r.NetRx == nil || *r.NetRx != 812010 || *r.NetTx != 313005 {
		t.Errorf("net = %v / %v", r.NetRx, r.NetTx)
	}
	// Files missing from the second root are null, not zero.
	if r.RAM != nil || r.Load != nil || snap.Host.UptimeSec != nil {
		t.Error("unreadable values must be nil")
	}
	if row.T != 1798109400 || row.CPU == nil || *row.CPU != 32 {
		t.Errorf("row = %+v", row)
	}
	if len(snap.Services) != 2 || !*snap.Services[0].Active || *snap.Services[1].Active {
		t.Errorf("services = %+v", snap.Services)
	}
}

func TestSnapshotMatchesContract(t *testing.T) {
	s := NewSampler(fixtureSources(t), quiet)
	s.Sample(context.Background(), time.Unix(1000, 0))
	snap, _ := s.Sample(context.Background(), time.Unix(1060, 0))
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	contracttest.AssertShape(t, b, "snapshot.json")
	var raw map[string]any
	json.Unmarshal(b, &raw)
	if apps, ok := raw["apps"].([]any); !ok || len(apps) != 0 {
		t.Errorf("apps = %v, want []", raw["apps"])
	}
	if sec, ok := raw["security"].(map[string]any); !ok || sec["lastLogin"] != nil {
		t.Errorf("security = %v", raw["security"])
	}
}

func TestSampleSurvivesBrokenReaders(t *testing.T) {
	src := fixtureSources(t)
	src.FS = procfs.FS{Root: t.TempDir()}
	src.DiskPath = "/no/such/path"
	src.ReaderTimeout = 50 * time.Millisecond
	src.Hostname = func() (string, error) { panic("boom") }
	src.Systemctl = func(ctx context.Context, _ ...string) ([]byte, error) {
		<-ctx.Done() // a hung systemctl
		time.Sleep(time.Hour)
		return nil, ctx.Err()
	}
	s := NewSampler(src, quiet)
	start := time.Now()
	snap, _ := s.Sample(context.Background(), time.Unix(1000, 0))
	if time.Since(start) > 2*time.Second {
		t.Errorf("sample took %v", time.Since(start))
	}
	if snap.Host.Name != nil || snap.Resources.RAM != nil || snap.Resources.Disk != nil {
		t.Error("failed readers must give nil")
	}
	if len(snap.Services) != 2 || snap.Services[0].Active != nil {
		t.Errorf("services = %+v", snap.Services)
	}
}

type fakeStore struct {
	mu       sync.Mutex
	saveErr  error
	saved    []store.Sample
	prunedAt []int64
}

func (f *fakeStore) Save(_ context.Context, smp store.Sample, _ []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saved = append(f.saved, smp)
	return nil
}

func (f *fakeStore) Prune(_ context.Context, before int64) (int64, error) {
	f.prunedAt = append(f.prunedAt, before)
	return 0, nil
}

func (f *fakeStore) Close() error { return nil }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestTickKeepsRunningWhenStoreFails(t *testing.T) {
	fs := &fakeStore{saveErr: errors.New("database is locked")}
	opens := 0
	c := &clock{time.Unix(1_800_000_000, 0)}
	srv := NewServer(Config{
		Open: func(context.Context) (Saver, error) {
			opens++
			if opens == 1 {
				return nil, errors.New("disk full")
			}
			return fs, nil
		},
		Now: c.now,
		Log: quiet,
	}, NewSampler(fixtureSources(t), quiet))

	srv.Tick(context.Background()) // open fails
	if srv.Latest() == nil {
		t.Fatal("latest snapshot must be kept in memory")
	}
	c.t = c.t.Add(time.Minute)
	srv.Tick(context.Background()) // open works, save fails
	if srv.Latest().SampledAt != c.t.Unix() {
		t.Error("latest not updated after failed save")
	}
	fs.saveErr = nil
	c.t = c.t.Add(time.Minute)
	srv.Tick(context.Background())
	if len(fs.saved) != 1 || opens != 2 {
		t.Errorf("saved = %d, opens = %d", len(fs.saved), opens)
	}
}

func TestHeartbeatSentEvenWhenStoreFails(t *testing.T) {
	var got []int64
	srv := NewServer(Config{
		Open: func(context.Context) (Saver, error) { return nil, errors.New("disk full") },
		Now:  (&clock{time.Unix(1_800_000_000, 0)}).now,
		Log:  quiet,
		Heartbeat: func(_ context.Context, snap contract.Snapshot) {
			got = append(got, snap.SampledAt)
		},
	}, NewSampler(fixtureSources(t), quiet))
	srv.Tick(context.Background())
	if len(got) != 1 || got[0] != 1_800_000_000 {
		t.Errorf("heartbeats = %v", got)
	}
}

func TestPruneOncePerHour(t *testing.T) {
	fs := &fakeStore{}
	c := &clock{time.Unix(1_800_000_000, 0)}
	srv := NewServer(Config{
		Open: func(context.Context) (Saver, error) { return fs, nil },
		Now:  c.now,
		Log:  quiet,
	}, NewSampler(fixtureSources(t), quiet))
	for i := 0; i < 61; i++ {
		srv.Tick(context.Background())
		c.t = c.t.Add(time.Minute)
	}
	if len(fs.prunedAt) != 2 {
		t.Fatalf("pruned %d times, want 2", len(fs.prunedAt))
	}
	if want := int64(1_800_000_000) - int64(store.Retention.Seconds()); fs.prunedAt[0] != want {
		t.Errorf("first prune before %d, want %d", fs.prunedAt[0], want)
	}
}

// TestServeWithSQLite runs the loop against a real database file.
func TestServeWithSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	srv := NewServer(Config{
		Interval: 20 * time.Millisecond,
		Open: func(ctx context.Context) (Saver, error) {
			return store.Open(ctx, path)
		},
		Log: quiet,
	}, NewSampler(fixtureSources(t), quiet))
	// Wait for stored data instead of a fixed time: CI runners under -race
	// can be slow enough that a short deadline ends before the migration.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	var b []byte
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ro, err := store.OpenReadOnly(context.Background(), path); err == nil {
			b, err = ro.Latest(context.Background())
			ro.Close()
			if err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("no snapshot stored within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	contracttest.AssertShape(t, b, "snapshot.json")
}

type fakePackages struct{ waited bool }

func (f *fakePackages) Poll(_ context.Context, st packages.Store, now time.Time) *contract.Packages {
	lists := now.Unix()
	return &contract.Packages{Manager: "apt", CheckedAt: now.Unix(), ListsUpdatedAt: &lists, Upgradable: 2, Security: 1, SecurityNames: []string{"openssl"}, RebootPackages: []string{}}
}

func (f *fakePackages) Wait() { f.waited = true }

func TestPackagesReachSnapshotAndHeartbeat(t *testing.T) {
	var hb contract.Snapshot
	src := &fakePackages{}
	srv := NewServer(Config{
		Open:      func(context.Context) (Saver, error) { return &fakeStore{}, nil },
		Log:       quiet,
		Packages:  src,
		Heartbeat: func(_ context.Context, s contract.Snapshot) { hb = s },
	}, NewSampler(fixtureSources(t), quiet))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv.Run(ctx)
	if hb.Packages == nil || hb.Packages.Security != 1 {
		t.Errorf("heartbeat packages = %+v", hb.Packages)
	}
	if !src.waited {
		t.Error("store closed without waiting for the package check")
	}
	b, _ := json.Marshal(srv.Latest())
	contracttest.AssertShape(t, b, "snapshot.json")
}
