// Package blobfs is the upload folder of ADR 0008 §1: files named by the
// SHA-256 of their bytes under <DATA_DIR>/uploads/<hh>/<hash>, staged in
// uploads/.tmp/ first. It implements knowledge.BlobStore. It does not hold
// the one lock of ADR 0008 §1; the knowledge service does.
package blobfs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// Layout of the upload folder (ADR 0008 §1).
const (
	uploadsDirName = "uploads"
	tmpDirName     = ".tmp"
	// tmpPrefix starts the name of every temporary file Stage creates.
	tmpPrefix = "upload-"
	hashLen   = sha256.Size * 2
)

// Modes of what the store creates (ADR 0005, Layout).
const (
	dirMode fs.FileMode = 0o700
)

// ErrInvalidHash reports a hash that is not 64 lower-case hex characters.
// Open, Remove and Publish return it before touching the file system.
var ErrInvalidHash = errors.New("blobfs: invalid hash")

// errInvalidRef reports a Staged.Ref that Stage cannot have made.
var errInvalidRef = errors.New("blobfs: invalid temporary file reference")

// Store is the upload folder in one data dir. It is safe for concurrent
// use; the caller serialises the changes to final names (Publish and
// Remove) with the one lock of ADR 0008 §1.
type Store struct {
	root string // <DATA_DIR>/uploads
	tmp  string // <DATA_DIR>/uploads/.tmp

	// sync flushes a file or directory to disk. Tests replace it.
	sync func(*os.File) error
	// beforeOpen, when not nil, runs in Open between the Lstat of a final
	// name and its open. It is nil in production; tests set it to swap
	// the final name in that window.
	beforeOpen func(path string)
}

var _ knowledge.BlobStore = (*Store)(nil)

// New prepares the upload folder in dataDir, which must exist: it creates
// uploads/ and uploads/.tmp/ with mode 0700 when missing, and sets them to
// 0700 when present. It refuses either one when it is not a directory, a
// symlink included. It syncs the parent of a directory it created, and
// uploads/ once before it returns.
func New(dataDir string) (*Store, error) {
	return open(dataDir, (*os.File).Sync)
}

// open is New with the function that flushes a file or directory to disk.
func open(dataDir string, sync func(*os.File) error) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("blobfs: data dir is required")
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("blobfs: resolve data dir: %w", err)
	}
	s := &Store{
		root: filepath.Join(dir, uploadsDirName),
		tmp:  filepath.Join(dir, uploadsDirName, tmpDirName),
		sync: sync,
	}
	for _, d := range []string{s.root, s.tmp} {
		created, err := ensureDir(d)
		if err != nil {
			return nil, err
		}
		if err := os.Chmod(d, dirMode); err != nil {
			return nil, fmt.Errorf("blobfs: set %s mode: %w", d, err)
		}
		// uploads/ itself is synced below, after .tmp/ is in it.
		if created && d == s.root {
			if err := s.syncPath(dir); err != nil {
				return nil, fmt.Errorf("blobfs: sync data dir: %w", err)
			}
		}
	}
	if err := s.syncPath(s.root); err != nil {
		return nil, fmt.Errorf("blobfs: sync upload folder: %w", err)
	}
	return s, nil
}

