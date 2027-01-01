package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/packages"
	"github.com/fndiamd/aveska-collector/internal/sshkey"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// Resource targets from docs/03-collector.md.
const (
	TargetMemoryBytes = 30 << 20
	TargetCPUPercent  = 1.0
	// staleAfter is how old the last sample may be before doctor complains.
	staleAfter = 3 * time.Minute
)

// Level is the outcome of one check.
type Level int

// Check levels.
const (
	OK Level = iota
	Warn
	Fail
)

func (l Level) String() string {
	switch l {
	case OK:
		return "OK"
	case Warn:
		return "PERINGATAN"
	}
	return "GAGAL"
}

// Check is one line of doctor output.
type Check struct {
	Level Level
	Text  string
}

// Doctor checks the installation and prints one line per check. It returns
// false when any check failed. It never changes anything.
func (h *Host) Doctor(ctx context.Context) bool {
	checks := h.Checks(ctx)
	ok := true
	for _, c := range checks {
		h.printf("[%s] %s\n", c.Level, c.Text)
		if c.Level == Fail {
			ok = false
		}
	}
	return ok
}

// Checks runs every check.
func (h *Host) Checks(ctx context.Context) []Check {
	var cs []Check
	add := func(l Level, format string, a ...any) { cs = append(cs, Check{l, fmt.Sprintf(format, a...)}) }

	h.checkBinary(add)
	h.checkUser(add)
	h.checkKeys(add)
	h.checkConfig(add)
	h.checkService(ctx, add)
	h.checkData(ctx, add)
	for _, n := range h.sshdNotes() {
		add(Warn, "%s", n)
	}
	h.checkWatchers(add)
	h.checkReaders(add)
	h.checkPackages(ctx, add)
	return cs
}

type addFunc func(Level, string, ...any)

func (h *Host) checkBinary(add addFunc) {
	st, err := os.Stat(h.P(BinPath))
	if err != nil {
		add(Fail, "binary %s tidak ada", BinPath)
		return
	}
	uid, _, err := h.Owner(h.P(BinPath))
	if err == nil && uid != 0 || st.Mode().Perm()&0o022 != 0 {
		add(Fail, "binary %s harus milik root dan tidak bisa ditulis user lain", BinPath)
		return
	}
	add(OK, "binary %s", BinPath)
}

func (h *Host) checkUser(add addFunc) {
	a, ok, err := h.lookupUser(User)
	if err != nil || !ok {
		add(Fail, "user %s tidak ada", User)
		return
	}
	if a.Home != HomeDir || a.Shell != Shell {
		add(Fail, "user %s harus memakai home %s dan shell %s (sekarang %s, %s)", User, HomeDir, Shell, a.Home, a.Shell)
	} else {
		add(OK, "user %s, home %s, shell %s", User, HomeDir, Shell)
	}
	if hash, found, err := h.shadowHash(User); err == nil && found {
		switch {
		case hash == "*":
			add(OK, "login password user %s mustahil", User)
		case strings.HasPrefix(hash, "!"):
			add(Warn, "user %s terkunci (!); sshd bisa menolaknya saat UsePAM no. Perbaiki dengan: sudo aveska install", User)
		default:
			add(Fail, "user %s punya password; jalankan: sudo aveska install", User)
		}
	}
	for _, g := range []string{"sudo", "wheel", "docker", "lxd"} {
		if gr, ok, _ := h.lookupGroup(g); ok && contains(gr.Members, User) {
			add(Fail, "user %s tidak boleh masuk grup %s", User, g)
		}
	}
	groups, _ := h.existingLogGroups()
	if missing, _ := h.missingGroups(User, groups); len(missing) > 0 {
		add(Warn, "user %s belum masuk grup %s, log tidak terbaca", User, strings.Join(missing, " "))
	}
}

func (h *Host) checkKeys(add addFunc) {
	for _, d := range []struct {
		path string
		dir  bool
	}{{HomeDir, true}, {SSHDir, true}, {AuthKeys, false}} {
		p := h.P(d.path)
		st, err := os.Lstat(p)
		if err != nil {
			add(Fail, "%s tidak ada", d.path)
			return
		}
		uid, _, err := h.Owner(p)
		if err != nil || uid != 0 || st.Mode().Perm()&0o022 != 0 || st.IsDir() != d.dir || st.Mode()&os.ModeSymlink != 0 {
			add(Fail, "%s harus milik root dan tidak bisa ditulis grup atau user lain; sshd akan menolak key", d.path)
			return
		}
	}
	data, err := os.ReadFile(h.P(AuthKeys))
	if err != nil {
		add(Fail, "%s tidak terbaca: %v", AuthKeys, err)
		return
	}
	n, bad := 0, 0
	for i, e := range sshkey.ParseFile(data) {
		t := strings.TrimSpace(e.Line)
		if e.Key == nil {
			if t != "" && t[0] != '#' {
				add(Warn, "%s baris %d tidak dikenali", AuthKeys, i+1)
			}
			continue
		}
		n++
		if !e.Restricted(QueryCommand) {
			bad++
			add(Fail, "key %s di baris %d tidak dibatasi ke \"%s\"; hapus dengan: sudo aveska key remove %s", e.Key.Fingerprint(), i+1, QueryCommand, e.Key.Fingerprint())
		}
	}
	switch {
	case n == 0:
		add(Fail, "belum ada key di %s", AuthKeys)
	case bad == 0:
		add(OK, "%d key, semuanya hanya bisa menjalankan query", n)
	}
}

