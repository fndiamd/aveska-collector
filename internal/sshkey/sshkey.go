// Package sshkey validates OpenSSH public keys and manages the restricted
// lines aveska writes to authorized_keys. It uses only the standard library:
// the key blob is decoded just far enough to check its type and size.
package sshkey

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// MinRSABits is the smallest RSA modulus accepted.
const MinRSABits = 3072

const (
	maxLine    = 16 << 10
	maxComment = 64
)

// Key is a parsed public key.
type Key struct {
	Type    string
	Blob    []byte
	Comment string
}

// Errors returned by Parse. Messages are shown to the admin.
var (
	ErrControl     = errors.New("key berisi baris baru atau karakter kontrol")
	ErrFormat      = errors.New("format key tidak dikenal, harapannya \"<tipe> <base64> [komentar]\"")
	ErrType        = errors.New("tipe key tidak didukung; pakai ssh-ed25519, ecdsa-sha2-nistp256/384/521, atau ssh-rsa minimal 3072 bit")
	ErrBlob        = errors.New("isi key rusak atau tidak cocok dengan tipenya")
	ErrRSATooSmall = fmt.Errorf("key RSA lebih kecil dari %d bit", MinRSABits)
)

var ecdsaPointLen = map[string]int{
	"nistp256": 65,
	"nistp384": 97,
	"nistp521": 133,
}

// Supported reports whether t is an accepted key type.
func Supported(t string) bool {
	switch t {
	case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		return true
	}
	return false
}

// Parse validates one public key line as printed by ssh-keygen. Options in
// front of the key are rejected: aveska writes its own.
func Parse(line string) (Key, error) {
	if len(line) > maxLine {
		return Key{}, ErrFormat
	}
	for _, r := range line {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return Key{}, ErrControl
		}
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return Key{}, ErrFormat
	}
	if !Supported(f[0]) {
		return Key{}, ErrType
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(f[1])
	if err != nil {
		return Key{}, ErrBlob
	}
	if err := checkBlob(f[0], blob); err != nil {
		return Key{}, err
	}
	return Key{Type: f[0], Blob: blob, Comment: cleanComment(strings.Join(f[2:], " "))}, nil
}

// Fingerprint is the SHA256 fingerprint as printed by ssh-keygen -l.
func (k Key) Fingerprint() string { return Fingerprint(k.Blob) }

