package install

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/heartbeat"
	"github.com/fndiamd/aveska-collector/internal/logread"
	"github.com/fndiamd/aveska-collector/internal/sshkey"
	"github.com/fndiamd/aveska-collector/internal/store"
)

// fakeHost simulates the commands install runs, over files in a temp root.
type fakeHost struct {
	*Host
	t       *testing.T
	out     *bytes.Buffer
	calls   []string
	owners  map[uint64][2]int
	enabled bool
	active  bool
	units   string
	show    string
	failCmd string
}

func newFake(t *testing.T) *fakeHost {
	t.Helper()
	root := t.TempDir()
	write := func(p, s string) {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/passwd", "root:x:0:0:root:/root:/bin/bash\nsyslog:x:104:110::/home/syslog:/usr/sbin/nologin\n")
	write("etc/group", "root:x:0:\nadm:x:4:syslog\nsudo:x:27:\nsystemd-journal:x:999:\n")
	write("etc/shadow", "root:*:19000:0:99999:7:::\n")
	write("etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\n#Match User anoncvs\nPermitRootLogin prohibit-password\n")
	write("build/aveska", "binary-v1")
	for _, d := range []string{"usr/local/bin", "etc/systemd/system", "run/lock"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	f := &fakeHost{
		t:      t,
		out:    &bytes.Buffer{},
		owners: map[uint64][2]int{},
		units:  "nginx.service enabled enabled\nphp8.3-fpm.service enabled enabled\nmysql.service enabled enabled\nssh.service enabled enabled\npostgresql@.service indirect enabled\n",
		show:   "MainPID=4242\nMemoryCurrent=12582912\nMemoryPeak=16777216\nCPUUsageNSec=1200000000\nActiveEnterTimestampMonotonic=1000000\nNRestarts=0\n",
	}
	f.Host = &Host{
		Root:  root,
		Euid:  0,
		Exe:   filepath.Join(root, "build/aveska"),
		In:    strings.NewReader(""),
		Out:   f.out,
		Run:   f.run,
		Chown: f.chown,
		Owner: f.owner,
		Now:   time.Now,
	}
	return f
}

// Owners are kept per inode, like the real file system, so a rename keeps
// the owner of the renamed file.
func inode(p string) (uint64, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return 0, err
	}
	return st.Sys().(*syscall.Stat_t).Ino, nil
}

func (f *fakeHost) chown(p string, uid, gid int) error {
	ino, err := inode(p)
	if err != nil {
		return err
	}
	f.owners[ino] = [2]int{uid, gid}
	return nil
}

func (f *fakeHost) owner(p string) (int, int, error) {
	ino, err := inode(p)
	if err != nil {
		return 0, 0, err
	}
	if o, ok := f.owners[ino]; ok {
		return o[0], o[1], nil
	}
	return 1000, 1000, nil
}

func (f *fakeHost) file(p string) string {
	b, err := os.ReadFile(f.P(p))
	if err != nil {
		return ""
	}
	return string(b)
}

func (f *fakeHost) setFile(p, s string) {
	if err := os.WriteFile(f.P(p), []byte(s), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	if name == "systemctl" && len(args) > 0 && (args[0] == "is-enabled" || args[0] == "is-active" || args[0] == "list-unit-files" || args[0] == "show") {
		switch args[0] {
		case "is-enabled":
			if f.enabled {
				return []byte("enabled\n"), nil
			}
			return []byte("disabled\n"), fmt.Errorf("exit 1")
		case "is-active":
			if f.active {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), fmt.Errorf("exit 3")
		case "list-unit-files":
			return []byte(f.units), nil
		case "show":
			return []byte(f.show), nil
		}
	}
	f.calls = append(f.calls, call)
	if f.failCmd != "" && strings.HasPrefix(call, f.failCmd) {
		return nil, fmt.Errorf("%s gagal", name)
	}
	switch name {
	case "useradd":
		f.useradd(args)
	case "usermod":
		f.usermod(args)
	case "userdel":
		f.editLines("etc/passwd", func(l string) string { return dropIf(l, "aveska:") })
		f.editLines("etc/shadow", func(l string) string { return dropIf(l, "aveska:") })
		f.editLines("etc/group", func(l string) string { return removeMember(dropIf(l, "aveska:"), "aveska") })
	case "groupdel":
		f.editLines("etc/group", func(l string) string { return dropIf(l, args[len(args)-1]+":") })
	case "systemctl":
		switch args[0] {
		case "enable":
			f.enabled, f.active = true, true
		case "disable":
			f.enabled, f.active = false, false
		}
	}
	return nil, nil
}

func dropIf(l, prefix string) string {
	if strings.HasPrefix(l, prefix) {
		return ""
	}
	return l
}

func removeMember(l, user string) string {
	if l == "" {
		return l
	}
	f := strings.Split(l, ":")
	var keep []string
	for _, m := range strings.Split(f[3], ",") {
		if m != "" && m != user {
			keep = append(keep, m)
		}
	}
	f[3] = strings.Join(keep, ",")
	return strings.Join(f, ":")
}

func (f *fakeHost) editLines(p string, fn func(string) string) {
	var out []string
	for _, l := range strings.Split(strings.TrimSuffix(f.file(p), "\n"), "\n") {
		if l = fn(l); l != "" {
			out = append(out, l)
		}
	}
	f.setFile(p, strings.Join(out, "\n")+"\n")
}

func flagVal(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeHost) addToGroups(user, list string) {
	if list == "" {
		return
	}
	for _, g := range strings.Split(list, ",") {
		f.editLines("etc/group", func(l string) string {
			p := strings.Split(l, ":")
			if p[0] != g {
				return l
			}
			if p[3] == "" {
				p[3] = user
			} else {
				p[3] += "," + user
			}
			return strings.Join(p, ":")
		})
	}
}

func (f *fakeHost) useradd(args []string) {
	user := args[len(args)-1]
	gid := 998
	if g := flagVal(args, "--gid"); g != "" {
		gr, _, _ := f.lookupGroup(g)
		gid = gr.GID
	} else {
		f.setFile("etc/group", f.file("etc/group")+user+":x:998:\n")
	}
	f.setFile("etc/passwd", f.file("etc/passwd")+fmt.Sprintf("%s:x:997:%d::%s:%s\n", user, gid, flagVal(args, "--home-dir"), flagVal(args, "--shell")))
	f.setFile("etc/shadow", f.file("etc/shadow")+user+":"+flagVal(args, "--password")+":19000::::::\n")
	f.addToGroups(user, flagVal(args, "--groups"))
}

func (f *fakeHost) usermod(args []string) {
	user := args[len(args)-1]
	f.editLines("etc/passwd", func(l string) string {
		p := strings.Split(l, ":")
		if p[0] != user {
			return l
		}
		p[5], p[6] = flagVal(args, "--home"), flagVal(args, "--shell")
		return strings.Join(p, ":")
	})
	f.editLines("etc/shadow", func(l string) string {
		p := strings.Split(l, ":")
		if p[0] != user {
			return l
		}
		p[1] = flagVal(args, "--password")
		return strings.Join(p, ":")
	})
	f.addToGroups(user, flagVal(args, "--groups"))
}

func str(b []byte) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...) }

func newKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blob := append(str([]byte("ssh-ed25519")), str(pub)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " " + comment
}

func fingerprint(t *testing.T, line string) string {
	k, err := sshkey.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	return k.Fingerprint()
}

// tree lists every file under root with mode, owner, and content, so tests
// can prove a dry run or a second run changed nothing.
func (f *fakeHost) tree() string {
	var b strings.Builder
	filepath.WalkDir(f.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || strings.HasSuffix(p, ".lock") {
			return err
		}
		st, _ := os.Lstat(p)
		uid, gid, _ := f.owner(p)
		fmt.Fprintf(&b, "%s %v %d:%d", strings.TrimPrefix(p, f.Root), st.Mode(), uid, gid)
		if !d.IsDir() {
			c, _ := os.ReadFile(p)
			fmt.Fprintf(&b, " %q", c)
		}
		b.WriteByte('\n')
		return nil
	})
	return b.String() + fmt.Sprintf("enabled=%v active=%v\n", f.enabled, f.active)
}

func mustInstall(t *testing.T, f *fakeHost, o InstallOptions) {
	t.Helper()
	if err := f.Install(context.Background(), o); err != nil {
		t.Fatalf("install: %v\n%s", err, f.out)
	}
}

func TestInstallFresh(t *testing.T) {
	f := newFake(t)
	key := newKey(t, "hp-fandi")
	mustInstall(t, f, InstallOptions{Key: key, Services: []string{"nginx"}, ServicesSet: true})

	a, ok, _ := f.lookupUser(User)
	if !ok || a.Home != HomeDir || a.Shell != Shell {
		t.Fatalf("user = %+v %v", a, ok)
	}
	if h, _, _ := f.shadowHash(User); h != "*" {
		t.Fatalf("password hash = %q, want *", h)
	}
	if missing, _ := f.missingGroups(User, LogGroups); len(missing) != 0 {
		t.Fatalf("missing groups %v", missing)
	}
	if g, _, _ := f.lookupGroup("sudo"); contains(g.Members, User) {
		t.Fatal("user added to sudo")
	}

	ak := f.file(AuthKeys)
	if !strings.HasPrefix(ak, `restrict,command="/usr/local/bin/aveska query" ssh-ed25519 `) || strings.Count(ak, "\n") != 1 {
		t.Fatalf("authorized_keys = %q", ak)
	}
	if f.file(BinPath) != "binary-v1" {
		t.Fatal("binary not copied")
	}
	if got := f.file(ConfigPath); !strings.Contains(got, `"nginx"`) {
		t.Fatalf("config = %q", got)
	}
	unit := f.file(UnitPath)
	if !strings.Contains(unit, "SupplementaryGroups=adm systemd-journal\n") || !strings.Contains(unit, "ExecStart=/usr/local/bin/aveska serve\n") {
		t.Fatalf("unit = %s", unit)
	}
	if !f.enabled || !f.active {
		t.Fatal("service not started")
	}

	g, _, _ := f.lookupGroup(User)
	for path, want := range map[string]struct {
		mode     fs.FileMode
		uid, gid int
	}{
		HomeDir:    {0o755, 0, 0},
		SSHDir:     {0o755, 0, 0},
		AuthKeys:   {0o644, 0, 0},
		ConfigDir:  {0o750, 0, g.GID},
		ConfigPath: {0o640, 0, g.GID},
		BinPath:    {0o755, 0, 0},
		UnitPath:   {0o644, 0, 0},
	} {
		st, err := os.Stat(f.P(path))
		if err != nil {
			t.Fatal(err)
		}
		uid, gid, _ := f.owner(f.P(path))
		if st.Mode().Perm() != want.mode || uid != want.uid || gid != want.gid {
			t.Errorf("%s: mode %o owner %d:%d, want %o %d:%d", path, st.Mode().Perm(), uid, gid, want.mode, want.uid, want.gid)
		}
	}
	wantCalls := []string{"useradd", "systemctl daemon-reload", "systemctl enable --now aveska.service"}
	if len(f.calls) != len(wantCalls) {
		t.Fatalf("calls = %q", f.calls)
	}
	for i, c := range wantCalls {
		if !strings.HasPrefix(f.calls[i], c) {
			t.Fatalf("call %d = %q, want %q", i, f.calls[i], c)
		}
	}
	if !strings.Contains(f.calls[0], "--password *") || !strings.Contains(f.calls[0], "--groups adm,systemd-journal") {
		t.Fatalf("useradd = %q", f.calls[0])
	}
}

