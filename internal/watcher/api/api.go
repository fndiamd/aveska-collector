// Package api is the watcher's HTTP API. This stage serves the collector
// side: POST /v1/heartbeat with a VPS token, and the public GET /healthz.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// MaxBody bounds a request body.
const MaxBody = 256 << 10

// Handler serves the API.
type Handler struct {
	st          *watchdb.Store
	onHeartbeat func(ctx context.Context, serverID string, applied bool) error
	now         func() time.Time
	log         *slog.Logger
	mux         *http.ServeMux
}

// New returns the API handler. onHeartbeat runs after each stored heartbeat.
func New(st *watchdb.Store, onHeartbeat func(ctx context.Context, serverID string, applied bool) error, now func() time.Time, log *slog.Logger) *Handler {
	if now == nil {
		now = time.Now
	}
	h := &Handler{st: st, onHeartbeat: onHeartbeat, now: now, log: log, mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /healthz", h.healthz)
	h.mux.HandleFunc("POST /v1/heartbeat", h.heartbeat)
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "Alamat tidak dikenal")
	})
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok"))
}

// Error codes of the watcher API.
const (
	CodeUnauthorized    = "unauthorized"
	CodeInvalidArgument = contract.CodeInvalidArgument
	CodeTooLarge        = "too_large"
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
	id, err := h.st.ServerByToken(r.Context(), token.Hash(t))
	if errors.Is(err, watchdb.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token tidak dikenal atau sudah dicabut")
		return "", false
	}
	if err != nil {
		h.log.Error("token lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
		return "", false
	}
	return id, true
}

func (h *Handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	received := h.now().Unix()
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
	applied, err := h.st.SaveHeartbeat(r.Context(), id, watchdb.Heartbeat{
		ReceivedAt: received,
		SampledAt:  hb.SampledAt,
		Collector:  hb.Collector,
		CPU:        hb.Resources.CPU,
		RAM:        hb.Resources.RAM,
		Disk:       hb.Resources.Disk,
		Raw:        raw,
	})
	if err != nil {
		h.log.Error("save heartbeat", "server", id, "err", err)
		writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
		return
	}
	// The heartbeat is stored; a rule error is logged, not reported to the
	// collector, which could do nothing about it.
	if h.onHeartbeat != nil {
		if err := h.onHeartbeat(r.Context(), id, applied); err != nil {
			h.log.Error("judge heartbeat", "server", id, "err", err)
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
