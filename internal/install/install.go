package install

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/sshkey"
)

// InstallOptions are the flags of aveska install.
type InstallOptions struct {
	// Key is a public key line. It may be empty on a reinstall when the
	// file already holds a key.
	Key string
	// Services replaces the configured services when ServicesSet is true.
	Services    []string
	ServicesSet bool
	DryRun      bool
}

// Install sets up the user, files, key, and systemd unit. Existing keys,
// configuration, and data are kept.
func (h *Host) Install(ctx context.Context, o InstallOptions) error {
	if err := h.requireRoot(o.DryRun); err != nil {
		return err
	}
	var key *sshkey.Key
	if o.Key != "" {
		k, err := sshkey.Parse(o.Key)
		if err != nil {
			return err
		}
		key = &k
	} else if n, _ := h.countKeys(); n == 0 {
		return errors.New("--key wajib diisi saat pemasangan pertama")
	}
	for _, s := range o.Services {
		if !config.ValidService(s) {
			return fmt.Errorf("nama service tidak valid: %q", s)
		}
	}
	if !o.DryRun {
		unlock, err := h.lock()
		if err != nil {
			return err
		}
		defer unlock()
	}

	services, setServices, err := h.chooseServices(ctx, o)
	if err != nil {
		return err
	}
	groups, err := h.existingLogGroups()
	if err != nil {
		return err
	}

	var binChanged, unitChanged, cfgChanged, started bool
	enabled, active := h.unitState(ctx)
	svc := owner{"root", User}

	steps := []step{
		h.userCreateStep(ctx, groups),
		h.userFixStep(ctx, groups),
		h.dirStep(HomeDir, 0o755, rootOwner),
		h.dirStep(SSHDir, 0o755, rootOwner),
		h.fileStep(keyDesc(key), AuthKeys, 0o644, rootOwner, func(cur []byte) ([]byte, error) {
			es := sshkey.ParseFile(cur)
			if key != nil {
				es, _ = sshkey.Add(es, *key, QueryCommand)
			}
			return sshkey.Render(es), nil
		}, nil),
		h.dirStep(ConfigDir, 0o750, svc),
		h.fileStep("konfigurasi "+ConfigPath+" root:aveska 640", ConfigPath, 0o640, svc, func(cur []byte) ([]byte, error) {
			return configContent(cur, services, setServices)
		}, &cfgChanged),
		h.fileStep("binary "+BinPath+" root:root 755", BinPath, 0o755, rootOwner, func([]byte) ([]byte, error) {
			return os.ReadFile(h.Exe)
		}, &binChanged),
		h.fileStep("unit systemd "+UnitPath, UnitPath, 0o644, rootOwner, func([]byte) ([]byte, error) {
			return UnitFile(groups), nil
		}, &unitChanged),
		{
			desc:   "systemctl daemon-reload",
			needed: func() (bool, error) { return unitChanged, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "daemon-reload") },
		},
		{
			desc:    "systemctl enable --now " + UnitName,
			needed:  func() (bool, error) { return !enabled || !active, nil },
			apply:   func() error { return h.run(ctx, "systemctl", "enable", "--now", UnitName) },
			changed: &started,
		},
		{
			desc:   "systemctl restart " + UnitName + " (binary, unit, atau konfigurasi berubah)",
			needed: func() (bool, error) { return (binChanged || unitChanged || cfgChanged) && !started, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "restart", UnitName) },
		},
	}
	if o.DryRun {
		h.printf("Rencana pemasangan (--dry-run, tidak ada yang diubah):\n")
	} else {
		h.printf("Memasang collector aveska:\n")
	}
	n, err := h.execute(steps, o.DryRun)
	if err != nil {
		return err
	}
	if key != nil {
		h.printf("\nKey %s %s\n", key.Fingerprint(), key.Comment)
	}
	h.printNotes()
	switch {
	case o.DryRun:
		h.printf("\n%d langkah akan dijalankan. Ulangi tanpa --dry-run untuk memasang.\n", n)
	case n == 0:
		h.printf("\nTidak ada yang berubah, collector sudah terpasang.\n")
	default:
		h.printf("\nSelesai. Sampel pertama tersedia dalam sekitar 1 menit.\nCoba dari laptop: ssh -i <private-key> aveska@<ip-vps> snapshot\nCek kondisi: sudo aveska doctor\n")
	}
	return nil
}

