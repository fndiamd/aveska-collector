package applog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var wib = time.FixedZone("WIB", 7*3600)

func parseFile(t *testing.T, f Format, name string) []Error {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p := &Parser{Format: f, Loc: wib}
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		p.Line(l)
	}
	return p.Flush()
}

func TestLaravel(t *testing.T) {
	errs := parseFile(t, Laravel, "laravel.log")
	if len(errs) != 5 {
		for _, e := range errs {
			t.Logf("%+v", e)
		}
		t.Fatalf("got %d errors, want 5", len(errs))
	}
	q := errs[0]
	if q.Type != "QueryException" || q.Location != "UserController" {
		t.Errorf("query exception %+v", q)
	}
	if strings.Contains(q.Message, "@") || !strings.Contains(q.Message, "[email]") || strings.Contains(q.Message, "exception") {
		t.Errorf("message not redacted or not cut: %q", q.Message)
	}
	if !q.At.Equal(time.Date(2026, 12, 25, 10, 0, 2, 0, wib)) {
		t.Errorf("time %v", q.At)
	}
	if errs[1].Fingerprint != q.Fingerprint {
		t.Errorf("same error with other values got another fingerprint: %s %s", q.Fingerprint, errs[1].Fingerprint)
	}
	m := errs[2]
	if m.Type != "MaxAttemptsExceededException" || m.Location != "SyncContentJob" || m.Message != `App\Jobs\SyncContentJob has been attempted too many times.` {
		t.Errorf("max attempts %+v", m)
	}
	if !m.At.Equal(time.Date(2026, 12, 25, 3, 0, 4, 0, time.UTC)) {
		t.Errorf("time with offset %v", m.At)
	}
	plain := errs[3]
	if plain.Type != "ERROR" || plain.Location != "" || strings.Contains(plain.Message, "abc123") {
		t.Errorf("plain error %+v", plain)
	}
	if errs[4].Fingerprint != plain.Fingerprint {
		t.Error("plain errors with other numbers differ")
	}
	if plain.Fingerprint == q.Fingerprint || len(q.Fingerprint) != 12 {
		t.Errorf("fingerprints %s %s", plain.Fingerprint, q.Fingerprint)
	}
}

func TestPHP(t *testing.T) {
	errs := parseFile(t, PHP, "debug.log")
	if len(errs) != 4 {
		for _, e := range errs {
			t.Logf("%+v", e)
		}
		t.Fatalf("got %d errors, want 4 (warnings and deprecations ignored)", len(errs))
	}
	u := errs[0]
	if u.Type != "Error" || u.Message != "Call to undefined function wc_get_product()" || u.Location != "plugin:shop-sync" {
		t.Errorf("uncaught %+v", u)
	}
	if !u.At.Equal(time.Date(2026, 12, 25, 3, 0, 3, 0, time.UTC)) {
		t.Errorf("time %v", u.At)
	}
	mem := errs[1]
	if mem.Type != "Fatal error" || mem.Location != "class-wpdb" || !strings.HasPrefix(mem.Message, "Allowed memory size") {
		t.Errorf("memory %+v", mem)
	}
	if p := errs[2]; p.Type != "Parse error" || p.Location != "theme:agency" {
		t.Errorf("parse error %+v", p)
	}
	fpm := errs[3]
	if fpm.Fingerprint != mem.Fingerprint || strings.HasSuffix(fpm.Message, `"`) {
		t.Errorf("FPM child output %+v vs %+v", fpm, mem)
	}
	if !fpm.At.Equal(time.Date(2026, 12, 25, 10, 0, 6, 0, wib)) {
		t.Errorf("time without zone uses Loc: %v", fpm.At)
	}
}

func TestRecordSpansReads(t *testing.T) {
	p := &Parser{Format: Laravel, Loc: wib}
	p.Line(`[2026-12-25 10:00:02] production.ERROR: boom {"exception":"[object] (RuntimeException(code: 0): boom at /var/www/vendor/x/Y.php:1)`)
	p.Line(`[stacktrace]`)
	if got := p.Take(); len(got) != 0 {
		t.Fatalf("pending record emitted early: %+v", got)
	}
	p.Line(`#0 /var/www/app/Services/Billing.php(10): run()`)
	got := p.Flush()
	if len(got) != 1 || got[0].Location != "Billing" || got[0].Type != "RuntimeException" {
		t.Fatalf("got %+v", got)
	}
	// A trace whose head was read before the collector started is noise.
	p.Line(`#1 {main}`)
	if got := p.Flush(); len(got) != 0 {
		t.Errorf("orphan lines produced %+v", got)
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		`Order 123 failed for 'budi' at 0xdeadbeef01`:        `Order ? failed for ? at ?`,
		`Job 550e8400-e29b-41d4-a716-446655440000 took 1.5s`: `Job ? took ?s`,
		"Table `users` missing \"x\"":                        `Table ? missing ?`,
		`SQLSTATE[HY000] [2002] Connection refused`:          `SQLSTATE[HY?] [?] Connection refused`,
		"  spaced\t out ":                                    `spaced out`,
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocation(t *testing.T) {
	cases := []struct {
		throw  string
		frames []string
		want   string
	}{
		{"/a/vendor/x/Conn.php", []string{"/a/vendor/y.php", "/a/app/Http/Ctl.php"}, "Ctl"},
		{"/a/vendor/x/Conn.php", nil, "Conn"},
		{"/a/app/Models/User.php", nil, "User"},
		{"/w/wp-includes/hook.php", []string{"/w/wp-content/mu-plugins/guard/g.php"}, "plugin:guard"},
		{"", nil, ""},
	}
	for _, c := range cases {
		if got := location(c.throw, c.frames); got != c.want {
			t.Errorf("location(%q, %v) = %q, want %q", c.throw, c.frames, got, c.want)
		}
	}
}

func BenchmarkLaravelLines(b *testing.B) {
	line := `[2026-12-25 10:00:01] production.INFO: GET /api/sync 200 {"userId":42,"ms":12}`
	p := &Parser{Format: Laravel, Loc: wib}
	b.SetBytes(int64(len(line) + 1))
	for b.Loop() {
		p.Line(line)
	}
	p.Flush()
}
