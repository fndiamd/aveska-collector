package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	c, err := Parse(strings.NewReader(`{"services":["nginx","php8.3-fpm","getty@tty1"],"watchers":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Services) != 3 {
		t.Errorf("services = %v", c.Services)
	}
}

func TestParseRejectsBadNames(t *testing.T) {
	for _, s := range []string{`"-nginx"`, `"a b"`, `"x;id"`, `"$(id)"`, `"a\nb"`, `""`, `"nginx","nginx"`} {
		if _, err := Parse(strings.NewReader(`{"services":[` + s + `]}`)); err == nil {
			t.Errorf("Parse(%s) err = nil", s)
		}
	}
}

func TestLoadMissingIsEmpty(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || len(c.Services) != 0 {
		t.Errorf("c = %+v, err = %v", c, err)
	}
}

func TestLoadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"services":["mysql"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || len(c.Services) != 1 || c.Services[0] != "mysql" {
		t.Errorf("c = %+v, err = %v", c, err)
	}
}

const tok = "vps_abcdefghijklmnopqrstuvwxyz012345"

func TestParseWatchers(t *testing.T) {
	c, err := Parse(strings.NewReader(`{"watchers":[
		{"url":"https://watcher.example.com","token":"` + tok + `"},
		{"url":"http://127.0.0.1:8080","token":"` + tok + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Watchers) != 2 || c.Watchers[0].Token != tok {
		t.Errorf("watchers = %+v", c.Watchers)
	}
}

func TestParseRejectsBadWatchers(t *testing.T) {
	for _, w := range []string{
		`{"url":"http://watcher.example.com","token":"` + tok + `"}`,
		`{"url":"https://watcher.example.com/","token":"` + tok + `"}`,
		`{"url":"https://watcher.example.com","token":"short"}`,
		`{"url":"https://watcher.example.com","token":"bad token with spaces 123"}`,
		`{"url":"ftp://watcher.example.com","token":"` + tok + `"}`,
		`{"url":"https://a.example.com","token":"` + tok + `"},{"url":"https://a.example.com","token":"` + tok + `"}`,
	} {
		if _, err := Parse(strings.NewReader(`{"watchers":[` + w + `]}`)); err == nil {
			t.Errorf("Parse(%s) err = nil", w)
		}
	}
}

func TestNormalizeWatcherURL(t *testing.T) {
	good := map[string]string{
		"https://Watcher.Example.com/":    "https://watcher.example.com",
		"https://w.example.com/aveska//":  "https://w.example.com/aveska",
		"http://localhost:8080":           "http://localhost:8080",
		"http://[::1]:8080":               "http://[::1]:8080",
		"https://100.64.0.1:8443":         "https://100.64.0.1:8443",
		"https://watcher.example.com:443": "https://watcher.example.com:443",
	}
	for in, want := range good {
		got, err := NormalizeWatcherURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeWatcherURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "watcher.example.com", "http://10.0.0.5:8080", "https://user:pw@w.example.com",
		"https://w.example.com/?a=1", "https://w.example.com/#x", "https:// w.example.com", "https://w.example.com\n",
	} {
		if got, err := NormalizeWatcherURL(in); err == nil {
			t.Errorf("NormalizeWatcherURL(%q) = %q, want error", in, got)
		}
	}
}

func TestParseApps(t *testing.T) {
	c, err := Parse(strings.NewReader(`{"apps":[
		{"name":"portal-data","type":"laravel","path":"/var/www/portal"},
		{"name":"blog","type":"wordpress","path":"/srv/blog","phpLog":"/var/log/php/blog.log"}],
		"accessLogs":["/var/log/nginx/access.log","/var/log/nginx/blog.access.log"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := c.App("blog"); !ok || a.PHPLog != "/var/log/php/blog.log" {
		t.Errorf("app %+v", a)
	}
	if got := c.AccessLogPaths(); len(got) != 2 {
		t.Errorf("access logs %v", got)
	}
	none, _ := Parse(strings.NewReader(`{}`))
	if got := none.AccessLogPaths(); len(got) != 1 || got[0] != DefaultAccessLog {
		t.Errorf("default access logs %v", got)
	}
	off, _ := Parse(strings.NewReader(`{"accessLogs":[]}`))
	if got := off.AccessLogPaths(); len(got) != 0 {
		t.Errorf("empty list turns traffic off: %v", got)
	}
}

func TestParseRejectsBadApps(t *testing.T) {
	for _, s := range []string{
		`{"apps":[{"name":"Portal","type":"laravel","path":"/var/www"}]}`,
		`{"apps":[{"name":"a;id","type":"laravel","path":"/var/www"}]}`,
		`{"apps":[{"name":"a","type":"django","path":"/var/www"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"var/www"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"/var/www/../etc"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"/"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"/x\ny"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"/x","phpLog":"rel.log"}]}`,
		`{"apps":[{"name":"a","type":"laravel","path":"/x"},{"name":"a","type":"wordpress","path":"/y"}]}`,
		`{"accessLogs":["nginx/access.log"]}`,
	} {
		if _, err := Parse(strings.NewReader(s)); err == nil {
			t.Errorf("Parse(%s) err = nil", s)
		}
	}
}
