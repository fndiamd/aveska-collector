package install

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Watcher locations on the watcher VPS.
const (
	WatcherUser     = "aveska-watcher"
	WatcherBinPath  = "/usr/local/bin/aveska-watcher"
	WatcherUnitName = "aveska-watcher.service"
	WatcherUnitPath = "/etc/systemd/system/aveska-watcher.service"
	WatcherEnvDir   = "/etc/aveska-watcher"
	WatcherEnvPath  = "/etc/aveska-watcher/env"
	WatcherStateDir = "/var/lib/aveska-watcher"
	WatcherLockPath = "/run/lock/aveska-watcher.lock"
	WatcherShell    = "/usr/sbin/nologin"
)

// WatcherUnit is the systemd unit, the same as deploy/aveska-watcher.service.
const WatcherUnit = `[Unit]
Description=aveska watcher
After=network-online.target
Wants=network-online.target

[Service]
User=aveska-watcher
Group=aveska-watcher
EnvironmentFile=/etc/aveska-watcher/env
ExecStart=/usr/local/bin/aveska-watcher serve
Restart=always
RestartSec=5
StateDirectory=aveska-watcher
StateDirectoryMode=0700
MemoryAccounting=yes
CPUAccounting=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectKernelLogs=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX

[Install]
WantedBy=multi-user.target
`

// WatcherEnv is the first content of the env file, the same as
// deploy/watcher.env.example. install fills PUBLIC_URL.
const WatcherEnv = `# /etc/aveska-watcher/env, milik root:root dengan izin 600.
# systemd membaca file ini sebagai root sebelum menjalankan watcher.
# Setelah mengubahnya: sudo systemctl restart aveska-watcher

# Alamat lokal yang diteruskan Caddy.
LISTEN=127.0.0.1:8080

# Alamat publik watcher, ditampilkan oleh pair dan server token.
PUBLIC_URL=

# Bot dari @BotFather dan chat ID tujuan alert.
TELEGRAM_BOT_TOKEN=
TELEGRAM_CHAT_ID=

# Zona waktu sampai aplikasi menyimpan konfigurasi.
TIMEZONE=Asia/Jakarta

# Ping pengawas watcher tiap menit selama watcher sehat, misalnya
# https://hc-ping.com/<uuid> dari Healthchecks.io. Kosong berarti mati.
HEALTHCHECK_URL=

# Alamat yang dicoba saat cek URL gagal, untuk memastikan watcher sendiri
# terhubung ke internet. Kosong berarti 1.1.1.1:443,8.8.8.8:443; off mematikan.
NET_CHECK=

# Push ke HP lewat FCM. Kosong berarti push mati dan alert hanya lewat
# Telegram. Langkahnya ada di docs/09-panduan-firebase.md.
# FCM_PROJECT_ID adalah ID proyek Firebase pembuat APK.
FCM_PROJECT_ID=
# File kunci service account, milik root:aveska-watcher dengan izin 640.
# Kosong berarti /etc/aveska-watcher/fcm.json.
FCM_CREDENTIALS=
`

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// ValidDomain reports whether d is a plain lowercase host name such as
// watcher.example.com.
func ValidDomain(d string) bool { return len(d) <= 253 && domainPattern.MatchString(d) }

// setEnvLine sets KEY=value in an env file, replacing the first active line
// for KEY or adding one at the end. Other lines stay as they are.
func setEnvLine(cur []byte, key, value string) []byte {
	lines := strings.Split(strings.TrimSuffix(string(cur), "\n"), "\n")
	for i, l := range lines {
		if k, _, ok := strings.Cut(strings.TrimSpace(l), "="); ok && strings.TrimSpace(k) == key {
			lines[i] = key + "=" + value
			return []byte(strings.Join(lines, "\n") + "\n")
		}
	}
	return []byte(strings.Join(append(lines, key+"="+value), "\n") + "\n")
}

func (h *Host) unitStateOf(ctx context.Context, unit string) (enabled, active bool) {
	out, _ := h.Run(ctx, "systemctl", "is-enabled", unit)
	enabled = strings.TrimSpace(string(out)) == "enabled"
	out, _ = h.Run(ctx, "systemctl", "is-active", unit)
	active = strings.TrimSpace(string(out)) == "active"
	return enabled, active
}

