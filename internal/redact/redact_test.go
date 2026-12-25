package redact

import (
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	cases := []struct{ in, want string }{
		{"user budi@example.com gagal", "user [email] gagal"},
		{"Authorization: Bearer abcdefghijklmnop123", "Authorization: Bearer [token]"},
		{`password=hunter22 user=x`, `password=[sensor] user=x`},
		{`{"password":"s3cr3t \"x\"","name":"a"}`, `{"password":[sensor],"name":"a"}`},
		{`DB_PASSWORD: rahasia`, `DB_PASSWORD: [sensor]`},
		{`api_key='k-123'`, `api_key=[sensor]`},
		{"GET https://example.com/reset?token=abc&email=x", "GET https://example.com/reset?[query]"},
		{`"GET /login?next=/admin HTTP/1.1"`, `"GET /login?[query] HTTP/1.1"`},
		{"mysql://root:pw@db:3306/app", "mysql://[sensor]@db:3306/app"},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", "jwt [token]"},
		{"Class 'App\\Foo' not found", "Class 'App\\Foo' not found"},
	}
	for _, c := range cases {
		if got := String(c.in); got != c.want {
			t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestLine(t *testing.T) {
	if got := Line("first a@b.co\n#0 stack", 100); got != "first [email]" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 200)
	got := Line(long, 301)
	if !strings.HasSuffix(got, "…") || len(got) > 301+len("…") {
		t.Errorf("not cut on a rune boundary: %d bytes", len(got))
	}
	if !strings.HasPrefix(got, "éé") || strings.ContainsRune(got, '�') {
		t.Errorf("broken rune in %q", got)
	}
}
