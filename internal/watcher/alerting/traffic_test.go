package alerting

import (
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

func (h *harness) beatTraffic(t *contract.HeartbeatTraffic) {
	h.t.Helper()
	ram, disk := 50.0, 40.0
	h.clock.advance(time.Minute) // only newer samples are judged
	now := h.clock.t.Unix()
	applied, err := h.st.SaveHeartbeat(h.ctx, "s1", watchdb.Heartbeat{ReceivedAt: now, SampledAt: now, Collector: "0.3.0", RAM: &ram, Disk: &disk, Raw: []byte("{}")})
	if err != nil {
		h.t.Fatal(err)
	}
	hb := &contract.Heartbeat{V: 1, SampledAt: now, Services: []contract.Service{}, Apps: []contract.HeartbeatApp{}, Traffic: t}
	if err := h.eng.OnHeartbeat(h.ctx, "s1", hb, applied); err != nil {
		h.t.Fatal(err)
	}
}

func f64(v float64) *float64 { return &v }

func Test5xxSpike(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 19, Errors5xx5m: 19}) // too few requests
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 100, Errors5xx5m: 5}) // exactly 5%
	h.expect()
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 100, Errors5xx5m: 6})
	h.expect("[PERINGATAN] Lonjakan error 5xx di db-prod-1\n6 dari 100 request (6%) dalam 5 menit.")
	h.clock.advance(time.Minute)
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 100, Errors5xx5m: 40})
	h.expect()
	h.beatTraffic(nil) // no access log this time: nothing changes
	h.expect()
	h.clock.advance(time.Minute)
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 100, Errors5xx5m: 1})
	h.expect("[PULIH] Error 5xx di db-prod-1 kembali normal (1% dalam 5 menit).")
}

func TestTrafficSpike(t *testing.T) {
	h := newHarness(t, -time.Hour)
	h.clock.set(0)
	// No baseline yet (less than 7 days of data): never a spike.
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 50000})
	h.expect()
	// 5x the baseline but under 1,000 a minute.
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 4000, BaselinePerMin: f64(100)})
	// Over 1,000 a minute but under 5x the baseline.
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 7500, BaselinePerMin: f64(400)})
	h.expect()
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 10500, BaselinePerMin: f64(400)})
	h.expect("[PERINGATAN] Lonjakan trafik di db-prod-1\n2100 request per menit, biasanya 400 pada jam ini.")
	h.clock.advance(5 * time.Minute)
	h.beatTraffic(&contract.HeartbeatTraffic{Requests5m: 2000, BaselinePerMin: f64(400)})
	h.expect("[PULIH] Trafik db-prod-1 kembali normal (400 request per menit).")
}
