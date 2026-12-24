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
