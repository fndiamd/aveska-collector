package logread

import (
	"context"
	"regexp"
	"strconv"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/journal"
	"github.com/fndiamd/aveska-collector/internal/store"
)

const oomKey = "journal:kernel"

// KernelMatches select kernel messages in every boot, unlike `journalctl -k`
// which only shows the current one.
var KernelMatches = []string{"_TRANSPORT=kernel"}

// reOOM matches the global and the cgroup OOM killer:
//
//	Out of memory: Killed process 1234 (php-fpm8.3) total-vm:...
//	Memory cgroup out of memory: Killed process 1234 (node) total-vm:...
var reOOM = regexp.MustCompile(`(?i:out of memory): Killed process (\d+) \(([^)]{1,64})\)`)

func parseOOM(msg string) (pid int, process string, ok bool) {
	m := reOOM.FindStringSubmatch(msg)
	if m == nil {
		return 0, "", false
	}
	pid, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, "", false
	}
	return pid, m[2], true
}

// OOM reports processes the kernel killed for lack of memory.
type OOM struct {
	Journal    journal.Reader
	MaxEntries int
}

// Name implements Reader.
func (r *OOM) Name() string { return "oom" }

// Read implements Reader. It fills nothing in the snapshot.
func (r *OOM) Read(ctx context.Context, st *store.Store, now time.Time, _ *contract.Snapshot) ([]contract.Event, error) {
	if r.MaxEntries <= 0 {
		r.MaxEntries = 5000
	}
	pos, found, err := st.Position(ctx, oomKey)
	if err != nil {
		return nil, err
	}
	if !found {
		// Kills before the collector was installed are old news.
		last, ok, err := r.Journal.Last(ctx, KernelMatches)
		if err != nil {
			return nil, err
		}
		pos = store.LogPosition{Offset: now.Unix()}
		if ok {
			pos = store.LogPosition{Cursor: last.Cursor}
		}
		return nil, st.SetPosition(ctx, oomKey, pos)
	}
	q := journal.Query{Matches: KernelMatches, Cursor: pos.Cursor, Max: r.MaxEntries}
	if pos.Cursor == "" {
		q.Since = time.Unix(pos.Offset, 0)
	}
	entries, err := r.Journal.Read(ctx, q)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	var evs []contract.Event
	for _, e := range entries {
		if pid, proc, ok := parseOOM(e.Message); ok {
			evs = append(evs, newEvent(contract.EventOOMKill, e.At, map[string]any{"process": proc, "pid": pid}))
		}
	}
	return evs, st.SetPosition(ctx, oomKey, store.LogPosition{Cursor: entries[len(entries)-1].Cursor})
}
