// Package buildinfo holds version data shared by both binaries.
package buildinfo

import (
	"encoding/json"
	"io"
)

// ContractVersion is the data contract version, the "v" field of every response.
const ContractVersion = 1

// Version is set at build time with
// -ldflags "-X github.com/fndiamd/aveska-collector/internal/buildinfo.Version=...".
var Version = "0.0.0-dev"

// CollectorVersion is the collector's version response (contracts/version.json).
type CollectorVersion struct {
	V         int    `json:"v"`
	Collector string `json:"collector"`
}

// WatcherVersion is the watcher's version response.
type WatcherVersion struct {
	V       int    `json:"v"`
	Watcher string `json:"watcher"`
}

// WriteJSON writes v as a single JSON line.
func WriteJSON(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}