// Stage streams r into a new file in uploads/.tmp/ (mode 0600) while
// hashing and counting it, and syncs the file. It reads at most limit+1
// bytes. When r holds more than limit bytes it returns an error matching
// knowledge.ErrTooLarge. On any error no temporary file is kept.
func (s *Store) Stage(r io.Reader, limit int64) (st knowledge.Staged, err error) {
	if limit < 0 {
		return knowledge.Staged{}, fmt.Errorf("blobfs: negative limit %d", limit)
	}
	f, err := os.CreateTemp(s.tmp, tmpPrefix+"*")
	if err != nil {
		return knowledge.Staged{}, fmt.Errorf("blobfs: create temporary file: %w", err)
	}
	path := f.Name()
	closed := false
	defer func() {
		if err == nil {
			return
		}
		if !closed {
			err = errors.Join(err, f.Close())
		}
		err = errors.Join(err, removeIfExists(path))
	}()

	readMax := limit
	if readMax < math.MaxInt64 {
		readMax++
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, readMax))
	if err != nil {
		return knowledge.Staged{}, fmt.Errorf("blobfs: stage upload: %w", err)
	}
	if n > limit {
		return knowledge.Staged{}, fmt.Errorf("blobfs: stage upload over %d bytes: %w", limit, knowledge.ErrTooLarge)
	}
	if err := s.sync(f); err != nil {
		return knowledge.Staged{}, fmt.Errorf("blobfs: sync temporary file: %w", err)
	}
	closed = true
	if err := f.Close(); err != nil {
		return knowledge.Staged{}, fmt.Errorf("blobfs: close temporary file: %w", err)
	}
	return knowledge.Staged{
		Hash: hex.EncodeToString(h.Sum(nil)),
		Size: n,
		Ref:  filepath.Base(path),
	}, nil
}

