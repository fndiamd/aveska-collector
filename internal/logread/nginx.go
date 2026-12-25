package logread

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/logtail"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Traffic limits.
const (
	// TopN is the length of topIps and topPaths.
	TopN = 5
	// maxKeysPerMinute bounds the addresses and paths remembered per
	// minute, so a scan of random paths cannot grow memory.
	maxKeysPerMinute = 1000
	maxPathLen       = 200
	ringMinutes      = 60
)

// Request is one parsed access log line.
type Request struct {
	At     time.Time
	IP     string
	Path   string
	Status int
}

// ParseAccess reads one line of the nginx "combined" format:
//
//	203.0.113.7 - - [25/Dec/2026:10:00:01 +0700] "GET /api/sync?x=1 HTTP/1.1" 200 512 "-" "curl/8"
//
// The path loses its query string. A request line that is not
// "METHOD PATH PROTO" keeps an empty path.
func ParseAccess(line []byte) (Request, bool) {
	var r Request
	sp := bytes.IndexByte(line, ' ')
	if sp <= 0 {
		return r, false
	}
	ip, err := netip.ParseAddr(string(line[:sp]))
	if err != nil {
		return r, false
	}
	r.IP = ip.Unmap().String()
	lb := bytes.IndexByte(line, '[')
	rb := bytes.IndexByte(line, ']')
	if lb < 0 || rb < lb {
		return r, false
	}
	t, err := time.Parse("02/Jan/2006:15:04:05 -0700", string(line[lb+1:rb]))
	if err != nil {
		return r, false
	}
	r.At = t
	rest := line[rb+1:]
	q1 := bytes.IndexByte(rest, '"')
	if q1 < 0 {
		return r, false
	}
	q2 := bytes.IndexByte(rest[q1+1:], '"')
	if q2 < 0 {
		return r, false
	}
	req := rest[q1+1 : q1+1+q2]
	after := bytes.TrimLeft(rest[q1+q2+2:], " ")
	if len(after) < 3 {
		return r, false
	}
	status, err := strconv.Atoi(string(after[:3]))
	if err != nil || status < 100 || status > 599 {
		return r, false
	}
	r.Status = status
	if parts := bytes.SplitN(req, []byte{' '}, 3); len(parts) == 3 && len(parts[1]) > 0 && parts[1][0] == '/' {
		p := parts[1]
		if i := bytes.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		if len(p) > maxPathLen {
			p = p[:maxPathLen]
		}
		r.Path = string(p)
	}
	return r, true
}

type minuteAgg struct {
	t      int64
	total  int64
	viaCDN int64
	ips    map[string]int64
	paths  map[string]int64
}

func (m *minuteAgg) bump(set map[string]int64, key string) {
	if _, ok := set[key]; ok || len(set) < maxKeysPerMinute {
		set[key]++
	}
}

// Nginx counts requests in the access logs: per minute in SQLite for the
// 5xx and traffic rules, and the top addresses and paths of the last hour in
// memory.
type Nginx struct {
	Paths    []string
	MaxBytes int64
	// Optional is set for the default path: a VPS without nginx then has
	// no traffic section and no error.
	Optional bool

	tails map[string]*logtail.Tailer
	ring  [ringMinutes]minuteAgg
	notes []string
}

// Name implements Reader.
func (r *Nginx) Name() string { return "nginx" }

// Notes implements Noter.
func (r *Nginx) Notes() []string { return r.notes }

func (r *Nginx) setup(ctx context.Context, st *store.Store) error {
	if r.tails != nil {
		return nil
	}
	tails := map[string]*logtail.Tailer{}
	for _, p := range r.Paths {
		var start *logtail.Position
		pos, found, err := st.Position(ctx, "file:nginx:"+p)
		if err != nil {
			return err
		}
		if found {
			start = &logtail.Position{Inode: pos.Inode, Offset: pos.Offset, HeadLen: pos.HeadLen, HeadSum: pos.HeadSum}
		}
		t := logtail.New(p, start)
		if r.MaxBytes > 0 {
			t.MaxBytes = r.MaxBytes
		}
		tails[p] = t
	}
	r.tails = tails
	return nil
}

func (r *Nginx) slot(minute int64) *minuteAgg {
	m := &r.ring[(minute/60)%ringMinutes]
	if m.t != minute {
		*m = minuteAgg{t: minute, ips: map[string]int64{}, paths: map[string]int64{}}
	}
	return m
}