// Fingerprint returns the SHA256 fingerprint of a key blob.
func Fingerprint(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// Options is the option list that limits a key to the query command.
func Options(command string) string { return `restrict,command="` + command + `"` }

// AuthorizedLine renders the restricted authorized_keys line for k.
func (k Key) AuthorizedLine(command string) string {
	s := Options(command) + " " + k.Type + " " + base64.StdEncoding.EncodeToString(k.Blob)
	if k.Comment != "" {
		s += " " + k.Comment
	}
	return s
}

// cleanComment keeps a short, printable comment that cannot carry options or
// shell syntax into the file.
func cleanComment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '@', r == '.', r == '_', r == '-', r == '+':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= maxComment {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// checkBlob decodes the SSH wire format of a public key.
func checkBlob(typ string, blob []byte) error {
	r := &wire{}
	*r = blob
	name, ok := r.next()
	if !ok || string(name) != typ {
		return ErrBlob
	}
	switch typ {
	case "ssh-ed25519":
		pub, ok := r.next()
		if !ok || len(pub) != 32 {
			return ErrBlob
		}
	case "ssh-rsa":
		e, ok := r.next()
		n, ok2 := r.next()
		if !ok || !ok2 || len(e) == 0 || len(n) == 0 || e[0]&0x80 != 0 || n[0]&0x80 != 0 {
			return ErrBlob
		}
		if new(big.Int).SetBytes(n).BitLen() < MinRSABits {
			return ErrRSATooSmall
		}
	default:
		curve, ok := r.next()
		point, ok2 := r.next()
		if !ok || !ok2 || "ecdsa-sha2-"+string(curve) != typ {
			return ErrBlob
		}
		if len(point) != ecdsaPointLen[string(curve)] || point[0] != 4 {
			return ErrBlob
		}
	}
	if len(*r) != 0 {
		return ErrBlob
	}
	return nil
}

type wire []byte

func (w *wire) next() ([]byte, bool) {
	if len(*w) < 4 {
		return nil, false
	}
	n := binary.BigEndian.Uint32(*w)
	if uint64(n) > uint64(len(*w)-4) {
		return nil, false
	}
	v := (*w)[4 : 4+n]
	*w = (*w)[4+n:]
	return v, true
}

// Entry is one line of an authorized_keys file.
type Entry struct {
	Line    string
	Options string
	// Key is nil when the line is blank, a comment, or not understood.
	Key *Key
}

// Restricted reports whether the entry carries exactly aveska's options.
func (e Entry) Restricted(command string) bool { return e.Key != nil && e.Options == Options(command) }

// ParseFile splits an authorized_keys file into entries, one per line.
// Lines aveska cannot read are kept as they are.
func ParseFile(data []byte) []Entry {
	if len(data) == 0 {
		return nil
	}
	var out []Entry
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		out = append(out, parseEntry(line))
	}
	return out
}

func parseEntry(line string) Entry {
	e := Entry{Line: line}
	t := strings.TrimSpace(line)
	if t == "" || t[0] == '#' {
		return e
	}
	opts, rest := t, ""
	if f := strings.Fields(t); len(f) > 0 && !Supported(f[0]) {
		opts, rest = splitOptions(t)
	} else {
		opts, rest = "", t
	}
	k, err := parseLoose(rest)
	if err != nil {
		return e
	}
	e.Options, e.Key = opts, &k
	return e
}

// parseLoose reads a key written by someone else: comments are kept as is and
// RSA size is not enforced, so such keys can still be listed and removed.
func parseLoose(s string) (Key, error) {
	f := strings.Fields(s)
	if len(f) < 2 || !Supported(f[0]) {
		return Key{}, ErrFormat
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return Key{}, ErrBlob
	}
	if err := checkBlob(f[0], blob); err != nil && !errors.Is(err, ErrRSATooSmall) {
		return Key{}, err
	}
	return Key{Type: f[0], Blob: blob, Comment: strings.Join(f[2:], " ")}, nil
}

// splitOptions separates the leading option list, honouring double quotes.
func splitOptions(s string) (opts, rest string) {
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && inQuote && i+1 < len(s):
			i++
		case c == '"':
			inQuote = !inQuote
		case (c == ' ' || c == '\t') && !inQuote:
			return s[:i], strings.TrimSpace(s[i:])
		}
	}
	return s, ""
}

// Render joins entries back into file content.
func Render(entries []Entry) []byte {
	var b bytes.Buffer
	for _, e := range entries {
		b.WriteString(e.Line)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// Add appends k unless a line with the same key exists. It reports whether
// the file changed. An existing line for the key is left alone, even when its
// options differ; doctor reports that case.
func Add(entries []Entry, k Key, command string) ([]Entry, bool) {
	if Find(entries, k.Fingerprint()) >= 0 {
		return entries, false
	}
	line := k.AuthorizedLine(command)
	return append(entries, Entry{Line: line, Options: Options(command), Key: &k}), true
}

// Remove drops every line whose key has the fingerprint fp.
func Remove(entries []Entry, fp string) ([]Entry, bool) {
	out := entries[:0:0]
	for _, e := range entries {
		if e.Key != nil && e.Key.Fingerprint() == fp {
			continue
		}
		out = append(out, e)
	}
	return out, len(out) != len(entries)
}

// Find returns the index of the first entry with fingerprint fp, or -1.
func Find(entries []Entry, fp string) int {
	for i, e := range entries {
		if e.Key != nil && e.Key.Fingerprint() == fp {
			return i
		}
	}
	return -1
}
