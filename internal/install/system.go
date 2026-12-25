package install

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// UnitFile renders the systemd unit. Only log groups the distro has are
// listed, because a missing group stops the unit from starting.
func UnitFile(groups []string) []byte {
	var b strings.Builder
	b.WriteString(`[Unit]
Description=aveska collector
After=network-online.target
Wants=network-online.target

[Service]
User=aveska
Group=aveska
`)
	if len(groups) > 0 {
		b.WriteString("SupplementaryGroups=" + strings.Join(groups, " ") + "\n")
	}
	b.WriteString(`ExecStart=/usr/local/bin/aveska serve
Restart=always
RestartSec=5
StateDirectory=aveska
StateDirectoryMode=0700
OOMScoreAdjust=-900
MemoryHigh=64M
MemoryAccounting=yes
CPUAccounting=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK

[Install]
WantedBy=multi-user.target
`)
	return []byte(b.String())
}

// knownService matches units worth offering during install.
var knownService = regexp.MustCompile(`^(nginx|apache2|httpd|caddy|php[0-9.]*-fpm|mysql|mysqld|mariadb|postgresql|redis-server|redis|valkey-server|supervisor|memcached)$`)

// discoverServices lists installed units the admin may want to watch.
func (h *Host) discoverServices(ctx context.Context) []string {
	out, err := h.Run(ctx, "systemctl", "list-unit-files", "--type=service", "--no-legend", "--no-pager")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var res []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		name := strings.TrimSuffix(f[0], ".service")
		if knownService.MatchString(name) && !seen[name] {
			seen[name] = true
			res = append(res, name)
		}
	}
	sort.Strings(res)
	return res
}

// unitState asks systemd whether the collector is enabled and active.
func (h *Host) unitState(ctx context.Context) (enabled, active bool) {
	out, _ := h.Run(ctx, "systemctl", "is-enabled", UnitName)
	enabled = strings.TrimSpace(string(out)) == "enabled"
	out, _ = h.Run(ctx, "systemctl", "is-active", UnitName)
	active = strings.TrimSpace(string(out)) == "active"
	return enabled, active
}

// sshdNotes reads sshd_config and its drop-ins and returns settings that may
// block the aveska user. Nothing is changed; the admin decides.
func (h *Host) sshdNotes() []string {
	files := []string{h.P("/etc/ssh/sshd_config")}
	drop, _ := filepath.Glob(h.P("/etc/ssh/sshd_config.d/*.conf"))
	sort.Strings(drop)
	files = append(files, drop...)
	var notes []string
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		name := strings.TrimPrefix(path, strings.TrimSuffix(h.Root, "/"))
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' {
				continue
			}
			key, val, _ := strings.Cut(strings.ReplaceAll(line, "\t", " "), " ")
			val = strings.TrimSpace(val)
			switch strings.ToLower(key) {
			case "allowusers":
				if !containsWord(val, User) {
					notes = append(notes, name+": AllowUsers tidak memuat aveska. Tambahkan \"aveska\" ke baris itu lalu reload ssh, atau HP tidak bisa masuk.")
				}
			case "allowgroups":
				if !containsWord(val, User) {
					notes = append(notes, name+": AllowGroups aktif. Tambahkan grup \"aveska\" ke baris itu lalu reload ssh, atau HP tidak bisa masuk.")
				}
			case "denyusers", "denygroups":
				if containsWord(val, User) {
					notes = append(notes, name+": "+key+" memuat aveska, jadi HP tidak bisa masuk.")
				}
			case "pubkeyauthentication":
				if strings.EqualFold(val, "no") {
					notes = append(notes, name+": PubkeyAuthentication no, jadi key HP tidak bisa dipakai.")
				}
			case "authorizedkeysfile":
				if !strings.Contains(val, ".ssh/authorized_keys") {
					notes = append(notes, name+": AuthorizedKeysFile tidak membaca .ssh/authorized_keys di home, jadi key HP tidak terbaca.")
				}
			case "match":
				notes = append(notes, name+": ada blok Match. Pastikan tidak ada aturan di dalamnya yang menolak user aveska.")
			}
		}
	}
	return dedupe(notes)
}

func containsWord(list, w string) bool {
	for _, f := range strings.Fields(list) {
		if f == w {
			return true
		}
	}
	return false
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
