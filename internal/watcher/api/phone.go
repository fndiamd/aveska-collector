package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
	"github.com/fndiamd/aveska-collector/internal/watcher/wconfig"
)

// Pairing limits.
const (
	// PairMaxFailures wrong codes delete the active code.
	PairMaxFailures = 5
	// PairPerMinute bounds POST /v1/pair requests from anyone.
	PairPerMinute = 20
	// MaxMuteMinutes is the longest mute, 7 days.
	MaxMuteMinutes = 7 * 24 * 60
)

// History ranges of GET /v1/apps/{id}/history and their bucket sizes.
var historyRanges = map[string]struct{ span, step time.Duration }{
	"24h": {24 * time.Hour, time.Hour},
	"7d":  {7 * 24 * time.Hour, 6 * time.Hour},
	"30d": {30 * 24 * time.Hour, 24 * time.Hour},
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) unavailable(w http.ResponseWriter, what string, err error) {
	h.Log.Error(what, "err", err)
	writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Watcher sedang bermasalah")
}

type phoneHandler func(w http.ResponseWriter, r *http.Request, dev watchdb.Device)

// phone wraps an endpoint that needs a phone token. Revoked tokens are gone
// from the database, so they fail on the next request.
func (h *Handler) phone(next phoneHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t, ok := token.FromHeader(r.Header.Get("Authorization"))
		if !ok {
			writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token tidak ada")
			return
		}
		if !token.HasPrefix(t, token.PrefixDevice) {
			writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token ini bukan token HP")
			return
		}
		dev, err := h.Store.DeviceByToken(r.Context(), token.Hash(t), h.Now().Unix())
		if errors.Is(err, watchdb.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Token tidak dikenal atau sudah dicabut")
			return
		}
		if err != nil {
			h.unavailable(w, "device lookup", err)
			return
		}
		next(w, r, dev)
	}
}

// decode reads a JSON body with v: 1 into dst.
func decode(w http.ResponseWriter, r *http.Request, dst any) ([]byte, bool) {
	raw, ok := readBody(w, r)
	if !ok {
		return nil, false
	}
	var head struct {
		V int `json:"v"`
	}
	if json.Unmarshal(raw, &head) != nil || json.Unmarshal(raw, dst) != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Isi permintaan bukan JSON yang valid")
		return nil, false
	}
	if head.V != buildinfo.ContractVersion {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "v harus 1")
		return nil, false
	}
	return raw, true
}

// limiter allows n events per window, for everyone together.
type limiter struct {
	n      int
	window time.Duration
	now    func() time.Time

	mu    sync.Mutex
	start time.Time
	count int
}

func newLimiter(n int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{n: n, window: window, now: now}
}

func (l *limiter) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.start) >= l.window {
		l.start, l.count = now, 0
	}
	l.count++
	return l.count <= l.n
}

func validDeviceName(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 60 &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func (h *Handler) pairDevice(w http.ResponseWriter, r *http.Request) {
	if !h.pair.allow() {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, CodeTooMany, "Terlalu banyak percobaan, tunggu 1 menit")
		return
	}
	var req struct {
		Code       string `json:"code"`
		DeviceName string `json:"deviceName"`
	}
	if _, ok := decode(w, r, &req); !ok {
		return
	}
	if len(req.Code) != 6 || strings.Trim(req.Code, "0123456789") != "" {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Kode pairing berisi 6 angka")
		return
	}
	if !validDeviceName(req.DeviceName) {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Nama HP harus 1-60 karakter dalam satu baris")
		return
	}
	tok := token.New(token.PrefixDevice)
	id, err := h.Store.Pair(r.Context(), token.Hash(req.Code), req.DeviceName, token.Hash(tok), h.Now().Unix(), PairMaxFailures)
	if errors.Is(err, watchdb.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Kode salah, sudah dipakai, atau kedaluwarsa. Buat kode baru dengan: sudo aveska-watcher pair")
		return
	}
	if err != nil {
		h.unavailable(w, "pair", err)
		return
	}
	h.Log.Info("phone paired", "device", DeviceID(id), "name", req.DeviceName)
	writeJSON(w, http.StatusOK, map[string]any{"v": buildinfo.ContractVersion, "deviceId": DeviceID(id), "token": tok})
}

// DeviceID is the public id of a device: "d" and its number.
func DeviceID(id int64) string { return "d" + strconv.FormatInt(id, 10) }

// AlertID is the public id of an alert: "al" and its number.
func AlertID(id int64) string { return "al" + strconv.FormatInt(id, 10) }

