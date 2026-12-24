// Package disk reads filesystem usage the way df does.
package disk

import (
	"context"
	"errors"
	"syscall"
)

// Usage is filesystem usage in bytes and percent.
type Usage struct {
	Total, Used uint64
	// Percent matches df's Use%: used / (used + available to unprivileged
	// users), so reserved root blocks do not hide a full disk.
	Percent float64
	// InodePercent is nil when the filesystem has no fixed inode count (btrfs).
	InodePercent *float64
}

// FromStatfs converts statfs output to Usage.
func FromStatfs(st syscall.Statfs_t) (Usage, error) {
	size := uint64(st.Frsize)
	if size == 0 {
		size = uint64(st.Bsize)
	}
	if size == 0 || st.Blocks == 0 || st.Bfree > st.Blocks {
		return Usage{}, errors.New("invalid statfs result")
	}
	used := (st.Blocks - st.Bfree) * size
	avail := st.Bavail * size
	u := Usage{Total: st.Blocks * size, Used: used}
	if used+avail > 0 {
		u.Percent = 100 * float64(used) / float64(used+avail)
	}
	if st.Files > 0 && st.Ffree <= st.Files {
		p := 100 * float64(st.Files-st.Ffree) / float64(st.Files)
		u.InodePercent = &p
	}
	return u, nil
}

// Read runs statfs on path. statfs can hang on a dead network mount, so the
// call runs in its own goroutine and Read gives up when ctx ends.
func Read(ctx context.Context, path string) (Usage, error) {
	type result struct {
		u   Usage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var st syscall.Statfs_t
		if err := syscall.Statfs(path, &st); err != nil {
			ch <- result{err: err}
			return
		}
		u, err := FromStatfs(st)
		ch <- result{u, err}
	}()
	select {
	case r := <-ch:
		return r.u, r.err
	case <-ctx.Done():
		return Usage{}, ctx.Err()
	}
}
