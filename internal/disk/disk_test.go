package disk

import (
	"context"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFromStatfsMatchesDf(t *testing.T) {
	// 80 GiB disk, 4 KiB blocks, 5% reserved for root.
	st := syscall.Statfs_t{
		Bsize: 4096, Frsize: 4096,
		Blocks: 20971520, Bfree: 2000000, Bavail: 951424,
		Files: 5242880, Ffree: 4063232,
	}
	u, err := FromStatfs(st)
	if err != nil {
		t.Fatal(err)
	}
	if u.Total != 20971520*4096 || u.Used != (20971520-2000000)*4096 {
		t.Errorf("u = %+v", u)
	}
	want := 100 * float64(20971520-2000000) / float64(20971520-2000000+951424)
	if math.Abs(u.Percent-want) > 1e-9 {
		t.Errorf("Percent = %v, want %v", u.Percent, want)
	}
	if u.InodePercent == nil || math.Abs(*u.InodePercent-22.5) > 1e-9 {
		t.Errorf("InodePercent = %v", u.InodePercent)
	}
}

func TestFromStatfsWithoutInodes(t *testing.T) {
	u, err := FromStatfs(syscall.Statfs_t{Bsize: 4096, Blocks: 100, Bfree: 50, Bavail: 50})
	if err != nil {
		t.Fatal(err)
	}
	if u.InodePercent != nil {
		t.Error("inode percent should be nil when Files is 0")
	}
	if _, err := FromStatfs(syscall.Statfs_t{}); err == nil {
		t.Error("empty statfs should fail")
	}
}

// TestReadComparesWithDf checks the root filesystem against df when df exists.
func TestReadComparesWithDf(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u, err := Read(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, "df", "-B1", "--output=size,used", "/").Output()
	if err != nil {
		t.Skipf("df unavailable: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	f := strings.Fields(lines[len(lines)-1])
	size, _ := strconv.ParseUint(f[0], 10, 64)
	used, _ := strconv.ParseUint(f[1], 10, 64)
	if u.Total != size {
		t.Errorf("Total = %d, df size = %d", u.Total, size)
	}
	// Used may move a little between the two calls.
	if diff := math.Abs(float64(u.Used) - float64(used)); diff > 0.01*float64(size) {
		t.Errorf("Used = %d, df used = %d", u.Used, used)
	}
}

func TestReadMissingPath(t *testing.T) {
	if _, err := Read(context.Background(), "/no/such/path"); err == nil {
		t.Error("want error")
	}
}
