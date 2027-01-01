package wconfig

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contracttest"
)

func sample(t *testing.T) Config {
	t.Helper()
	c, err := Parse(contracttest.Load(t, "config.json"))
	if err != nil {
		t.Fatalf("contract example: %v", err)
	}
	return c
}

func TestContractExampleIsValid(t *testing.T) {
	c := sample(t)
	if c.Revision != 7 || len(c.Apps) != 2 || c.Limits.RAM != 90 || c.Quiet.Enabled {
		t.Errorf("parsed = %+v", c)
	}
	b, _ := json.Marshal(Default("Asia/Jakarta"))
	contracttest.AssertShape(t, b, "config.json")
	d := Default("Asia/Jakarta")
	if err := d.Validate(); err != nil {
		t.Errorf("default: %v", err)
	}
	if d.Quiet.Enabled {
		t.Error("quiet hours must be off by default")
	}
}

func TestValidateRejects(t *testing.T) {
	for name, edit := range map[string]func(*Config){
		"version":         func(c *Config) { c.V = 2 },
		"timezone":        func(c *Config) { c.Timezone = "Mars/Base" },
		"quiet format":    func(c *Config) { c.Quiet.From = "7:00" },
		"quiet same":      func(c *Config) { c.Quiet.To = c.Quiet.From },
		"quiet workspace": func(c *Config) { c.Quiet.WorkspaceIDs = []string{"nope"} },
		"remind format":   func(c *Config) { c.Remind.At = "24:00" },
		"ram limit":       func(c *Config) { c.Limits.RAM = 100 },
		"disk limit":      func(c *Config) { c.Limits.Disk = 5 },
		"dup workspace":   func(c *Config) { c.Workspaces = append(c.Workspaces, c.Workspaces[0]) },
		"bad id":          func(c *Config) { c.Servers[0].ID = "s 1" },
		"server ws":       func(c *Config) { c.Servers[0].WorkspaceID = "nope" },
		"app server":      func(c *Config) { s := "s9"; c.Apps[0].ServerID = &s },
		"app scheme":      func(c *Config) { c.Apps[0].URL = "ftp://data.example.com" },
		"app userinfo":    func(c *Config) { c.Apps[0].URL = "https://user:pass@data.example.com" },
		"health path":     func(c *Config) { c.Apps[0].HealthPath = "up" },
		"name newline":    func(c *Config) { c.Apps[0].Name = "a\nb" },
		"empty name":      func(c *Config) { c.Workspaces[0].Name = "" },
	} {
		c := sample(t)
		edit(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestInQuietCrossesMidnightInJakarta(t *testing.T) {
	c := sample(t)
	c.Quiet = Quiet{Enabled: true, From: "22:00", To: "07:00", WorkspaceIDs: []string{"w1"}}
	wib := time.FixedZone("WIB", 7*3600)
	for _, tc := range []struct {
		clock string
		ws    string
		want  bool
	}{
		{"21:59", "w1", false},
		{"22:00", "w1", true},
		{"23:59", "w1", true},
		{"00:00", "w1", true},
		{"06:59", "w1", true},
		{"07:00", "w1", false},
		{"12:00", "w1", false},
		{"23:00", "w2", false}, // not a chosen workspace
		{"23:00", "", false},
	} {
		at, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-24 "+tc.clock, wib)
		// The same instant in UTC must give the same answer.
		if got := c.InQuiet(tc.ws, at.UTC()); got != tc.want {
			t.Errorf("%s %s: got %v", tc.clock, tc.ws, got)
		}
	}
	c.Quiet.Enabled = false
	at, _ := time.ParseInLocation("15:04", "23:00", wib)
	if c.InQuiet("w1", at) {
		t.Error("disabled quiet hours hold alerts")
	}
	// A range inside one day.
	c.Quiet = Quiet{Enabled: true, From: "12:00", To: "13:30", WorkspaceIDs: []string{"w2"}}
	for clock, want := range map[string]bool{"11:59": false, "12:00": true, "13:29": true, "13:30": false} {
		at, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-24 "+clock, wib)
		if got := c.InQuiet("w2", at); got != want {
			t.Errorf("day range %s: got %v", clock, got)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for _, tc := range []struct{ url, path, want string }{
		{"https://data.example.com", "/up", "https://data.example.com/up"},
		{"https://data.example.com/", "/up", "https://data.example.com/up"},
		{"https://example.com/app", "/health", "https://example.com/app/health"},
		{"https://example.com/?a=1", "/up", "https://example.com/up?a=1"},
		{"https://example.com", "", "https://example.com"},
	} {
		if got := (App{URL: tc.url, HealthPath: tc.path}).CheckURL(); got != tc.want {
			t.Errorf("%s + %s = %s, want %s", tc.url, tc.path, got, tc.want)
		}
	}
}

func TestWithRevisionKeepsUnknownFields(t *testing.T) {
	raw := []byte(`{"v":1,"revision":3,"future":{"x":12345678901234567890},"timezone":"Asia/Jakarta"}`)
	out, err := WithRevision(raw, 4)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `"revision":4`) || !strings.Contains(s, `12345678901234567890`) || !strings.Contains(s, `"future"`) {
		t.Errorf("out = %s", s)
	}
}

func TestTelegramAlwaysDefaultsToTrue(t *testing.T) {
	cases := map[string]bool{
		`{}`:                            true,
		`{"notify":{}}`:                 true,
		`{"notify":{"telegram":true}}`:  true,
		`{"notify":{"telegram":false}}`: false,
		`{"notify":{"telegram":null}}`:  true,
	}
	for raw, want := range cases {
		var c Config
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		if got := c.TelegramAlways(); got != want {
			t.Errorf("%s: TelegramAlways = %v, want %v", raw, got, want)
		}
	}
}

func TestDailyReminder(t *testing.T) {
	for name, tc := range map[string]struct {
		remind *Remind
		h, m   int
		on     bool
	}{
		"missing":   {nil, 9, 0, true},
		"empty":     {&Remind{}, 9, 0, true},
		"off":       {&Remind{Daily: new(false), At: "08:15"}, 8, 15, false},
		"only time": {&Remind{At: "21:45"}, 21, 45, true},
	} {
		h, m, on := Config{Remind: tc.remind}.DailyReminder()
		if h != tc.h || m != tc.m || on != tc.on {
			t.Errorf("%s: %02d:%02d %v", name, h, m, on)
		}
	}
}