func TestInstallTwiceChangesNothing(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	before := f.tree()
	f.calls, f.out = nil, &bytes.Buffer{}
	f.Host.Out = f.out
	mustInstall(t, f, InstallOptions{})
	if after := f.tree(); after != before {
		t.Fatalf("second install changed files:\n--- before\n%s--- after\n%s", before, after)
	}
	if len(f.calls) != 0 {
		t.Fatalf("second install ran %q", f.calls)
	}
	if !strings.Contains(f.out.String(), "Tidak ada yang berubah") {
		t.Fatalf("output: %s", f.out)
	}
}

func TestReinstallKeepsKeysAndDataAndRestartsOnNewBinary(t *testing.T) {
	f := newFake(t)
	k1, k2 := newKey(t, "satu"), newKey(t, "dua")
	mustInstall(t, f, InstallOptions{Key: k1, Services: []string{"nginx"}, ServicesSet: true})
	if err := os.MkdirAll(f.P(StateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	f.setFile(store.DefaultPath, "data")
	cfg := `{"services": ["nginx"], "watchers": [{"url": "https://w.example", "token": "vps_0123456789abcdefghij"}]}` + "\n"
	f.setFile(ConfigPath, cfg)
	f.setFile("build/aveska", "binary-v2")
	f.calls = nil

	mustInstall(t, f, InstallOptions{Key: k2})
	ak := sshkey.ParseFile([]byte(f.file(AuthKeys)))
	if sshkey.Find(ak, fingerprint(t, k1)) < 0 || sshkey.Find(ak, fingerprint(t, k2)) < 0 {
		t.Fatalf("keys lost: %s", f.file(AuthKeys))
	}
	if f.file(store.DefaultPath) != "data" {
		t.Fatal("data changed")
	}
	if f.file(ConfigPath) != cfg {
		t.Fatalf("config rewritten: %s", f.file(ConfigPath))
	}
	if f.file(BinPath) != "binary-v2" {
		t.Fatal("binary not updated")
	}
	if len(f.calls) != 1 || f.calls[0] != "systemctl restart aveska.service" {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestInstallServicesFlagKeepsOtherConfigFields(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	f.setFile(ConfigPath, `{"services":["nginx"],"apps":[{"name":"toko","type":"laravel","path":"/var/www/toko"}],"later":{"x":1}}`)
	mustInstall(t, f, InstallOptions{Services: []string{"nginx", "mysql"}, ServicesSet: true})
	got := f.file(ConfigPath)
	if !strings.Contains(got, `"mysql"`) || !strings.Contains(got, `"toko"`) || !strings.Contains(got, `"later"`) {
		t.Fatalf("config = %s", got)
	}
}

func TestInstallDryRunChangesNothing(t *testing.T) {
	f := newFake(t)
	f.Euid = 1000
	before := f.tree()
	if err := f.Install(context.Background(), InstallOptions{Key: newKey(t, "a"), DryRun: true}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if after := f.tree(); after != before {
		t.Fatalf("dry run changed files:\n%s\n%s", before, after)
	}
	if len(f.calls) != 0 {
		t.Fatalf("dry run ran %q", f.calls)
	}
	out := f.out.String()
	for _, want := range []string{"[rencana] buat user sistem aveska", "[rencana] systemctl enable --now", "mysql, nginx, php8.3-fpm", "--dry-run"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "systemctl restart") && strings.Contains(out, "[rencana] systemctl restart") {
		t.Errorf("fresh install should not plan a restart:\n%s", out)
	}
}

func TestUninstallDryRunChangesNothing(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	before := f.tree()
	f.calls = nil
	if err := f.Uninstall(context.Background(), true, true); err != nil {
		t.Fatal(err)
	}
	if f.tree() != before || len(f.calls) != 0 {
		t.Fatalf("dry run changed something: %q", f.calls)
	}
}

func TestInstallRequiresRootAndKey(t *testing.T) {
	f := newFake(t)
	f.Euid = 1000
	if err := f.Install(context.Background(), InstallOptions{Key: newKey(t, "a")}); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("err = %v", err)
	}
	f.Euid = 0
	if err := f.Install(context.Background(), InstallOptions{}); err == nil || !strings.Contains(err.Error(), "--key") {
		t.Fatalf("err = %v", err)
	}
	for _, bad := range []string{"ssh-dss AAAA", newKey(t, "a") + "\nssh-ed25519 AAAA", `command="/bin/sh" ` + newKey(t, "a")} {
		if err := f.Install(context.Background(), InstallOptions{Key: bad}); err == nil {
			t.Errorf("accepted key %q", bad)
		}
	}
	if err := f.Install(context.Background(), InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx;id"}, ServicesSet: true}); err == nil {
		t.Error("accepted bad service name")
	}
	if exists(f.P(HomeDir)) || len(f.calls) != 0 {
		t.Fatal("rejected install changed the system")
	}
}

func TestInstallFixesExistingUser(t *testing.T) {
	f := newFake(t)
	f.setFile("etc/passwd", f.file("etc/passwd")+"aveska:x:997:998::/home/aveska:/bin/bash\n")
	f.setFile("etc/group", f.file("etc/group")+"aveska:x:998:\n")
	f.setFile("etc/shadow", f.file("etc/shadow")+"aveska:!:19000::::::\n")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	if f.calls[0] != "usermod --home /opt/aveska --shell /bin/sh --password * --append --groups adm,systemd-journal aveska" {
		t.Fatalf("calls = %q", f.calls)
	}
	if h, _, _ := f.shadowHash(User); h != "*" {
		t.Fatalf("hash = %q", h)
	}
}

func TestInstallReusesLeftoverGroup(t *testing.T) {
	f := newFake(t)
	f.setFile("etc/group", f.file("etc/group")+"aveska:x:990:\n")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	if !strings.Contains(f.calls[0], "--gid aveska") || strings.Contains(f.calls[0], "--user-group") {
		t.Fatalf("useradd = %q", f.calls[0])
	}
}

func TestInstallWithoutLogGroups(t *testing.T) {
	f := newFake(t)
	f.setFile("etc/group", "root:x:0:\n")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	if strings.Contains(f.file(UnitPath), "SupplementaryGroups") || strings.Contains(f.calls[0], "--groups") {
		t.Fatalf("unit or useradd mentions missing groups:\n%s\n%s", f.file(UnitPath), f.calls[0])
	}
}

func TestInstallStopsAtFailedStep(t *testing.T) {
	f := newFake(t)
	f.failCmd = "useradd"
	err := f.Install(context.Background(), InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	if err == nil || !strings.Contains(f.out.String(), "[gagal]") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	if exists(f.P(BinPath)) {
		t.Fatal("continued after failure")
	}
}

func TestInstallPromptsForServices(t *testing.T) {
	f := newFake(t)
	f.TTY = true
	f.In = strings.NewReader("9\n1,2,1\n")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a")})
	got := f.file(ConfigPath)
	if !strings.Contains(got, `"mysql"`) || !strings.Contains(got, `"nginx"`) || strings.Contains(got, "php") {
		t.Fatalf("config = %s", got)
	}
	if !strings.Contains(f.out.String(), "Pilihan tidak dikenal") {
		t.Fatal("bad choice not reported")
	}
}

func TestInstallWithoutTTYWatchesNoService(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a")})
	if got := f.file(ConfigPath); !strings.Contains(got, `"services": []`) {
		t.Fatalf("config = %s", got)
	}
	if !strings.Contains(f.out.String(), "--services mysql,nginx,php8.3-fpm") {
		t.Fatalf("no hint:\n%s", f.out)
	}
}

func TestInstallWarnsAboutAllowUsers(t *testing.T) {
	f := newFake(t)
	os.MkdirAll(f.P("/etc/ssh/sshd_config.d"), 0o755)
	f.setFile("/etc/ssh/sshd_config.d/10-hard.conf", "AllowUsers deploy root\n")
	before := f.file("/etc/ssh/sshd_config.d/10-hard.conf")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	if !strings.Contains(f.out.String(), "AllowUsers tidak memuat aveska") {
		t.Fatalf("no warning:\n%s", f.out)
	}
	if f.file("/etc/ssh/sshd_config.d/10-hard.conf") != before {
		t.Fatal("sshd config changed")
	}
}

func TestUninstallKeepsDataThenPurge(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	os.MkdirAll(f.P(StateDir), 0o700)
	f.setFile(store.DefaultPath, "data")
	f.calls = nil

	if err := f.Uninstall(context.Background(), false, false); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	for _, gone := range []string{BinPath, UnitPath} {
		if exists(f.P(gone)) {
			t.Errorf("%s still exists", gone)
		}
	}
	if _, ok, _ := f.lookupUser(User); ok {
		t.Error("user still exists")
	}
	if _, ok, _ := f.lookupGroup(User); ok {
		t.Error("group still exists")
	}
	if g, _, _ := f.lookupGroup("adm"); contains(g.Members, User) {
		t.Error("still in adm")
	}
	for _, kept := range []string{AuthKeys, ConfigPath, store.DefaultPath} {
		if !exists(f.P(kept)) {
			t.Errorf("%s removed without --purge", kept)
		}
	}
	if f.enabled || f.active {
		t.Error("service still enabled")
	}
	want := []string{"systemctl disable --now aveska.service", "systemctl daemon-reload", "userdel aveska"}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %q", f.calls)
	}

	// Reinstalling restores everything with the old key and data.
	mustInstall(t, f, InstallOptions{})
	if f.file(store.DefaultPath) != "data" || f.file(AuthKeys) == "" {
		t.Fatal("reinstall lost key or data")
	}

	if err := f.Uninstall(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{ConfigDir, StateDir, HomeDir, BinPath, UnitPath} {
		if exists(f.P(gone)) {
			t.Errorf("%s still exists after purge", gone)
		}
	}
	// Running it again is safe and does nothing.
	f.calls = nil
	if err := f.Uninstall(context.Background(), true, false); err != nil || len(f.calls) != 0 {
		t.Fatalf("second uninstall: %v %q", err, f.calls)
	}
}

func TestKeyCommands(t *testing.T) {
	f := newFake(t)
	k1, k2 := newKey(t, "satu"), newKey(t, "dua")
	if err := f.KeyAdd(k1, false); err == nil || !strings.Contains(err.Error(), "belum terpasang") {
		t.Fatalf("add before install: %v", err)
	}
	mustInstall(t, f, InstallOptions{Key: k1, ServicesSet: true})

	if err := f.KeyAdd(k2, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.file(AuthKeys), fingerprint(t, k2)) || strings.Count(f.file(AuthKeys), "\n") != 1 {
		t.Fatal("dry run wrote the key")
	}
	if err := f.KeyAdd(k2, false); err != nil {
		t.Fatal(err)
	}
	before := f.file(AuthKeys)
	if err := f.KeyAdd(k2, false); err != nil || f.file(AuthKeys) != before {
		t.Fatalf("duplicate add: %v", err)
	}
	if uid, _, _ := f.owner(f.P(AuthKeys)); uid != 0 {
		t.Fatal("authorized_keys not owned by root after rewrite")
	}
	for _, bad := range []string{"", "ssh-rsa AAAA", k1 + "\n" + k2, "restrict " + k1} {
		if err := f.KeyAdd(bad, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	f.Euid = 1000
	if err := f.KeyAdd(newKey(t, "x"), false); err == nil {
		t.Error("non-root add allowed")
	}
	f.out.Reset()
	if err := f.KeyList(); err != nil {
		t.Fatal(err)
	}
	list := f.out.String()
	if !strings.Contains(list, fingerprint(t, k1)) || !strings.Contains(list, fingerprint(t, k2)) || strings.Contains(list, "TIDAK") {
		t.Fatalf("list:\n%s", list)
	}
	f.Euid = 0

	if err := f.KeyRemove("tanpa-prefix", false); err == nil {
		t.Error("bad fingerprint accepted")
	}
	if err := f.KeyRemove("SHA256:tidakada", false); err == nil {
		t.Error("unknown fingerprint accepted")
	}
	if err := f.KeyRemove(fingerprint(t, k1), false); err != nil {
		t.Fatal(err)
	}
	es := sshkey.ParseFile([]byte(f.file(AuthKeys)))
	if sshkey.Find(es, fingerprint(t, k1)) >= 0 || sshkey.Find(es, fingerprint(t, k2)) < 0 {
		t.Fatalf("remove dropped the wrong key:\n%s", f.file(AuthKeys))
	}
	f.out.Reset()
	if err := f.KeyRemove(fingerprint(t, k2), false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "tidak ada key tersisa") {
		t.Fatalf("no last-key warning: %s", f.out)
	}
}

func TestKeyCommandsRespectLock(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	unlock, err := f.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := f.KeyAdd(newKey(t, "b"), false); err == nil || !strings.Contains(err.Error(), "sedang berjalan") {
		t.Fatalf("err = %v", err)
	}
}

func TestDoctorHealthy(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	os.MkdirAll(f.P("/proc"), 0o755)
	f.setFile("/proc/uptime", "3601.00 7000.00\n")
	os.MkdirAll(f.P("/proc/4242"), 0o755)
	f.setFile("/proc/4242/status", "Name:\taveska\nVmRSS:\t   14336 kB\nThreads:\t7\n")
	os.MkdirAll(f.P(StateDir), 0o700)
	writeSnapshot(t, f, time.Now().Add(-30*time.Second))
	logread.WriteStatus(f.P(ReaderStatusPath), logread.Status{At: time.Now().Unix(), Readers: []logread.ReaderStatus{{Name: "ssh", OK: true}, {Name: "oom", OK: true}}})

	f.out.Reset()
	if !f.Doctor(context.Background()) {
		t.Fatalf("doctor failed:\n%s", f.out)
	}
	out := f.out.String()
	for _, want := range []string{"[OK] 1 key, semuanya hanya bisa menjalankan query", "[OK] RAM collector RSS 14.0 MB, cgroup 12.0 MB, puncak 16.0 MB, target di bawah 30 MB", "[OK] CPU collector rata-rata 0.03% selama 1h0m0s", "[OK] sampel terakhir", "service: nginx"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "PERINGATAN") {
		t.Errorf("unexpected warning:\n%s", out)
	}
}

func TestDoctorFindsProblems(t *testing.T) {
	f := newFake(t)
	foreign := newKey(t, "lama")
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	f.setFile(AuthKeys, f.file(AuthKeys)+foreign+"\n")
	os.Chmod(f.P(SSHDir), 0o775)
	f.active = false
	f.show = "MemoryCurrent=[not set]\n"
	os.MkdirAll(f.P(StateDir), 0o700)
	writeSnapshot(t, f, time.Now().Add(-10*time.Minute))

	f.out.Reset()
	if f.Doctor(context.Background()) {
		t.Fatal("doctor passed")
	}
	out := f.out.String()
	for _, want := range []string{"[GAGAL] /opt/aveska/.ssh harus milik root", "[GAGAL] aveska.service tidak berjalan", "[GAGAL] sampel terakhir 10m"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}

	os.Chmod(f.P(SSHDir), 0o755)
	f.out.Reset()
	f.Doctor(context.Background())
	if !strings.Contains(f.out.String(), "tidak dibatasi") || !strings.Contains(f.out.String(), fingerprint(t, foreign)) {
		t.Fatalf("unrestricted key not reported:\n%s", f.out)
	}
}

func TestDoctorWarnsAboutHeavyCollector(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	os.MkdirAll(f.P("/proc"), 0o755)
	f.setFile("/proc/uptime", "601.00 0\n")
	os.MkdirAll(f.P("/proc/77"), 0o755)
	f.setFile("/proc/77/status", "VmRSS:\t   2048 kB\n")
	f.show = "MainPID=77\nMemoryCurrent=" + strconv.Itoa(40<<20) + "\nCPUUsageNSec=" + strconv.Itoa(12e9) + "\nActiveEnterTimestampMonotonic=1000000\nNRestarts=3\n"
	f.out.Reset()
	f.Doctor(context.Background())
	out := f.out.String()
	for _, want := range []string{"[PERINGATAN] RAM collector RSS 2.0 MB, cgroup 40.0 MB", "[PERINGATAN] CPU collector rata-rata 2.00%", "dijalankan ulang systemd 3 kali"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
}

func TestDoctorIgnoresFileCache(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	cg := "/sys/fs/cgroup/system.slice/aveska.service"
	os.MkdirAll(f.P(cg), 0o755)
	f.setFile(cg+"/memory.stat", fmt.Sprintf("anon 1\nfile 2\nactive_file %d\ninactive_file %d\n", 20<<20, 30<<20))
	f.show = "ControlGroup=/system.slice/aveska.service\nMemoryCurrent=" + strconv.Itoa(62<<20) + "\n"
	f.out.Reset()
	f.Doctor(context.Background())
	if want := "[OK] RAM collector cgroup 12.0 MB"; !strings.Contains(f.out.String(), want) {
		t.Errorf("lacks %q:\n%s", want, f.out)
	}
}

func TestDoctorPackages(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	os.MkdirAll(f.P(StateDir), 0o700)
	now := time.Now()
	writeSnapshot(t, f, now)
	doctor := func(want ...string) {
		t.Helper()
		f.out.Reset()
		f.Doctor(ctx)
		for _, w := range want {
			if !strings.Contains(f.out.String(), w) {
				t.Errorf("lacks %q:\n%s", w, f.out)
			}
		}
	}
	doctor()
	if strings.Contains(f.out.String(), "paket") {
		t.Errorf("packages reported without apt-get:\n%s", f.out)
	}

	os.MkdirAll(f.P("/usr/bin"), 0o755)
	f.setFile("/usr/bin/apt-get", "")
	doctor("[PERINGATAN] daftar paket apt kosong", "[PERINGATAN] belum ada hasil cek update paket")

	lists := f.P("/var/lib/apt/lists")
	os.MkdirAll(lists, 0o755)
	f.setFile("/var/lib/apt/lists/InRelease", "")
	save := func(at time.Time) {
		s, err := store.Open(ctx, f.P(store.DefaultPath))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.SavePackages(ctx, at.Unix(), []byte(fmt.Sprintf(`{"checkedAt":%d,"upgradable":12,"security":3}`, at.Unix()))); err != nil {
			t.Fatal(err)
		}
	}
	save(now.Add(-2 * time.Hour))
	doctor("[OK] daftar paket apt diperbarui", "[OK] update paket: 3 keamanan, 12 total, dicek 2h0m0s lalu")

	old := now.Add(-9 * 24 * time.Hour)
	os.Chtimes(lists+"/InRelease", old, old)
	os.Chtimes(lists, old, old)
	save(now.Add(-20 * time.Hour))
	doctor("[PERINGATAN] daftar paket apt terakhir diperbarui 9 hari lalu; cek: systemctl status apt-daily.timer", "[PERINGATAN] update paket: 3 keamanan, 12 total, dicek 20h0m0s lalu")
}

func writeSnapshot(t *testing.T, f *fakeHost, at time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, f.P(store.DefaultPath))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := fmt.Sprintf(`{"v":1,"sampledAt":%d}`, at.Unix())
	if err := s.Save(ctx, store.Sample{T: at.Unix()}, []byte(snap)); err != nil {
		t.Fatal(err)
	}
}

func TestUnitFileMatchesDocs(t *testing.T) {
	doc, err := os.ReadFile("../../docs/03-collector.md")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(doc), "```ini\n")
	end := strings.Index(string(doc)[start+7:], "```")
	want := string(doc)[start+7 : start+7+end]
	if got := string(UnitFile([]string{"adm", "systemd-journal"})); got != want {
		t.Fatalf("unit differs from docs/03-collector.md:\n%s\n---\n%s", got, want)
	}
}

func TestSSHDNotes(t *testing.T) {
	f := newFake(t)
	os.MkdirAll(f.P("/etc/ssh/sshd_config.d"), 0o755)
	f.setFile("/etc/ssh/sshd_config", "AllowUsers fandi aveska\nAllowGroups ops\nPubkeyAuthentication no\n# AllowUsers x\n")
	f.setFile("/etc/ssh/sshd_config.d/50-cloud.conf", "DenyUsers aveska\nAuthorizedKeysFile /etc/ssh/keys/%u\nMatch User git\n")
	notes := strings.Join(f.sshdNotes(), "\n")
	for _, want := range []string{"AllowGroups", "PubkeyAuthentication", "DenyUsers", "AuthorizedKeysFile", "blok Match"} {
		if !strings.Contains(notes, want) {
			t.Errorf("lacks %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "AllowUsers tidak memuat") {
		t.Errorf("AllowUsers with aveska flagged:\n%s", notes)
	}
}

func TestDiscoverServices(t *testing.T) {
	f := newFake(t)
	got := f.discoverServices(context.Background())
	sort.Strings(got)
	if strings.Join(got, ",") != "mysql,nginx,php8.3-fpm" {
		t.Fatalf("got %v", got)
	}
}

const (
	tokA = "vps_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tokB = "vps_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestWatcherCommands(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if err := f.WatcherAdd(ctx, "https://w1.example.com", tokA, false); err == nil {
		t.Fatal("add before install must fail")
	}
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	f.calls = nil

	// Dry run changes nothing.
	before := f.file(ConfigPath)
	if err := f.WatcherAdd(ctx, "https://w1.example.com/", tokA, true); err != nil {
		t.Fatal(err)
	}
	if f.file(ConfigPath) != before || len(f.calls) != 0 {
		t.Fatal("dry run changed something")
	}

	if err := f.WatcherAdd(ctx, "https://W1.example.com/", tokA, false); err != nil {
		t.Fatal(err)
	}
	if err := f.WatcherAdd(ctx, "https://w2.example.com", tokB, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.P(ConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Watchers) != 2 || cfg.Watchers[0].URL != "https://w1.example.com" || cfg.Watchers[1].Token != tokB {
		t.Fatalf("watchers = %+v", cfg.Watchers)
	}
	if len(cfg.Services) != 1 || cfg.Services[0] != "nginx" {
		t.Fatalf("services lost: %+v", cfg.Services)
	}
	if st, _ := os.Stat(f.P(ConfigPath)); st.Mode().Perm() != 0o640 {
		t.Errorf("config mode = %o", st.Mode().Perm())
	}
	if len(f.calls) != 2 || f.calls[0] != "systemctl restart aveska.service" {
		t.Fatalf("calls = %q", f.calls)
	}

	// Same token again: nothing changes, no restart.
	f.calls = nil
	f.out.Reset()
	if err := f.WatcherAdd(ctx, "https://w1.example.com", tokA, false); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || !strings.Contains(f.out.String(), "sudah terdaftar") {
		t.Fatalf("calls = %q out = %s", f.calls, f.out)
	}
	// A new token replaces the old one.
	if err := f.WatcherAdd(ctx, "https://w1.example.com", tokB, false); err != nil {
		t.Fatal(err)
	}
	cfg, _ = config.Load(f.P(ConfigPath))
	if len(cfg.Watchers) != 2 || cfg.Watchers[0].Token != tokB {
		t.Fatalf("token not replaced: %+v", cfg.Watchers)
	}

	f.out.Reset()
	if err := f.WatcherList(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.out.String(), "vps_") || !strings.Contains(f.out.String(), "https://w2.example.com  belum ada heartbeat") {
		t.Fatalf("list = %s", f.out)
	}

	if err := f.WatcherRemove(ctx, "https://w3.example.com", false); err == nil {
		t.Fatal("removing an unknown watcher must fail")
	}
	if err := f.WatcherRemove(ctx, "https://w1.example.com", false); err != nil {
		t.Fatal(err)
	}
	cfg, _ = config.Load(f.P(ConfigPath))
	if len(cfg.Watchers) != 1 || cfg.Watchers[0].URL != "https://w2.example.com" {
		t.Fatalf("after remove = %+v", cfg.Watchers)
	}

	for _, bad := range [][2]string{{"http://w.example.com", tokA}, {"https://w.example.com", "short"}} {
		if err := f.WatcherAdd(ctx, bad[0], bad[1], false); err == nil {
			t.Errorf("WatcherAdd(%q, %q) accepted", bad[0], bad[1])
		}
	}
	f.Euid = 1000
	if err := f.WatcherAdd(ctx, "https://w4.example.com", tokA, false); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("non-root err = %v", err)
	}
}

func TestReinstallKeepsWatchers(t *testing.T) {
	f := newFake(t)
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), Services: []string{"nginx"}, ServicesSet: true})
	if err := f.WatcherAdd(context.Background(), "https://w1.example.com", tokA, false); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, f, InstallOptions{Services: []string{"mysql"}, ServicesSet: true})
	cfg, err := config.Load(f.P(ConfigPath))
	if err != nil || len(cfg.Watchers) != 1 || cfg.Services[0] != "mysql" {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestDoctorReportsWatcherDelivery(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	mustInstall(t, f, InstallOptions{Key: newKey(t, "a"), ServicesSet: true})
	for _, w := range []string{"https://ok.example.com", "https://bad.example.com", "https://old.example.com", "https://new.example.com"} {
		if err := f.WatcherAdd(ctx, w, tokA, false); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(f.P(StateDir), 0o700)
	now := time.Unix(1_800_000_000, 0)
	f.Now = func() time.Time { return now }
	err := heartbeat.WriteStatus(f.P(WatcherStatusPath), heartbeat.StatusReport{UpdatedAt: now.Unix(), Watchers: []heartbeat.Status{
		{URL: "https://ok.example.com", LastOKAt: now.Unix() - 40},
		{URL: "https://bad.example.com", LastOKAt: now.Unix() - 600, LastErrorAt: now.Unix() - 20, LastError: "HTTP 401: token salah"},
		{URL: "https://old.example.com", LastOKAt: now.Unix() - 600},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	f.Doctor(ctx)
	out := f.out.String()
	for _, want := range []string{
		"[OK] watcher https://ok.example.com: heartbeat terakhir diterima 40s lalu",
		"[GAGAL] watcher https://bad.example.com: gagal 20s lalu: HTTP 401: token salah",
		"[GAGAL] watcher https://old.example.com: heartbeat terakhir diterima 10m0s lalu",
		"[PERINGATAN] watcher https://new.example.com: belum ada heartbeat",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor lacks %q:\n%s", want, out)
		}
	}
}
