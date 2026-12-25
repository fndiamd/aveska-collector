package logread

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/logtail"
	"github.com/fndiamd/aveska-collector/internal/store"
)

func TestParseAccess(t *testing.T) {
	b, _ := os.ReadFile(filepath.Join("testdata", "access.log"))
	var got []Request
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if r, ok := ParseAccess([]byte(l)); ok {
			got = append(got, r)
		}
	}
	if len(got) != 5 {
		t.Fatalf("parsed %d lines: %+v", len(got), got)
	}
	first := got[0]
	if first.IP != "203.0.113.7" || first.Path != "/api/sync" || first.Status != 200 || !first.At.Equal(time.Date(2026, 12, 25, 3, 0, 1, 0, time.UTC)) {
		t.Errorf("first %+v", first)
	}
	if got[3].IP != "2001:db8::5" || got[3].Status != 404 {
		t.Errorf("ipv6 %+v", got[3])
	}
	if got[4].Path != "" || got[4].Status != 400 {
		t.Errorf("binary request %+v", got[4])
	}
}

func accessLine(ip, path string, status int, at time.Time) string {
	return fmt.Sprintf("%s - - [%s] \"GET %s HTTP/1.1\" %d 10 \"-\" \"t\"\n", ip, at.Format("02/Jan/2006:15:04:05 -0700"), path, status)
}

func TestNginxTraffic(t *testing.T) {
	st := openStore(t)
	log := filepath.Join(t.TempDir(), "access.log")
	write(t, log, accessLine("192.0.2.1", "/old", 200, t0.Add(-time.Hour)))
	r := &Nginx{Paths: []string{log}}
	now := t0
	_, snap := read(t, r, st, now)
	if snap.Traffic == nil || snap.Traffic.Requests1h != 0 || snap.HeartbeatTraffic == nil || snap.HeartbeatTraffic.BaselinePerMin != nil {
		t.Fatalf("first read counted old lines: %+v", snap.Traffic)
	}
	var lines strings.Builder
	for i := 0; i < 30; i++ {
		lines.WriteString(accessLine("203.0.113.7", "/api/sync?page="+fmt.Sprint(i), 200, now.Add(-time.Duration(i)*time.Second)))
	}
	for i := 0; i < 3; i++ {
		lines.WriteString(accessLine("198.51.100.9", "/", 502, now.Add(-10*time.Second)))
	}
	lines.WriteString(accessLine("198.51.100.10", "/login", 404, now.Add(-30*time.Minute)))
	write(t, log, lines.String())
	_, snap = read(t, r, st, now.Add(90*time.Second))
	tr := snap.Traffic
	if tr.Requests1h != 34 || tr.Status.S2xx != 30 || tr.Status.S5xx != 3 || tr.Status.S4xx != 1 {
		t.Fatalf("traffic %+v", tr)
	}
	if tr.TopIPs[0] != (contract.IPCount{IP: "203.0.113.7", Count: 30}) || tr.TopPaths[0] != (contract.PathCount{Path: "/api/sync", Count: 30}) {
		t.Errorf("top %+v %+v", tr.TopIPs, tr.TopPaths)
	}
	hb := snap.HeartbeatTraffic
	if hb.Requests5m != 33 || hb.Errors5xx5m != 3 {
		t.Errorf("heartbeat traffic %+v", hb)
	}
}

func TestNginxSnapshotMatchesContract(t *testing.T) {
	st := openStore(t)
	log := filepath.Join(t.TempDir(), "access.log")
	write(t, log, "")
	r := &Nginx{Paths: []string{log}}
	read(t, r, st, t0)
	write(t, log, accessLine("203.0.113.7", "/", 200, t0))
	_, snap := read(t, r, st, t0.Add(time.Second))
	snap.V, snap.Services, snap.Apps = 1, []contract.Service{}, []contract.App{}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	contracttest.AssertShape(t, b, "snapshot.json")
}

func TestNginxMissingDefaultLogIsQuiet(t *testing.T) {
	st := openStore(t)
	r := &Nginx{Paths: []string{filepath.Join(t.TempDir(), "access.log")}, Optional: true}
	evs, snap := read(t, r, st, t0)
	if len(evs) != 0 || snap.Traffic != nil || snap.HeartbeatTraffic != nil {
		t.Fatalf("traffic without a log: %+v", snap.Traffic)
	}
	r = &Nginx{Paths: []string{filepath.Join(t.TempDir(), "named.log")}}
	var s contract.Snapshot
	if _, err := r.Read(t.Context(), st, t0, &s); err == nil {
		t.Error("a configured log that is missing must be reported")
	}
}

func TestNginxCloudflareNote(t *testing.T) {
	st := openStore(t)
	log := filepath.Join(t.TempDir(), "access.log")
	write(t, log, "")
	r := &Nginx{Paths: []string{log}}
	read(t, r, st, t0)
	var lines strings.Builder
	for i := 0; i < 120; i++ {
		lines.WriteString(accessLine("172.70.1.2", "/", 200, t0))
	}
	write(t, log, lines.String())
	read(t, r, st, t0.Add(time.Second))
	if n := r.Notes(); len(n) != 1 || !strings.Contains(n[0], "real_ip_header CF-Connecting-IP") {
		t.Fatalf("notes %v", n)
	}
}