func parseID(s, prefix string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimPrefix(s, prefix), 10, 64)
	return n, err == nil && n > 0 && strings.HasPrefix(s, prefix)
}

// config returns the stored configuration, or the default with revision 0.
func (h *Handler) config(ctx context.Context) ([]byte, error) {
	raw, _, err := h.Store.Config(ctx)
	if errors.Is(err, watchdb.ErrNotFound) {
		return json.Marshal(wconfig.Default(h.Timezone))
	}
	return raw, err
}

func (h *Handler) parsedConfig(ctx context.Context) (wconfig.Config, error) {
	raw, err := h.config(ctx)
	if err != nil {
		return wconfig.Config{}, err
	}
	return wconfig.Parse(raw)
}

func writeRaw(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(raw)
}

func (h *Handler) getConfig(w http.ResponseWriter, r *http.Request, _ watchdb.Device) {
	raw, err := h.config(r.Context())
	if err != nil {
		h.unavailable(w, "read config", err)
		return
	}
	writeRaw(w, http.StatusOK, raw)
}

// putConfig saves the configuration when its revision is the latest the
// watcher has. Otherwise it answers 409 with the latest configuration, so a
// change from another phone is not overwritten.
func (h *Handler) putConfig(w http.ResponseWriter, r *http.Request, dev watchdb.Device) {
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	cfg, err := wconfig.Parse(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, err.Error())
		return
	}
	saved, rev, err := h.Store.PutConfig(r.Context(), cfg, raw, cfg.Revision, h.Now().Unix())
	if errors.Is(err, watchdb.ErrConflict) {
		latest, err := h.config(r.Context())
		if err != nil {
			h.unavailable(w, "read config", err)
			return
		}
		writeRaw(w, http.StatusConflict, latest)
		return
	}
	if err != nil {
		h.unavailable(w, "save config", err)
		return
	}
	h.Log.Info("config saved", "revision", rev, "device", DeviceID(dev.ID))
	if h.OnConfig != nil {
		h.OnConfig()
	}
	writeRaw(w, http.StatusOK, saved)
}

func (h *Handler) serverToken(w http.ResponseWriter, r *http.Request, dev watchdb.Device) {
	id := r.PathValue("id")
	cfg, err := h.parsedConfig(r.Context())
	if err != nil {
		h.unavailable(w, "read config", err)
		return
	}
	srv, ok := cfg.Server(id)
	if !ok {
		writeError(w, http.StatusNotFound, CodeNotFound, "VPS ini belum ada di konfigurasi watcher; simpan konfigurasi dulu")
		return
	}
	tok := token.New(token.PrefixVPS)
	if _, err := h.Store.SetServerToken(r.Context(), srv.ID, srv.Name, token.Hash(tok), h.Now().Unix()); err != nil {
		h.unavailable(w, "server token", err)
		return
	}
	h.Log.Info("server token issued", "server", srv.ID, "device", DeviceID(dev.ID))
	writeJSON(w, http.StatusOK, map[string]any{"v": buildinfo.ContractVersion, "serverId": srv.ID, "token": tok})
}

type lastValues struct {
	CPU  *float64 `json:"cpu"`
	RAM  *float64 `json:"ram"`
	Disk *float64 `json:"disk"`
}

type serverJSON struct {
	ID              string      `json:"id"`
	Status          string      `json:"status"`
	LastHeartbeatAt *int64      `json:"lastHeartbeatAt"`
	Last            *lastValues `json:"last"`
}

type appJSON struct {
	ID           string   `json:"id"`
	Status       string   `json:"status"`
	CheckedAt    int64    `json:"checkedAt"`
	HTTPStatus   *int     `json:"httpStatus"`
	LatencyMs    *int     `json:"latencyMs"`
	Uptime24h    *float64 `json:"uptime24h"`
	SSLExpiresAt *int64   `json:"sslExpiresAt"`
	Error        *string  `json:"error"`
}

// Status values of GET /v1/state.
const (
	StatusOK      = "ok"
	StatusWarning = "warning"
	StatusDown    = "down"
)

