package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
)

func TestPositionRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if _, ok, err := s.Position(ctx, "file:/x"); err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := LogPosition{Inode: 1 << 40, Offset: 99, HeadLen: 256, HeadSum: 0xfedcba98, Cursor: "s=abc"}
	if err := s.SetPosition(ctx, "file:/x", want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Position(ctx, "file:/x")
	if err != nil || !ok || got != want {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
}

func TestEventQueueAndCursor(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	ev := func(i int) contract.Event {
		return contract.Event{ID: fmt.Sprintf("e%d", i), Type: contract.EventOOMKill, At: int64(i), Data: map[string]any{"pid": i}}
	}
	if err := s.AddEvents(ctx, []contract.Event{ev(1), ev(2)}); err != nil {
		t.Fatal(err)
	}
	// A watcher seen for the first time does not get old events.
	c, err := s.EventCursor(ctx, "https://w")
	if err != nil || c.Seq != 2 {
		t.Fatalf("cursor %+v err %v", c, err)
	}
	if err := s.AddEvents(ctx, []contract.Event{ev(3), ev(3), ev(4)}); err != nil {
		t.Fatal(err)
	}
	got, last, err := s.EventsAfter(ctx, c.Seq, 100)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d events, err %v", len(got), err)
	}
	var first contract.Event
	json.Unmarshal(got[0], &first)
	if first.ID != "e3" {
		t.Errorf("first = %+v", first)
	}
	c.Seq = last
	s.SetEventCursor(ctx, "https://w", c)
	if got, _, _ := s.EventsAfter(ctx, c.Seq, 100); len(got) != 0 {
		t.Errorf("events after delivery: %d", len(got))
	}
	if err := s.RemoveEventCursors(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEventQueueIsBounded(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	var evs []contract.Event
	for i := 0; i < EventLimit+50; i++ {
		evs = append(evs, contract.Event{ID: fmt.Sprintf("e%d", i), Type: "x", At: 1, Data: map[string]any{}})
	}
	if err := s.AddEvents(ctx, evs); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.EventsAfter(ctx, 0, 5000)
	if len(got) != EventLimit {
		t.Fatalf("queue has %d events", len(got))
	}
	var first contract.Event
	json.Unmarshal(got[0], &first)
	if first.ID != "e50" {
		t.Errorf("oldest kept = %s", first.ID)
	}
}

func TestFailedLoginsAndKnownIPs(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	s.AddFailedLogins(ctx, map[MinuteIP]int{{60, "192.0.2.1"}: 3, {120, "192.0.2.2"}: 5})
	s.AddFailedLogins(ctx, map[MinuteIP]int{{60, "192.0.2.1"}: 4})
	total, top, err := s.FailedLogins(ctx, 0)
	if err != nil || total != 12 || top != "192.0.2.1" {
		t.Fatalf("total=%d top=%q err=%v", total, top, err)
	}
	if total, top, _ := s.FailedLogins(ctx, 1000); total != 0 || top != "" {
		t.Errorf("empty window: %d %q", total, top)
	}
	by, _ := s.FailedByIP(ctx, 100)
	if by["192.0.2.2"] != 5 || len(by) != 1 {
		t.Errorf("by ip %v", by)
	}

	if l, _ := s.LastLogin(ctx); l != nil {
		t.Fatal("last login before any")
	}
	if n, _ := s.RecordLogin(ctx, 10, "deploy", "198.51.100.1"); !n {
		t.Error("first address not reported new")
	}
	if n, _ := s.RecordLogin(ctx, 50, "deploy", "198.51.100.1"); n {
		t.Error("known address reported new")
	}
	if n, _ := s.RecordLogin(ctx, 40, "root", "198.51.100.2"); !n {
		t.Error("new address not reported")
	}
	l, _ := s.LastLogin(ctx)
	if l == nil || l.User != "deploy" || l.At != 50 {
		t.Errorf("an older login replaced the last one: %+v", l)
	}
}

func TestErrorGroups(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	hit := func(fp string, at int64) ErrorHit {
		return ErrorHit{App: "portal", Fingerprint: fp, Type: "QueryException", Message: "m " + fp, Location: "UserController", At: at}
	}
	fresh, err := s.RecordErrors(ctx, []ErrorHit{hit("aa", 100), hit("aa", 130), hit("bb", 200)})
	if err != nil || len(fresh) != 2 {
		t.Fatalf("fresh %v err %v", fresh, err)
	}
	if fresh, _ := s.RecordErrors(ctx, []ErrorHit{hit("aa", 300)}); len(fresh) != 0 {
		t.Error("known fingerprint reported new")
	}
	if n, _ := s.ErrorCount(ctx, "portal", 0); n != 4 {
		t.Errorf("count = %d", n)
	}
	if n, _ := s.ErrorCount(ctx, "other", 0); n != 0 {
		t.Errorf("other app count = %d", n)
	}
	groups, err := s.ErrorGroups(ctx, "portal", 0, 100)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups %v err %v", groups, err)
	}
	g := groups[0]
	if g.Fingerprint != "aa" || g.Count != 3 || g.FirstAt != 100 || g.LastAt != 300 {
		t.Errorf("group %+v", g)
	}
	if groups, _ := s.ErrorGroups(ctx, "portal", 250, 100); len(groups) != 1 || groups[0].Count != 1 {
		t.Errorf("windowed groups %+v", groups)
	}
}

func TestHTTPBaselineNeedsSevenDays(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	now := int64(1798109400) // 10:10 UTC
	hour := now / 3600 * 3600
	for d := int64(1); d <= 6; d++ {
		s.AddHTTP(ctx, map[int64]HTTPCounts{hour - d*86400: {Total: 420}})
	}
	if b, err := s.HTTPBaseline(ctx, now); err != nil || b != nil {
		t.Fatalf("baseline with 6 days = %v err %v", b, err)
	}
	s.AddHTTP(ctx, map[int64]HTTPCounts{hour - 7*86400 + 60: {Total: 420, S5: 2}})
	// Another hour of the day does not count.
	s.AddHTTP(ctx, map[int64]HTTPCounts{hour - 86400 + 3600: {Total: 99999}})
	b, err := s.HTTPBaseline(ctx, now)
	if err != nil || b == nil || *b != 7 {
		t.Fatalf("baseline = %v err %v", b, err)
	}
	c, _ := s.HTTPSince(ctx, hour-7*86400)
	if c.S5 != 2 || c.Total != 7*420+99999 {
		t.Errorf("since = %+v", c)
	}
}

func TestPruneLogs(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	now := time.Unix(10_000_000, 0)
	old := now.Add(-100 * 24 * time.Hour).Unix()
	s.AddFailedLogins(ctx, map[MinuteIP]int{{old, "a"}: 1})
	s.RecordLogin(ctx, old, "u", "a")
	s.RecordErrors(ctx, []ErrorHit{{App: "x", Fingerprint: "f", At: old}})
	s.AddHTTP(ctx, map[int64]HTTPCounts{old: {Total: 1}})
	s.AddEvents(ctx, []contract.Event{{ID: "e", At: old, Data: map[string]any{}}})
	if err := s.PruneLogs(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"ssh_failed", "ssh_known_ips", "error_groups", "error_hits", "http_minutes", "events"} {
		var n int
		s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n)
		if n != 0 {
			t.Errorf("%s has %d rows after prune", table, n)
		}
	}
}