func keyDesc(k *sshkey.Key) string {
	if k == nil {
		return "file key " + AuthKeys + " root:root 644"
	}
	return "file key " + AuthKeys + " root:root 644, berisi key " + k.Fingerprint()
}

func (h *Host) printNotes() {
	notes := h.sshdNotes()
	if len(notes) == 0 {
		return
	}
	h.printf("\nPerhatian, konfigurasi SSH tidak diubah oleh aveska:\n")
	for _, n := range notes {
		h.printf("  - %s\n", n)
	}
}

// countKeys counts key lines already in authorized_keys.
func (h *Host) countKeys() (int, error) {
	data, err := os.ReadFile(h.P(AuthKeys))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range sshkey.ParseFile(data) {
		if e.Key != nil {
			n++
		}
	}
	return n, nil
}

func (h *Host) userCreateStep(ctx context.Context, groups []string) step {
	return step{
		desc: "buat user sistem aveska (home " + HomeDir + ", shell " + Shell + ", tanpa password)",
		needed: func() (bool, error) {
			_, ok, err := h.lookupUser(User)
			return !ok, err
		},
		apply: func() error {
			args := []string{"--system", "--home-dir", HomeDir, "--no-create-home", "--shell", Shell, "--password", "*"}
			if _, ok, err := h.lookupGroup(User); err != nil {
				return err
			} else if ok {
				args = append(args, "--gid", User)
			} else {
				args = append(args, "--user-group")
			}
			if len(groups) > 0 {
				args = append(args, "--groups", strings.Join(groups, ","))
			}
			return h.run(ctx, "useradd", append(args, User)...)
		},
	}
}

// userFixStep repairs an existing user: home, shell, an impossible password,
// and log groups.
func (h *Host) userFixStep(ctx context.Context, groups []string) step {
	desc := "sesuaikan user aveska: home, shell, password mustahil"
	if len(groups) > 0 {
		desc += ", grup " + strings.Join(groups, " ")
	}
	var missing []string
	return step{
		desc: desc,
		needed: func() (bool, error) {
			a, ok, err := h.lookupUser(User)
			if err != nil || !ok {
				return false, err
			}
			if missing, err = h.missingGroups(User, groups); err != nil {
				return false, err
			}
			hash, found, err := h.shadowHash(User)
			badHash := err == nil && found && hash != "*"
			return a.Home != HomeDir || a.Shell != Shell || badHash || len(missing) > 0, nil
		},
		apply: func() error {
			args := []string{"--home", HomeDir, "--shell", Shell, "--password", "*"}
			if len(missing) > 0 {
				args = append(args, "--append", "--groups", strings.Join(missing, ","))
			}
			return h.run(ctx, "usermod", append(args, User)...)
		},
	}
}

// chooseServices decides which services go into a new configuration. It
// returns setServices=false when the existing configuration should be kept.
func (h *Host) chooseServices(ctx context.Context, o InstallOptions) ([]string, bool, error) {
	if o.ServicesSet {
		return o.Services, true, nil
	}
	if exists(h.P(ConfigPath)) {
		return nil, false, nil
	}
	found := h.discoverServices(ctx)
	if len(found) == 0 {
		return nil, true, nil
	}
	if o.DryRun || !h.TTY {
		h.printf("Service yang ditemukan: %s\n", strings.Join(found, ", "))
		if o.DryRun {
			h.printf("Tanpa --dry-run, kamu akan diminta memilih. Bisa juga langsung dengan --services %s\n\n", strings.Join(found, ","))
		} else {
			h.printf("Tidak ada terminal untuk memilih, jadi belum ada service yang dipantau.\nPilih nanti dengan: sudo aveska install --services %s\n\n", strings.Join(found, ","))
		}
		return nil, true, nil
	}
	return h.promptServices(found)
}