func (h *Host) checkConfig(add addFunc) {
	cfg, err := config.Load(h.P(ConfigPath))
	if errors.Is(err, fs.ErrPermission) {
		add(Warn, "%s tidak terbaca sebagai user ini; jalankan dengan sudo", ConfigPath)
		return
	}
	if err != nil {
		add(Fail, "%s: %v", ConfigPath, err)
		return
	}
	apps := ""
	if len(cfg.Apps) > 0 {
		names := make([]string, len(cfg.Apps))
		for i, a := range cfg.Apps {
			names[i] = a.Name
		}
		apps = ", app: " + strings.Join(names, ", ")
	}
	if len(cfg.Services) == 0 {
		add(OK, "konfigurasi valid, belum ada service yang dipantau%s", apps)
		return
	}
	add(OK, "konfigurasi valid, service: %s%s", strings.Join(cfg.Services, ", "), apps)
}

func (h *Host) checkService(ctx context.Context, add addFunc) {
	enabled, active := h.unitState(ctx)
	if !enabled {
		add(Fail, "%s tidak aktif saat boot; jalankan: sudo systemctl enable --now %s", UnitName, UnitName)
	}
	if !active {
		add(Fail, "%s tidak berjalan; lihat: journalctl -u %s -n 50", UnitName, UnitName)
		return
	}
	if enabled {
		add(OK, "%s berjalan dan aktif saat boot", UnitName)
	}
	h.checkUsage(ctx, add)
}

// checkUsage reports memory and average CPU of the unit from systemd's
// accounting, which is how resource use is measured on a VPS.
func (h *Host) checkUsage(ctx context.Context, add addFunc) {
	out, err := h.Run(ctx, "systemctl", "show", UnitName, "--property=MainPID,ControlGroup,MemoryCurrent,MemoryPeak,CPUUsageNSec,ActiveEnterTimestampMonotonic,NRestarts")
	if err != nil {
		return
	}
	p := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			p[k] = v
		}
	}
	// The cgroup count misses binary pages already charged to whoever copied
	// the file, so the process RSS is reported too and the larger is judged.
	var parts []string
	var worst uint64
	if pid, ok := parseUint(p["MainPID"]); ok && pid > 0 {
		if rss, ok := h.rss(pid); ok {
			parts = append(parts, fmt.Sprintf("RSS %.1f MB", float64(rss)/(1<<20)))
			worst = max(worst, rss)
		}
	}
	if mem, ok := parseUint(p["MemoryCurrent"]); ok {
		// File cache is charged to the cgroup but given back on demand; the
		// package check alone reads more than the target.
		mem -= min(mem, h.fileCache(p["ControlGroup"]))
		text := fmt.Sprintf("cgroup %.1f MB", float64(mem)/(1<<20))
		if peak, ok := parseUint(p["MemoryPeak"]); ok {
			text += fmt.Sprintf(", puncak %.1f MB", float64(peak)/(1<<20))
		}
		parts = append(parts, text)
		worst = max(worst, mem)
	}
	if len(parts) > 0 {
		lvl := OK
		if worst > TargetMemoryBytes {
			lvl = Warn
		}
		add(lvl, "RAM collector %s, target di bawah %d MB", strings.Join(parts, ", "), TargetMemoryBytes>>20)
	}
	cpu, cpuOK := parseUint(p["CPUUsageNSec"])
	start, startOK := parseUint(p["ActiveEnterTimestampMonotonic"])
	up, upOK := h.uptime()
	if cpuOK && startOK && upOK {
		since := up - time.Duration(start)*time.Microsecond
		if since > time.Minute {
			pct := float64(cpu) / float64(since.Nanoseconds()) * 100
			lvl := OK
			if pct > TargetCPUPercent {
				lvl = Warn
			}
			add(lvl, "CPU collector rata-rata %.2f%% selama %s, target di bawah %.0f%%", pct, since.Truncate(time.Minute), TargetCPUPercent)
		}
	}
	if n, ok := parseUint(p["NRestarts"]); ok && n > 0 {
		add(Warn, "collector sudah dijalankan ulang systemd %d kali; lihat: journalctl -u %s", n, UnitName)
	}
}

