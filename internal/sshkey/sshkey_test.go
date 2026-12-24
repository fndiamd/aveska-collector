package sshkey

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const cmd = "/usr/local/bin/aveska query"

func str(b []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(b)))
	return append(out, b...)
}

func mpint(n *big.Int) []byte {
	b := n.Bytes()
	if len(b) > 0 && b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	return str(b)
}

func line(typ string, blob []byte, comment string) string {
	s := typ + " " + base64.StdEncoding.EncodeToString(blob)
	if comment != "" {
		s += " " + comment
	}
	return s
}

func ed25519Line(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return line("ssh-ed25519", append(str([]byte("ssh-ed25519")), str(pub)...), comment)
}

func ecdsaLine(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := k.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	blob := append(str([]byte("ecdsa-sha2-nistp256")), str([]byte("nistp256"))...)
	blob = append(blob, str(ek.Bytes())...)
	return line("ecdsa-sha2-nistp256", blob, "")
}

func rsaLine(t *testing.T, bits int) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	blob := append(str([]byte("ssh-rsa")), mpint(big.NewInt(int64(k.E)))...)
	blob = append(blob, mpint(k.N)...)
	return line("ssh-rsa", blob, "")
}

func TestParseAccepts(t *testing.T) {
	for name, l := range map[string]string{
		"ed25519":    ed25519Line(t, "hp-fandi"),
		"ecdsa":      ecdsaLine(t),
		"rsa3072":    rsaLine(t, 3072),
		"no comment": ed25519Line(t, ""),
	} {
		k, err := Parse(l)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.HasPrefix(k.Fingerprint(), "SHA256:") {
			t.Errorf("%s: fingerprint %q", name, k.Fingerprint())
		}
	}
}

func TestParseRejects(t *testing.T) {
	good := ed25519Line(t, "hp")
	f := strings.Fields(good)
	other := strings.Fields(ed25519Line(t, ""))
	wrongInner := line("ssh-ed25519", append(str([]byte("ssh-rsa")), str(make([]byte, 32))...), "")
	shortEd := line("ssh-ed25519", append(str([]byte("ssh-ed25519")), str(make([]byte, 31))...), "")
	trailing := line("ssh-ed25519", append(append(str([]byte("ssh-ed25519")), str(make([]byte, 32))...), 0), "")
	for name, tc := range map[string]struct {
		in   string
		want error
	}{
		"empty":          {"", ErrFormat},
		"type only":      {"ssh-ed25519", ErrFormat},
		"dsa":            {"ssh-dss " + f[1], ErrType},
		"options":        {`command="/bin/sh" ` + good, ErrType},
		"restrict":       {"restrict " + good, ErrType},
		"newline":        {good + "\n" + other[0] + " " + other[1], ErrControl},
		"trailing nl":    {good + "\n", ErrControl},
		"carriage ret":   {good + "\r", ErrControl},
		"nul":            {good + "\x00", ErrControl},
		"bad base64":     {"ssh-ed25519 AAAA$$$", ErrBlob},
		"type mismatch":  {"ecdsa-sha2-nistp256 " + f[1], ErrBlob},
		"inner mismatch": {wrongInner, ErrBlob},
		"short ed25519":  {shortEd, ErrBlob},
		"trailing bytes": {trailing, ErrBlob},
		"rsa 2048":       {rsaLine(t, 2048), ErrRSATooSmall},
		"huge":           {"ssh-ed25519 " + strings.Repeat("A", 20000), ErrFormat},
	} {
		if _, err := Parse(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestCommentIsCleaned(t *testing.T) {
	l := ed25519Line(t, `hp "fandi",command="x" $(id)`)
	k, err := Parse(l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(k.Comment, "\"$(), ") {
		t.Fatalf("comment not cleaned: %q", k.Comment)
	}
	out := k.AuthorizedLine(cmd)
	if strings.Count(out, `"`) != 2 {
		t.Fatalf("line has extra quotes: %q", out)
	}
}

func TestAuthorizedLineRoundTrip(t *testing.T) {
	k, err := Parse(ed25519Line(t, "hp-fandi"))
	if err != nil {
		t.Fatal(err)
	}
	want := `restrict,command="/usr/local/bin/aveska query" ssh-ed25519 `
	l := k.AuthorizedLine(cmd)
	if !strings.HasPrefix(l, want) || !strings.HasSuffix(l, " hp-fandi") {
		t.Fatalf("line = %q", l)
	}
	es := ParseFile([]byte(l + "\n"))
	if len(es) != 1 || !es[0].Restricted(cmd) || es[0].Key.Fingerprint() != k.Fingerprint() {
		t.Fatalf("entries = %+v", es)
	}
}

func TestFileAddRemoveKeepsOtherLines(t *testing.T) {
	k1, _ := Parse(ed25519Line(t, "satu"))
	k2, _ := Parse(ed25519Line(t, "dua"))
	foreign := ed25519Line(t, "orang lain")
	file := "# dikelola aveska\n\n" + foreign + "\nbaris rusak\n"
	es := ParseFile([]byte(file))
	if len(es) != 4 {
		t.Fatalf("got %d entries", len(es))
	}
	if es[2].Key == nil || es[2].Restricted(cmd) {
		t.Fatalf("foreign key should parse as unrestricted: %+v", es[2])
	}
	es, changed := Add(es, k1, cmd)
	if !changed {
		t.Fatal("first add did not change")
	}
	es, changed = Add(es, k1, cmd)
	if changed {
		t.Fatal("duplicate add changed the file")
	}
	es, _ = Add(es, k2, cmd)
	es, changed = Remove(es, k1.Fingerprint())
	if !changed || Find(es, k1.Fingerprint()) >= 0 || Find(es, k2.Fingerprint()) < 0 {
		t.Fatal("remove did not drop only k1")
	}
	if _, changed = Remove(es, "SHA256:tidakada"); changed {
		t.Fatal("removing unknown fingerprint changed the file")
	}
	got := string(Render(es))
	if !strings.HasPrefix(got, file) {
		t.Fatalf("other lines changed:\n%s", got)
	}
}

func TestOptionsWithQuotedSpaces(t *testing.T) {
	l := ed25519Line(t, "x")
	es := ParseFile([]byte(`from="10.0.0.1",command="echo a b" ` + l + "\n"))
	if es[0].Key == nil || es[0].Options != `from="10.0.0.1",command="echo a b"` {
		t.Fatalf("entry = %+v", es[0])
	}
	if es[0].Restricted(cmd) {
		t.Fatal("foreign options counted as restricted")
	}
}

func TestParseFileEmpty(t *testing.T) {
	if es := ParseFile(nil); len(es) != 0 {
		t.Fatalf("got %d entries", len(es))
	}
}

// TestFingerprintMatchesSSHKeygen checks against the real tool when present.
func TestFingerprintMatchesSSHKeygen(t *testing.T) {
	bin, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not installed")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "k")
	if out, err := exec.Command(bin, "-q", "-t", "ed25519", "-N", "", "-C", "tes", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	k, err := Parse(strings.TrimSpace(string(pub)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "-l", "-E", "sha256", "-f", path+".pub").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(out))[1]; got != k.Fingerprint() {
		t.Fatalf("fingerprint %q, ssh-keygen %q", k.Fingerprint(), got)
	}
}