// state lists servers that sent at least one heartbeat and apps that were
// checked at least once. Status comes from the active alerts: down for a
// critical one, warning for any other or for an app whose last check
// failed.
func (h *Handler) state(w http.ResponseWriter, r *http.Request, _ watchdb.Device) {
	ctx := r.Context()
	now := h.Now()
	cfg, err := h.parsedConfig(ctx)
	if err != nil {
		h.unavailable(w, "read config", err)
		return
	}
	servers, err := h.Store.Servers(ctx)
	if err != nil {
		h.unavailable(w, "read servers", err)
		return
	}
	alerts, err := h.Store.Alerts(ctx, true, 5000)
	if err != nil {
		h.unavailable(w, "read alerts", err)
		return
	}
	worst := map[string]string{} // "server/s1" -> status
	for _, a := range alerts {
		if a.Status != watchdb.StatusFiring {
			continue
		}
		k := a.TargetType + "/" + a.TargetID
		if a.Severity == "critical" {
			worst[k] = StatusDown
		} else if worst[k] == "" {
			worst[k] = StatusWarning
		}
	}
	out := struct {
		V       int          `json:"v"`
		Now     int64        `json:"now"`
		Servers []serverJSON `json:"servers"`
		Apps    []appJSON    `json:"apps"`
	}{V: buildinfo.ContractVersion, Now: now.Unix(), Servers: []serverJSON{}, Apps: []appJSON{}}
	for _, s := range servers {
		if s.LastHeartbeatAt == nil {
			continue
		}
		status := worst["server/"+s.ID]
		if status == "" {
			status = StatusOK
		}
		out.Servers = append(out.Servers, serverJSON{ID: s.ID, Status: status, LastHeartbeatAt: s.LastHeartbeatAt, Last: &lastValues{s.CPU, s.RAM, s.Disk}})
	}
	states, err := h.Store.AppStates(ctx)
	if err != nil {
		h.unavailable(w, "read app states", err)
		return
	}
	uptime, err := h.Store.Uptime(ctx, now.Add(-24*time.Hour).Unix())
	if err != nil {
		h.unavailable(w, "read uptime", err)
		return
	}
	for _, a := range cfg.Apps {
		st, ok := states[a.ID]
		if !ok {
			continue
		}
		status := worst["app/"+a.ID]
		if status == "" && !st.OK {
			status = StatusWarning
		}
		if status == "" {
			status = StatusOK
		}
		var up *float64
		if v, ok := uptime[a.ID]; ok {
			up = &v
		}
		out.Apps = append(out.Apps, appJSON{ID: a.ID, Status: status, CheckedAt: st.CheckedAt, HTTPStatus: st.HTTPStatus,
			LatencyMs: st.LatencyMs, Uptime24h: up, SSLExpiresAt: st.SSLExpiresAt, Error: st.Error})
	}
	writeJSON(w, http.StatusOK, out)
}

type historyPoint struct {
	T         int64   `json:"t"`
	Uptime    float64 `json:"uptime"`
	LatencyMs *int    `json:"latencyMs"`
}

func (h *Handler) appHistory(w http.ResponseWriter, r *http.Request, _ watchdb.Device) {
	id := r.PathValue("id")
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "24h"
	}
	spec, ok := historyRanges[rng]
	if !ok {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "range harus 24h, 7d, atau 30d")
		return
	}
	cfg, err := h.parsedConfig(r.Context())
	if err != nil {
		h.unavailable(w, "read config", err)
		return
	}
	if _, ok := cfg.App(id); !ok {
		writeError(w, http.StatusNotFound, CodeNotFound, "App tidak ada di konfigurasi watcher")
		return
	}
	step := int64(spec.step / time.Second)
	// Start at a bucket boundary so the first bucket is whole.
	since := (h.Now().Add(-spec.span).Unix()/step + 1) * step
	pts, err := h.Store.AppHistory(r.Context(), id, since, step)
	if err != nil {
		h.unavailable(w, "read history", err)
		return
	}
	out := struct {
		V       int            `json:"v"`
		AppID   string         `json:"appId"`
		Range   string         `json:"range"`
		StepSec int64          `json:"stepSec"`
		Points  []historyPoint `json:"points"`
	}{V: buildinfo.ContractVersion, AppID: id, Range: rng, StepSec: step, Points: []historyPoint{}}
	for _, p := range pts {
		out.Points = append(out.Points, historyPoint{T: p.T, Uptime: p.Uptime, LatencyMs: p.LatencyMs})
	}
	writeJSON(w, http.StatusOK, out)
}

