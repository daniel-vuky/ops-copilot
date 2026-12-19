package localfs

import (
	"fmt"
	"math"
	"syscall"
)

// freeBytes returns the bytes available to an unprivileged process on the
// filesystem that holds path: Bavail times the fragment size, or the block
// size when the fragment size is not set, clamped to math.MaxInt64 (ADR
// 0025 decision 7). Bsize and Frsize are int64 on linux/amd64 and
// linux/arm64.
func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	bsize := st.Frsize
	if bsize <= 0 {
		bsize = st.Bsize
	}
	if bsize <= 0 {
		return 0, fmt.Errorf("statfs reports block size %d", bsize)
	}
	limit := uint64(math.MaxInt64 / bsize) //nolint:gosec // G115: bsize > 0 is checked above, so the quotient is positive
	if st.Bavail > limit {
		return math.MaxInt64, nil
	}
	return int64(st.Bavail) * bsize, nil //nolint:gosec // G115: bounded by the check above
}
