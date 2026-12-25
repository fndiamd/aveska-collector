package logread

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/journal"
	"github.com/fndiamd/aveska-collector/internal/store"
)

var t0 = time.Unix(1798109400, 0).UTC()

// fakeJournal keeps entries in memory; cursors are "c<index>".
type fakeJournal struct {
	entries []journal.Entry
	err     error
	queries []journal.Query
}

func (f *fakeJournal) add(at time.Time, ident string, pid int, msg string) {
	f.entries = append(f.entries, journal.Entry{Cursor: fmt.Sprintf("c%d", len(f.entries)), At: at, Ident: ident, PID: pid, Message: msg})
}

// addFixture appends "ident|pid|message" lines, one second apart.
func (f *fakeJournal) addFixture(t *testing.T, name string, at time.Time) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		parts := strings.SplitN(line, "|", 3)
		pid, _ := strconv.Atoi(parts[1])
		f.add(at.Add(time.Duration(i)*time.Second), parts[0], pid, parts[2])
	}
}

func (f *fakeJournal) Read(_ context.Context, q journal.Query) ([]journal.Entry, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return nil, f.err
	}
	start := 0
	if q.Cursor != "" {
		n, _ := strconv.Atoi(strings.TrimPrefix(q.Cursor, "c"))
		start = n + 1
	}
	var out []journal.Entry
	for _, e := range f.entries[min(start, len(f.entries)):] {
		if q.Cursor == "" && e.At.Before(q.Since) {
			continue
		}
		out = append(out, e)
		if q.Max > 0 && len(out) >= q.Max {
			break
		}
	}
	return out, nil
}

func (f *fakeJournal) Last(context.Context, []string) (journal.Entry, bool, error) {
	if f.err != nil {
		return journal.Entry{}, false, f.err
	}
	if len(f.entries) == 0 {
		return journal.Entry{}, false, nil
	}
	return f.entries[len(f.entries)-1], true, nil
}

func openStore(t testing.TB) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func read(t *testing.T, r Reader, st *store.Store, now time.Time) ([]contract.Event, contract.Snapshot) {
	t.Helper()
	var snap contract.Snapshot
	evs, err := r.Read(context.Background(), st, now, &snap)
	if err != nil {
		t.Fatal(err)
	}
	return evs, snap
}

