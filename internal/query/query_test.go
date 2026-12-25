package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/store"
)

var now = time.Unix(1798109400, 0)

func f(v float64) *float64 { return &v }

// newDB fills a database with one sample a minute for the last 7 days.
func newDB(t *testing.T, snapshot string) Env {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "metrics.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for ts := now.Unix() - 7*86400; ts <= now.Unix(); ts += 60 {
		v := float64(ts%100) / 2
		if err := st.Save(ctx, store.Sample{T: ts, CPU: f(v), RAM: f(v), Disk: f(v), NetRx: f(1000.4), NetTx: f(2000)}, []byte(snapshot)); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	return Env{
		Open: func(ctx context.Context) (Reader, error) { return store.OpenReadOnly(ctx, path) },
		Now:  func() time.Time { return now },
	}
}

func run(t *testing.T, env Env, line string) (int, []byte) {
	t.Helper()
	var out bytes.Buffer
	code := Run(context.Background(), env, line, &out)
	return code, out.Bytes()
}

func errorCode(t *testing.T, b []byte) string {
	t.Helper()
	var r contract.ErrorResponse
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("error output %q is not JSON: %v", b, err)
	}
	if r.V != 1 || r.Error.Message == "" {
		t.Errorf("bad error response %s", b)
	}
	return r.Error.Code
}

func TestRejectsCommandsOutsideTheList(t *testing.T) {
	env := newDB(t, contractSnapshot(t))
	cases := map[string]string{
		"":                                  contract.CodeUnknownCommand,
		"status; id":                        contract.CodeUnknownCommand,
		"snapshot;id":                       contract.CodeUnknownCommand,
		"$(id)":                             contract.CodeUnknownCommand,
		"`id`":                              contract.CodeUnknownCommand,
		"snapshot\nid":                      contract.CodeUnknownCommand,
		"snapshot\n":                        contract.CodeUnknownCommand,
		"SNAPSHOT":                          contract.CodeUnknownCommand,
		"shutdown":                          contract.CodeUnknownCommand,
		"sh":                                contract.CodeUnknownCommand,
		" snapshot":                         contract.CodeUnknownCommand,
		"snapshot extra":                    contract.CodeInvalidArgument,
		"snapshot ":                         contract.CodeInvalidArgument,
		"version x":                         contract.CodeInvalidArgument,
		"history cpu":                       contract.CodeInvalidArgument,
		"history cpu 1h extra":              contract.CodeInvalidArgument,
		"history cpu  1h":                   contract.CodeInvalidArgument,
		"history gpu 1h":                    contract.CodeInvalidArgument,
		"history cpu 30d":                   contract.CodeInvalidArgument,
		"history cpu 1h;id":                 contract.CodeInvalidArgument,
		"history cpu\t1h":                   contract.CodeInvalidArgument,
		"errors":                            contract.CodeInvalidArgument,
		"errors $(id)":                      contract.CodeInvalidArgument,
		"errors ../etc":                     contract.CodeInvalidArgument,
		"errors portal-data extra":          contract.CodeInvalidArgument,
		"errors unknown-app":                contract.CodeNotFound,
		"errors " + strings.Repeat("a", 41): contract.CodeInvalidArgument,
		strings.Repeat("a", 200):            contract.CodeUnknownCommand,
	}
	for line, want := range cases {
		code, out := run(t, env, line)
		if code == 0 {
			t.Errorf("%q: exit 0", line)
			continue
		}
		if got := errorCode(t, out); got != want {
			t.Errorf("%q: code %q, want %q", line, got, want)
		}
	}
}

func TestVersion(t *testing.T) {
	env := Env{Open: func(context.Context) (Reader, error) { t.Fatal("version must not open the store"); return nil, nil }}
	code, out := run(t, env, "version")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	contracttest.AssertShape(t, out, "version.json")
}

