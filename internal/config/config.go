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
