package packages

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/redact"
)

const (
	// Timeout bounds one simulation. Under the unit's MemoryHigh it takes
	// about half a minute with a large set of package lists.
	Timeout = 60 * time.Second
	// maxOutput bounds what is read from apt-get.
	maxOutput = 2 << 20
	// maxNames bounds each list of names.
	maxNames = 50
)

// ErrNoApt means the host has no apt-get.
var ErrNoApt = errors.New("apt-get not found")

// AptGet runs the simulation. It needs no root and changes nothing. The empty
// cache paths make apt build its cache in memory, since the unit cannot write
// /var/cache/apt.
func AptGet(ctx context.Context) ([]byte, error) {
	path, err := exec.LookPath("apt-get")
	if err != nil {
		return nil, ErrNoApt
	}
	return run(ctx, path, "-s",
		"-o", "Debug::NoLocking=true",
		"-o", "Dir::Cache::pkgcache=",
		"-o", "Dir::Cache::srcpkgcache=",
		"dist-upgrade")
}

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LANG=C", "LC_ALL=C")
	// Without this, a grandchild holding the pipe would block Wait.
	cmd.WaitDelay = 2 * time.Second
	out := &limited{max: maxOutput, full: cancel}
	errOut := &limited{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, errOut
	err := cmd.Run()
	if out.over {
		return nil, fmt.Errorf("output exceeds %d bytes", maxOutput)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.Join(strings.Fields(errOut.buf.String()), " ")
		return nil, fmt.Errorf("%w: %s", err, redact.Line(msg, 300))
	}
	return out.buf.Bytes(), nil
}

// limited keeps at most max bytes and calls full, if set, at the first excess.
type limited struct {
	buf  bytes.Buffer
	max  int
	over bool
	full func()
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); len(p) > room {
		l.buf.Write(p[:max(room, 0)])
		if !l.over && l.full != nil {
			l.full()
		}
		l.over = true
	} else {
		l.buf.Write(p)
	}
	return len(p), nil
}

// validName is the Debian package name syntax with an optional architecture.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+.~_-]{0,127}(:[a-z0-9-]{1,32})?$`)

// parse counts the packages a simulated upgrade would install:
//
//	Inst openssl [3.0.13-0ubuntu3.4] (3.0.13-0ubuntu3.5 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
//
// A package is a security update when one of its sources, listed after the
// new version, is a -security suite.
func parse(out []byte) (upgradable, security int, names []string) {
	for line := range strings.Lines(string(out)) {
		rest, ok := strings.CutPrefix(line, "Inst ")
		if !ok {
			continue
		}
		upgradable++
		name, rest, _ := strings.Cut(rest, " ")
		_, rest, _ = strings.Cut(rest, "(")
		inside, _, _ := strings.Cut(rest, ")")
		_, sources, _ := strings.Cut(inside, " ")
		if strings.Contains(sources, "-security") {
			security++
			names = append(names, name)
		}
	}
	return upgradable, security, cleanNames(names)
}

// cleanNames drops anything that is not a package name, sorts, and keeps the
// first 50. It never returns nil, so the JSON is a list.
func cleanNames(in []string) []string {
	out := []string{}
	for _, n := range in {
		if n = strings.TrimSpace(n); validName.MatchString(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out[:min(len(out), maxNames)]
}
