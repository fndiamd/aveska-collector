// Package install sets up, checks, and removes the collector on a VPS:
// install, uninstall, key, and doctor. Every change is a step that can be
// printed with --dry-run and is skipped when the system already matches, so
// running a command twice is safe.
package install

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Fixed locations on the VPS.
const (
	User       = "aveska"
	BinPath    = "/usr/local/bin/aveska"
	UnitName   = "aveska.service"
	UnitPath   = "/etc/systemd/system/aveska.service"
	ConfigDir  = "/etc/aveska"
	ConfigPath = "/etc/aveska/config.json"
	HomeDir    = "/opt/aveska"
	SSHDir     = "/opt/aveska/.ssh"
	AuthKeys   = "/opt/aveska/.ssh/authorized_keys"
	StateDir   = "/var/lib/aveska"
	LockPath   = "/run/lock/aveska.lock"
	Shell      = "/bin/sh"
	// QueryCommand is the forced command written for every key.
	QueryCommand = BinPath + " query"
)

// LogGroups give the collector read access to logs, when the distro has them.
var LogGroups = []string{"adm", "systemd-journal"}

// commandTimeout bounds every external command.
const commandTimeout = 60 * time.Second

// Host is the system being changed. Root is a path prefix so tests can work
// in a temporary folder; on a VPS it is "/".
type Host struct {
	Root string
	Euid int
	// Exe is the path of the running aveska binary, copied by install.
	Exe string
	In  io.Reader
	TTY bool
	Out io.Writer
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Chown and Owner take paths that already include Root.
	Chown func(path string, uid, gid int) error
	Owner func(path string) (uid, gid int, err error)
	Now   func() time.Time
}

// System returns the real host.
func System(in io.Reader, out io.Writer) (*Host, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	tty := false
	if f, ok := in.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			tty = true
		}
	}
	return &Host{
		Root:  "/",
		Euid:  os.Geteuid(),
		Exe:   exe,
		In:    in,
		TTY:   tty,
		Out:   out,
		Run:   runCommand,
		Chown: os.Lchown,
		Owner: statOwner,
		Now:   time.Now,
	}, nil
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"LC_ALL=C", "SYSTEMD_PAGER=", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			err = fmt.Errorf("%s: %w: %s", name, err, msg)
		} else {
			err = fmt.Errorf("%s: %w", name, err)
		}
	}
	return out.Bytes(), err
}

func statOwner(path string) (int, int, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("owner not available")
	}
	return int(s.Uid), int(s.Gid), nil
}

// P maps an absolute VPS path into Root.
func (h *Host) P(path string) string { return filepath.Join(h.Root, path) }

func (h *Host) printf(format string, a ...any) { fmt.Fprintf(h.Out, format, a...) }

func (h *Host) run(ctx context.Context, name string, args ...string) error {
	_, err := h.Run(ctx, name, args...)
	return err
}

// lock takes an exclusive lock so two admin commands do not race on the same
// files. The returned function releases it.
func (h *Host) lock() (func(), error) { return h.lockAt(LockPath) }

func (h *Host) lockAt(path string) (func(), error) {
	p := h.P(path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("perintah aveska lain sedang berjalan, coba lagi sebentar")
	}
	return func() { f.Close() }, nil
}

func (h *Host) requireRoot(dryRun bool) error {
	if dryRun || h.Euid == 0 {
		return nil
	}
	return errors.New("perintah ini butuh root, jalankan dengan sudo (atau tambahkan --dry-run untuk melihat rencananya)")
}

// account is one /etc/passwd entry.
type account struct {
	Name     string
	UID, GID int
	Home     string
	Shell    string
}

// lookupUser reads <root>/etc/passwd. Users from NSS sources such as LDAP are
// not seen, which is fine for a local system user.
func (h *Host) lookupUser(name string) (account, bool, error) {
	var res account
	found := false
	err := scanColon(h.P("/etc/passwd"), func(f []string) bool {
		if len(f) < 7 || f[0] != name {
			return true
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			return true
		}
		res = account{Name: f[0], UID: uid, GID: gid, Home: f[5], Shell: f[6]}
		found = true
		return false
	})
	return res, found, err
}

type group struct {
	Name    string
	GID     int
	Members []string
}

func (h *Host) lookupGroup(name string) (group, bool, error) {
	var res group
	found := false
	err := scanColon(h.P("/etc/group"), func(f []string) bool {
		if len(f) < 4 || f[0] != name {
			return true
		}
		gid, err := strconv.Atoi(f[2])
		if err != nil {
			return true
		}
		var members []string
		if f[3] != "" {
			members = strings.Split(f[3], ",")
		}
		res = group{Name: f[0], GID: gid, Members: members}
		found = true
		return false
	})
	return res, found, err
}

// shadowHash returns the password field from <root>/etc/shadow.
func (h *Host) shadowHash(name string) (string, bool, error) {
	hash, found := "", false
	err := scanColon(h.P("/etc/shadow"), func(f []string) bool {
		if len(f) < 2 || f[0] != name {
			return true
		}
		hash, found = f[1], true
		return false
	})
	return hash, found, err
}

func scanColon(path string, fn func([]string) bool) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if !fn(strings.Split(line, ":")) {
			return nil
		}
	}
	return sc.Err()
}

// existingLogGroups returns the log groups this distro has.
func (h *Host) existingLogGroups() ([]string, error) {
	var out []string
	for _, g := range LogGroups {
		_, ok, err := h.lookupGroup(g)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, g)
		}
	}
	return out, nil
}

// missingGroups lists groups in want that user is not a member of.
func (h *Host) missingGroups(user string, want []string) ([]string, error) {
	var out []string
	for _, name := range want {
		g, ok, err := h.lookupGroup(name)
		if err != nil {
			return nil, err
		}
		if ok && !contains(g.Members, user) {
			out = append(out, name)
		}
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