// Publish hard-links the temporary file of st to the final name of
// st.Hash, then syncs uploads/ when it created <hh>, and always syncs
// <hh> after the link. When the final name is already there it keeps that
// file and created is false: Publish never writes over a final name. That
// file must be a regular file of st.Size bytes, or Publish returns an
// error. It removes the temporary file in every case but one: an invalid
// st.Hash or st.Ref is refused, without touching the file system, and the
// caller's Discard has nothing it may remove. created reports whether
// this call made the final name, also when err is not nil.
func (s *Store) Publish(st knowledge.Staged) (created bool, err error) {
	if !validHash(st.Hash) {
		return false, ErrInvalidHash
	}
	if !validRef(st.Ref) {
		return false, errInvalidRef
	}
	tmp := filepath.Join(s.tmp, st.Ref)
	defer func() { err = errors.Join(err, removeIfExists(tmp)) }()

	fi, err := os.Lstat(tmp)
	if err != nil {
		return false, fmt.Errorf("blobfs: stat temporary file: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != st.Size {
		return false, fmt.Errorf("blobfs: temporary file %s does not match its upload", st.Ref)
	}

	hashDir := filepath.Join(s.root, st.Hash[:2])
	newDir, err := ensureDir(hashDir)
	if err != nil {
		return false, err
	}
	if newDir {
		if err := s.syncPath(s.root); err != nil {
			return false, fmt.Errorf("blobfs: sync upload folder: %w", err)
		}
	}

	final := filepath.Join(hashDir, st.Hash)
	err = os.Link(tmp, final)
	switch {
	case errors.Is(err, fs.ErrExist):
		return false, checkExisting(final, st.Size)
	case err != nil:
		return false, fmt.Errorf("blobfs: publish upload: %w", err)
	}
	if err := s.syncPath(hashDir); err != nil {
		return true, fmt.Errorf("blobfs: sync %s: %w", hashDir, err)
	}
	return true, nil
}

// Discard removes the temporary file of st if it is still there. It does
// nothing for a Ref that Stage cannot have made, and ignores errors: the
// start sweep removes what is left in uploads/.tmp/.
func (s *Store) Discard(st knowledge.Staged) {
	if !validRef(st.Ref) {
		return
	}
	_ = removeIfExists(filepath.Join(s.tmp, st.Ref))
}

// Remove removes the final name of hash. A missing file is not an error.
// The caller checks first that no live document uses hash (ADR 0008 §1).
func (s *Store) Remove(hash string) error {
	if !validHash(hash) {
		return ErrInvalidHash
	}
	if err := removeIfExists(s.final(hash)); err != nil {
		return fmt.Errorf("blobfs: remove upload: %w", err)
	}
	return nil
}

// Open opens the file under the final name of hash for reading. A missing
// file gives an error matching fs.ErrNotExist. It refuses anything but a
// regular file, a symlink included.
//
// The Lstat gives a clear error for what is already there. The open itself
// does not follow a symlink at the final name (O_NOFOLLOW: one swapped in
// after the Lstat fails with ELOOP) and does not wait for a writer
// (O_NONBLOCK: a FIFO swapped in opens at once), and the Stat on the
// handle refuses anything but a regular file. O_NONBLOCK does not change
// reads of a regular file. A swapped <hh> directory is still followed;
// that needs write access to uploads/ as the server's user (ADR 0008 §1).
func (s *Store) Open(hash string) (io.ReadCloser, error) {
	if !validHash(hash) {
		return nil, ErrInvalidHash
	}
	path := s.final(hash)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("blobfs: stat upload: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("blobfs: upload %s is not a regular file", hash)
	}
	if s.beforeOpen != nil {
		s.beforeOpen(path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: path is the upload folder plus a validated hash
	if err != nil {
		return nil, fmt.Errorf("blobfs: open upload: %w", err)
	}
	fi, err = f.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("blobfs: stat upload: %w", err), f.Close())
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.Join(fmt.Errorf("blobfs: upload %s is not a regular file", hash), f.Close())
	}
	return f, nil
}

// Sweep empties uploads/.tmp/ and removes every regular file under a final
// name whose hash live reports false (ADR 0008 §1, start sweep). It never
// follows a symlink, and it leaves alone any name that is not a final
// name. It goes on after an error and returns them all.
//
// Sweep runs only at start, before any Stage or Publish: it deletes the
// temporary files of uploads in flight, and it trusts live as a snapshot
// that no upload changes while it runs.
func (s *Store) Sweep(live func(hash string) bool) error {
	var errs []error

	tmpEntries, err := os.ReadDir(s.tmp)
	if err != nil {
		return fmt.Errorf("blobfs: read temporary dir: %w", err)
	}
	for _, e := range tmpEntries {
		if err := os.RemoveAll(filepath.Join(s.tmp, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("blobfs: sweep temporary file: %w", err))
		}
	}

	dirs, err := os.ReadDir(s.root)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("blobfs: read upload folder: %w", err))...)
	}
	for _, d := range dirs {
		prefix := d.Name()
		if !d.IsDir() || !validPrefix(prefix) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(s.root, prefix))
		if err != nil {
			errs = append(errs, fmt.Errorf("blobfs: read %s: %w", prefix, err))
			continue
		}
		for _, f := range files {
			hash := f.Name()
			if !f.Type().IsRegular() || !validHash(hash) || hash[:2] != prefix || live(hash) {
				continue
			}
			if err := removeIfExists(s.final(hash)); err != nil {
				errs = append(errs, fmt.Errorf("blobfs: sweep upload: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// final returns the final name of a valid hash.
func (s *Store) final(hash string) string {
	return filepath.Join(s.root, hash[:2], hash)
}

// syncPath flushes the file or directory at path to disk.
func (s *Store) syncPath(path string) (err error) {
	f, err := os.Open(path) //nolint:gosec // G304: path is the upload folder plus a validated name
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return s.sync(f)
}

// ensureDir creates path with mode 0700 when missing, and reports whether
// it did. It refuses anything at path that is not a directory, a symlink
// included.
func ensureDir(path string) (created bool, err error) {
	err = os.Mkdir(path, dirMode)
	switch {
	case err == nil:
		return true, nil
	case !errors.Is(err, fs.ErrExist):
		return false, fmt.Errorf("blobfs: create %s: %w", path, err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false, fmt.Errorf("blobfs: stat %s: %w", path, err)
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("blobfs: %s is not a directory", path)
	}
	return false, nil
}

// checkExisting accepts the file already under a final name only when it
// is a regular file of size bytes; it never changes it.
func checkExisting(final string, size int64) error {
	fi, err := os.Lstat(final)
	if err != nil {
		return fmt.Errorf("blobfs: stat existing upload: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != size {
		return fmt.Errorf("blobfs: existing upload %s is not a regular file of %d bytes", filepath.Base(final), size)
	}
	return nil
}

// removeIfExists removes path; a missing path is not an error.
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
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

// validRef reports whether ref can name a temporary file made by Stage: a
// plain name in uploads/.tmp/ with the Stage prefix.
func validRef(ref string) bool {
	return strings.HasPrefix(ref, tmpPrefix) && filepath.Base(ref) == ref && !strings.ContainsAny(ref, `/\`)
}