type targetJSON struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type alertJSON struct {
	ID         string     `json:"id"`
	Rule       string     `json:"rule"`
	Severity   string     `json:"severity"`
	Status     string     `json:"status"`
	Target     targetJSON `json:"target"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	StartedAt  int64      `json:"startedAt"`
	ResolvedAt *int64     `json:"resolvedAt"`
	MutedUntil *int64     `json:"mutedUntil"`
}

func alertOut(a watchdb.Alert, now int64) alertJSON {
	var started int64
	if a.StartedAt != nil {
		started = *a.StartedAt
	}
	muted := a.MutedUntil
	if muted != nil && *muted <= now {
		muted = nil
	}
	return alertJSON{ID: AlertID(a.ID), Rule: a.Rule, Severity: a.Severity, Status: a.Status,
		Target: targetJSON{a.TargetType, a.TargetID}, Title: a.Title, Body: a.Body,
		StartedAt: started, ResolvedAt: a.ResolvedAt, MutedUntil: muted}
}

func (h *Handler) alerts(w http.ResponseWriter, r *http.Request, _ watchdb.Device) {
	q := r.URL.Query()
	limit := 50
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, CodeInvalidArgument, "limit harus 1-100")
			return
		}
		limit = n
	}
	var before int64
	if s := q.Get("before"); s != "" {
		n, ok := parseID(s, "al")
		if !ok {
			writeError(w, http.StatusBadRequest, CodeInvalidArgument, "before harus id alert, misalnya al12")
			return
		}
		before = n
	}
	// One more than asked tells whether another page exists.
	list, err := h.Store.AlertPage(r.Context(), before, limit+1)
	if err != nil {
		h.unavailable(w, "read alerts", err)
		return
	}
	out := struct {
		V          int         `json:"v"`
		Alerts     []alertJSON `json:"alerts"`
		NextBefore *string     `json:"nextBefore"`
	}{V: buildinfo.ContractVersion, Alerts: []alertJSON{}}
	if len(list) > limit {
		list = list[:limit]
		next := AlertID(list[limit-1].ID)
		out.NextBefore = &next
	}
	now := h.Now().Unix()
	for _, a := range list {
		out.Alerts = append(out.Alerts, alertOut(a, now))
	}
	writeJSON(w, http.StatusOK, out)
}

// mute silences the reminders of a firing alert for some minutes; 0 ends
// the mute. The answer is the alert as it is now.
func (h *Handler) mute(w http.ResponseWriter, r *http.Request, dev watchdb.Device) {
	id, ok := parseID(r.PathValue("id"), "al")
	if !ok {
		writeError(w, http.StatusNotFound, CodeNotFound, "Alert tidak ditemukan")
		return
	}
	var req struct {
		Minutes *int `json:"minutes"`
	}
	if _, ok := decode(w, r, &req); !ok {
		return
	}
	if req.Minutes == nil || *req.Minutes < 0 || *req.Minutes > MaxMuteMinutes {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, fmt.Sprintf("minutes harus 0-%d", MaxMuteMinutes))
		return
	}
	now := h.Now()
	var until *int64
	if *req.Minutes > 0 {
		u := now.Add(time.Duration(*req.Minutes) * time.Minute).Unix()
		until = &u
	}
	switch err := h.Store.Mute(r.Context(), id, until); {
	case errors.Is(err, watchdb.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "Alert tidak ditemukan")
		return
	case errors.Is(err, watchdb.ErrResolved):
		writeError(w, http.StatusConflict, CodeConflict, "Alert sudah pulih")
		return
	case err != nil:
		h.unavailable(w, "mute", err)
		return
	}
	a, err := h.Store.AlertByID(r.Context(), id)
	if err != nil {
		h.unavailable(w, "read alert", err)
		return
	}
	h.Log.Info("alert muted", "alert", AlertID(id), "minutes", *req.Minutes, "device", DeviceID(dev.ID))
	writeJSON(w, http.StatusOK, map[string]any{"v": buildinfo.ContractVersion, "alert": alertOut(a, now.Unix())})
}

func (h *Handler) devicePush(w http.ResponseWriter, r *http.Request, dev watchdb.Device) {
	var req struct {
		Token *string `json:"token"`
	}
	if _, ok := decode(w, r, &req); !ok {
		return
	}
	if req.Token != nil && (*req.Token == "" || len(*req.Token) > 4096 || strings.ContainsAny(*req.Token, " \t\r\n")) {
		writeError(w, http.StatusBadRequest, CodeInvalidArgument, "Token FCM tidak valid")
		return
	}
	if err := h.Store.SetPushToken(r.Context(), dev.ID, req.Token); err != nil {
		h.unavailable(w, "push token", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) testNotification(w http.ResponseWriter, r *http.Request, dev watchdb.Device) {
	err := ErrNoChannel
	if h.Notify != nil {
		err = h.Notify(r.Context(), fmt.Sprintf("[TES] Notifikasi uji dari %s.", dev.Name), dev)
	}
	if errors.Is(err, ErrNoChannel) {
		writeError(w, http.StatusServiceUnavailable, CodeUnavailable, "Telegram belum diatur di watcher dan push HP ini belum aktif")
		return
	}
	if err != nil {
		h.unavailable(w, "test notification", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
