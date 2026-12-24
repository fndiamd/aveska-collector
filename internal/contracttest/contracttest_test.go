package contracttest

import (
	"encoding/json"
	"testing"
)

func TestDiff(t *testing.T) {
	var want, ok, bad any
	json.Unmarshal([]byte(`{"a":1,"b":{"c":"x"},"d":[{"e":true}]}`), &want)
	json.Unmarshal([]byte(`{"a":2,"b":null,"d":[{"e":false},{"e":null}]}`), &ok)
	json.Unmarshal([]byte(`{"a":"2","b":{"c":"x","z":1},"d":[{}]}`), &bad)
	if d := Diff("$", want, ok); len(d) != 0 {
		t.Errorf("unexpected diff: %v", d)
	}
	if d := Diff("$", want, bad); len(d) != 3 {
		t.Errorf("want 3 differences, got %v", d)
	}
}