// Read implements Reader.
func (r *Nginx) Read(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) ([]contract.Event, error) {
	r.notes = nil
	if len(r.Paths) == 0 {
		return nil, nil
	}
	if err := r.setup(ctx, st); err != nil {
		return nil, err
	}
	minutes := map[int64]store.HTTPCounts{}
	hourAgo := now.Add(-time.Hour).Unix()
	readable := 0
	var errs []error
	for _, p := range r.Paths {
		t := r.tails[p]
		_, err := t.Read(func(line []byte) {
			req, ok := ParseAccess(line)
			if !ok {
				return
			}
			at := req.At.Unix()
			if at > now.Unix()+60 {
				at = now.Unix() // clock skew
			}
			minute := at / 60 * 60
			c := minutes[minute]
			c.Total++
			switch req.Status / 100 {
			case 2:
				c.S2++
			case 3:
				c.S3++
			case 4:
				c.S4++
			case 5:
				c.S5++
			}
			minutes[minute] = c
			if at < hourAgo {
				return
			}
			m := r.slot(minute)
			m.total++
			if isCloudflare(req.IP) {
				m.viaCDN++
			}
			m.bump(m.ips, req.IP)
			if req.Path != "" {
				m.bump(m.paths, req.Path)
			}
		})
		switch {
		case err == nil:
			readable++
		case errors.Is(err, fs.ErrNotExist) && r.Optional:
			// nginx not installed or not logging yet: no traffic section.
		default:
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		}
		if t.Started() {
			pos := t.Position()
			if err := st.SetPosition(ctx, "file:nginx:"+p, store.LogPosition{Inode: pos.Inode, Offset: pos.Offset, HeadLen: pos.HeadLen, HeadSum: pos.HeadSum}); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := st.AddHTTP(ctx, minutes); err != nil {
		errs = append(errs, err)
	}
	if readable == 0 {
		return nil, errors.Join(errs...)
	}
	if err := r.fill(ctx, st, now, snap); err != nil {
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (r *Nginx) fill(ctx context.Context, st *store.Store, now time.Time, snap *contract.Snapshot) error {
	cur := now.Unix() / 60 * 60
	hour, err := st.HTTPSince(ctx, cur-59*60)
	if err != nil {
		return err
	}
	// The last 5 complete minutes; the current one is still filling.
	five, err := st.HTTPBetween(ctx, cur-5*60, cur)
	if err != nil {
		return err
	}
	base, err := st.HTTPBaseline(ctx, now.Unix())
	if err != nil {
		return err
	}
	ips, paths := map[string]int64{}, map[string]int64{}
	var total, viaCDN int64
	for i := range r.ring {
		m := &r.ring[i]
		if m.t < cur-59*60 || m.t > cur {
			continue
		}
		total += m.total
		viaCDN += m.viaCDN
		for k, n := range m.ips {
			ips[k] += n
		}
		for k, n := range m.paths {
			paths[k] += n
		}
	}
	snap.Traffic = &contract.Traffic{
		Requests1h: hour.Total,
		Status:     contract.TrafficStatus{S2xx: hour.S2, S3xx: hour.S3, S4xx: hour.S4, S5xx: hour.S5},
		TopIPs:     []contract.IPCount{},
		TopPaths:   []contract.PathCount{},
	}
	for _, kv := range top(ips) {
		snap.Traffic.TopIPs = append(snap.Traffic.TopIPs, contract.IPCount{IP: kv.key, Count: kv.n})
	}
	for _, kv := range top(paths) {
		snap.Traffic.TopPaths = append(snap.Traffic.TopPaths, contract.PathCount{Path: kv.key, Count: kv.n})
	}
	snap.HeartbeatTraffic = &contract.HeartbeatTraffic{Requests5m: five.Total, Errors5xx5m: five.S5, BaselinePerMin: base}
	if total >= 100 && viaCDN*2 >= total {
		r.notes = append(r.notes, "access log nginx: sebagian besar request tercatat dari IP Cloudflare; pasang set_real_ip_from untuk rentang Cloudflare dan real_ip_header CF-Connecting-IP supaya IP teratas benar")
	}
	return nil
}

type keyCount struct {
	key string
	n   int64
}

func top(m map[string]int64) []keyCount {
	out := make([]keyCount, 0, len(m))
	for k, n := range m {
		out = append(out, keyCount{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].n != out[j].n {
			return out[i].n > out[j].n
		}
		return out[i].key < out[j].key
	})
	if len(out) > TopN {
		out = out[:TopN]
	}
	return out
}

// cloudflare lists the published Cloudflare ranges
// (https://www.cloudflare.com/ips/).
var cloudflare = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
		"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
		"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
		"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
		"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func isCloudflare(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	for _, p := range cloudflare {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
