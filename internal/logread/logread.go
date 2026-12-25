// Package logread holds the log readers of the collector: SSH logins and OOM
// kills from journald, application errors from Laravel and PHP logs, and
// request counts from nginx access logs. Each reader runs once per sample,
// reads a bounded amount, stores what it found, fills its part of the
// snapshot, and returns events for the watchers.
package logread

import (
	"context"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/events"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Reader is one log source.
type Reader interface {
	// Name is used in logs.
	Name() string
	// Read handles new log data. It always fills its part of snap, with
	// nil values when the source could not be read, and returns the error
	// for logging.
	Read(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) ([]contract.Event, error)
}

// newEvent builds an event with a fresh id.
func newEvent(typ string, at time.Time, data map[string]any) contract.Event {
	return contract.Event{ID: events.NewID(time.Now()), Type: typ, At: at.Unix(), Data: data}
}

func ptr[T any](v T) *T { return &v }