func contractSnapshot(t *testing.T) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, contracttest.Load(t, "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestSnapshot(t *testing.T) {
	env := newDB(t, `{"v":1,"apps":[]}`)
	code, out := run(t, env, "snapshot")
	if code != 0 || strings.TrimSpace(string(out)) != `{"v":1,"apps":[]}` {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestSnapshotWithoutDatabase(t *testing.T) {
	env := Env{
		Open: func(ctx context.Context) (Reader, error) {
			return store.OpenReadOnly(ctx, filepath.Join(t.TempDir(), "none.db"))
		},
		Now: time.Now,
	}
	code, out := run(t, env, "snapshot")
	if code == 0 || errorCode(t, out) != contract.CodeUnavailable {
		t.Errorf("exit %d: %s", code, out)
	}
	// An empty database also answers unavailable.
	path := filepath.Join(t.TempDir(), "empty.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	env.Open = func(ctx context.Context) (Reader, error) { return store.OpenReadOnly(ctx, path) }
	code, out = run(t, env, "snapshot")
	if code == 0 || errorCode(t, out) != contract.CodeUnavailable {
		t.Errorf("empty db: exit %d: %s", code, out)
	}
}

func TestHistory(t *testing.T) {
	env := newDB(t, `{"v":1,"apps":[]}`)
	want := map[string]struct {
		step   int64
		points int
	}{"1h": {60, 60}, "24h": {300, 288}, "7d": {2100, 288}}
	for _, metric := range []string{"cpu", "ram", "disk", "net"} {
		for rng, w := range want {
			code, out := run(t, env, "history "+metric+" "+rng)
			if code != 0 {
				t.Fatalf("%s %s: exit %d: %s", metric, rng, code, out)
			}
			contracttest.AssertShape(t, out, "history.json")
			var h contract.History
			json.Unmarshal(out, &h)
			if h.Metric != metric || h.Range != rng || h.StepSec != w.step || len(h.Points) != w.points {
				t.Errorf("%s %s: metric %s range %s step %d points %d", metric, rng, h.Metric, h.Range, h.StepSec, len(h.Points))
			}
			last := h.Points[len(h.Points)-1]
			if last.T > now.Unix() || last.T+w.step <= now.Unix() {
				t.Errorf("%s %s: last bucket %d does not hold now", metric, rng, last.T)
			}
			for _, p := range h.Points {
				if p.Max < p.Avg {
					t.Errorf("max %v < avg %v", p.Max, p.Avg)
				}
				if p.T%w.step != 0 {
					t.Errorf("bucket %d not aligned to %d", p.T, w.step)
				}
			}
			if metric == "net" && (h.Unit != "bytesPerSec" || h.Points[0].Avg != 3000) {
				t.Errorf("net: unit %s avg %v", h.Unit, h.Points[0].Avg)
			}
			if metric != "net" && h.Unit != "percent" {
				t.Errorf("%s: unit %s", metric, h.Unit)
			}
		}
	}
}

func TestErrors(t *testing.T) {
	env := newDB(t, contractSnapshot(t))
	code, out := run(t, env, "errors portal-data")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	contracttest.AssertShape(t, out, "errors.json")
	var e contract.Errors
	json.Unmarshal(out, &e)
	if e.App != "portal-data" || e.Groups == nil || e.Since != now.Unix()-86400 {
		t.Errorf("errors = %+v", e)
	}
}

type brokenReader struct{}

func (brokenReader) Latest(context.Context) ([]byte, error) { return nil, errors.New("disk I/O error") }
func (brokenReader) History(context.Context, string, int64, int64) ([]contract.Point, error) {
	return nil, errors.New("database is locked")
}
func (brokenReader) ErrorGroups(context.Context, string, int64, int) ([]contract.ErrorGroup, error) {
	return nil, errors.New("database is locked")
}
func (brokenReader) Close() error { return nil }

func TestStoreErrorsAreUnavailable(t *testing.T) {
	env := Env{Open: func(context.Context) (Reader, error) { return brokenReader{}, nil }, Now: time.Now}
	for _, line := range []string{"snapshot", "history cpu 1h", "errors portal-data"} {
		code, out := run(t, env, line)
		if code == 0 || errorCode(t, out) != contract.CodeUnavailable {
			t.Errorf("%s: exit %d: %s", line, code, out)
		}
		if strings.Contains(string(out), "locked") || strings.Contains(string(out), "I/O") {
			t.Errorf("%s: internal error leaked: %s", line, out)
		}
	}
}

func TestErrorsFromStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "metrics.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	st.Save(ctx, store.Sample{T: now.Unix()}, []byte(contractSnapshot(t)))
	hit := func(fp string, at int64) store.ErrorHit {
		return store.ErrorHit{App: "portal-data", Fingerprint: fp, Type: "QueryException", Message: "m", Location: "UserController", At: at}
	}
	st.RecordErrors(ctx, []store.ErrorHit{
		hit("old000000000", now.Unix()-2*86400),
		hit("a1b2c3d4e5f6", now.Unix()-3600), hit("a1b2c3d4e5f6", now.Unix()-60),
		hit("ffffffffffff", now.Unix()-120),
	})
	st.Close()
	env := Env{Open: func(ctx context.Context) (Reader, error) { return store.OpenReadOnly(ctx, path) }, Now: func() time.Time { return now }}
	code, out := run(t, env, "errors portal-data")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	contracttest.AssertShape(t, out, "errors.json")
	var e contract.Errors
	json.Unmarshal(out, &e)
	if len(e.Groups) != 2 || e.Groups[0].Fingerprint != "a1b2c3d4e5f6" || e.Groups[0].Count != 2 {
		t.Errorf("groups %+v", e.Groups)
	}
	if code, out := run(t, env, "errors other-app"); code == 0 || errorCode(t, out) != contract.CodeNotFound {
		t.Errorf("unknown app: exit %d %s", code, out)
	}
}
