package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/fndiamd/aveska-collector/internal/install"
)

var errNoHost = errors.New("no host in tests")

// Tests never touch the real system: every admin command gets this stub.
func init() {
	newHost = func(io.Writer) (*install.Host, error) { return nil, errNoHost }
}

func TestParseMixed(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "")
	pos, err := parseMixed(fs, []string{"add", "ssh-ed25519 AAAA x", "--dry-run"})
	if err != nil || !*dry || len(pos) != 2 || pos[1] != "ssh-ed25519 AAAA x" {
		t.Fatalf("pos = %q dry = %v err = %v", pos, *dry, err)
	}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := parseMixed(fs, []string{"add", "--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestAdminUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"install", "extra"},
		{"install", "--bogus"},
		{"uninstall", "now"},
		{"key"},
		{"key", "add"},
		{"key", "add", "a", "b"},
		{"key", "list", "x"},
		{"key", "list", "--dry-run"},
		{"key", "remove"},
		{"key", "rotate", "x"},
		{"doctor", "x"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, noEnv, &out, &errOut); code != 2 {
			t.Errorf("run(%q) = %d, want 2 (stderr %q)", args, code, errOut.String())
		}
	}
}

func TestAdminCommandsReachHost(t *testing.T) {
	for _, args := range [][]string{
		{"install", "--key", "ssh-ed25519 AAAA", "--services", "nginx,mysql", "--dry-run"},
		{"uninstall", "--purge", "--dry-run"},
		{"key", "add", "ssh-ed25519 AAAA", "--dry-run"},
		{"key", "list"},
		{"key", "remove", "SHA256:x"},
		{"doctor"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, noEnv, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), errNoHost.Error()) {
			t.Errorf("run(%q) = %d, stderr %q", args, code, errOut.String())
		}
	}
}

func TestSplitList(t *testing.T) {
	if got := splitList(" nginx, ,mysql "); strings.Join(got, "|") != "nginx|mysql" {
		t.Fatalf("got %q", got)
	}
	if got := splitList(""); got == nil || len(got) != 0 {
		t.Fatalf("empty list = %#v", got)
	}
}
