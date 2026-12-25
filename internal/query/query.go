// Package query answers the fixed commands an SSH key may run. The command
// line comes from SSH_ORIGINAL_COMMAND and is matched against a fixed list;
// it is never passed to a shell.
package query

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// maxLine bounds the command line length.
const maxLine = 128

// Reader is what queries need from the store.
type Reader interface {
	Latest(ctx context.Context) ([]byte, error)
	History(ctx context.Context, metric string, start, step int64) ([]contract.Point, error)
	ErrorGroups(ctx context.Context, app string, since int64, limit int) ([]contract.ErrorGroup, error)
	Close() error
}

// Env is everything a query depends on.
type Env struct {
	// Open opens the store; called only by commands that need data.
	Open func(ctx context.Context) (Reader, error)
	Now  func() time.Time
}

// Error is a contract error with its code.
type Error struct {
	Code, Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func fail(code, msg string) *Error { return &Error{code, msg} }

var (
	errUnknown     = fail(contract.CodeUnknownCommand, "Perintah tidak dikenal")
	errInvalid     = fail(contract.CodeInvalidArgument, "Argumen tidak valid")
	errNoData      = fail(contract.CodeUnavailable, "Data belum tersedia")
	errUnavailable = fail(contract.CodeUnavailable, "Data tidak bisa dibaca")
	errNoApp       = fail(contract.CodeNotFound, "App tidak ditemukan")
)

var appName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

type historyRange struct {
	span, step int64
}

// Ranges keep each chart at or below 288 points.
var ranges = map[string]historyRange{
	"1h":  {3600, 60},
	"24h": {86400, 300},
	"7d":  {604800, 2100},
}

var units = map[string]string{
	"cpu":  "percent",
	"ram":  "percent",
	"disk": "percent",
	"net":  "bytesPerSec",
}

// Parse splits a command line into fields. Only single spaces separate
// fields; anything else outside [a-z0-9-] is rejected.
func Parse(line string) ([]string, error) {
	if line == "" || len(line) > maxLine {
		return nil, errUnknown
	}
	fields := strings.Split(line, " ")
	for i, f := range fields {
		if f == "" || strings.IndexFunc(f, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
		}) >= 0 {
			if i == 0 {
				return nil, errUnknown
			}
			return nil, errInvalid
		}
	}
	return fields, nil
}

// Run executes line and writes JSON to w. It returns the process exit code:
// 0 on success, 1 when an error response was written.
func Run(ctx context.Context, env Env, line string, w io.Writer) int {
	v, err := execute(ctx, env, line)
	if err != nil {
		var qe *Error
		if !errors.As(err, &qe) {
			qe = errUnavailable
		}
		writeJSON(w, contract.ErrorResponse{
			V:     buildinfo.ContractVersion,
			Error: contract.ErrorDetail{Code: qe.Code, Message: qe.Message},
		})
		return 1
	}
	if raw, ok := v.(json.RawMessage); ok {
		w.Write(append(raw, '\n'))
		return 0
	}
	if err := writeJSON(w, v); err != nil {
		return 1
	}
	return 0
}

func writeJSON(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }

func execute(ctx context.Context, env Env, line string) (any, error) {
	f, err := Parse(line)
	if err != nil {
		return nil, err
	}
	switch f[0] {
	case "version":
		if len(f) != 1 {
			return nil, errInvalid
		}
		return buildinfo.CollectorVersion{V: buildinfo.ContractVersion, Collector: buildinfo.Version}, nil
	case "snapshot":
		if len(f) != 1 {
			return nil, errInvalid
		}
		return withStore(ctx, env, func(r Reader) (any, error) { return latest(ctx, r) })
	case "history":
		if len(f) != 3 {
			return nil, errInvalid
		}
		unit, ok := units[f[1]]
		rg, ok2 := ranges[f[2]]
		if !ok || !ok2 {
			return nil, errInvalid
		}
		return withStore(ctx, env, func(r Reader) (any, error) {
			return history(ctx, r, env.Now(), f[1], f[2], unit, rg)
		})
	case "errors":
		if len(f) != 2 || !appName.MatchString(f[1]) {
			return nil, errInvalid
		}
		return withStore(ctx, env, func(r Reader) (any, error) {
			return appErrors(ctx, r, env.Now(), f[1])
		})
	}
	return nil, errUnknown
}

func withStore(ctx context.Context, env Env, fn func(Reader) (any, error)) (any, error) {
	r, err := env.Open(ctx)
	if err != nil {
		return nil, errNoData
	}
	defer r.Close()
	return fn(r)
}

func latest(ctx context.Context, r Reader) (json.RawMessage, error) {
	b, err := r.Latest(ctx)
	if errors.Is(err, store.ErrNoData) {
		return nil, errNoData
	}
	if err != nil {
		return nil, errUnavailable
	}
	if !json.Valid(b) {
		return nil, errUnavailable
	}
	return json.RawMessage(b), nil
}

func history(ctx context.Context, r Reader, now time.Time, metric, rangeName, unit string, rg historyRange) (contract.History, error) {
	// Buckets are aligned to the step; the last one holds the current,
	// partial bucket.
	end := now.Unix() / rg.step * rg.step
	start := end - rg.span + rg.step
	pts, err := r.History(ctx, metric, start, rg.step)
	if err != nil {
		return contract.History{}, errUnavailable
	}
	places := 1
	if unit == "bytesPerSec" {
		places = 0
	}
	for i := range pts {
		pts[i].Avg = round(pts[i].Avg, places)
		pts[i].Max = round(pts[i].Max, places)
	}
	return contract.History{
		V:       buildinfo.ContractVersion,
		Metric:  metric,
		Range:   rangeName,
		Unit:    unit,
		StepSec: rg.step,
		Points:  pts,
	}, nil
}

// MaxErrorGroups bounds the errors answer.
const MaxErrorGroups = 100

// appErrors answers errors <app> for an app listed in the latest snapshot.
func appErrors(ctx context.Context, r Reader, now time.Time, app string) (contract.Errors, error) {
	b, err := latest(ctx, r)
	if err != nil {
		return contract.Errors{}, err
	}
	var snap struct {
		Apps []struct {
			Name string `json:"name"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		return contract.Errors{}, errUnavailable
	}
	for _, a := range snap.Apps {
		if a.Name == app {
			since := now.Add(-24 * time.Hour).Unix()
			groups, err := r.ErrorGroups(ctx, app, since, MaxErrorGroups)
			if err != nil {
				return contract.Errors{}, errUnavailable
			}
			return contract.Errors{
				V:      buildinfo.ContractVersion,
				App:    app,
				Since:  since,
				Groups: groups,
			}, nil
		}
	}
	return contract.Errors{}, errNoApp
}

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}
