package logread

import (
	"context"
	"net/netip"
	"regexp"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/journal"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// SSH limits from docs/02-kontrak-data.md.
const (
	BurstThreshold = 20
	BurstWindow    = 5 * time.Minute
	BurstRepeat    = 30 * time.Minute
	// SeedWindow is how far back the journal is read on the first run to
	// learn the addresses that already log in.
	SeedWindow = 30 * 24 * time.Hour
	seedMax    = 20000
	sshKey     = "journal:ssh"
)

// SSHMatches select the OpenSSH daemon. OpenSSH 9.8 and later log
// authentication from a separate sshd-session process.
var SSHMatches = []string{"SYSLOG_IDENTIFIER=sshd", "SYSLOG_IDENTIFIER=sshd-session"}

type sshKind int

const (
	sshAccepted sshKind = iota + 1
	sshFailed
	sshPreauthClose
)

type sshLine struct {
	kind   sshKind
	method string
	user   string
	ip     string
}

var (
	reAccepted = regexp.MustCompile(`^Accepted (\S+) for (\S+) from (\S+) port \d+`)
	reFailed   = regexp.MustCompile(`^Failed (\S+) for (?:invalid user )?(\S*) from (\S+) port \d+`)
	rePreauth  = regexp.MustCompile(`^(?:Connection closed|Disconnected) (?:by|from) (?:authenticating|invalid) user (\S*) (\S+) port \d+ \[preauth\]`)
)

func validIP(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return a.WithZone("").Unmap().String(), true
}

// parseSSH recognises the OpenSSH lines that matter: a successful login, a
// failed attempt, and a connection closed before login.
func parseSSH(msg string) (sshLine, bool) {
	var l sshLine
	var m []string
	switch {
	case len(msg) > 9 && msg[:9] == "Accepted ":
		m = reAccepted.FindStringSubmatch(msg)
		if m == nil {
			return l, false
		}
		l = sshLine{kind: sshAccepted, method: m[1], user: m[2], ip: m[3]}
	case len(msg) > 7 && msg[:7] == "Failed ":
		m = reFailed.FindStringSubmatch(msg)
		if m == nil {
			return l, false
		}
		l = sshLine{kind: sshFailed, method: m[1], user: m[2], ip: m[3]}
	default:
		m = rePreauth.FindStringSubmatch(msg)
		if m == nil {
			return l, false
		}
		l = sshLine{kind: sshPreauthClose, user: m[1], ip: m[2]}
	}
	ip, ok := validIP(l.ip)
	if !ok {
		return sshLine{}, false
	}
	l.ip = ip
	return l, true
}

// SSH reads OpenSSH logins from journald.
type SSH struct {
	Journal journal.Reader
	// SelfUser is the account the phone app logs in with; its logins are
	// the app's own polling and are not reported.
	SelfUser string
	// MaxEntries bounds one Read.
	MaxEntries int

	failedPIDs map[int]bool
	lastBurst  map[string]time.Time
}

// Name implements Reader.
func (r *SSH) Name() string { return "ssh" }

// Read implements Reader.
func (r *SSH) Read(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) ([]contract.Event, error) {
	snap.Security = contract.Security{}
	evs, err := r.read(ctx, st, now)
	if err != nil {
		return nil, err
	}
	since := now.Add(-24 * time.Hour).Unix()
	total, top, err := st.FailedLogins(ctx, since)
	if err != nil {
		return evs, err
	}
	last, err := st.LastLogin(ctx)
	if err != nil {
		return evs, err
	}
	snap.Security.FailedLogins24h = ptr(total)
	if top != "" {
		snap.Security.TopFailedIP = ptr(top)
	}
	snap.Security.LastLogin = last
	return evs, nil
}

func (r *SSH) read(ctx context.Context, st *store.Store, now time.Time) ([]contract.Event, error) {
	if r.failedPIDs == nil {
		r.failedPIDs = map[int]bool{}
		r.lastBurst = map[string]time.Time{}
	}
	if r.MaxEntries <= 0 {
		r.MaxEntries = 5000
	}
	pos, found, err := st.Position(ctx, sshKey)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, r.seed(ctx, st, now)
	}
	q := journal.Query{Matches: SSHMatches, Cursor: pos.Cursor, Max: r.MaxEntries}
	if pos.Cursor == "" {
		q.Since = time.Unix(pos.Offset, 0)
	}
	entries, err := r.Journal.Read(ctx, q)
	if err != nil {
		return nil, err
	}
	var evs []contract.Event
	failed := map[store.MinuteIP]int{}
	for _, e := range entries {
		l, ok := parseSSH(e.Message)
		if !ok {
			continue
		}
		switch l.kind {
		case sshAccepted:
			delete(r.failedPIDs, e.PID)
			if l.user == r.SelfUser {
				continue
			}
			isNew, err := st.RecordLogin(ctx, e.At.Unix(), l.user, l.ip)
			if err != nil {
				return nil, err
			}
			evs = append(evs, newEvent(contract.EventSSHLogin, e.At, map[string]any{"user": l.user, "ip": l.ip, "newIp": isNew}))
		case sshFailed:
			r.failedPIDs[e.PID] = true
			failed[store.MinuteIP{Minute: e.At.Unix() / 60 * 60, IP: l.ip}]++
		case sshPreauthClose:
			// A closed connection counts only when it logged no failed
			// attempt, so a password guess is not counted twice. Key-only
			// scanners log nothing but this line.
			if r.failedPIDs[e.PID] {
				delete(r.failedPIDs, e.PID)
				continue
			}
			failed[store.MinuteIP{Minute: e.At.Unix() / 60 * 60, IP: l.ip}]++
		}
	}
	if len(r.failedPIDs) > 10000 {
		r.failedPIDs = map[int]bool{}
	}
	if err := st.AddFailedLogins(ctx, failed); err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		if err := st.SetPosition(ctx, sshKey, store.LogPosition{Cursor: entries[len(entries)-1].Cursor}); err != nil {
			return nil, err
		}
	}
	bursts, err := r.bursts(ctx, st, now)
	return append(evs, bursts...), err
}

