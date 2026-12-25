package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/logread"
)

func noEnv(string) (string, bool) { return "", false }

func envWith(cmd string) lookupEnv {
	return func(k string) (string, bool) {
		if k == "SSH_ORIGINAL_COMMAND" {
			return cmd, true
		}
		return "", false
	}
}

func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, noEnv, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var v buildinfo.CollectorVersion
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if v.V != 1 || v.Collector != buildinfo.Version {
		t.Fatalf("got %+v", v)
	}
}

func TestRunRejectsOtherArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"version", "extra"}, {"version;id"}, {"install"}, {"serve", "extra"}} {
		var out, errOut bytes.Buffer
		if code := run(args, noEnv, &out, &errOut); code == 0 {
			t.Errorf("run(%q) exit = 0, want non-zero", args)
		}
		if out.Len() != 0 {
			t.Errorf("run(%q) wrote stdout %q", args, out.String())
		}
	}
}

func TestQueryUsesSSHOriginalCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"query"}, envWith("version"), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	contracttest.AssertShape(t, out.Bytes(), "version.json")

	out.Reset()
	if code := run([]string{"query"}, envWith("version; id"), &out, &errOut); code == 0 {
		t.Error("injected command accepted")
	}
	if !strings.Contains(out.String(), `"unknown_command"`) {
		t.Errorf("out = %s", out.String())
	}
	// No command at all, as with a plain "ssh aveska@host".
	out.Reset()
	if code := run([]string{"query"}, noEnv, &out, &errOut); code == 0 || !strings.Contains(out.String(), "unknown_command") {
		t.Errorf("empty command: %s", out.String())
	}
	if code := run([]string{"query", "snapshot"}, envWith("version"), &out, &errOut); code == 0 {
		t.Error("arguments together with SSH_ORIGINAL_COMMAND must be rejected")
	}
}

// TestServeAndQuery builds the binary, runs serve against the host, then
// queries the database it wrote.
func TestServeAndQuery(t *testing.T) {
	if _, err := os.Stat("/proc/stat"); err != nil {
		t.Skip("needs Linux /proc")
	}
	if testing.Short() {
		t.Skip("short")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "aveska")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	db := filepath.Join(dir, "metrics.db")
	cfg := filepath.Join(dir, "config.json")
	os.WriteFile(cfg, []byte(`{"services":["aveska-test-missing"]}`), 0o600)

	serve := exec.Command(bin, "serve", "--db", db, "--config", cfg, "--interval", "1s")
	var logs bytes.Buffer
	serve.Stderr = &logs
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	if err := serve.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := serve.Wait(); err != nil {
		t.Fatalf("serve exited with %v\n%s", err, logs.String())
	}

	q := func(cmd string) []byte {
		c := exec.Command(bin, "query", "--db", db)
		c.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND="+cmd)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("query %q: %v\n%s", cmd, err, out)
		}
		return out
	}
	snap := q("snapshot")
	contracttest.AssertShape(t, snap, "snapshot.json")
	var s struct {
		Resources struct {
			CPU *float64 `json:"cpu"`
			RAM *float64 `json:"ram"`
		} `json:"resources"`
	}
	json.Unmarshal(snap, &s)
	if s.Resources.CPU == nil || s.Resources.RAM == nil {
		t.Errorf("cpu or ram missing after two samples: %s", snap)
	}
	contracttest.AssertShape(t, q("history cpu 1h"), "history.json")

	// doctor reads what the log readers did from the state folder.
	st, err := logread.ReadStatus(filepath.Join(dir, logread.StatusFile))
	if err != nil {
		t.Fatalf("reader status not written: %v", err)
	}
	names := map[string]bool{}
	for _, r := range st.Readers {
		names[r.Name] = true
	}
	for _, want := range []string{"ssh", "oom", "apps", "nginx"} {
		if !names[want] {
			t.Errorf("reader %s missing from %+v", want, st.Readers)
		}
	}
}
