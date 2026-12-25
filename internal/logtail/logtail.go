// Package logtail follows a growing log file the way `tail -F` does, but in
// bounded steps: every Read hands over at most MaxBytes of whole lines and
// remembers the inode and offset, so the caller can store the position and
// carry on after a restart.
//
// Rotation (the path now names another inode) finishes the old file first,
// then starts the new one from its beginning. A file that shrank was
// truncated and is read again from the start. A line without its newline yet
// is left for the next Read, except at the end of a rotated file.
package logtail

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"syscall"
)

// ErrSymlink is returned for a log path that is a symbolic link. Log folders
// are often writable by the web server user, who could otherwise point the
// collector at any file its log groups can read.
var ErrSymlink = errors.New("file log berupa symlink; arahkan ke file aslinya")

// DefaultMaxBytes bounds one Read, so a burst of log lines costs a few
// milliseconds per sample instead of a CPU spike.
const DefaultMaxBytes = 4 << 20

// Position is where reading stopped. Inode 0 means nothing was read yet.
// HeadLen and HeadSum fingerprint the first bytes of the file, because a
// deleted file's inode number is often given to the next file created.
type Position struct {
	Inode   uint64
	Offset  int64
	HeadLen int64
	HeadSum uint32
}

// headMax is how many leading bytes identify a file.
const headMax = 256

// Tailer follows one log file. It is not safe for concurrent use.
type Tailer struct {
	// Resolve returns the file to follow now. A fixed path returns itself;
	// Laravel daily logs return the newest file.
	Resolve  func() (string, error)
	MaxBytes int64

	pos   Position
	known bool // pos came from a previous run or Read
	f     *os.File
	buf   []byte
}

// New returns a tailer for path. A nil start means the file was never read:
// the first Read skips to its end, so an existing log is not reported as new.
func New(path string, start *Position) *Tailer {
	return NewResolver(func() (string, error) { return path, nil }, start)
}

// NewResolver is New with a path that may change, such as the newest of
// several daily files.
func NewResolver(resolve func() (string, error), start *Position) *Tailer {
	t := &Tailer{Resolve: resolve, MaxBytes: DefaultMaxBytes}
	if start != nil {
		t.pos, t.known = *start, true
	}
	return t
}

// Position returns where the last Read stopped.
func (t *Tailer) Position() Position { return t.pos }

// Started reports whether the position is worth storing: a file was opened,
// or the file did not exist yet, so the one that appears later is read from
// its first line.
func (t *Tailer) Started() bool { return t.known }

// Close releases the open file.
func (t *Tailer) Close() error {
	if t.f == nil {
		return nil
	}
	err := t.f.Close()
	t.f = nil
	return err
}

func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// Read calls line for each complete line, without its newline, until the
// file has no more or MaxBytes were read. The slice is only valid during the
// call. It returns whether the end of the file was reached.
func (t *Tailer) Read(line func([]byte)) (bool, error) {
	if t.MaxBytes <= 0 {
		t.MaxBytes = DefaultMaxBytes
	}
	budget := t.MaxBytes
	path, err := t.Resolve()
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Lstat(path); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return false, ErrSymlink
			}
			return t.read(path, inode(fi), budget, line)
		}
	}
	if errors.Is(err, os.ErrNotExist) && t.f == nil && !t.known {
		// Not created yet: whatever appears later is new.
		t.pos, t.known = Position{}, true
	}
	if t.f != nil && errors.Is(err, os.ErrNotExist) {
		// Rotated away without a successor yet: finish the old file.
		_, eof, rerr := t.readFrom(line, budget, true)
		if rerr == nil && eof {
			t.Close()
			t.pos = Position{}
		}
		return false, err
	}
	return false, err
}

func (t *Tailer) read(path string, ino uint64, budget int64, line func([]byte)) (bool, error) {
	if t.f != nil && t.pos.Inode != ino {
		// Rotated: finish the old file, including a last line without
		// newline, before moving on.
		n, eof, err := t.readFrom(line, budget, true)
		budget -= n
		if err != nil || !eof {
			return false, err
		}
		t.Close()
		t.pos = Position{Inode: ino}
		t.known = true
	}
	if t.f == nil {
		// O_NOFOLLOW closes the gap between Lstat and open.
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, syscall.ELOOP) {
			return false, ErrSymlink
		}
		if err != nil {
			return false, err
		}
		ofi, err := f.Stat()
		if err != nil {
			f.Close()
			return false, err
		}
		ino = inode(ofi)
		switch {
		case !t.known:
			t.pos = Position{Inode: ino, Offset: ofi.Size()}
		case t.pos.Inode != ino || !sameHead(f, t.pos):
			t.pos = Position{Inode: ino}
		}
		t.f, t.known = f, true
	}
	if fi, err := t.f.Stat(); err == nil && fi.Size() < t.pos.Offset {
		t.pos = Position{Inode: t.pos.Inode} // truncated
	}
	if budget <= 0 {
		return false, nil
	}
	_, eof, err := t.readFrom(line, budget, false)
	t.updateHead()
	return eof, err
}

// sameHead reports whether f still starts with the bytes pos remembers.
func sameHead(f *os.File, pos Position) bool {
	if pos.HeadLen == 0 {
		return true
	}
	buf := make([]byte, pos.HeadLen)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return false
	}
	return crc32.ChecksumIEEE(buf) == pos.HeadSum
}

// updateHead fingerprints up to headMax leading bytes already read.
func (t *Tailer) updateHead() {
	n := min(t.pos.Offset, headMax)
	if n <= t.pos.HeadLen {
		return
	}
	buf := make([]byte, n)
	if _, err := t.f.ReadAt(buf, 0); err != nil {
		return
	}
	t.pos.HeadLen, t.pos.HeadSum = n, crc32.ChecksumIEEE(buf)
}

// readFrom reads whole lines from the open file at the current offset. With
// final set, a trailing partial line at the end of the file is a line too.
func (t *Tailer) readFrom(line func([]byte), budget int64, final bool) (int64, bool, error) {
	const chunk = 64 << 10
	if cap(t.buf) < chunk {
		t.buf = make([]byte, chunk)
	}
	var total int64
	var carry []byte
	for total < budget {
		want := int64(len(t.buf))
		if rest := budget - total; rest < want {
			want = rest
		}
		n, err := t.f.ReadAt(t.buf[:want], t.pos.Offset+total+int64(len(carry)))
		data := t.buf[:n]
		if len(carry) > 0 {
			data = append(carry, data...)
		}
		eof := errors.Is(err, io.EOF)
		if err != nil && !eof {
			return total, false, err
		}
		last := bytes.LastIndexByte(data, '\n')
		consumed := 0
		if last >= 0 {
			for _, l := range bytes.Split(data[:last], []byte{'\n'}) {
				line(bytes.TrimSuffix(l, []byte{'\r'}))
			}
			consumed = last + 1
		}
		rest := data[consumed:]
		total += int64(consumed)
		if eof {
			if final && len(rest) > 0 {
				line(rest)
				total += int64(len(rest))
			}
			t.pos.Offset += total
			return total, true, nil
		}
		carry = append(carry[:0:0], rest...)
		if int64(len(carry)) >= budget {
			// One line longer than the whole budget: drop it rather than
			// stall on it forever.
			total += int64(len(carry))
			carry = nil
		}
		if n == 0 {
			break
		}
	}
	t.pos.Offset += total
	return total, false, nil
}
