package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/api"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// PairValid is how long a pairing code works.
const PairValid = 10 * time.Minute

// openAdmin parses the --env flag of an admin command, checks the number of
// positional arguments, and opens the database.
func openAdmin(name string, args []string, nargs int, stderr io.Writer) (settings, *watchdb.Store, []string, func(), int) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	envPath := fs.String("env", EnvPath, "file pengaturan")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) != nargs {
		fmt.Fprintln(stderr, usage)
		return settings{}, nil, nil, nil, 2
	}
	s, err := adminSettings(*envPath)
	if err != nil {
		return settings{}, nil, nil, nil, fail(stderr, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	st, err := watchdb.Open(ctx, s.DB)
	cancel()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return settings{}, nil, nil, nil, fail(stderr, fmt.Errorf("%s hanya terbaca oleh user aveska-watcher; jalankan dengan sudo", s.DB))
		}
		return settings{}, nil, nil, nil, fail(stderr, fmt.Errorf("buka %s: %w", s.DB, err))
	}
	return s, st, pos, func() { st.Close(); fixOwner(s.DB) }, 0
}

// newPairCode returns 6 random digits.
func newPairCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func runPair(args []string, stdout, stderr io.Writer) int {
	s, st, _, done, code := openAdmin("pair", args, 0, stderr)
	if done == nil {
		return code
	}
	defer done()
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		loc = time.UTC
	}
	pc := newPairCode()
	exp := time.Now().Add(PairValid)
	if err := st.SetPairCode(context.Background(), token.Hash(pc), exp.Unix()); err != nil {
		return fail(stderr, err)
	}
	addr := s.PublicURL
	if addr == "" {
		addr = "https://<alamat-watcher>"
	}
	fmt.Fprintf(stdout, "Kode pairing: %s\n\n", pc)
	fmt.Fprintf(stdout, "Berlaku sampai %s, sekali pakai. Kode lama tidak berlaku lagi.\n", exp.In(loc).Format("15:04 MST"))
	fmt.Fprintf(stdout, "Di aplikasi aveska: Pengaturan > Watcher, isi alamat %s dan kode di atas.\n", addr)
	fmt.Fprintf(stdout, "Setelah %d kali kode salah, kode ini dihapus dan perlu dibuat lagi.\n", api.PairMaxFailures)
	return 0
}

func runDevices(args []string, stdout, stderr io.Writer) int {
	s, st, _, done, code := openAdmin("devices", args, 0, stderr)
	if done == nil {
		return code
	}
	defer done()
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		loc = time.UTC
	}
	list, err := st.Devices(context.Background())
	if err != nil {
		return fail(stderr, err)
	}
	if len(list) == 0 {
		fmt.Fprintln(stdout, "Belum ada HP. Hubungkan dengan: sudo aveska-watcher pair")
		return 0
	}
	for _, d := range list {
		seen := "belum pernah"
		if d.LastSeenAt != nil {
			seen = time.Unix(*d.LastSeenAt, 0).In(loc).Format("2 Jan 15:04")
		}
		push := "tanpa push"
		if d.PushToken != nil {
			push = "push aktif"
		}
		fmt.Fprintf(stdout, "%-5s %-24s dipasangkan %s, terakhir terlihat %s, %s\n",
			api.DeviceID(d.ID), d.Name, time.Unix(d.CreatedAt, 0).In(loc).Format("2 Jan 2006"), seen, push)
	}
	return 0
}

func runRevoke(args []string, stdout, stderr io.Writer) int {
	_, st, pos, done, code := openAdmin("revoke", args, 1, stderr)
	if done == nil {
		return code
	}
	defer done()
	id, err := strconv.ParseInt(strings.TrimPrefix(pos[0], "d"), 10, 64)
	if err != nil || id <= 0 {
		return fail(stderr, fmt.Errorf("id HP %q tidak valid; lihat: sudo aveska-watcher devices", pos[0]))
	}
	if err := st.RevokeDevice(context.Background(), id); errors.Is(err, watchdb.ErrNotFound) {
		return fail(stderr, fmt.Errorf("HP %s tidak terdaftar", api.DeviceID(id)))
	} else if err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintf(stdout, "HP %s dicabut. Tokennya langsung ditolak.\n", api.DeviceID(id))
	return 0
}

func runBackup(args []string, stdout, stderr io.Writer) int {
	_, st, pos, done, code := openAdmin("backup", args, 1, stderr)
	if done == nil {
		return code
	}
	defer done()
	dst, err := filepath.Abs(pos[0])
	if err != nil {
		return fail(stderr, err)
	}
	if _, err := os.Lstat(dst); err == nil {
		return fail(stderr, fmt.Errorf("%s sudah ada; pilih nama file lain", dst))
	}
	// The copy holds token hashes and the configuration: keep it private
	// from the first byte.
	old := syscall.Umask(0o077)
	err = st.Backup(context.Background(), dst)
	syscall.Umask(old)
	if err != nil {
		return fail(stderr, err)
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintf(stdout, "Cadangan database ditulis ke %s (izin 600).\n", dst)
	fmt.Fprintf(stdout, "File env %s tidak ikut; simpan token Telegram secara terpisah.\n", EnvPath)
	fmt.Fprintln(stdout, "Pulihkan: hentikan watcher, salin file ini ke /var/lib/aveska-watcher/watcher.db milik aveska-watcher, lalu nyalakan lagi.")
	return 0
}
