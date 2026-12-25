// Package journal reads systemd journal entries through `journalctl -o json`.
// The journal file format has no stable pure-Go reader and the collector is
// built without cgo, so the collector asks journalctl, bounded in time and in
// entries, and resumes from the cursor of the last entry it handled.
package journal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

// Entry is one journal record, reduced to the fields the readers use.
type Entry struct {
	Cursor  string
	At      time.Time
	Ident   string
	PID     int
	Message string
}

// Query selects entries. Matches are journalctl FIELD=value arguments;
// several values of one field match any of them. Cursor, when set, starts
// after that entry; otherwise Since applies.
type Query struct {
	Matches []string
	Cursor  string
	Since   time.Time
	// Max stops reading after that many entries. The caller resumes from
	// the cursor of the last one.
	Max int
}

// Reader reads the journal.
type Reader interface {
	Read(ctx context.Context, q Query) ([]Entry, error)
	// Last returns the newest matching entry, or ok false when there is
	// none.
	Last(ctx context.Context, matches []string) (Entry, bool, error)
}

// Journalctl runs the journalctl binary.
type Journalctl struct {
	// Path defaults to "journalctl".
	Path string
	// Timeout bounds one run; DefaultTimeout when zero.
	Timeout time.Duration
}

// DefaultTimeout stops a journalctl that hangs, so a reader never stays
// busy for good.
const DefaultTimeout = time.Minute

func (j Journalctl) path() string {
	if j.Path == "" {
		return "journalctl"
	}
	return j.Path
}

// Read implements Reader.
func (j Journalctl) Read(ctx context.Context, q Query) ([]Entry, error) {
	args := []string{"--no-pager", "--quiet", "--output=json"}
	switch {
	case q.Cursor != "":
		args = append(args, "--after-cursor="+q.Cursor)
	case !q.Since.IsZero():
		args = append(args, "--since=@"+strconv.FormatInt(q.Since.Unix(), 10))
	}
	args = append(args, q.Matches...)
	return j.run(ctx, args, q.Max)
}

// Last implements Reader.
func (j Journalctl) Last(ctx context.Context, matches []string) (Entry, bool, error) {
	args := append([]string{"--no-pager", "--quiet", "--output=json", "--lines=1"}, matches...)
	es, err := j.run(ctx, args, 1)
	if err != nil || len(es) == 0 {
		return Entry{}, false, err
	}
	return es[len(es)-1], true, nil
}

func (j Journalctl) run(ctx context.Context, args []string, max int) ([]Entry, error) {
	timeout := j.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, j.path(), args...)
	cmd.Env = []string{"LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	entries, perr := Parse(out, max)
	stopped := max > 0 && len(entries) >= max
	if stopped {
		cancel() // enough for this round; the rest waits for the next one
	}
	io.Copy(io.Discard, out)
	werr := cmd.Wait()
	if perr != nil {
		return entries, perr
	}
	if werr != nil && !stopped {
		if ctx.Err() != nil {
			return entries, ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(werr, &ee) && ee.ExitCode() == 1 && len(entries) == 0 && stderr.Len() == 0 {
			return nil, nil // journalctl exits 1 when nothing matched on old versions
		}
		return entries, fmt.Errorf("journalctl: %w: %s", werr, stderr.String())
	}
	return entries, nil
}

// raw is the JSON of one entry. MESSAGE is a string, or an array of bytes
// when it is not valid UTF-8.
type raw struct {
	Cursor   string          `json:"__CURSOR"`
	Realtime string          `json:"__REALTIME_TIMESTAMP"`
	Ident    json.RawMessage `json:"SYSLOG_IDENTIFIER"`
	PID      json.RawMessage `json:"_PID"`
	Message  json.RawMessage `json:"MESSAGE"`
}

func text(b json.RawMessage) string {
	if len(b) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	var bs []byte
	var nums []int
	if json.Unmarshal(b, &nums) == nil {
		for _, n := range nums {
			bs = append(bs, byte(n))
		}
		return string(bs)
	}
	return ""
}

// maxLine bounds one JSON entry; longer entries are skipped.
const maxLine = 256 << 10

// Parse reads journalctl JSON lines, at most max entries when max > 0.
// Lines longer than maxLine are skipped, so one huge entry cannot stop the
// reader.
func Parse(r io.Reader, max int) ([]Entry, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var out []Entry
	var line []byte
	tooLong := false
	for {
		part, isPrefix, err := br.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		if !tooLong {
			line = append(line, part...)
			tooLong = len(line) > maxLine
		}
		if isPrefix {
			continue
		}
		if !tooLong {
			if e, ok := decode(line); ok {
				out = append(out, e)
				if max > 0 && len(out) >= max {
					return out, nil
				}
			}
		}
		line, tooLong = line[:0], false
	}
}

func decode(b []byte) (Entry, bool) {
	var e raw
	if err := json.Unmarshal(b, &e); err != nil || e.Cursor == "" {
		return Entry{}, false
	}
	us, _ := strconv.ParseInt(e.Realtime, 10, 64)
	pid, _ := strconv.Atoi(text(e.PID))
	return Entry{
		Cursor:  e.Cursor,
		At:      time.UnixMicro(us),
		Ident:   text(e.Ident),
		PID:     pid,
		Message: text(e.Message),
	}, true
}

type limitedBuffer struct{ b []byte }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := 512 - len(l.b); room > 0 {
		l.b = append(l.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (l *limitedBuffer) Len() int       { return len(l.b) }
func (l *limitedBuffer) String() string { return string(l.b) }
