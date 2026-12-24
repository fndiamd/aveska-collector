// Package collector samples the host and runs the serve loop.
package collector

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/disk"
	"github.com/fndiamd/aveska-collector/internal/procfs"
	"github.com/fndiamd/aveska-collector/internal/services"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Sources tells the sampler where to read from. Tests point it at fixtures.
type Sources struct {
	FS            procfs.FS
	DiskPath      string
	Services      []string
	Systemctl     services.Runner
	Hostname      func() (string, error)
	ReaderTimeout time.Duration
}

// DefaultSources reads the real host.
func DefaultSources(serviceNames []string) Sources {
	return Sources{
		FS:            procfs.FS{Root: "/"},
		DiskPath:      "/",
		Services:      serviceNames,
		Systemctl:     services.Systemctl,
		Hostname:      os.Hostname,
		ReaderTimeout: 5 * time.Second,
	}
}

// Sampler keeps the previous counters needed for CPU and network rates.
type Sampler struct {
	src     Sources
	log     *slog.Logger
	prevCPU *procfs.CPUTimes
	prevNet map[string]procfs.NetCounters
	prevAt  time.Time
}

// NewSampler returns a sampler. The first Sample has no CPU or network rate.
func NewSampler(src Sources, log *slog.Logger) *Sampler {
	if src.ReaderTimeout <= 0 {
		src.ReaderTimeout = 5 * time.Second
	}
	return &Sampler{src: src, log: log}
}

// guard runs fn with a timeout and turns a panic into an error, so one broken
// reader cannot stop the collector. A reader that ignores the timeout leaks
// its goroutine but no longer blocks the sample.
func guard[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- result{err: fmt.Errorf("panic: %v", r)}
			}
		}()
		v, err := fn(ctx)
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func ptr[T any](v T) *T { return &v }

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}

// Sample reads every source once. Values that fail to read are nil; failures
// are logged and never returned.
func (s *Sampler) Sample(ctx context.Context, now time.Time) (contract.Snapshot, store.Sample) {
	t := now.Unix()
	to := s.src.ReaderTimeout
	snap := contract.Snapshot{
		V:         buildinfo.ContractVersion,
		Collector: buildinfo.Version,
		SampledAt: t,
		Host:      contract.Host{Arch: runtime.GOARCH},
		Services:  []contract.Service{},
		Apps:      []contract.App{},
	}
	res := &snap.Resources
	warn := func(reader string, err error) {
		s.log.Warn("reader failed", "reader", reader, "err", err)
	}

	if name, err := guard(ctx, to, func(context.Context) (string, error) { return s.src.Hostname() }); err == nil {
		snap.Host.Name = &name
	} else {
		warn("hostname", err)
	}
	if osName, err := guard(ctx, to, func(context.Context) (string, error) { return s.src.FS.ReadOSRelease() }); err == nil {
		snap.Host.OS = &osName
	} else {
		warn("os-release", err)
	}
	if up, err := guard(ctx, to, func(context.Context) (int64, error) { return s.src.FS.ReadUptime() }); err == nil {
		snap.Host.UptimeSec = &up
	} else {
		warn("uptime", err)
	}

	if cpu, err := guard(ctx, to, func(context.Context) (procfs.CPUTimes, error) { return s.src.FS.ReadStat() }); err == nil {
		if s.prevCPU != nil {
			if u, ok := procfs.CPUBetween(*s.prevCPU, cpu); ok {
				res.CPU = ptr(round(u.Busy, 1))
				res.IOWait = ptr(round(u.IOWait, 1))
				res.Steal = ptr(round(u.Steal, 1))
			}
		}
		s.prevCPU = &cpu
	} else {
		s.prevCPU = nil
		warn("cpu", err)
	}

	if m, err := guard(ctx, to, func(context.Context) (procfs.Memory, error) { return s.src.FS.ReadMeminfo() }); err == nil {
		res.RAM = ptr(round(m.UsedPercent(), 1))
		res.RAMTotal = ptr(m.Total)
		res.RAMUsed = ptr(m.Used())
		res.Swap = ptr(round(m.SwapPercent(), 1))
	} else {
		warn("memory", err)
	}

	if d, err := guard(ctx, to, func(ctx context.Context) (disk.Usage, error) { return disk.Read(ctx, s.src.DiskPath) }); err == nil {
		res.Disk = ptr(round(d.Percent, 1))
		res.DiskTotal = ptr(d.Total)
		res.DiskUsed = ptr(d.Used)
		if d.InodePercent != nil {
			res.Inode = ptr(round(*d.InodePercent, 1))
		}
	} else {
		warn("disk", err)
	}

	if n, err := guard(ctx, to, func(context.Context) (map[string]procfs.NetCounters, error) { return s.src.FS.ReadNetDev() }); err == nil {
		if s.prevNet != nil {
			if rx, tx, ok := procfs.NetRate(s.prevNet, n, now.Sub(s.prevAt).Seconds()); ok {
				res.NetRx = ptr(math.Round(rx))
				res.NetTx = ptr(math.Round(tx))
			}
		}
		s.prevNet, s.prevAt = n, now
	} else {
		s.prevNet = nil
		warn("network", err)
	}

	if l, err := guard(ctx, to, func(context.Context) ([3]float64, error) { return s.src.FS.ReadLoadavg() }); err == nil {
		res.Load = &l
	} else {
		warn("load", err)
	}

	if len(s.src.Services) > 0 {
		active, err := guard(ctx, to, func(ctx context.Context) ([]bool, error) {
			return services.Active(ctx, s.src.Systemctl, s.src.Services)
		})
		if err != nil {
			warn("services", err)
		}
		for i, name := range s.src.Services {
			svc := contract.Service{Name: name}
			if err == nil {
				svc.Active = ptr(active[i])
			}
			snap.Services = append(snap.Services, svc)
		}
	}

	smp := store.Sample{T: t, CPU: res.CPU, RAM: res.RAM, Disk: res.Disk, NetRx: res.NetRx, NetTx: res.NetTx}
	return snap, smp
}
