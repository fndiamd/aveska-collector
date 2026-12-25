package alerting

import (
	"fmt"
	"math"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// Request rules from docs/02-kontrak-data.md.
const (
	Rule5xxSpike     = "http_5xx_spike"
	RuleTrafficSpike = "traffic_spike"

	// Spike5xxShare and Spike5xxMin: more than 5% of at least 20 requests in
	// 5 minutes.
	Spike5xxShare = 0.05
	Spike5xxMin   = 20
	// TrafficFactor and TrafficMinPerMin: more than 5 times the average of
	// the same hour over 7 days, and more than 1,000 requests a minute.
	TrafficFactor    = 5.0
	TrafficMinPerMin = 1000.0
)

func is5xxSpike(t *contract.HeartbeatTraffic) bool {
	return t.Requests5m >= Spike5xxMin && float64(t.Errors5xx5m) > Spike5xxShare*float64(t.Requests5m)
}

func isTrafficSpike(t *contract.HeartbeatTraffic) bool {
	perMin := float64(t.Requests5m) / 5
	return t.BaselinePerMin != nil && perMin > TrafficFactor**t.BaselinePerMin && perMin > TrafficMinPerMin
}

// judgeTraffic fires and resolves the 5xx and traffic spike rules. A
// heartbeat without traffic keeps them as they are.
func (v eval) judgeTraffic(srv watchdb.ServerState, t *contract.HeartbeatTraffic) error {
	if t == nil {
		return nil
	}
	share := 0.0
	if t.Requests5m > 0 {
		share = float64(t.Errors5xx5m) / float64(t.Requests5m) * 100
	}
	perMin := math.Round(float64(t.Requests5m) / 5)
	rules := []struct {
		rule        string
		on          bool
		title, body string
		recovered   string
	}{
		{
			rule:      Rule5xxSpike,
			on:        is5xxSpike(t),
			title:     fmt.Sprintf("Lonjakan error 5xx di %s", srv.Name),
			body:      fmt.Sprintf("%d dari %d request (%s) dalam 5 menit.", t.Errors5xx5m, t.Requests5m, pct(share)),
			recovered: fmt.Sprintf("Error 5xx di %s kembali normal (%s dalam 5 menit).", srv.Name, pct(share)),
		},
		{
			rule:      RuleTrafficSpike,
			on:        isTrafficSpike(t),
			title:     fmt.Sprintf("Lonjakan trafik di %s", srv.Name),
			body:      fmt.Sprintf("%.0f request per menit, biasanya %s pada jam ini.", perMin, baseline(t.BaselinePerMin)),
			recovered: fmt.Sprintf("Trafik %s kembali normal (%.0f request per menit).", srv.Name, perMin),
		},
	}
	for _, r := range rules {
		a, err := v.active(r.rule, TargetServer, srv.ID, "")
		if err != nil {
			return err
		}
		switch {
		case r.on && a == nil:
			err = v.fire(watchdb.Alert{Rule: r.rule, Severity: SeverityWarning, TargetType: TargetServer, TargetID: srv.ID, Title: r.title, Body: r.body})
		case !r.on && a != nil:
			err = v.resolve(*a, r.recovered)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func baseline(b *float64) string {
	if b == nil {
		return "belum diketahui"
	}
	return fmt.Sprintf("%.0f", math.Round(*b))
}
