// Package procfs parses the Linux /proc files the collector samples. Parsers
// take an io.Reader so tests can feed fixtures; Read* helpers open the file
// under a root directory, "/" in production.
package procfs

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxFileSize bounds how much of a /proc file is read.
const maxFileSize = 1 << 20

// FS reads files below Root, which is "/" on a real host.
type FS struct {
	Root string
}

func (fs FS) open(name string) (io.ReadCloser, error) {
	f, err := os.Open(filepath.Join(fs.Root, name))
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(f, maxFileSize), f}, nil
}

func read[T any](fs FS, name string, parse func(io.Reader) (T, error)) (T, error) {
	var zero T
	f, err := fs.open(name)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	v, err := parse(f)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

// CPUTimes are the aggregate jiffy counters from the "cpu" line of /proc/stat.
// Guest time is already included in User and Nice, so it is not kept.
type CPUTimes struct {
	User, Nice, System, Idle, IOWait, IRQ, SoftIRQ, Steal uint64
}

func (c CPUTimes) total() uint64 {
	return c.User + c.Nice + c.System + c.Idle + c.IOWait + c.IRQ + c.SoftIRQ + c.Steal
}

// ReadStat reads /proc/stat.
func (fs FS) ReadStat() (CPUTimes, error) { return read(fs, "proc/stat", ParseStat) }

// ParseStat parses the aggregate cpu line of /proc/stat.
func ParseStat(r io.Reader) (CPUTimes, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 || fields[0] != "cpu" {
			continue
		}
		// Kernels before 2.6.11 have fewer columns; steal needs at least 8.
		if len(fields) < 9 {
			return CPUTimes{}, errors.New("cpu line has too few fields")
		}
		var v [8]uint64
		for i := range v {
			n, err := strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				return CPUTimes{}, fmt.Errorf("cpu field %d: %w", i+1, err)
			}
			v[i] = n
		}
		return CPUTimes{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]}, nil
	}
	if err := sc.Err(); err != nil {
		return CPUTimes{}, err
	}
	return CPUTimes{}, errors.New("no cpu line")
}

// CPUUsage holds percentages of the interval between two samples.
type CPUUsage struct {
	// Busy is time spent running work: everything except idle, iowait and
	// steal, which are reported on their own.
	Busy, IOWait, Steal float64
}

// CPUBetween returns usage between two samples. ok is false when the counters
// did not advance or went backwards, as after a counter reset.
func CPUBetween(prev, cur CPUTimes) (u CPUUsage, ok bool) {
	pt, ct := prev.total(), cur.total()
	if ct <= pt || cur.Idle < prev.Idle || cur.IOWait < prev.IOWait || cur.Steal < prev.Steal {
		return CPUUsage{}, false
	}
	total := float64(ct - pt)
	idle := float64(cur.Idle - prev.Idle)
	iowait := float64(cur.IOWait - prev.IOWait)
	steal := float64(cur.Steal - prev.Steal)
	busy := total - idle - iowait - steal
	if busy < 0 {
		busy = 0
	}
	return CPUUsage{
		Busy:   100 * busy / total,
		IOWait: 100 * iowait / total,
		Steal:  100 * steal / total,
	}, true
}

// Memory is read from /proc/meminfo, in bytes.
type Memory struct {
	Total, Available, SwapTotal, SwapFree uint64
}

// Used follows `free`: total minus MemAvailable, not minus MemFree.
func (m Memory) Used() uint64 {
	if m.Available > m.Total {
		return 0
	}
	return m.Total - m.Available
}

// UsedPercent is Used as a share of Total.
func (m Memory) UsedPercent() float64 {
	if m.Total == 0 {
		return 0
	}
	return 100 * float64(m.Used()) / float64(m.Total)
}

// SwapPercent is used swap as a share of swap size; 0 when there is no swap.
func (m Memory) SwapPercent() float64 {
	if m.SwapTotal == 0 || m.SwapFree > m.SwapTotal {
		return 0
	}
	return 100 * float64(m.SwapTotal-m.SwapFree) / float64(m.SwapTotal)
}

// ReadMeminfo reads /proc/meminfo.
func (fs FS) ReadMeminfo() (Memory, error) { return read(fs, "proc/meminfo", ParseMeminfo) }

// ParseMeminfo parses /proc/meminfo. MemTotal and MemAvailable are required;
// MemAvailable exists since Linux 3.14.
func ParseMeminfo(r io.Reader) (Memory, error) {
	want := map[string]*uint64{}
	var m Memory
	want["MemTotal"] = &m.Total
	want["MemAvailable"] = &m.Available
	want["SwapTotal"] = &m.SwapTotal
	want["SwapFree"] = &m.SwapFree
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		dst, ok := want[key]
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return Memory{}, fmt.Errorf("%s has no value", key)
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return Memory{}, fmt.Errorf("%s: %w", key, err)
		}
		if len(fields) > 1 && fields[1] == "kB" {
			n *= 1024
		}
		*dst = n
		seen[key] = true
	}
	if err := sc.Err(); err != nil {
		return Memory{}, err
	}
	for _, k := range []string{"MemTotal", "MemAvailable"} {
		if !seen[k] {
			return Memory{}, fmt.Errorf("missing %s", k)
		}
	}
	return m, nil
}

