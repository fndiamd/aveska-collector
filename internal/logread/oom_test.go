package logread

import (
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
)

func TestOOMReportsNewKillsOnly(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{}
	j.add(t0.Add(-time.Hour), "kernel", 0, "Out of memory: Killed process 1 (old) total-vm:1kB")
	r := &OOM{Journal: j}
	if evs, _ := read(t, r, st, t0); len(evs) != 0 {
		t.Fatalf("kill before install reported: %+v", evs)
	}
	j.addFixture(t, "kernel.txt", t0.Add(time.Second))
	evs, _ := read(t, r, st, t0.Add(time.Minute))
	if len(evs) != 2 {
		t.Fatalf("events %+v", evs)
	}
	if e := evs[0]; e.Type != contract.EventOOMKill || e.Data["process"] != "php-fpm8.3" || e.Data["pid"] != 48211 || e.At != t0.Add(3*time.Second).Unix() {
		t.Errorf("event %+v", e)
	}
	if evs[1].Data["process"] != "node" {
		t.Errorf("cgroup kill %+v", evs[1])
	}
	if evs, _ := read(t, r, st, t0.Add(2*time.Minute)); len(evs) != 0 {
		t.Errorf("read twice: %+v", evs)
	}
	if q := j.queries[len(j.queries)-1]; q.Matches[0] != "_TRANSPORT=kernel" {
		t.Errorf("query %+v", q)
	}
}

func TestOOMEmptyJournalStartsNow(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{}
	r := &OOM{Journal: j}
	read(t, r, st, t0)
	j.add(t0.Add(time.Second), "kernel", 0, "Out of memory: Killed process 9 (mysqld) total-vm:1kB")
	if evs, _ := read(t, r, st, t0.Add(time.Minute)); len(evs) != 1 || evs[0].Data["process"] != "mysqld" {
		t.Fatalf("events %+v", evs)
	}
}