func TestNginxKeysPerMinuteAreBounded(t *testing.T) {
	st := openStore(t)
	log := filepath.Join(t.TempDir(), "access.log")
	write(t, log, "")
	r := &Nginx{Paths: []string{log}}
	read(t, r, st, t0)
	var lines strings.Builder
	for i := 0; i < 3*maxKeysPerMinute; i++ {
		lines.WriteString(accessLine(fmt.Sprintf("10.0.%d.%d", i/256, i%256), fmt.Sprintf("/p%d", i), 200, t0))
	}
	write(t, log, lines.String())
	_, snap := read(t, r, st, t0.Add(time.Second))
	m := r.slot(t0.Unix() / 60 * 60)
	if len(m.ips) != maxKeysPerMinute || len(m.paths) != maxKeysPerMinute || snap.Traffic.Requests1h != 3*maxKeysPerMinute {
		t.Errorf("ips %d paths %d total %d", len(m.ips), len(m.paths), snap.Traffic.Requests1h)
	}
}

func BenchmarkNginxRead(b *testing.B) {
	line := []byte(`203.0.113.7 - - [25/Dec/2026:10:00:01 +0700] "GET /api/sync?page=3 HTTP/1.1" 200 512 "https://example.com/" "Mozilla/5.0 (X11; Linux x86_64)"`)
	b.SetBytes(int64(len(line) + 1))
	for b.Loop() {
		if _, ok := ParseAccess(line); !ok {
			b.Fatal("not parsed")
		}
	}
}

// BenchmarkNginxReaderBudget reads one full per-sample budget (4 MB) of
// access log through the reader, SQLite included. At one sample a minute,
// the time per op divided by 60 s is the CPU share of a busy log.
func BenchmarkNginxReaderBudget(b *testing.B) {
	st := openStore(b)
	log := filepath.Join(b.TempDir(), "access.log")
	f, _ := os.Create(log)
	var size int64
	for i := 0; size < logtail.DefaultMaxBytes; i++ {
		n, _ := f.WriteString(accessLine(fmt.Sprintf("10.0.%d.%d", i%7, i%250), fmt.Sprintf("/api/item/%d", i%400), 200+(i%4)*100, t0.Add(-time.Duration(i%3000)*time.Second)))
		size += int64(n)
	}
	f.Close()
	fi, _ := os.Stat(log)
	ino := fi.Sys().(*syscall.Stat_t).Ino
	b.SetBytes(size)
	for b.Loop() {
		st.SetPosition(b.Context(), "file:nginx:"+log, store.LogPosition{Inode: ino})
		r := &Nginx{Paths: []string{log}}
		var snap contract.Snapshot
		if _, err := r.Read(b.Context(), st, t0, &snap); err != nil || snap.Traffic == nil {
			b.Fatal(err)
		}
	}
}

// TestTrafficSpikeFromSyntheticLog writes a week of steady traffic (2
// requests a minute) and then a burst, reading the log every simulated hour
// like the collector would. No request leaves the test.
func TestTrafficSpikeFromSyntheticLog(t *testing.T) {
	st := openStore(t)
	log := filepath.Join(t.TempDir(), "access.log")
	write(t, log, "")
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	r := &Nginx{Paths: []string{log}}
	read(t, r, st, start)
	now := start
	for h := 0; h < 7*24; h++ {
		var b strings.Builder
		for s := 0; s < 3600; s += 30 {
			b.WriteString(accessLine("198.51.100.1", "/", 200, now.Add(time.Duration(s)*time.Second)))
		}
		write(t, log, b.String())
		now = now.Add(time.Hour)
		_, snap := read(t, r, st, now)
		if h < 7*24-1 && snap.HeartbeatTraffic.BaselinePerMin != nil {
			t.Fatalf("baseline after %d hours", h+1)
		}
	}
	_, snap := read(t, r, st, now.Add(time.Minute))
	base := snap.HeartbeatTraffic.BaselinePerMin
	if base == nil || *base != 2 {
		t.Fatalf("baseline after 7 days = %v", base)
	}
	// A burst of 6,500 requests over the last 5 minutes: 1,300 a minute.
	var b strings.Builder
	burstEnd := now.Add(5 * time.Minute)
	for i := 0; i < 6500; i++ {
		b.WriteString(accessLine(fmt.Sprintf("203.0.113.%d", i%200), "/promo", 200, burstEnd.Add(-time.Duration(i%290)*time.Second)))
	}
	write(t, log, b.String())
	_, snap = read(t, r, st, burstEnd)
	ht := snap.HeartbeatTraffic
	perMin := float64(ht.Requests5m) / 5
	if ht.Requests5m < 6400 || perMin <= 1000 || perMin <= 5**ht.BaselinePerMin {
		t.Fatalf("burst not seen as a spike: %+v (baseline %v)", ht, *ht.BaselinePerMin)
	}
	if snap.Traffic.TopPaths[0].Path != "/promo" {
		t.Errorf("top paths %+v", snap.Traffic.TopPaths)
	}
}
