package logread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/fndiamd/aveska-collector/internal/redact"
)

// StatusFile is written next to the database after every sample, so doctor
// reports what the collector itself could read as its own user.
const StatusFile = "readers.json"

// ReaderStatus is the outcome of one reader in the last sample.
type ReaderStatus struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Status is the content of StatusFile.
type Status struct {
	At      int64          `json:"at"`
	Readers []ReaderStatus `json:"readers"`
	Notes   []string       `json:"notes,omitempty"`
}

// Noter is a reader with advice for doctor, such as a missing real_ip.
type Noter interface {
	Notes() []string
}

// NewReaderStatus records the result of a reader, with secrets removed from
// the error.
func NewReaderStatus(name string, err error) ReaderStatus {
	s := ReaderStatus{Name: name, OK: err == nil}
	if err == nil {
		return s
	}
	// errors.Join puts one error per line; keep up to 10 of them.
	lines := strings.Split(err.Error(), "\n")
	if len(lines) > 10 {
		lines = lines[:10]
	}
	for i, l := range lines {
		lines[i] = redact.Line(l, 300)
	}
	s.Error = strings.Join(lines, "\n")
	return s
}

// WriteStatus replaces the file at path atomically.
func WriteStatus(path string, s Status) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// ReadStatus reads a file written by WriteStatus.
func ReadStatus(path string) (Status, error) {
	var s Status
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}
