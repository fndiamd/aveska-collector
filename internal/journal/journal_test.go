package journal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample = `{"__CURSOR":"s=a;i=1","__REALTIME_TIMESTAMP":"1798109340123456","SYSLOG_IDENTIFIER":"sshd-session","_PID":"4242","MESSAGE":"Accepted publickey for deploy from 192.0.2.10 port 51234 ssh2: ED25519 SHA256:x"}
not json
{"__CURSOR":"s=a;i=2","__REALTIME_TIMESTAMP":"1798109341000000","SYSLOG_IDENTIFIER":"kernel","MESSAGE":[79,79,77,255]}
{"__REALTIME_TIMESTAMP":"1","MESSAGE":"no cursor"}
{"__CURSOR":"s=a;i=3","__REALTIME_TIMESTAMP":"1798109342000000","MESSAGE":null}
`

func TestParse(t *testing.T) {
	es, err := Parse(strings.NewReader(sample), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 3 {
		t.Fatalf("got %d entries", len(es))
	}
	e := es[0]
	if e.Cursor != "s=a;i=1" || e.Ident != "sshd-session" || e.PID != 4242 || !e.At.Equal(time.UnixMicro(1798109340123456)) {
		t.Errorf("entry %+v", e)
	}
	if es[1].Message != "OOM\xff" {
		t.Errorf("byte array message = %q", es[1].Message)
	}
	if es[2].Message != "" {
		t.Errorf("null message = %q", es[2].Message)
	}
	if es, _ := Parse(strings.NewReader(sample), 2); len(es) != 2 {
		t.Errorf("max not applied: %d", len(es))
	}
}

func TestParseSkipsHugeLine(t *testing.T) {
	huge := `{"__CURSOR":"big","MESSAGE":"` + strings.Repeat("x", maxLine+10) + `"}` + "\n"
	es, err := Parse(strings.NewReader(huge+sample), 0)
	if err != nil || len(es) != 3 || es[0].Cursor != "s=a;i=1" {
		t.Fatalf("entries %d err %v", len(es), err)
	}
}

// fakeJournalctl writes a script that records its arguments and prints out.
func fakeJournalctl(t *testing.T, out string, exit int) (Journalctl, string) {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "out.json")
	os.WriteFile(data, []byte(out), 0o600)
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ncat " + data + "\nexit " + string(rune('0'+exit)) + "\n"
	p := filepath.Join(dir, "journalctl")
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return Journalctl{Path: p}, argsFile
}

func TestJournalctlArguments(t *testing.T) {
	j, argsFile := fakeJournalctl(t, sample, 0)
	ctx := context.Background()
	es, err := j.Read(ctx, Query{Matches: []string{"SYSLOG_IDENTIFIER=sshd", "SYSLOG_IDENTIFIER=sshd-session"}, Cursor: "s=a;i=0"})
	if err != nil || len(es) != 3 {
		t.Fatalf("entries %d err %v", len(es), err)
	}
	args, _ := os.ReadFile(argsFile)
	want := "--no-pager\n--quiet\n--output=json\n--after-cursor=s=a;i=0\nSYSLOG_IDENTIFIER=sshd\nSYSLOG_IDENTIFIER=sshd-session\n"
	if string(args) != want {
		t.Errorf("args:\n%s", args)
	}
	j.Read(ctx, Query{Matches: []string{"_TRANSPORT=kernel"}, Since: time.Unix(1700000000, 0)})
	args, _ = os.ReadFile(argsFile)
	if !strings.Contains(string(args), "--since=@1700000000\n") {
		t.Errorf("since args:\n%s", args)
	}
	last, ok, err := j.Last(ctx, []string{"_TRANSPORT=kernel"})
	if err != nil || !ok || last.Cursor != "s=a;i=1" {
		t.Errorf("last %+v ok %v err %v", last, ok, err)
	}
}

func TestJournalctlStopsAtMax(t *testing.T) {
	j, _ := fakeJournalctl(t, strings.Repeat(sample, 50), 0)
	es, err := j.Read(context.Background(), Query{Max: 10})
	if err != nil || len(es) != 10 {
		t.Fatalf("entries %d err %v", len(es), err)
	}
}

func TestJournalctlFailure(t *testing.T) {
	j, _ := fakeJournalctl(t, "", 3)
	if _, err := j.Read(context.Background(), Query{}); err == nil {
		t.Fatal("exit 3 not reported")
	}
	if _, err := (Journalctl{Path: "/nonexistent/journalctl"}).Read(context.Background(), Query{}); err == nil {
		t.Fatal("missing binary not reported")
	}
}

func TestJournalctlTimeout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "journalctl")
	os.WriteFile(p, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700)
	start := time.Now()
	if _, err := (Journalctl{Path: p, Timeout: 200 * time.Millisecond}).Read(context.Background(), Query{}); err == nil {
		t.Fatal("hung journalctl not reported")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %v", d)
	}
}