func (h *Host) promptServices(found []string) ([]string, bool, error) {
	h.printf("Service yang ditemukan:\n")
	for i, s := range found {
		h.printf("  %d) %s\n", i+1, s)
	}
	in := bufio.NewReader(h.In)
	for {
		h.printf("Pilih nomor yang dipantau, pisahkan dengan koma. Enter = semua, 0 = tidak ada: ")
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return nil, false, errors.New("input berhenti sebelum service dipilih")
		}
		line = strings.TrimSpace(line)
		switch line {
		case "":
			return found, true, nil
		case "0":
			return nil, true, nil
		}
		var picked []string
		ok := true
		for _, f := range strings.Split(line, ",") {
			i, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil || i < 1 || i > len(found) {
				ok = false
				break
			}
			if !contains(picked, found[i-1]) {
				picked = append(picked, found[i-1])
			}
		}
		if ok {
			h.printf("\n")
			return picked, true, nil
		}
		h.printf("Pilihan tidak dikenal.\n")
	}
}

// configContent writes services into the configuration while keeping every
// other field. With set=false the current file is kept as it is.
func configContent(cur []byte, services []string, set bool) ([]byte, error) {
	if cur != nil && !set {
		if _, err := config.Parse(bytes.NewReader(cur)); err != nil {
			return nil, fmt.Errorf("%s tidak valid, perbaiki dulu: %w", ConfigPath, err)
		}
		return cur, nil
	}
	fields := map[string]json.RawMessage{}
	if cur != nil {
		if err := json.Unmarshal(cur, &fields); err != nil {
			return nil, fmt.Errorf("%s tidak valid, perbaiki dulu: %w", ConfigPath, err)
		}
	}
	if services == nil {
		services = []string{}
	}
	raw, err := json.Marshal(services)
	if err != nil {
		return nil, err
	}
	fields["services"] = raw
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	if cur != nil && bytes.Equal(normalizeJSON(cur), normalizeJSON(out)) {
		return cur, nil
	}
	if _, err := config.Parse(bytes.NewReader(out)); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizeJSON(b []byte) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	out, _ := json.Marshal(v)
	return out
}

