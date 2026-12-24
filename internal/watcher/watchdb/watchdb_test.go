package watchdb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenTwiceAndFileMode(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "w.db")
	s, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerToken(ctx, "s1", "db", []byte("hash"), 1); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if id, err := s.ServerByToken(ctx, []byte("hash")); err != nil || id != "s1" {
		t.Errorf("id = %q, err = %v", id, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o", st.Mode().Perm())
	}
	ro, err := OpenReadOnly(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.SetServerToken(ctx, "s2", "", []byte("x"), 1); err == nil {
		t.Error("read-only store accepted a write")
	}
	if _, err := OpenReadOnly(ctx, filepath.Join(t.TempDir(), "none.db")); err == nil {
		t.Error("OpenReadOnly created a file")
	}
}

func TestSetServerTokenKeepsName(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, filepath.Join(t.TempDir(), "w.db"))
	defer s.Close()
	created, _ := s.SetServerToken(ctx, "s1", "", []byte("a"), 1)
	srv, _ := s.ServerByID(ctx, "s1")
	if !created || srv.Name != "s1" {
		t.Errorf("created = %v name = %q", created, srv.Name)
	}
	s.SetServerToken(ctx, "s1", "db-prod-1", []byte("b"), 2)
	created, _ = s.SetServerToken(ctx, "s1", "", []byte("c"), 3)
	srv, _ = s.ServerByID(ctx, "s1")
	if created || srv.Name != "db-prod-1" {
		t.Errorf("created = %v name = %q", created, srv.Name)
	}
	for _, h := range []string{"a", "b"} {
		if _, err := s.ServerByToken(ctx, []byte(h)); err != ErrNotFound {
			t.Errorf("old token %q still valid", h)
		}
	}
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	s, _ := Open(ctx, filepath.Join(t.TempDir(), "w.db"))
	defer s.Close()
	now := time.Unix(1_800_000_000, 0)
	old := now.Add(-AlertRetention - time.Hour).Unix()
	recent := now.Add(-time.Hour).Unix()
	for i, resolvedAt := range []int64{old, recent} {
		_, err := s.Apply(ctx, Change{Alert: Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: string(rune('a' + i)), Status: StatusResolved, ResolvedAt: &resolvedAt}})
		if err != nil {
			t.Fatal(err)
		}
	}
	firing := Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: "c", Status: StatusFiring}
	if _, err := s.Apply(ctx, Change{Alert: firing, Message: "x", Now: old}); err != nil {
		t.Fatal(err)
	}
	m, _, _ := s.NextMessage(ctx)
	s.MarkSent(ctx, m.ID, now.Add(-MessageRetention-time.Hour).Unix())
	s.Enqueue(ctx, "waiting", old)
	if err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	all, _ := s.Alerts(ctx, false, 10)
	if len(all) != 2 {
		t.Errorf("alerts = %+v", all)
	}
	msgs, _ := s.Messages(ctx)
	if len(msgs) != 1 || msgs[0].Text != "waiting" {
		t.Errorf("messages = %+v", msgs)
	}
	// Only one active alert per rule and target.
	if _, err := s.Apply(ctx, Change{Alert: firing}); err == nil {
		t.Error("second active alert for the same rule and target accepted")
	}
}
