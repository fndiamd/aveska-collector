// Package api is the watcher's HTTP API from docs/02-kontrak-data.md: the
// collector side with VPS tokens, the phone side with phone tokens, and the
// public GET /healthz. A VPS token is never accepted where a phone token is
// expected, and the other way round.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// ErrNoChannel means no channel could deliver a test notification.
var ErrNoChannel = errors.New("no notification channel")

// MaxBody bounds a request body.
const MaxBody = 256 << 10

// Deps are what the handler needs from the rest of the watcher. Only Store
// is required.
type Deps struct {
	Store *watchdb.Store
	// OnHeartbeat runs after each stored heartbeat.
	OnHeartbeat func(ctx context.Context, serverID string, hb *contract.Heartbeat, applied bool) error
	// OnEvent runs once for each event id of a server.
	OnEvent func(ctx context.Context, serverID string, ev contract.Event) error
	// OnConfig runs after the phone saved a configuration.
	OnConfig func()
	// Health reports why the watcher is not working, nil when it is.
	Health func() error
	// Notify queues a test notification for Telegram and for the phone's
	// push. It returns ErrNoChannel when neither can deliver; nil Notify
	// behaves the same.
	Notify func(ctx context.Context, text string, dev watchdb.Device) error
	// Timezone is the default of a configuration not saved yet.
	Timezone string
	Now      func() time.Time
	Log      *slog.Logger
}

// Handler serves the API.
type Handler struct {
	Deps
	mux  *http.ServeMux
	pair *limiter
}

// New returns the API handler.
func New(d Deps) *Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Timezone == "" {
		d.Timezone = "UTC"
	}
	h := &Handler{Deps: d, mux: http.NewServeMux(), pair: newLimiter(PairPerMinute, time.Minute, d.Now)}
	h.mux.HandleFunc("GET /healthz", h.healthz)
	h.mux.HandleFunc("POST /v1/heartbeat", h.heartbeat)
	h.mux.HandleFunc("POST /v1/events", h.events)
	h.mux.HandleFunc("POST /v1/pair", h.pairDevice)
	h.mux.HandleFunc("GET /v1/config", h.phone(h.getConfig))
	h.mux.HandleFunc("PUT /v1/config", h.phone(h.putConfig))
	h.mux.HandleFunc("POST /v1/servers/{id}/token", h.phone(h.serverToken))
	h.mux.HandleFunc("GET /v1/state", h.phone(h.state))
	h.mux.HandleFunc("GET /v1/apps/{id}/history", h.phone(h.appHistory))
	h.mux.HandleFunc("GET /v1/alerts", h.phone(h.alerts))
	h.mux.HandleFunc("POST /v1/alerts/{id}/mute", h.phone(h.mute))
	h.mux.HandleFunc("PUT /v1/device/push", h.phone(h.devicePush))
	h.mux.HandleFunc("POST /v1/test-notification", h.phone(h.testNotification))
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "Alamat tidak dikenal")
	})
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

// healthz answers "ok", or 503 when the watcher is stuck, so an outside
// monitor notices a watcher that runs but no longer judges rules.
func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if h.Health != nil {
		if err := h.Health(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("tidak sehat: " + err.Error()))
			return
		}
	}
	w.Write([]byte("ok"))
}

// Error codes of the watcher API.
const (
	CodeUnauthorized    = "unauthorized"
	CodeInvalidArgument = contract.CodeInvalidArgument
	CodeNotFound        = contract.CodeNotFound
	CodeConflict        = "conflict"
	CodeTooLarge        = "too_large"
	CodeTooMany         = "too_many_requests"
	CodeUnavailable     = contract.CodeUnavailable
)

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(contract.ErrorResponse{V: buildinfo.ContractVersion, Error: contract.ErrorDetail{Code: code, Message: msg}})
}

