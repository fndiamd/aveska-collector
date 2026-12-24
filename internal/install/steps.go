package install

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// step is one change. needed reports whether the system differs from the
// wanted state; nil means always. apply makes the change. When needed is
// true, changed (if set) is flagged, also in a dry run, so later steps such
// as a restart can depend on it.
type step struct {
	desc    string
	needed  func() (bool, error)
	apply   func() error
	changed *bool
}

// execute runs or, in a dry run, prints the steps in order and stops at the
// first error. It reports how many steps changed (or would change) anything.
func (h *Host) execute(steps []step, dryRun bool) (int, error) {
	n := 0
	for _, s := range steps {
		need := true
		if s.needed != nil {
			var err error
			if need, err = s.needed(); err != nil {
				return n, fmt.Errorf("%s: %w", s.desc, err)
			}
		}
		if !need {
			h.printf("  [sudah]   %s\n", s.desc)
			continue
		}
		n++
		if s.changed != nil {
			*s.changed = true
		}
		if dryRun {
			h.printf("  [rencana] %s\n", s.desc)
			continue
		}
		if err := s.apply(); err != nil {
			h.printf("  [gagal]   %s\n", s.desc)
			return n, fmt.Errorf("%s: %w", s.desc, err)
		}
		h.printf("  [ubah]    %s\n", s.desc)
	}
	return n, nil
}

// owner resolves a user and group name to ids at apply time, because the
// aveska user may be created by an earlier step.
type owner struct{ user, group string }

var rootOwner = owner{"root", "root"}

func (h *Host) ids(o owner) (int, int, error) {
	uid, gid := 0, 0
	if o.user != "root" {
		a, ok, err := h.lookupUser(o.user)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, fmt.Errorf("user %s belum ada", o.user)
		}
		uid = a.UID
	}
	if o.group != "root" {
		g, ok, err := h.lookupGroup(o.group)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, fmt.Errorf("grup %s belum ada", o.group)
		}
		gid = g.GID
	}
	return uid, gid, nil
}

// attrsDiffer reports whether path is missing or has another mode or owner.
// An owner that cannot be resolved yet (user not created) counts as different.
func (h *Host) attrsDiffer(path string, mode fs.FileMode, o owner, dir bool) (bool, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if st.IsDir() != dir || st.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s ada tetapi jenisnya salah, periksa manual", path)
	}
	if st.Mode().Perm() != mode {
		return true, nil
	}
	uid, gid, err := h.ids(o)
	if err != nil {
		return true, nil
	}
	cu, cg, err := h.Owner(path)
	if err != nil {
		return false, err
	}
	return cu != uid || cg != gid, nil
}

// dirStep ensures a directory exists with mode and owner.
func (h *Host) dirStep(path string, mode fs.FileMode, o owner) step {
	p := h.P(path)
	return step{
		desc: fmt.Sprintf("folder %s %s:%s %o", path, o.user, o.group, mode),
		needed: func() (bool, error) {
			return h.attrsDiffer(p, mode, o, true)
		},
		apply: func() error {
			if err := os.MkdirAll(p, mode); err != nil {
				return err
			}
			return h.setAttrs(p, mode, o)
		},
	}
}

func (h *Host) setAttrs(p string, mode fs.FileMode, o owner) error {
	uid, gid, err := h.ids(o)
	if err != nil {
		return err
	}
	if err := h.Chown(p, uid, gid); err != nil {
		return err
	}
	return os.Chmod(p, mode)
}

// fileStep ensures a file has the content returned by want, mode, and owner.
// want receives the current content (nil when missing) so it can merge.
func (h *Host) fileStep(desc, path string, mode fs.FileMode, o owner, want func(cur []byte) ([]byte, error), changed *bool) step {
	p := h.P(path)
	var content []byte
	return step{
		desc:    desc,
		changed: changed,
		needed: func() (bool, error) {
			cur, err := os.ReadFile(p)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
			if content, err = want(cur); err != nil {
				return false, err
			}
			if cur == nil || !bytes.Equal(cur, content) {
				return true, nil
			}
			return h.attrsDiffer(p, mode, o, false)
		},
		apply: func() error {
			return h.writeAtomic(p, content, mode, o)
		},
	}
}

// writeAtomic writes through a temporary file in the same folder and renames
// it, so readers such as sshd never see a half-written file.
func (h *Host) writeAtomic(p string, data []byte, mode fs.FileMode, o owner) error {
	uid, gid, err := h.ids(o)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := h.Chown(tmp, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// removeStep deletes a file or, with all, a whole folder.
func (h *Host) removeStep(path string, all bool) step {
	p := h.P(path)
	desc := "hapus " + path
	return step{
		desc:   desc,
		needed: func() (bool, error) { return exists(p), nil },
		apply: func() error {
			if all {
				return os.RemoveAll(p)
			}
			return os.Remove(p)
		},
	}
}
