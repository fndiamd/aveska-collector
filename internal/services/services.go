// Package services reads systemd unit states with systemctl.
package services

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs systemctl with args and returns stdout. Tests replace it.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Systemctl runs the real systemctl binary.
func Systemctl(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	cmd.Env = []string{"LC_ALL=C", "SYSTEMD_PAGER=", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	return cmd.Output()
}

// Active reports whether each unit is active, in the order given. Names must
// already be validated by config.ValidService. A unit systemd does not know is
// reported inactive.
func Active(ctx context.Context, run Runner, names []string) ([]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := append([]string{"show", "--no-pager", "--property=Id,LoadState,ActiveState", "--"}, names...)
	out, err := run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("systemctl show: %w", err)
	}
	return parseShow(out, len(names))
}

// parseShow parses blocks of KEY=VALUE lines separated by blank lines, one
// block per unit in argument order.
func parseShow(out []byte, n int) ([]bool, error) {
	var res []bool
	block := map[string]string{}
	flush := func() {
		if len(block) == 0 {
			return
		}
		res = append(res, block["LoadState"] == "loaded" && block["ActiveState"] == "active")
		block = map[string]string{}
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			flush()
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			block[k] = v
		}
	}
	flush()
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(res) != n {
		return nil, fmt.Errorf("systemctl returned %d units, want %d", len(res), n)
	}
	return res, nil
}
