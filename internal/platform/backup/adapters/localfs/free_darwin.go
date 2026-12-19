package localfs

import (
	"errors"
	"math"
	"syscall"
)

// freeBytes returns the bytes available to an unprivileged process on the
// filesystem that holds path: Bavail times the block size, clamped to
// math.MaxInt64 (ADR 0025 decision 7). Bsize is uint32 on darwin.
func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bsize == 0 {
		return 0, errors.New("statfs reports block size 0")
	}
	bsize := uint64(st.Bsize)
	if st.Bavail > math.MaxInt64/bsize {
		return math.MaxInt64, nil
	}
	return int64(st.Bavail * bsize), nil //nolint:gosec // G115: bounded by the check above
}