// vpsServer resolves the server id of the request's VPS token. The server
// comes only from the token, so one VPS cannot report for another.
func (h *Handler) vpsServer(w http.ResponseWriter, r *http.Request) (string, bool) {
	t, ok := token.FromHeader(r.Header.Get("Authorization"))
	if !ok {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token tidak ada")
		return "", false
	}
	if !token.HasPrefix(t, token.PrefixVPS) {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token ini bukan token VPS")
		return "", false
	}
	id, err := h.Store.ServerByToken(r.Context(), token.Hash(t))
	if errors.Is(err, watchdb.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token tidak dikenal atau sudah dicabut")
		return "", false
	}
	if err != nil {
		h.Log.Error("token lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
		return "", false
	}
	return id, true
}

func (h *Handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	received := h.Now().Unix()
	id, ok := h.vpsServer(w, r)
	if !ok {
		return
	}
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	var hb contract.Heartbeat
	if err := json.Unmarshal(raw, &hb); err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Heartbeat bukan JSON yang valid")
		return
	}
	if hb.V != buildinfo.ContractVersion || hb.SampledAt <= 0 || len(hb.Collector) > 64 {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Heartbeat tidak sesuai kontrak v1")
		return
	}
	for _, v := range []*float64{hb.Resources.CPU, hb.Resources.RAM, hb.Resources.Disk} {
		if v != nil && (*v < 0 || *v > 100) {
			writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Persen harus 0-100")
			return
		}
	}
	if t := hb.Traffic; t != nil && (t.Requests5m < 0 || t.Errors5xx5m < 0 || t.Errors5xx5m > t.Requests5m || t.BaselinePerMin != nil && *t.BaselinePerMin < 0) {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Nilai trafik tidak valid")
		return
	}
	if p := hb.Packages; p != nil && (p.CheckedAt <= 0 || p.Upgradable < 0 || p.Upgradable > MaxPackages || p.Security < 0 || p.Security > MaxPackages) {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Jumlah update paket tidak valid")
		return
	}
	applied, err := h.Store.SaveHeartbeat(r.Context(), id, watchdb.Heartbeat{
		ReceivedAt: received,
		SampledAt:  hb.SampledAt,
		Collector:  hb.Collector,
		CPU:        hb.Resources.CPU,
		RAM:        hb.Resources.RAM,
		Disk:       hb.Resources.Disk,
		Raw:        raw,
	})
	if err != nil {
		h.Log.Error("save heartbeat", "server", id, "err", err)
		writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
		return
	}
	// The heartbeat is stored; a rule error is logged, not reported to the
	// collector, which could do nothing about it.
	if h.OnHeartbeat != nil {
		if err := h.OnHeartbeat(r.Context(), id, &hb, applied); err != nil {
			h.Log.Error("judge heartbeat", "server", id, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// MaxPackages bounds the update counts of a heartbeat.
const MaxPackages = 100_000

// MaxEvents bounds one POST /v1/events.
const MaxEvents = 100

var eventID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// events stores the ids of a batch and judges each event seen for the first
// time. Unknown types are accepted and ignored, so a newer collector still
// gets through.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	id, ok := h.vpsServer(w, r)
	if !ok {
		return
	}
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	var batch contract.Events
	if err := json.Unmarshal(raw, &batch); err != nil || batch.V != buildinfo.ContractVersion {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Event tidak sesuai kontrak v1")
		return
	}
	if len(batch.Events) > MaxEvents {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Maksimal 100 event per permintaan")
		return
	}
	for _, ev := range batch.Events {
		if !eventID.MatchString(ev.ID) || ev.Type == "" || len(ev.Type) > 40 || ev.At <= 0 || ev.Data == nil {
			writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Event tidak sesuai kontrak v1")
			return
		}
	}
	now := h.Now().Unix()
	for _, ev := range batch.Events {
		fresh, err := h.Store.MarkEvent(r.Context(), id, ev.ID, now)
		if err != nil {
			h.Log.Error("store event", "server", id, "err", err)
			writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
			return
		}
		if !fresh || h.OnEvent == nil {
			continue
		}
		if err := h.OnEvent(r.Context(), id, ev); err != nil {
			h.Log.Error("judge event", "server", id, "type", ev.Type, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body := http.MaxBytesReader(w, r.Body, MaxBody)
	buf, err := io.ReadAll(body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, CodeTooLarge, "Isi permintaan terlalu besar")
		return nil, false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Isi permintaan tidak terbaca")
		return nil, false
	}
	return buf, true
}