// parseUint reads a systemd number; "[not set]" and the max value mean unknown.
func parseUint(s string) (uint64, bool) {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == ^uint64(0) {
		return 0, false
	}
	return v, true
}

// rss reads VmRSS of a process in bytes.
func (h *Host) rss(pid uint64) (uint64, bool) {
	b, err := os.ReadFile(h.P(fmt.Sprintf("/proc/%d/status", pid)))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			f := strings.Fields(v)
			if len(f) == 2 && f[1] == "kB" {
				kb, err := strconv.ParseUint(f[0], 10, 64)
				return kb << 10, err == nil
			}
		}
	}
	return 0, false
}

// fileCache reads how much of a cgroup's memory is file cache, 0 if unknown.
func (h *Host) fileCache(cgroup string) uint64 {
	if !strings.HasPrefix(cgroup, "/") {
		return 0
	}
	b, err := os.ReadFile(h.P(filepath.Join("/sys/fs/cgroup", cgroup, "memory.stat")))
	if err != nil {
		return 0
	}
	var sum uint64
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) == 2 && (f[0] == "active_file" || f[0] == "inactive_file") {
			v, _ := parseUint(f[1])
			sum += v
		}
	}
	return sum
}

func (h *Host) uptime() (time.Duration, bool) {
	b, err := os.ReadFile(h.P("/proc/uptime"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(sec * float64(time.Second)), true
}

func (h *Host) checkData(ctx context.Context, add addFunc) {
	path := h.P(store.DefaultPath)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrPermission) {
		add(Warn, "%s tidak terbaca sebagai user ini; jalankan dengan sudo", store.DefaultPath)
		return
	} else if err != nil {
		add(Fail, "database %s belum ada", store.DefaultPath)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, err := store.OpenReadOnly(ctx, path)
	if err != nil {
		add(Fail, "database tidak bisa dibuka: %v", err)
		return
	}
	defer s.Close()
	b, err := s.Latest(ctx)
	if errors.Is(err, store.ErrNoData) {
		add(Warn, "belum ada sampel; tunggu sekitar 1 menit setelah collector berjalan")
		return
	}
	if err != nil {
		add(Fail, "snapshot tidak terbaca: %v", err)
		return
	}
	var snap struct {
		SampledAt int64 `json:"sampledAt"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		add(Fail, "snapshot rusak: %v", err)
		return
	}
	age := h.Now().Sub(time.Unix(snap.SampledAt, 0)).Truncate(time.Second)
	if age > staleAfter {
		add(Fail, "sampel terakhir %s lalu; collector tidak menyimpan data baru", age)
		return
	}
	add(OK, "sampel terakhir %s lalu", age)
}

// listsOld is the age of the package lists that suggests apt-daily.timer is
// off, so pending updates would go unnoticed.
const listsOld = 7 * 24 * time.Hour

// checkPackages reports the last package check and the age of the lists it
// relies on. Hosts without apt-get have neither.
func (h *Host) checkPackages(ctx context.Context, add addFunc) {
	if _, err := os.Stat(h.P("/usr/bin/apt-get")); err != nil {
		return
	}
	now := h.Now()
	lists := packages.ListsUpdatedAt(h.P(packages.ListsDir))
	switch {
	case lists == nil:
		add(Warn, "daftar paket apt kosong, update tidak terlihat; jalankan: sudo apt update")
	case now.Sub(time.Unix(*lists, 0)) > listsOld:
		add(Warn, "daftar paket apt terakhir diperbarui %d hari lalu; cek: systemctl status apt-daily.timer", int(now.Sub(time.Unix(*lists, 0)).Hours()/24))
	default:
		add(OK, "daftar paket apt diperbarui %s lalu", now.Sub(time.Unix(*lists, 0)).Truncate(time.Minute))
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, err := store.OpenReadOnly(ctx, h.P(store.DefaultPath))
	if err != nil {
		return // checkData has reported it
	}
	defer s.Close()
	b, err := s.Packages(ctx)
	if err != nil {
		add(Warn, "belum ada hasil cek update paket; cek pertama berjalan 2 menit setelah collector menyala")
		return
	}
	r, err := packages.ParseResult(b)
	if err != nil {
		add(Warn, "hasil cek update paket rusak: %v", err)
		return
	}
	age := now.Sub(time.Unix(r.CheckedAt, 0)).Truncate(time.Minute)
	text := fmt.Sprintf("update paket: %d keamanan, %d total, dicek %s lalu", r.Security, r.Upgradable, age)
	if age > 2*packages.Every {
		add(Warn, "%s; belum ada cek baru yang berhasil, lihat: journalctl -u %s", text, UnitName)
		return
	}
	add(OK, "%s", text)
}
