// Package contracttest checks JSON output against the examples in contracts/.
package contracttest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// Load returns the bytes of contracts/<name>, found by walking up to go.mod.
func Load(t testing.TB, name string) []byte {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			b, err := os.ReadFile(filepath.Join(dir, "contracts", name))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// AssertShape fails unless got has the same keys and value types as the
// contract example. A null in got matches any type, since unreadable values
// are null. Arrays are compared by their first element when both have one.
func AssertShape(t testing.TB, got []byte, contractName string) {
	t.Helper()
	var want, have any
	if err := json.Unmarshal(Load(t, contractName), &want); err != nil {
		t.Fatalf("contract %s: %v", contractName, err)
	}
	if err := json.Unmarshal(got, &have); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	for _, e := range Diff("$", want, have) {
		t.Errorf("%s: %s", contractName, e)
	}
}

// Diff lists shape differences between want and have.
func Diff(path string, want, have any) []string {
	if have == nil {
		return nil
	}
	var out []string
	switch w := want.(type) {
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: want object, got %T", path, have)}
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			hv, ok := h[k]
			if !ok {
				out = append(out, fmt.Sprintf("%s.%s: missing", path, k))
				continue
			}
			out = append(out, Diff(path+"."+k, w[k], hv)...)
		}
		for k := range h {
			if _, ok := w[k]; !ok {
				out = append(out, fmt.Sprintf("%s.%s: not in contract", path, k))
			}
		}
	case []any:
		h, ok := have.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: want array, got %T", path, have)}
		}
		if len(w) > 0 {
			for i, hv := range h {
				out = append(out, Diff(fmt.Sprintf("%s[%d]", path, i), w[0], hv)...)
			}
		}
	case nil:
		// The contract allows anything here.
	default:
		if fmt.Sprintf("%T", want) != fmt.Sprintf("%T", have) {
			out = append(out, fmt.Sprintf("%s: want %T, got %T", path, want, have))
		}
	}
	return out
}
