package localfs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
)

// hashLen is the length of an upload's name: the lower-case hex SHA-256 of
// its bytes (ADR 0008 §1).
const hashLen = sha256.Size * 2

// LinkUploads hard-links into backups/<name>.tmp/uploads/ every regular
// file uploads/<hh>/<hash> not linked yet and returns how many it linked
// in this call (ADR 0025 decision 5). <hash> is 64 lower-case hex
// characters and <hh> its first two; every other entry of uploads/
// (.tmp/ included) is skipped, but an entry named like an <hh> that is not
// a real directory fails. A destination that exists (linked by the first
// pass) is skipped; a not-exist error is skipped only when Lstat shows the
// source is gone (deleted while the copy runs); every other link error
// fails, the cross-device one of a backups/ on another filesystem
// included. It checks ctx before each <hh> directory.
func (f *Files) LinkUploads(ctx context.Context, name string) (int, error) {
	final, err := f.backupPath(name)
	if err != nil {
		return 0, err
	}
	dstRoot := filepath.Join(final+backup.TmpSuffix, uploadsDirName)
	if err := requireDir(dstRoot); err != nil {
		return 0, err
	}
	srcRoot := filepath.Join(f.dataDir, uploadsDirName)
	if err := requireDir(srcRoot); err != nil {
		return 0, err
	}
	des, err := os.ReadDir(srcRoot)
	if err != nil {
		return 0, fmt.Errorf("localfs: read %s: %w", srcRoot, err)
	}

	linked := 0
	for _, de := range des {
		hh := de.Name()
		if !validPrefix(hh) {
			continue
		}
		if !de.Type().IsDir() {
			return linked, fmt.Errorf("localfs: %s is not a directory", filepath.Join(srcRoot, hh))
		}
		if err := ctx.Err(); err != nil {
			return linked, fmt.Errorf("localfs: link uploads: %w", err)
		}
		n, err := f.linkPrefix(filepath.Join(srcRoot, hh), filepath.Join(dstRoot, hh), hh)
		linked += n
		if err != nil {
			return linked, err
		}
	}
	return linked, nil
}

// linkPrefix links the uploads of one <hh> directory src into dst, which
// it creates (0700, an existing one is fine) only when it has a file to
// link, and returns how many it linked.
func (f *Files) linkPrefix(src, dst, hh string) (int, error) {
	des, err := os.ReadDir(src)
	if err != nil {
		return 0, fmt.Errorf("localfs: read %s: %w", src, err)
	}
	linked := 0
	made := false
	for _, de := range des {
		hash := de.Name()
		if !de.Type().IsRegular() || !validHash(hash) || hash[:2] != hh {
			continue
		}
		if !made {
			if err := ensureDir(dst); err != nil {
				return linked, err
			}
			made = true
		}
		from := filepath.Join(src, hash)
		to := filepath.Join(dst, hash)
		err := f.link(from, to)
		switch {
		case err == nil:
			linked++
		case errors.Is(err, fs.ErrExist):
			// Linked by the first pass.
		case errors.Is(err, fs.ErrNotExist):
			gone, lerr := vanished(from)
			if lerr != nil {
				return linked, errors.Join(linkError(from, to, err), lerr)
			}
			if !gone {
				return linked, linkError(from, to, err)
			}
			// Deleted between listing and linking.
		default:
			return linked, linkError(from, to, err)
		}
	}
	return linked, nil
}

// linkError wraps a failed link of from to to. The error keeps the reason
// as a word the secret filter leaves readable (the hash in a path may be
// redacted), and errors.Is still matches the cause.
func linkError(from, to string, err error) error {
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("localfs: link %s to %s: backups and uploads are on different filesystems: %w", from, to, err)
	}
	return fmt.Errorf("localfs: link %s to %s: %w", from, to, err)
}

// vanished reports whether nothing is at path any more, without following
// a symlink.
func vanished(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	}
	return false, fmt.Errorf("localfs: stat %s: %w", path, err)
}

// ensureDir creates path with mode 0700 when missing. It refuses anything
// at path that is not a real directory, a symlink included.
func ensureDir(path string) error {
	err := os.Mkdir(path, dirMode)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("localfs: create %s: %w", path, err)
	}
	return requireDir(path)
}

// validHash reports whether h matches ^[0-9a-f]{64}$.
func validHash(h string) bool {
	return len(h) == hashLen && isLowerHex(h)
}

// validPrefix reports whether p is a two-character <hh> directory name.
func validPrefix(p string) bool {
	return len(p) == 2 && isLowerHex(p)
}

// isLowerHex reports whether every byte of s is 0-9 or a-f.
func isLowerHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
