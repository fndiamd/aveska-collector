package procfs

import (
	"math"
	"os"
	"strings"
	"testing"
)

var (
	fixture  = FS{Root: "testdata"}
	fixture2 = FS{Root: "testdata/proc2-root"}
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestStatAndCPUBetween(t *testing.T) {
	prev, err := fixture.ReadStat()
	if err != nil {
		t.Fatal(err)
	}
	if prev != (CPUTimes{10000, 500, 3000, 80000, 1000, 0, 200, 300}) {
		t.Fatalf("prev = %+v", prev)
	}
	cur, err := fixture2.ReadStat()
	if err != nil {
		t.Fatal(err)
	}
	u, ok := CPUBetween(prev, cur)
	if !ok {
		t.Fatal("CPUBetween not ok")
	}
	// Total delta 5000: idle 3000, iowait 200, steal 200, busy 1600.
	if !near(u.Busy, 32) || !near(u.IOWait, 4) || !near(u.Steal, 4) {
		t.Fatalf("usage = %+v", u)
	}
}

func TestCPUBetweenRejectsNoProgressAndReset(t *testing.T) {
	a := CPUTimes{User: 100, Idle: 100}
	if _, ok := CPUBetween(a, a); ok {
		t.Error("same sample should not be ok")
	}
	if _, ok := CPUBetween(a, CPUTimes{User: 300, Idle: 50}); ok {
		t.Error("idle going backwards should not be ok")
	}
}

func TestParseStatErrors(t *testing.T) {
	for _, in := range []string{"", "intr 1 2\n", "cpu 1 2 3\n", "cpu a b c d e f g h\n"} {
		if _, err := ParseStat(strings.NewReader(in)); err == nil {
			t.Errorf("ParseStat(%q) err = nil", in)
		}
	}
}

func TestMeminfo(t *testing.T) {
	m, err := fixture.ReadMeminfo()
	if err != nil {
		t.Fatal(err)
	}
	if m.Total != 8127996*1024 || m.Available != 2324952*1024 {
		t.Fatalf("m = %+v", m)
	}
	if m.Used() != (8127996-2324952)*1024 {
		t.Errorf("Used = %d", m.Used())
	}
	if got := m.UsedPercent(); math.Abs(got-71.396) > 0.01 {
		t.Errorf("UsedPercent = %v", got)
	}
	if got := m.SwapPercent(); math.Abs(got-3.0) > 0.01 {
		t.Errorf("SwapPercent = %v", got)
	}
}

func TestMeminfoWithoutSwapOrAvailable(t *testing.T) {
	m, err := ParseMeminfo(strings.NewReader("MemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.SwapPercent() != 0 || m.UsedPercent() != 75 {
		t.Errorf("m = %+v", m)
	}
	if _, err := ParseMeminfo(strings.NewReader("MemTotal: 1000 kB\nMemFree: 10 kB\n")); err == nil {
		t.Error("missing MemAvailable should fail")
	}
}

func TestNetDevFiltersVirtualInterfaces(t *testing.T) {
	n, err := fixture.ReadNetDev()
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 2 {
		t.Fatalf("interfaces = %v", n)
	}
	if n["eth0"] != (NetCounters{Rx: 1000000000, Tx: 500000000}) {
		t.Errorf("eth0 = %+v", n["eth0"])
	}
	for _, name := range []string{"lo", "docker0", "br-1a2b3c", "vethab12cd"} {
		if _, ok := n[name]; ok {
			t.Errorf("%s should be ignored", name)
		}
	}
}

func TestNetRateHandlesCounterReset(t *testing.T) {
	prev, err := fixture.ReadNetDev()
	if err != nil {
		t.Fatal(err)
	}
	cur, err := fixture2.ReadNetDev()
	if err != nil {
		t.Fatal(err)
	}
	rx, tx, ok := NetRate(prev, cur, 60)
	if !ok {
		t.Fatal("not ok")
	}
	// eth0: 48,720,000 and 18,780,000 bytes; ens4 reset to 600 and 300.
	if !near(rx, (48720000+600)/60.0) || !near(tx, (18780000+300)/60.0) {
		t.Fatalf("rx = %v, tx = %v", rx, tx)
	}
	if _, _, ok := NetRate(prev, cur, 0); ok {
		t.Error("zero interval should not be ok")
	}
}

func TestNetRateSkipsNewInterface(t *testing.T) {
	rx, tx, _ := NetRate(map[string]NetCounters{}, map[string]NetCounters{"eth1": {Rx: 5000, Tx: 5000}}, 60)
	if rx != 0 || tx != 0 {
		t.Errorf("rx = %v, tx = %v", rx, tx)
	}
}

func TestLoadavgAndUptime(t *testing.T) {
	l, err := fixture.ReadLoadavg()
	if err != nil {
		t.Fatal(err)
	}
	if l != [3]float64{1.40, 1.22, 1.08} {
		t.Errorf("load = %v", l)
	}
	u, err := fixture.ReadUptime()
	if err != nil {
		t.Fatal(err)
	}
	if u != 10368000 {
		t.Errorf("uptime = %d", u)
	}
	if _, err := ParseLoadavg(strings.NewReader("1.0 2.0")); err == nil {
		t.Error("short loadavg should fail")
	}
	if _, err := ParseUptime(strings.NewReader("")); err == nil {
		t.Error("empty uptime should fail")
	}
}

func TestOSRelease(t *testing.T) {
	s, err := fixture.ReadOSRelease()
	if err != nil {
		t.Fatal(err)
	}
	if s != "Ubuntu 24.04" {
		t.Errorf("os = %q", s)
	}
	s, err = ParseOSRelease(strings.NewReader("PRETTY_NAME='Arch Linux'\nNAME=Arch\n"))
	if err != nil || s != "Arch Linux" {
		t.Errorf("os = %q, err = %v", s, err)
	}
}

func TestMissingFile(t *testing.T) {
	_, err := FS{Root: t.TempDir()}.ReadStat()
	if !os.IsNotExist(err) {
		t.Errorf("err = %v", err)
	}
}

// TestHostProc reads the real /proc so parser drift on a live kernel shows up.
func TestHostProc(t *testing.T) {
	if _, err := os.Stat("/proc/stat"); err != nil {
		t.Skip("no /proc")
	}
	fs := FS{Root: "/"}
	if _, err := fs.ReadStat(); err != nil {
		t.Error(err)
	}
	if _, err := fs.ReadMeminfo(); err != nil {
		t.Error(err)
	}
	if _, err := fs.ReadNetDev(); err != nil {
		t.Error(err)
	}
	if _, err := fs.ReadLoadavg(); err != nil {
		t.Error(err)
	}
	if _, err := fs.ReadUptime(); err != nil {
		t.Error(err)
	}
}
