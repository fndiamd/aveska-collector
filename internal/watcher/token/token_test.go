package token

import (
	"bytes"
	"strings"
	"testing"

	"github.com/fndiamd/aveska-collector/internal/config"
)

func TestNew(t *testing.T) {
	a, b := New(PrefixVPS), New(PrefixVPS)
	if a == b || !strings.HasPrefix(a, "vps_") || len(a) != 47 {
		t.Fatalf("tokens %q %q", a, b)
	}
	if !config.ValidToken(a) {
		t.Errorf("collector rejects watcher token %q", a)
	}
	if bytes.Equal(Hash(a), Hash(b)) || len(Hash(a)) != 32 {
		t.Error("bad hash")
	}
}

func TestFromHeader(t *testing.T) {
	if tok, ok := FromHeader("Bearer vps_abc"); !ok || tok != "vps_abc" {
		t.Errorf("got %q %v", tok, ok)
	}
	for _, h := range []string{"", "Bearer ", "bearer vps_abc", "Basic abc", "Bearer a b", "Bearer " + strings.Repeat("x", 300)} {
		if _, ok := FromHeader(h); ok {
			t.Errorf("FromHeader(%q) accepted", h)
		}
	}
}
