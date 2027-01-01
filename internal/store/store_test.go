package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
)

func f(v float64) *float64 { return &v }

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "metrics.db")
	s, err := Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func TestOpenCreatesPrivateFile(t *testing.T) {
	_, p := openTemp(t)
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

func TestReopenKeepsData(t *testing.T) {
	ctx := context.Background()
	s, p := openTemp(t)
	if err := s.Save(ctx, Sample{T: 100, CPU: f(1)}, []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if b, err := s2.Latest(ctx); err != nil || string(b) != `{"v":1}` {
		t.Errorf("latest = %s, err = %v", b, err)
	}
}

func TestLatest(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if _, err := s.Latest(ctx); !errors.Is(err, ErrNoData) {
		t.Fatalf("err = %v, want ErrNoData", err)
	}
	for i, snap := range []string{`{"a":1}`, `{"a":2}`} {
		if err := s.Save(ctx, Sample{T: int64(60 * (i + 1))}, []byte(snap)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.Latest(ctx)
	if err != nil || string(b) != `{"a":2}` {
		t.Errorf("latest = %s, err = %v", b, err)
	}
}

func TestHistoryBuckets(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	// Bucket 0 (t 1000..1299): 10, 30, nil. Bucket 1: 50. Bucket 2: only nil.
	rows := []Sample{
		{T: 1000, CPU: f(10), NetRx: f(100), NetTx: f(50)},
		{T: 1060, CPU: f(30), NetRx: f(300), NetTx: nil},
		{T: 1120},
		{T: 1300, CPU: f(50), NetRx: f(10), NetTx: f(20)},
		{T: 1600},
		{T: 900, CPU: f(99)}, // before start
	}
	for _, r := range rows {
		if err := s.Save(ctx, r, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.History(ctx, "cpu", 1000, 300)
	if err != nil {
		t.Fatal(err)
	}
	want := []contract.Point{{T: 1000, Avg: 20, Max: 30}, {T: 1300, Avg: 50, Max: 50}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("cpu = %+v, want %+v", got, want)
	}
	net, err := s.History(ctx, "net", 1000, 300)
	if err != nil {
		t.Fatal(err)
	}
	// A sample missing rx or tx is left out of the net sum.
	if len(net) != 2 || net[0] != (contract.Point{T: 1000, Avg: 150, Max: 150}) || net[1].Avg != 30 {
		t.Errorf("net = %+v", net)
	}
	if _, err := s.History(ctx, "cpu; DROP TABLE samples", 0, 60); err == nil {
		t.Error("unknown metric should fail")
	}
	empty, err := s.History(ctx, "ram", 1000, 300)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty = %#v, err = %v", empty, err)
	}
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	for _, ts := range []int64{100, 200, 300} {
		if err := s.Save(ctx, Sample{T: ts, CPU: f(1)}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.Prune(ctx, 250)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, err = %v", n, err)
	}
	pts, _ := s.History(ctx, "cpu", 0, 60)
	if len(pts) != 1 || pts[0].T != 300 {
		t.Errorf("left = %+v", pts)
	}
	// The latest snapshot survives pruning.
	if _, err := s.Latest(ctx); err != nil {
		t.Error(err)
	}
}

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenReadOnly(ctx, filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Error("missing file should fail")
	}
	s, p := openTemp(t)
	if err := s.Save(ctx, Sample{T: 60}, []byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if b, err := ro.Latest(ctx); err != nil || string(b) != `{"x":1}` {
		t.Errorf("latest = %s, err = %v", b, err)
	}
	if err := ro.Save(ctx, Sample{T: 120}, []byte(`{}`)); err == nil {
		t.Error("read-only store accepted a write")
	}
}

// TestLockedDatabaseReturnsError holds the write lock from another connection
// and checks that Save fails with an error instead of hanging or panicking.
func TestLockedDatabaseReturnsError(t *testing.T) {
	s, p := openTemp(t)
	other, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = s.Save(ctx, Sample{T: 60}, []byte(`{}`))
	if err == nil {
		t.Fatal("Save succeeded while the database was locked")
	}
	if d := time.Since(start); d > 7*time.Second {
		t.Errorf("Save took %v", d)
	}
	conn.ExecContext(context.Background(), "ROLLBACK")
	if err := s.Save(context.Background(), Sample{T: 60}, []byte(`{}`)); err != nil {
		t.Errorf("Save after unlock: %v", err)
	}
}

func TestPackagesRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if _, err := s.Packages(ctx); !errors.Is(err, ErrNoData) {
		t.Fatalf("err = %v, want ErrNoData", err)
	}
	for i, body := range []string{`{"security":1}`, `{"security":0}`} {
		if err := s.SavePackages(ctx, int64(i), []byte(body)); err != nil {
			t.Fatal(err)
		}
		if b, err := s.Packages(ctx); err != nil || string(b) != body {
			t.Errorf("packages = %s, err = %v", b, err)
		}
	}
}