// NetCounters are cumulative byte counters for one interface.
type NetCounters struct {
	Rx, Tx uint64
}

// ignoredInterface reports interfaces left out of traffic totals: loopback
// and the virtual links of containers, which would count traffic twice.
func ignoredInterface(name string) bool {
	return name == "lo" ||
		strings.HasPrefix(name, "veth") ||
		strings.HasPrefix(name, "docker") ||
		strings.HasPrefix(name, "br-")
}

// ReadNetDev reads /proc/net/dev.
func (fs FS) ReadNetDev() (map[string]NetCounters, error) {
	return read(fs, "proc/net/dev", ParseNetDev)
}

// ParseNetDev parses /proc/net/dev, skipping ignored interfaces.
func ParseNetDev(r io.Reader) (map[string]NetCounters, error) {
	out := map[string]NetCounters{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "|") {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 16 {
			return nil, fmt.Errorf("interface %q has %d fields", name, len(fields))
		}
		if ignoredInterface(name) {
			continue
		}
		rx, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("interface %q rx: %w", name, err)
		}
		tx, err := strconv.ParseUint(fields[8], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("interface %q tx: %w", name, err)
		}
		out[name] = NetCounters{Rx: rx, Tx: tx}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// NetRate returns total receive and transmit bytes per second over seconds.
// Interfaces missing from prev are skipped. A counter lower than before was
// reset (interface recreated or 32-bit wrap), so its current value is taken as
// the bytes moved since the reset.
func NetRate(prev, cur map[string]NetCounters, seconds float64) (rx, tx float64, ok bool) {
	if seconds <= 0 {
		return 0, 0, false
	}
	var drx, dtx uint64
	for name, c := range cur {
		p, seen := prev[name]
		if !seen {
			continue
		}
		drx += delta(p.Rx, c.Rx)
		dtx += delta(p.Tx, c.Tx)
	}
	return float64(drx) / seconds, float64(dtx) / seconds, true
}

func delta(prev, cur uint64) uint64 {
	if cur < prev {
		return cur
	}
	return cur - prev
}

// ReadLoadavg reads /proc/loadavg.
func (fs FS) ReadLoadavg() ([3]float64, error) { return read(fs, "proc/loadavg", ParseLoadavg) }

// ParseLoadavg parses the 1, 5 and 15 minute load averages.
func ParseLoadavg(r io.Reader) ([3]float64, error) {
	var out [3]float64
	b, err := io.ReadAll(r)
	if err != nil {
		return out, err
	}
	fields := strings.Fields(string(b))
	if len(fields) < 3 {
		return out, errors.New("too few fields")
	}
	for i := range out {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return out, fmt.Errorf("field %d: %w", i+1, err)
		}
		out[i] = v
	}
	return out, nil
}

// ReadUptime reads /proc/uptime.
func (fs FS) ReadUptime() (int64, error) { return read(fs, "proc/uptime", ParseUptime) }

// ParseUptime returns whole seconds since boot.
func ParseUptime(r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0, errors.New("empty")
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, err
	}
	if v < 0 {
		return 0, errors.New("negative uptime")
	}
	return int64(v), nil
}

// ReadOSRelease reads /etc/os-release, falling back to /usr/lib/os-release.
func (fs FS) ReadOSRelease() (string, error) {
	s, err := read(fs, "etc/os-release", ParseOSRelease)
	if errors.Is(err, os.ErrNotExist) {
		return read(fs, "usr/lib/os-release", ParseOSRelease)
	}
	return s, err
}

// ParseOSRelease returns "NAME VERSION_ID", such as "Ubuntu 24.04", or
// PRETTY_NAME when either is missing.
func ParseOSRelease(r io.Reader) (string, error) {
	vals := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		if uq, err := strconv.Unquote(v); err == nil {
			v = uq
		} else {
			v = strings.Trim(v, `"'`)
		}
		vals[k] = v
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if vals["NAME"] != "" && vals["VERSION_ID"] != "" {
		return vals["NAME"] + " " + vals["VERSION_ID"], nil
	}
	if vals["PRETTY_NAME"] != "" {
		return vals["PRETTY_NAME"], nil
	}
	if vals["NAME"] != "" {
		return vals["NAME"], nil
	}
	return "", errors.New("no NAME or PRETTY_NAME")
}
