package logtail

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, tl *Tailer) []string {
	t.Helper()
	var got []string
	if _, err := tl.Read(func(b []byte) { got = append(got, string(b)) }); err != nil {
		t.Fatal(err)
	}
	return got
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestFirstReadSkipsExistingContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "old 1\nold 2\n")
	tl := New(p, nil)
	defer tl.Close()
	expect(t, readAll(t, tl))
	appendFile(t, p, "new 1\n")
	expect(t, readAll(t, tl), "new 1")
}

func TestPartialLineWaits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, "a\nhalf")
	expect(t, readAll(t, tl), "a")
	appendFile(t, p, " done\r\n")
	expect(t, readAll(t, tl), "half done")
}

func TestRotationFinishesOldFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "access.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, "before\nlast-without-newline")
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	appendFile(t, p, "after\n")
	expect(t, readAll(t, tl), "before", "last-without-newline", "after")
	appendFile(t, p, "more\n")
	expect(t, readAll(t, tl), "more")
}

func TestTruncateStartsOver(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, "one\ntwo\n")
	readAll(t, tl)
	if err := os.Truncate(p, 0); err != nil { // copytruncate
		t.Fatal(err)
	}
	appendFile(t, p, "x\n")
	expect(t, readAll(t, tl), "x")
}

func TestResumeFromStoredPosition(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	readAll(t, tl)
	appendFile(t, p, "seen\n")
	readAll(t, tl)
	pos := tl.Position()
	tl.Close()

	appendFile(t, p, "while down\n")
	tl = New(p, &pos)
	defer tl.Close()
	expect(t, readAll(t, tl), "while down")
}

func TestStoredPositionOfRotatedFileStartsAtBeginning(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "x\n")
	tl := New(p, nil)
	readAll(t, tl)
	pos := tl.Position()
	tl.Close()
	os.Remove(p)
	appendFile(t, p, "fresh\n")
	tl = New(p, &pos)
	defer tl.Close()
	expect(t, readAll(t, tl), "fresh")
}

func TestBudgetSpreadsOverReads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	tl.MaxBytes = 10
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, "aaaa\nbbbb\ncccc\n")
	expect(t, readAll(t, tl), "aaaa", "bbbb")
	expect(t, readAll(t, tl), "cccc")
}

func TestLineLongerThanBudgetIsDropped(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	tl.MaxBytes = 8
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, strings.Repeat("z", 20)+"\nok\n")
	for i := 0; i < 5; i++ {
		for _, l := range readAll(t, tl) {
			if l == "ok" {
				return
			}
		}
	}
	t.Fatal("reader stalled on a long line")
}

func TestResolverSwitchesToNewestFile(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "laravel-2026-12-24.log")
	appendFile(t, cur, "")
	tl := NewResolver(func() (string, error) { return cur, nil }, nil)
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, cur, "late\n")
	cur = filepath.Join(dir, "laravel-2026-12-25.log")
	appendFile(t, cur, "next day\n")
	expect(t, readAll(t, tl), "late", "next day")
}

func TestMissingFile(t *testing.T) {
	tl := New(filepath.Join(t.TempDir(), "none.log"), nil)
	if _, err := tl.Read(func([]byte) {}); !os.IsNotExist(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestFileCreatedLaterIsReadFromStart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "laravel.log")
	tl := New(p, nil)
	defer tl.Close()
	if _, err := tl.Read(func([]byte) {}); !os.IsNotExist(err) {
		t.Fatalf("err = %v", err)
	}
	if !tl.Started() {
		t.Fatal("a missing file should start the position")
	}
	appendFile(t, p, "first error\n")
	expect(t, readAll(t, tl), "first error")
}

func TestRotatedAwayFinishesOldFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	defer tl.Close()
	readAll(t, tl)
	appendFile(t, p, "last\n")
	os.Rename(p, p+".1")
	var got []string
	tl.Read(func(b []byte) { got = append(got, string(b)) })
	expect(t, got, "last")
	appendFile(t, p, "new\n")
	expect(t, readAll(t, tl), "new")
}

func TestUnreadableFileDoesNotStart(t *testing.T) {
	tl := NewResolver(func() (string, error) { return "", os.ErrPermission }, nil)
	tl.Read(func([]byte) {})
	if tl.Started() {
		t.Error("permission error started the position")
	}
}

func TestReusedInodeIsDetectedByHead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	readAll(t, tl)
	appendFile(t, p, "first file line\n")
	readAll(t, tl)
	pos := tl.Position()
	tl.Close()
	// The same inode number with other content, as ext4 does after a
	// delete and create.
	pos.HeadSum ^= 1
	tl = New(p, &pos)
	defer tl.Close()
	appendFile(t, p, "more\n")
	expect(t, readAll(t, tl), "first file line", "more")
}

func TestHeadKeepsResumeWorking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, p, "")
	tl := New(p, nil)
	readAll(t, tl)
	appendFile(t, p, strings.Repeat("a", 300)+"\n")
	readAll(t, tl)
	pos := tl.Position()
	if pos.HeadLen != headMax {
		t.Fatalf("head %d", pos.HeadLen)
	}
	tl.Close()
	appendFile(t, p, "next\n")
	tl = New(p, &pos)
	defer tl.Close()
	expect(t, readAll(t, tl), "next")
}

func TestSymlinkIsRefused(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	appendFile(t, secret, "root:x:0:0\n")
	link := filepath.Join(dir, "app.log")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	tl := New(link, &Position{})
	var got []string
	_, err := tl.Read(func(b []byte) { got = append(got, string(b)) })
	if !errors.Is(err, ErrSymlink) || len(got) != 0 {
		t.Fatalf("err = %v, lines = %q; want ErrSymlink and nothing read", err, got)
	}
}
