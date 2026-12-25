package logread

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fndiamd/aveska-collector/internal/applog"
	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/logtail"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// NewErrorsPerApp bounds the app_error_new events of one app per sample, so
// a broken deploy does not flood the phone.
const NewErrorsPerApp = 5

// Files of the Laravel queue and scheduler signs, see docs/03-collector.md.
const (
	QueueSign     = "storage/framework/aveska-queue"
	SchedulerSign = "storage/framework/aveska-schedule"
)

// LaravelLog returns the newest storage/logs/laravel*.log of an app, which
// covers both the single and the daily channel.
func LaravelLog(appPath string) (string, error) {
	dir := filepath.Join(appPath, "storage", "logs")
	matches, err := filepath.Glob(filepath.Join(dir, "laravel*.log"))
	if err != nil {
		return "", err
	}
	var best string
	var bestMod time.Time
	for _, m := range matches {
		// Lstat: a symlink planted by the web server user is skipped.
		fi, err := os.Lstat(m)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if best == "" || fi.ModTime().After(bestMod) {
			best, bestMod = m, fi.ModTime()
		}
	}
	if best == "" {
		// No log yet: tell a missing file from an unreadable folder.
		if _, err := os.ReadDir(dir); err != nil {
			return "", err
		}
		return "", fs.ErrNotExist
	}
	return best, nil
}

// WordPressLog is the debug.log of WP_DEBUG_LOG.
func WordPressLog(appPath string) string {
	return filepath.Join(appPath, "wp-content", "debug.log")
}

// appSource is one log of one app.
type appSource struct {
	key    string
	tail   *logtail.Tailer
	parser *applog.Parser
	// missingOK means a missing file is normal (a Laravel app without
	// errors yet) rather than unreadable.
	missingOK bool
}

// Apps reads the error logs and queue signs of the configured apps.
type Apps struct {
	Apps     []config.App
	MaxBytes int64
	Loc      *time.Location

	sources map[string][]*appSource
}

// Name implements Reader.
func (r *Apps) Name() string { return "apps" }

func (r *Apps) setup(ctx context.Context, st *store.Store) error {
	if r.sources != nil {
		return nil
	}
	r.sources = map[string][]*appSource{}
	for _, a := range r.Apps {
		var list []*appSource
		add := func(kind string, resolve func() (string, error), format applog.Format, missingOK bool) error {
			key := "file:" + a.Name + ":" + kind
			var start *logtail.Position
			pos, found, err := st.Position(ctx, key)
			if err != nil {
				return err
			}
			if found {
				start = &logtail.Position{Inode: pos.Inode, Offset: pos.Offset, HeadLen: pos.HeadLen, HeadSum: pos.HeadSum}
			}
			t := logtail.NewResolver(resolve, start)
			if r.MaxBytes > 0 {
				t.MaxBytes = r.MaxBytes
			}
			list = append(list, &appSource{key: key, tail: t, parser: &applog.Parser{Format: format, Loc: r.Loc}, missingOK: missingOK})
			return nil
		}
		var err error
		switch a.Type {
		case config.AppLaravel:
			path := a.Path
			err = add("laravel", func() (string, error) { return LaravelLog(path) }, applog.Laravel, true)
		case config.AppWordPress:
			p := WordPressLog(a.Path)
			err = add("wordpress", func() (string, error) { return p, nil }, applog.PHP, false)
		}
		if err == nil && a.PHPLog != "" {
			p := a.PHPLog
			err = add("php", func() (string, error) { return p, nil }, applog.PHP, false)
		}
		if err != nil {
			r.sources = nil
			return err
		}
		r.sources[a.Name] = list
	}
	return nil
}

// Read implements Reader.
func (r *Apps) Read(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) ([]contract.Event, error) {
	snap.Apps = []contract.App{}
	if err := r.setup(ctx, st); err != nil {
		return nil, err
	}
	var evs []contract.Event
	var errs []error
	for _, a := range r.Apps {
		app := contract.App{Name: a.Name, Type: a.Type}
		if a.Type == config.AppLaravel {
			app.QueueSeenAt = modTime(filepath.Join(a.Path, QueueSign))
			app.SchedulerSeenAt = modTime(filepath.Join(a.Path, SchedulerSign))
		}
		readable, fresh, err := r.readApp(ctx, st, a, now)
		if err != nil {
			errs = append(errs, err)
		}
		if readable {
			n, err := st.ErrorCount(ctx, a.Name, now.Add(-24*time.Hour).Unix())
			if err != nil {
				errs = append(errs, err)
			} else {
				app.Errors24h = ptr(n)
			}
		}
		for i, h := range fresh {
			if i == NewErrorsPerApp {
				break
			}
			evs = append(evs, newEvent(contract.EventAppErrorNew, time.Unix(h.At, 0), map[string]any{
				"app": a.Name, "fingerprint": h.Fingerprint, "type": h.Type, "message": h.Message, "location": h.Location,
			}))
		}
		snap.Apps = append(snap.Apps, app)
	}
	return evs, errors.Join(errs...)
}

// readApp reads every log of one app. readable is false when no log of the
// app could be read for a reason other than a missing Laravel log.
func (r *Apps) readApp(ctx context.Context, st *store.Store, a config.App, now time.Time) (bool, []store.ErrorHit, error) {
	var hits []store.ErrorHit
	var errs []error
	readable := false
	for _, src := range r.sources[a.Name] {
		eof, err := src.tail.Read(func(b []byte) { src.parser.Line(string(b)) })
		var found []applog.Error
		if eof {
			found = src.parser.Flush()
		} else {
			found = src.parser.Take()
		}
		switch {
		case err == nil:
			readable = true
		case errors.Is(err, fs.ErrNotExist) && src.missingOK:
			readable = true
			err = nil
		}
		if err != nil {
			errs = append(errs, err)
		}
		for _, e := range found {
			at := e.At.Unix()
			if at > now.Unix() || at < now.Add(-24*time.Hour).Unix() {
				at = now.Unix() // clock skew or a replayed old line
			}
			hits = append(hits, store.ErrorHit{App: a.Name, Fingerprint: e.Fingerprint, Type: e.Type, Message: e.Message, Location: e.Location, At: at})
		}
		if src.tail.Started() {
			p := src.tail.Position()
			if err := st.SetPosition(ctx, src.key, store.LogPosition{Inode: p.Inode, Offset: p.Offset, HeadLen: p.HeadLen, HeadSum: p.HeadSum}); err != nil {
				errs = append(errs, err)
			}
		}
	}
	fresh, err := st.RecordErrors(ctx, hits)
	if err != nil {
		errs = append(errs, err)
	}
	return readable, fresh, errors.Join(errs...)
}

func modTime(p string) *int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return nil
	}
	return ptr(fi.ModTime().Unix())
}