// WatcherInstall sets up aveska-watcher on its own VPS: system user, env
// file, binary, and systemd unit. An existing env file keeps every value;
// only PUBLIC_URL follows --domain. HTTPS comes from Caddy, which the admin
// installs separately.
func (h *Host) WatcherInstall(ctx context.Context, domain string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	if !ValidDomain(domain) {
		return fmt.Errorf("--domain %q tidak valid: tulis nama host saja, misalnya watcher.example.com", domain)
	}
	if !dryRun {
		unlock, err := h.lockAt(WatcherLockPath)
		if err != nil {
			return err
		}
		defer unlock()
	}
	publicURL := "https://" + domain
	var binChanged, unitChanged, envChanged, started bool
	enabled, active := h.unitStateOf(ctx, WatcherUnitName)
	steps := []step{
		{
			desc: "buat user sistem " + WatcherUser + " (home " + WatcherStateDir + ", shell " + WatcherShell + ", tanpa password)",
			needed: func() (bool, error) {
				_, ok, err := h.lookupUser(WatcherUser)
				return !ok, err
			},
			apply: func() error {
				args := []string{"--system", "--home-dir", WatcherStateDir, "--no-create-home", "--shell", WatcherShell, "--password", "*"}
				if _, ok, err := h.lookupGroup(WatcherUser); err != nil {
					return err
				} else if ok {
					args = append(args, "--gid", WatcherUser)
				} else {
					args = append(args, "--user-group")
				}
				return h.run(ctx, "useradd", append(args, WatcherUser)...)
			},
		},
		h.dirStep(WatcherEnvDir, 0o755, rootOwner),
		h.fileStep("pengaturan "+WatcherEnvPath+" root:root 600, PUBLIC_URL="+publicURL, WatcherEnvPath, 0o600, rootOwner, func(cur []byte) ([]byte, error) {
			if cur == nil {
				cur = []byte(WatcherEnv)
			}
			return setEnvLine(cur, "PUBLIC_URL", publicURL), nil
		}, &envChanged),
		h.fileStep("binary "+WatcherBinPath+" root:root 755", WatcherBinPath, 0o755, rootOwner, func([]byte) ([]byte, error) {
			return os.ReadFile(h.Exe)
		}, &binChanged),
		h.fileStep("unit systemd "+WatcherUnitPath, WatcherUnitPath, 0o644, rootOwner, func([]byte) ([]byte, error) {
			return []byte(WatcherUnit), nil
		}, &unitChanged),
		{
			desc:   "systemctl daemon-reload",
			needed: func() (bool, error) { return unitChanged, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "daemon-reload") },
		},
		{
			desc:    "systemctl enable --now " + WatcherUnitName,
			needed:  func() (bool, error) { return !enabled || !active, nil },
			apply:   func() error { return h.run(ctx, "systemctl", "enable", "--now", WatcherUnitName) },
			changed: &started,
		},
		{
			desc:   "systemctl restart " + WatcherUnitName + " (binary, unit, atau pengaturan berubah)",
			needed: func() (bool, error) { return (binChanged || unitChanged || envChanged) && !started, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "restart", WatcherUnitName) },
		},
	}
	if dryRun {
		h.printf("Rencana pemasangan watcher (--dry-run, tidak ada yang diubah):\n")
	} else {
		h.printf("Memasang aveska-watcher:\n")
	}
	n, err := h.execute(steps, dryRun)
	if err != nil {
		return err
	}
	if dryRun {
		h.printf("\n%d langkah akan dijalankan. Ulangi tanpa --dry-run untuk memasang.\n", n)
		return nil
	}
	if n == 0 {
		h.printf("\nTidak ada yang berubah, watcher sudah terpasang.\n")
	}
	h.printf(`
Langkah berikutnya:
1. Caddy untuk HTTPS. Isi /etc/caddy/Caddyfile lalu: sudo systemctl reload caddy

   %s {
       reverse_proxy 127.0.0.1:8080
   }

2. Isi TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID: sudo nano %s
   lalu: sudo systemctl restart aveska-watcher
3. Cek: sudo aveska-watcher test-telegram && sudo aveska-watcher doctor
4. Hubungkan HP: sudo aveska-watcher pair
5. Pasang pengawas watcher (HEALTHCHECK_URL), lihat docs/07-panduan-watcher.md.
`, domain, WatcherEnvPath)
	return nil
}
