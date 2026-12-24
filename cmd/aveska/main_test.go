package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
)

func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 {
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
	for _, args := range [][]string{nil, {"serve"}, {"version", "extra"}, {"version;id"}} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code == 0 {
			t.Errorf("run(%q) exit = 0, want non-zero", args)
		}
		if out.Len() != 0 {
			t.Errorf("run(%q) wrote stdout %q", args, out.String())
		}
	}
}
