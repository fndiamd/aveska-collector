package collector

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/store"
)

type fakeReader struct {
	name  string
	delay time.Duration
	err   error
	panic bool
	mu    sync.Mutex
	calls int
}

func (r *fakeReader) Name() string { return r.name }

func (r *fakeReader) Read(_ context.Context, _ *store.Store, now time.Time, snap *contract.Snapshot) ([]contract.Event, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	if r.panic {
		panic("boom")
	}
	time.Sleep(r.delay)
	n := 3
	snap.Security.FailedLogins24h = &n
	return []contract.Event{{ID: r.name + now.Format("1504"), Type: contract.EventOOMKill, At: now.Unix(), Data: map[string]any{}}}, r.err
}

func (r *fakeReader) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func newSQLiteServer(t *testing.T, readers ...*fakeReader) (*Server, *store.Store, *clock) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := &clock{time.Unix(1_800_000_000, 0)}
	cfg := Config{
		Open:          func(context.Context) (Saver, error) { return st, nil },
		Now:           c.now,
		Log:           quiet,
		ReaderTimeout: 50 * time.Millisecond,
	}
	for _, r := range readers {
		cfg.Readers = append(cfg.Readers, r)
	}
	return NewServer(cfg, NewSampler(fixtureSources(t), quiet)), st, c
}

func queued(t *testing.T, st *store.Store) []string {
	t.Helper()
	raw, _, err := st.EventsAfter(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range raw {
		var e contract.Event
		json.Unmarshal(r, &e)
		ids = append(ids, e.ID)
	}
	return ids
}

func TestReadersFillSnapshotAndQueueEvents(t *testing.T) {
	r := &fakeReader{name: "ssh"}
	srv, st, _ := newSQLiteServer(t, r)
	srv.Tick(context.Background())
	if got := srv.Latest().Security.FailedLogins24h; got == nil || *got != 3 {
		t.Errorf("security not merged: %v", got)
	}
	if ids := queued(t, st); len(ids) != 1 {
		t.Errorf("queued %v", ids)
	}
}

func TestBrokenReaderDoesNotStopOthers(t *testing.T) {
	bad := &fakeReader{name: "bad", panic: true}
	failing := &fakeReader{name: "failing", err: errors.New("no permission")}
	good := &fakeReader{name: "good"}
	srv, st, _ := newSQLiteServer(t, bad, failing, good)
	srv.Tick(context.Background())
	if srv.Latest() == nil {
		t.Fatal("no snapshot")
	}
	if ids := queued(t, st); len(ids) != 2 {
		t.Errorf("queued %v, want events of failing and good", ids)
	}
}

func TestSlowReaderIsSkippedUntilDone(t *testing.T) {
	slow := &fakeReader{name: "slow", delay: 300 * time.Millisecond}
	srv, st, c := newSQLiteServer(t, slow)
	start := time.Now()
	srv.Tick(context.Background())
	if d := time.Since(start); d > 250*time.Millisecond {
		t.Errorf("tick waited %v for a slow reader", d)
	}
	if srv.Latest().Security.FailedLogins24h != nil {
		t.Error("late reader result merged")
	}
	c.t = c.t.Add(time.Minute)
	srv.Tick(context.Background())
	if slow.count() != 1 {
		t.Errorf("busy reader called again: %d", slow.count())
	}
	time.Sleep(400 * time.Millisecond)
	if len(queued(t, st)) != 0 {
		t.Error("events of a timed-out read queued")
	}
}
