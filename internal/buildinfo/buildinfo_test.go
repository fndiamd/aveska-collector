package buildinfo

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func keys(t *testing.T, data []byte) []string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestCollectorVersionMatchesContract(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "contracts", "version.json"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteJSON(&buf, CollectorVersion{V: ContractVersion, Collector: Version}); err != nil {
		t.Fatal(err)
	}
	if got, exp := keys(t, buf.Bytes()), keys(t, want); !reflect.DeepEqual(got, exp) {
		t.Fatalf("keys = %v, contract = %v", got, exp)
	}
	var c CollectorVersion
	if err := json.Unmarshal(want, &c); err != nil {
		t.Fatal(err)
	}
	if c.V != ContractVersion {
		t.Fatalf("contract v = %d, ContractVersion = %d", c.V, ContractVersion)
	}
}