func types(evs []contract.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func TestParseSSH(t *testing.T) {
	cases := []struct {
		msg  string
		want sshLine
	}{
		{"Accepted publickey for deploy from 203.0.113.5 port 51234 ssh2: ED25519 SHA256:x", sshLine{sshAccepted, "publickey", "deploy", "203.0.113.5"}},
		{"Accepted keyboard-interactive/pam for root from 2001:db8::1 port 2 ssh2", sshLine{sshAccepted, "keyboard-interactive/pam", "root", "2001:db8::1"}},
		{"Failed password for invalid user  from 192.0.2.1 port 3 ssh2", sshLine{sshFailed, "password", "", "192.0.2.1"}},
		{"Failed none for invalid user x from 192.0.2.1 port 3 ssh2", sshLine{sshFailed, "none", "x", "192.0.2.1"}},
		{"Connection closed by invalid user  192.0.2.1 port 3 [preauth]", sshLine{sshPreauthClose, "", "", "192.0.2.1"}},
	}
	for _, c := range cases {
		got, ok := parseSSH(c.msg)
		if !ok || got != c.want {
			t.Errorf("parseSSH(%q) = %+v %v", c.msg, got, ok)
		}
	}
	for _, msg := range []string{
		"Invalid user admin from 192.0.2.44 port 1",
		"Received disconnect from 192.0.2.1 port 3:11: Bye Bye [preauth]",
		"Accepted publickey for x from host.example port 1 ssh2",
		"Connection closed by 192.0.2.1 port 3 [preauth]",
	} {
		if l, ok := parseSSH(msg); ok {
			t.Errorf("parseSSH(%q) = %+v", msg, l)
		}
	}
}

func TestSSHFirstRunSeedsWithoutEvents(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{}
	j.addFixture(t, "ssh-old.txt", t0.Add(-48*time.Hour))
	r := &SSH{Journal: j, SelfUser: "aveska"}
	evs, snap := read(t, r, st, t0)
	if len(evs) != 0 {
		t.Fatalf("first run sent %v", types(evs))
	}
	if l := snap.Security.LastLogin; l == nil || l.User != "deploy" || l.IP != "203.0.113.5" {
		t.Errorf("last login from history: %+v", l)
	}
	if *snap.Security.FailedLogins24h != 0 {
		t.Errorf("history counted as failures: %d", *snap.Security.FailedLogins24h)
	}

	// A known address logging in again is not new.
	j.add(t0.Add(time.Minute), "sshd", 5000, "Accepted publickey for deploy from 203.0.113.5 port 1 ssh2")
	evs, _ = read(t, r, st, t0.Add(2*time.Minute))
	if len(evs) != 1 || evs[0].Data["newIp"] != false {
		t.Fatalf("events %+v", evs)
	}
}

func TestSSHOldAndNewOpenSSH(t *testing.T) {
	for _, name := range []string{"ssh-old.txt", "ssh-new.txt"} {
		t.Run(name, func(t *testing.T) {
			st := openStore(t)
			j := &fakeJournal{}
			r := &SSH{Journal: j, SelfUser: "aveska"}
			read(t, r, st, t0) // empty journal: starts from now
			j.addFixture(t, name, t0.Add(time.Second))
			evs, snap := read(t, r, st, t0.Add(time.Minute))
			sec := snap.Security
			switch name {
			case "ssh-old.txt":
				if *sec.FailedLogins24h != 4 || *sec.TopFailedIP != "192.0.2.44" {
					t.Errorf("failed %d top %s", *sec.FailedLogins24h, *sec.TopFailedIP)
				}
				if len(evs) != 1 || evs[0].Data["user"] != "deploy" || evs[0].Data["ip"] != "203.0.113.5" || evs[0].Data["newIp"] != true {
					t.Errorf("events %+v", evs)
				}
			case "ssh-new.txt":
				if *sec.FailedLogins24h != 2 || *sec.TopFailedIP != "2001:db8::7" {
					t.Errorf("failed %d top %s", *sec.FailedLogins24h, *sec.TopFailedIP)
				}
				if len(evs) != 1 || evs[0].Data["user"] != "root" || evs[0].Data["ip"] != "198.51.100.20" {
					t.Errorf("events %+v", evs)
				}
			}
			if sec.LastLogin == nil || sec.LastLogin.User == "aveska" {
				t.Errorf("last login %+v", sec.LastLogin)
			}
			// Nothing is read twice.
			if evs, _ := read(t, r, st, t0.Add(2*time.Minute)); len(evs) != 0 {
				t.Errorf("second read sent %v", types(evs))
			}
		})
	}
}

func TestSSHFailedBurst(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{}
	r := &SSH{Journal: j, SelfUser: "aveska"}
	read(t, r, st, t0)
	for i := 0; i < 20; i++ {
		j.add(t0.Add(time.Duration(i)*5*time.Second), "sshd", 100+i, "Failed password for root from 192.0.2.44 port 1 ssh2")
	}
	if evs, _ := read(t, r, st, t0.Add(2*time.Minute)); len(evs) != 0 {
		t.Fatalf("20 attempts raised %v", types(evs))
	}
	j.add(t0.Add(2*time.Minute), "sshd", 200, "Failed password for root from 192.0.2.44 port 1 ssh2")
	evs, _ := read(t, r, st, t0.Add(3*time.Minute))
	if len(evs) != 1 || evs[0].Type != contract.EventSSHFailedBurst || evs[0].Data["count"] != 21 || evs[0].Data["ip"] != "192.0.2.44" {
		t.Fatalf("events %+v", evs)
	}
	// Repeats wait 30 minutes.
	j.add(t0.Add(3*time.Minute), "sshd", 201, "Failed password for root from 192.0.2.44 port 1 ssh2")
	if evs, _ := read(t, r, st, t0.Add(4*time.Minute)); len(evs) != 0 {
		t.Fatalf("repeated burst %v", types(evs))
	}
}

func TestSSHJournalUnreadable(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{err: fmt.Errorf("permission denied")}
	r := &SSH{Journal: j, SelfUser: "aveska"}
	var snap contract.Snapshot
	if _, err := r.Read(context.Background(), st, t0, &snap); err == nil {
		t.Fatal("error not returned")
	}
	if snap.Security.FailedLogins24h != nil || snap.Security.LastLogin != nil || snap.Security.TopFailedIP != nil {
		t.Errorf("security not null: %+v", snap.Security)
	}
}

func TestSSHReadIsBounded(t *testing.T) {
	st := openStore(t)
	j := &fakeJournal{}
	r := &SSH{Journal: j, SelfUser: "aveska", MaxEntries: 3}
	read(t, r, st, t0)
	for i := 0; i < 7; i++ {
		j.add(t0.Add(time.Second), "sshd", i, "Failed password for root from 192.0.2.1 port 1 ssh2")
	}
	var counts []int
	for i := 0; i < 4; i++ {
		_, snap := read(t, r, st, t0.Add(time.Minute))
		counts = append(counts, *snap.Security.FailedLogins24h)
	}
	if !slices.Equal(counts, []int{3, 6, 7, 7}) {
		t.Errorf("counts per read %v", counts)
	}
	if q := j.queries[len(j.queries)-1]; q.Max != 3 || q.Cursor != "c6" {
		t.Errorf("last query %+v", q)
	}
}