// Uninstall stops and removes the collector. Keys, configuration, and data
// stay unless purge is set.
func (h *Host) Uninstall(ctx context.Context, purge, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	if !dryRun {
		unlock, err := h.lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	var unitRemoved bool
	enabled, active := h.unitState(ctx)
	steps := []step{
		{
			desc: "systemctl disable --now " + UnitName,
			needed: func() (bool, error) {
				return enabled || active, nil
			},
			apply: func() error { return h.run(ctx, "systemctl", "disable", "--now", UnitName) },
		},
		withChanged(h.removeStep(UnitPath, false), &unitRemoved),
		{
			desc:   "systemctl daemon-reload",
			needed: func() (bool, error) { return unitRemoved, nil },
			apply:  func() error { return h.run(ctx, "systemctl", "daemon-reload") },
		},
		h.removeStep(BinPath, false),
		{
			desc: "hapus user aveska",
			needed: func() (bool, error) {
				_, ok, err := h.lookupUser(User)
				return ok, err
			},
			apply: func() error { return h.run(ctx, "userdel", User) },
		},
		{
			desc: "hapus grup aveska",
			needed: func() (bool, error) {
				_, ok, err := h.lookupGroup(User)
				return ok, err
			},
			apply: func() error {
				// userdel may already have removed it.
				if _, ok, _ := h.lookupGroup(User); !ok {
					return nil
				}
				return h.run(ctx, "groupdel", User)
			},
		},
	}
	if purge {
		steps = append(steps, h.removeStep(ConfigDir, true), h.removeStep(StateDir, true), h.removeStep(HomeDir, true))
	}
	if dryRun {
		h.printf("Rencana penghapusan (--dry-run, tidak ada yang diubah):\n")
	} else {
		h.printf("Menghapus collector aveska:\n")
	}
	if _, err := h.execute(steps, dryRun); err != nil {
		return err
	}
	if !purge {
		var kept []string
		for _, p := range []string{AuthKeys, ConfigDir, StateDir} {
			if exists(h.P(p)) {
				kept = append(kept, p)
			}
		}
		if len(kept) > 0 {
			h.printf("\nDisimpan untuk pemasangan ulang: %s\nHapus semuanya dengan: sudo aveska uninstall --purge\n", strings.Join(kept, ", "))
		}
	}
	return nil
}

func withChanged(s step, changed *bool) step {
	s.changed = changed
	return s
}

// KeyAdd adds a key with the forced query command.
func (h *Host) KeyAdd(line string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	k, err := sshkey.Parse(line)
	if err != nil {
		return err
	}
	return h.editKeys(dryRun, func(es []sshkey.Entry) ([]sshkey.Entry, error) {
		es, changed := sshkey.Add(es, k, QueryCommand)
		if !changed {
			h.printf("Key %s sudah terdaftar, tidak ada yang diubah.\n", k.Fingerprint())
			return nil, nil
		}
		verb := "Ditambahkan"
		if dryRun {
			verb = "Akan ditambahkan (--dry-run)"
		}
		h.printf("%s: %s %s %s\n", verb, k.Fingerprint(), k.Type, k.Comment)
		return es, nil
	})
}

// KeyRemove removes every line holding the key with fingerprint fp.
func (h *Host) KeyRemove(fp string, dryRun bool) error {
	if err := h.requireRoot(dryRun); err != nil {
		return err
	}
	if !strings.HasPrefix(fp, "SHA256:") {
		return errors.New("fingerprint harus berawalan SHA256:, lihat dengan: aveska key list")
	}
	return h.editKeys(dryRun, func(es []sshkey.Entry) ([]sshkey.Entry, error) {
		out, changed := sshkey.Remove(es, fp)
		if !changed {
			return nil, fmt.Errorf("key %s tidak ditemukan", fp)
		}
		left := 0
		for _, e := range out {
			if e.Key != nil {
				left++
			}
		}
		verb := "Dihapus"
		if dryRun {
			verb = "Akan dihapus (--dry-run)"
		}
		h.printf("%s: %s\n", verb, fp)
		if left == 0 {
			h.printf("Perhatian: tidak ada key tersisa. HP tidak bisa membaca VPS ini sampai key baru ditambahkan.\n")
		}
		return out, nil
	})
}

// editKeys reads, changes, and atomically rewrites authorized_keys under the
// lock. fn returns nil entries when nothing should be written.
func (h *Host) editKeys(dryRun bool, fn func([]sshkey.Entry) ([]sshkey.Entry, error)) error {
	if !exists(h.P(SSHDir)) {
		return errors.New("collector belum terpasang, jalankan: sudo aveska install --key \"...\"")
	}
	if !dryRun {
		unlock, err := h.lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	cur, err := os.ReadFile(h.P(AuthKeys))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	es, err := fn(sshkey.ParseFile(cur))
	if err != nil || es == nil || dryRun {
		return err
	}
	return h.writeAtomic(h.P(AuthKeys), sshkey.Render(es), 0o644, rootOwner)
}

// KeyList prints every key in authorized_keys.
func (h *Host) KeyList() error {
	data, err := os.ReadFile(h.P(AuthKeys))
	if errors.Is(err, fs.ErrNotExist) {
		h.printf("Belum ada key. Tambahkan dengan: sudo aveska key add \"ssh-ed25519 ...\"\n")
		return nil
	}
	if err != nil {
		return err
	}
	n := 0
	for _, e := range sshkey.ParseFile(data) {
		if e.Key == nil {
			continue
		}
		n++
		status := "hanya query"
		if !e.Restricted(QueryCommand) {
			status = "TIDAK DIBATASI"
		}
		h.printf("%s  %-20s %-14s %s\n", e.Key.Fingerprint(), e.Key.Type, status, e.Key.Comment)
	}
	if n == 0 {
		h.printf("Belum ada key. Tambahkan dengan: sudo aveska key add \"ssh-ed25519 ...\"\n")
	}
	return nil
}
