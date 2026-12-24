// Package config loads the collector configuration, /etc/aveska/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
)

// DefaultPath is where the installer writes the configuration.
const DefaultPath = "/etc/aveska/config.json"

const maxSize = 1 << 20

// Config is the collector configuration. Unknown fields are ignored so later
// stages can add apps and watchers without breaking older binaries.
type Config struct {
	// Services are systemd unit names to report, such as "nginx".
	Services []string `json:"services"`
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
	return c, nil
}
