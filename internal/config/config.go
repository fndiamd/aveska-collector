// Package config loads the collector configuration, /etc/aveska/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultPath is where the installer writes the configuration.
const DefaultPath = "/etc/aveska/config.json"

const maxSize = 1 << 20

// Config is the collector configuration. Unknown fields are ignored so later
// stages can add apps and watchers without breaking older binaries.
type Config struct {
	// Services are systemd unit names to report, such as "nginx".
	Services []string `json:"services"`
	// Watchers receive a heartbeat every sample.
	Watchers []Watcher `json:"watchers"`
	// Apps are the web applications whose logs and queue signs are read.
	Apps []App `json:"apps,omitempty"`
	// AccessLogs are the nginx access logs to count. Nil means the default
	// DefaultAccessLog; an empty list turns traffic off.
	AccessLogs *[]string `json:"accessLogs,omitempty"`
}

// App types.
const (
	AppLaravel   = "laravel"
	AppWordPress = "wordpress"
)

// App is a web application on this VPS.
type App struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Path is the application folder: the Laravel root with artisan, or the
	// WordPress root with wp-content.
	Path string `json:"path"`
	// PHPLog is an extra PHP error log of this app, such as the error_log
	// of its PHP-FPM pool. Optional.
	PHPLog string `json:"phpLog,omitempty"`
}

// DefaultAccessLog is read when the configuration names no access logs.
const DefaultAccessLog = "/var/log/nginx/access.log"

// Limits of the lists.
const (
	MaxApps       = 50
	MaxAccessLogs = 20
)

var appNameRe = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// ValidAppName reports whether name can be used in the errors query.
func ValidAppName(name string) bool { return appNameRe.MatchString(name) }

// ValidLogPath reports whether p is a clean absolute path on one line.
func ValidLogPath(p string) bool {
	return len(p) > 1 && len(p) <= 4096 && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsAny(p, "\x00\r\n")
}

// AccessLogPaths returns the access logs to read.
func (c Config) AccessLogPaths() []string {
	if c.AccessLogs == nil {
		return []string{DefaultAccessLog}
	}
	return *c.AccessLogs
}

// App returns the app called name.
func (c Config) App(name string) (App, bool) {
	for _, a := range c.Apps {
		if a.Name == name {
			return a, true
		}
	}
	return App{}, false
}

// ValidateApp checks one app entry.
func ValidateApp(a App) error {
	if !ValidAppName(a.Name) {
		return fmt.Errorf("nama app %q tidak valid; pakai huruf kecil, angka, dan tanda minus, maksimal 40", a.Name)
	}
	if a.Type != AppLaravel && a.Type != AppWordPress {
		return fmt.Errorf("jenis app %q tidak dikenal; pilih laravel atau wordpress", a.Type)
	}
	if !ValidLogPath(a.Path) || a.Path == "/" {
		return fmt.Errorf("folder app %q harus path absolut yang bersih", a.Path)
	}
	if a.PHPLog != "" && !ValidLogPath(a.PHPLog) {
		return fmt.Errorf("log PHP %q harus path absolut yang bersih", a.PHPLog)
	}
	return nil
}

// Watcher is one aveska-watcher the collector reports to.
type Watcher struct {
	// URL is the watcher base address, such as https://watcher.example.com.
	URL string `json:"url"`
	// Token is the VPS token the watcher issued for this server.
	Token string `json:"token"`
}

var token = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)

// ValidToken reports whether t looks like a watcher token.
func ValidToken(t string) bool { return token.MatchString(t) }

// NormalizeWatcherURL checks a watcher address and returns it without a
// trailing slash. HTTPS is required; plain HTTP is accepted only for a
// loopback host, which is how a watcher is tested on one machine.
func NormalizeWatcherURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", fmt.Errorf("alamat watcher tidak valid: %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("alamat watcher tidak boleh memuat user, query, atau fragment: %q", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return "", fmt.Errorf("alamat watcher wajib https: %q", raw)
		}
	default:
		return "", fmt.Errorf("alamat watcher wajib https: %q", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:-]{0,99}$`)

// ValidService reports whether name is a safe systemd unit name.
func ValidService(name string) bool { return serviceName.MatchString(name) }

// Load reads path. A missing file yields an empty configuration.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	return Parse(io.LimitReader(f, maxSize))
}

// Parse decodes and validates a configuration.
func Parse(r io.Reader) (Config, error) {
	var c Config
	if err := json.NewDecoder(r).Decode(&c); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	seen := map[string]bool{}
	for _, s := range c.Services {
		if !ValidService(s) {
			return Config{}, fmt.Errorf("config: invalid service name %q", s)
		}
		if seen[s] {
			return Config{}, fmt.Errorf("config: duplicate service %q", s)
		}
		seen[s] = true
	}
	if len(c.Apps) > MaxApps {
		return Config{}, fmt.Errorf("config: maksimal %d app", MaxApps)
	}
	names := map[string]bool{}
	for _, a := range c.Apps {
		if err := ValidateApp(a); err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		if names[a.Name] {
			return Config{}, fmt.Errorf("config: duplicate app %q", a.Name)
		}
		names[a.Name] = true
	}
	if c.AccessLogs != nil {
		if len(*c.AccessLogs) > MaxAccessLogs {
			return Config{}, fmt.Errorf("config: maksimal %d access log", MaxAccessLogs)
		}
		for _, p := range *c.AccessLogs {
			if !ValidLogPath(p) {
				return Config{}, fmt.Errorf("config: access log %q harus path absolut yang bersih", p)
			}
		}
	}
	urls := map[string]bool{}
	for i, w := range c.Watchers {
		n, err := NormalizeWatcherURL(w.URL)
		if err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		if n != w.URL {
			return Config{}, fmt.Errorf("config: tulis alamat watcher sebagai %q", n)
		}
		if urls[n] {
			return Config{}, fmt.Errorf("config: duplicate watcher %q", n)
		}
		urls[n] = true
		if !ValidToken(w.Token) {
			return Config{}, fmt.Errorf("config: token watcher ke-%d tidak valid", i+1)
		}
	}
	return c, nil
}
