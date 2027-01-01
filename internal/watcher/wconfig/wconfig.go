// Package wconfig is the monitoring configuration the phone syncs to the
// watcher with PUT /v1/config (contracts/config.json): workspaces, servers,
// apps, limits, and quiet hours.
package wconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Config is the shape of contracts/config.json.
type Config struct {
	V          int         `json:"v"`
	Revision   int64       `json:"revision"`
	Timezone   string      `json:"timezone"`
	Quiet      Quiet       `json:"quiet"`
	Limits     Limits      `json:"limits"`
	Workspaces []Workspace `json:"workspaces"`
	Servers    []Server    `json:"servers"`
	Apps       []App       `json:"apps"`
	// Notify is optional; a configuration saved before Tahap 8 has none.
	Notify *Notify `json:"notify,omitempty"`
	// Remind is optional; a configuration saved before Tahap 12 has none.
	Remind *Remind `json:"remind,omitempty"`
}

// Remind sets the daily reminder of warnings that are still active. Missing
// fields mean the defaults.
type Remind struct {
	Daily *bool `json:"daily,omitempty"`
	// At is "HH:MM" in Timezone.
	At string `json:"at,omitempty"`
}

// DailyReminder returns the reminder time and whether reminders are on.
func (c Config) DailyReminder() (hour, minute int, on bool) {
	at := DefaultRemindAt
	on = true
	if c.Remind != nil {
		if c.Remind.At != "" {
			at = c.Remind.At
		}
		on = c.Remind.Daily == nil || *c.Remind.Daily
	}
	m, ok := minutes(at)
	return m / 60, m % 60, on && ok
}

// Notify chooses how alerts reach the owner.
type Notify struct {
	// Telegram false sends a message to Telegram only when push could not
	// deliver it. Missing means true.
	Telegram *bool `json:"telegram"`
}

// TelegramAlways reports whether every message also goes to Telegram.
func (c Config) TelegramAlways() bool {
	return c.Notify == nil || c.Notify.Telegram == nil || *c.Notify.Telegram
}

// Quiet holds the quiet hours. From and To are "HH:MM" in Timezone; the
// range may cross midnight.
type Quiet struct {
	Enabled      bool     `json:"enabled"`
	From         string   `json:"from"`
	To           string   `json:"to"`
	WorkspaceIDs []string `json:"workspaceIds"`
}

// Limits are the RAM and disk thresholds in percent.
type Limits struct {
	RAM  float64 `json:"ram"`
	Disk float64 `json:"disk"`
}

// Workspace groups servers and apps.
type Workspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Server is a VPS the phone connects to. The watcher uses only ID,
// WorkspaceID, and Name; the other fields are kept for the phone.
type Server struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
}

// App is a web application whose URL the watcher checks.
type App struct {
	ID           string  `json:"id"`
	WorkspaceID  string  `json:"workspaceId"`
	ServerID     *string `json:"serverId"`
	CollectorApp *string `json:"collectorApp"`
	Name         string  `json:"name"`
	URL          string  `json:"url"`
	HealthPath   string  `json:"healthPath"`
}

// Defaults from docs/02-kontrak-data.md.
const (
	DefaultRAM  = 90
	DefaultDisk = 80
	// DefaultRemindAt is when active warnings are repeated each day.
	DefaultRemindAt = "09:00"
	// MaxItems bounds each list.
	MaxItems = 500
)

// Default is the configuration before the phone saved one.
func Default(timezone string) Config {
	return Config{
		V:          1,
		Timezone:   timezone,
		Quiet:      Quiet{From: "22:00", To: "07:00", WorkspaceIDs: []string{}},
		Limits:     Limits{RAM: DefaultRAM, Disk: DefaultDisk},
		Workspaces: []Workspace{},
		Servers:    []Server{},
		Apps:       []App{},
		Notify:     &Notify{Telegram: new(true)},
		Remind:     &Remind{Daily: new(true), At: DefaultRemindAt},
	}
}

// IDPattern is the shape of every id in the configuration.
var IDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

var clockPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Parse decodes and validates a configuration.
func Parse(raw []byte) (Config, error) {
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, errors.New("konfigurasi bukan JSON yang valid")
	}
	return c, c.Validate()
}

func validName(field, s string) error {
	if s == "" || utf8.RuneCountInString(s) > 80 || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%s harus 1-80 karakter dalam satu baris", field)
	}
	return nil
}