// bursts reports addresses with more than BurstThreshold failed attempts in
// BurstWindow, each at most once per BurstRepeat.
func (r *SSH) bursts(ctx context.Context, st *store.Store, now time.Time) ([]contract.Event, error) {
	byIP, err := st.FailedByIP(ctx, now.Add(-BurstWindow).Unix()/60*60)
	if err != nil {
		return nil, err
	}
	var evs []contract.Event
	for ip, n := range byIP {
		if n <= BurstThreshold || now.Sub(r.lastBurst[ip]) < BurstRepeat {
			continue
		}
		r.lastBurst[ip] = now
		evs = append(evs, newEvent(contract.EventSSHFailedBurst, now, map[string]any{"ip": ip, "count": n, "windowSec": int(BurstWindow / time.Second)}))
	}
	for ip, t := range r.lastBurst {
		if now.Sub(t) >= BurstRepeat {
			delete(r.lastBurst, ip)
		}
	}
	return evs, nil
}

// seed runs once: it records the logins of SeedWindow without events, so
// their addresses are not reported as new and the last login is known, and
// starts reading after the newest entry.
func (r *SSH) seed(ctx context.Context, st *store.Store, now time.Time) error {
	last, ok, err := r.Journal.Last(ctx, SSHMatches)
	if err != nil {
		return err
	}
	pos := store.LogPosition{Offset: now.Unix()}
	if ok {
		pos = store.LogPosition{Cursor: last.Cursor}
		entries, err := r.Journal.Read(ctx, journal.Query{Matches: SSHMatches, Since: now.Add(-SeedWindow), Max: seedMax})
		if err != nil {
			return err
		}
		for _, e := range entries {
			if l, ok := parseSSH(e.Message); ok && l.kind == sshAccepted && l.user != r.SelfUser {
				if _, err := st.RecordLogin(ctx, e.At.Unix(), l.user, l.ip); err != nil {
					return err
				}
			}
		}
	}
	return st.SetPosition(ctx, sshKey, pos)
}