// Validate checks the fields the watcher relies on.
func (c *Config) Validate() error {
	if c.V != 1 {
		return errors.New("v harus 1")
	}
	if c.Revision < 0 {
		return errors.New("revision tidak boleh negatif")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil || c.Timezone == "" {
		return fmt.Errorf("zona waktu %q tidak dikenal", c.Timezone)
	}
	if !clockPattern.MatchString(c.Quiet.From) || !clockPattern.MatchString(c.Quiet.To) {
		return errors.New("jam tenang harus berbentuk HH:MM")
	}
	if c.Quiet.From == c.Quiet.To {
		return errors.New("jam tenang mulai dan selesai tidak boleh sama")
	}
	if c.Remind != nil && c.Remind.At != "" && !clockPattern.MatchString(c.Remind.At) {
		return errors.New("jam pengingat harus berbentuk HH:MM")
	}
	for _, v := range []float64{c.Limits.RAM, c.Limits.Disk} {
		if v < 10 || v > 99 {
			return errors.New("batas RAM dan disk harus 10-99")
		}
	}
	if len(c.Workspaces) > MaxItems || len(c.Servers) > MaxItems || len(c.Apps) > MaxItems {
		return fmt.Errorf("maksimal %d workspace, VPS, dan app", MaxItems)
	}
	ws := map[string]bool{}
	for _, w := range c.Workspaces {
		if !IDPattern.MatchString(w.ID) || ws[w.ID] {
			return fmt.Errorf("id workspace %q tidak valid atau dobel", w.ID)
		}
		if err := validName("nama workspace", w.Name); err != nil {
			return err
		}
		ws[w.ID] = true
	}
	for _, id := range c.Quiet.WorkspaceIDs {
		if !ws[id] {
			return fmt.Errorf("jam tenang memakai workspace %q yang tidak ada", id)
		}
	}
	servers := map[string]bool{}
	for _, s := range c.Servers {
		if !IDPattern.MatchString(s.ID) || servers[s.ID] {
			return fmt.Errorf("id VPS %q tidak valid atau dobel", s.ID)
		}
		if !ws[s.WorkspaceID] {
			return fmt.Errorf("VPS %s memakai workspace %q yang tidak ada", s.ID, s.WorkspaceID)
		}
		if err := validName("nama VPS", s.Name); err != nil {
			return err
		}
		if len(s.Host) > 253 || len(s.User) > 64 || len(s.Mode) > 32 || s.Port < 0 || s.Port > 65535 {
			return fmt.Errorf("alamat VPS %s tidak valid", s.ID)
		}
		servers[s.ID] = true
	}
	apps := map[string]bool{}
	for _, a := range c.Apps {
		if !IDPattern.MatchString(a.ID) || apps[a.ID] {
			return fmt.Errorf("id app %q tidak valid atau dobel", a.ID)
		}
		if !ws[a.WorkspaceID] {
			return fmt.Errorf("app %s memakai workspace %q yang tidak ada", a.ID, a.WorkspaceID)
		}
		if a.ServerID != nil && !servers[*a.ServerID] {
			return fmt.Errorf("app %s memakai VPS %q yang tidak ada", a.ID, *a.ServerID)
		}
		if a.CollectorApp != nil && len(*a.CollectorApp) > 40 {
			return fmt.Errorf("collectorApp app %s terlalu panjang", a.ID)
		}
		if err := validName("nama app", a.Name); err != nil {
			return err
		}
		if err := validURL(a.URL); err != nil {
			return fmt.Errorf("URL app %s: %w", a.ID, err)
		}
		if a.HealthPath != "" && (a.HealthPath[0] != '/' || len(a.HealthPath) > 200 || strings.ContainsAny(a.HealthPath, " \t\r\n#")) {
			return fmt.Errorf("healthPath app %s harus diawali / tanpa spasi, maksimal 200", a.ID)
		}
		apps[a.ID] = true
	}
	return nil
}

func validURL(s string) error {
	if len(s) > 500 {
		return errors.New("terlalu panjang")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("harus alamat http atau https")
	}
	if u.User != nil {
		return errors.New("jangan simpan nama pengguna atau password di URL")
	}
	if u.Fragment != "" {
		return errors.New("tanpa bagian #")
	}
	return nil
}

// CheckURL is the address the checker requests: the app URL with the
// health path appended.
func (a App) CheckURL() string {
	if a.HealthPath == "" {
		return a.URL
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return a.URL
	}
	u.Path = strings.TrimRight(u.Path, "/") + a.HealthPath
	u.RawPath = ""
	return u.String()
}

// Location returns the configured time zone, or UTC when it is unknown.
func (c *Config) Location() *time.Location {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// InQuiet reports whether quiet hours hold back non-critical alerts for a
// workspace at t.
func (c *Config) InQuiet(workspaceID string, t time.Time) bool {
	if !c.Quiet.Enabled || workspaceID == "" {
		return false
	}
	found := false
	for _, id := range c.Quiet.WorkspaceIDs {
		if id == workspaceID {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	from, ok1 := minutes(c.Quiet.From)
	to, ok2 := minutes(c.Quiet.To)
	if !ok1 || !ok2 || from == to {
		return false
	}
	lt := t.In(c.Location())
	now := lt.Hour()*60 + lt.Minute()
	if from < to {
		return now >= from && now < to
	}
	return now >= from || now < to // crosses midnight
}

func minutes(hhmm string) (int, bool) {
	if !clockPattern.MatchString(hhmm) {
		return 0, false
	}
	return int(hhmm[0]-'0')*600 + int(hhmm[1]-'0')*60 + int(hhmm[3]-'0')*10 + int(hhmm[4]-'0'), true
}

// Server returns the server with id.
func (c *Config) Server(id string) (Server, bool) {
	for _, s := range c.Servers {
		if s.ID == id {
			return s, true
		}
	}
	return Server{}, false
}

// App returns the app with id.
func (c *Config) App(id string) (App, bool) {
	for _, a := range c.Apps {
		if a.ID == id {
			return a, true
		}
	}
	return App{}, false
}

// AppsOn returns the apps that run on a server.
func (c *Config) AppsOn(serverID string) []App {
	var out []App
	for _, a := range c.Apps {
		if a.ServerID != nil && *a.ServerID == serverID {
			out = append(out, a)
		}
	}
	return out
}

// CollectorApp returns the app on serverID linked to the collector app
// name, so its alerts can target the app.
func (c *Config) CollectorApp(serverID, name string) (App, bool) {
	for _, a := range c.Apps {
		if a.ServerID != nil && *a.ServerID == serverID && a.CollectorApp != nil && *a.CollectorApp == name {
			return a, true
		}
	}
	return App{}, false
}

// WithRevision returns raw with its "revision" field set to rev. Every other
// field, known or not, is kept, so a newer app can add fields the watcher
// does not know.
func WithRevision(raw []byte, rev int64) ([]byte, error) {
	var m map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	m["revision"] = json.RawMessage(fmt.Sprint(rev))
	return json.Marshal(m)
}
