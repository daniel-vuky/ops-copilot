package blobfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// newStore returns a Store on a fresh data dir, and that dir.
func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s, dir
}

// hashHex returns the lower-case hex SHA-256 of b.
func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// permOf returns the permission bits of path, without following a symlink.
func permOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return fi.Mode().Perm()
}

// tmpEntries returns the names in uploads/.tmp.
func tmpEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, uploadsDirName, tmpDirName))
	if err != nil {
		t.Fatalf("read tmp dir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// finalPath returns the final name of hash under dir.
func finalPath(dir, hash string) string {
	return filepath.Join(dir, uploadsDirName, hash[:2], hash)
}

// stage stages b with a generous limit.
func stage(t *testing.T, s *Store, b []byte) knowledge.Staged {
	t.Helper()
	st, err := s.Stage(bytes.NewReader(b), int64(len(b))+10)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	return st
}

// publish stages and publishes b and returns the Staged and created.
func publish(t *testing.T, s *Store, b []byte) (knowledge.Staged, bool) {
	t.Helper()
	st := stage(t, s, b)
	created, err := s.Publish(st)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	return st, created
}

func TestStoreImplementsBlobStore(t *testing.T) {
	t.Parallel()
	var _ knowledge.BlobStore = (*Store)(nil)
}

func TestNewCreatesDirs0700(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir); err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, p := range []string{
		filepath.Join(dir, uploadsDirName),
		filepath.Join(dir, uploadsDirName, tmpDirName),
	} {
		if got := permOf(t, p); got != 0o700 {
			t.Errorf("%s mode = %#o, want 0700", p, got)
		}
	}
}

func TestNewTightensExistingDirs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp := filepath.Join(dir, uploadsDirName, tmpDirName)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Dir(tmp), tmp} {
		if err := os.Chmod(p, 0o755); err != nil { //nolint:gosec // G302: the test loosens the mode on purpose
			t.Fatal(err)
		}
	}
	if _, err := New(dir); err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, p := range []string{filepath.Dir(tmp), tmp} {
		if got := permOf(t, p); got != 0o700 {
			t.Errorf("%s mode = %#o, want 0700", p, got)
		}
	}
}

func TestNewRefusesNonDirectory(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, uploads string){
		"file": func(t *testing.T, uploads string) {
			if err := os.WriteFile(uploads, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, uploads string) {
			if err := os.Symlink(t.TempDir(), uploads); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			setup(t, filepath.Join(dir, uploadsDirName))
			if _, err := New(dir); err == nil {
				t.Fatal("New succeeded, want an error")
			}
		})
	}
}

func TestNewRequiresDataDir(t *testing.T) {
	t.Parallel()
	if _, err := New(""); err == nil {
		t.Fatal("New(\"\") succeeded, want an error")
	}
}

func TestStageHashesAndMeasures(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("hello, upload folder\n")

	st, err := s.Stage(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if st.Hash != hashHex(data) {
		t.Errorf("Hash = %s, want %s", st.Hash, hashHex(data))
	}
	if st.Size != int64(len(data)) {
		t.Errorf("Size = %d, want %d", st.Size, len(data))
	}
	if st.Ref == "" || strings.ContainsAny(st.Ref, `/\`) {
		t.Errorf("Ref = %q, want a plain file name", st.Ref)
	}
	tmp := filepath.Join(dir, uploadsDirName, tmpDirName, st.Ref)
	got, err := os.ReadFile(tmp) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatalf("read temp file: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("temp file = %q, want %q", got, data)
	}
	if got := permOf(t, tmp); got != 0o600 {
		t.Errorf("temp file mode = %#o, want 0600", got)
	}
}

func TestStageEmpty(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	st, err := s.Stage(bytes.NewReader(nil), 0)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if st.Size != 0 || st.Hash != hashHex(nil) {
		t.Errorf("Staged = %+v, want size 0 and the empty hash", st)
	}
}

func TestStageTooLargeKeepsNoFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	const limit = 100
	data := bytes.Repeat([]byte{'x'}, limit+1)
	r := &countingReader{r: io.MultiReader(bytes.NewReader(data), infiniteReader{})}

	_, err := s.Stage(r, limit)
	if !errors.Is(err, knowledge.ErrTooLarge) {
		t.Fatalf("Stage err = %v, want ErrTooLarge", err)
	}
	if r.n != limit+1 {
		t.Errorf("Stage read %d bytes, want limit+1 = %d", r.n, limit+1)
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want nothing", names)
	}
}

func TestStageAtLimit(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	const limit = 100
	data := bytes.Repeat([]byte{'y'}, limit)
	st, err := s.Stage(bytes.NewReader(data), limit)
	if err != nil {
		t.Fatalf("Stage at the limit: %v", err)
	}
	if st.Size != limit {
		t.Errorf("Size = %d, want %d", st.Size, limit)
	}
}

func TestStageRefusesNegativeLimit(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	if _, err := s.Stage(bytes.NewReader(nil), -1); err == nil {
		t.Fatal("Stage with limit -1 succeeded, want an error")
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want nothing", names)
	}
}

func TestStageReadErrorKeepsNoFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	boom := errors.New("boom")
	r := io.MultiReader(strings.NewReader("partial"), errReader{boom})
	if _, err := s.Stage(r, 1000); !errors.Is(err, boom) {
		t.Fatalf("Stage err = %v, want the reader's error", err)
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want nothing", names)
	}
}

func TestStageSyncsTempFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("sync me")
	tmpDir := filepath.Join(dir, uploadsDirName, tmpDirName)
	var synced []string
	s.sync = func(f *os.File) error {
		synced = append(synced, f.Name())
		if filepath.Dir(f.Name()) == tmpDir {
			fi, err := f.Stat()
			if err != nil {
				t.Errorf("stat synced temp file: %v", err)
			} else if fi.Size() != int64(len(data)) {
				t.Errorf("temp file synced at %d bytes, want all %d", fi.Size(), len(data))
			}
		}
		return f.Sync()
	}

	st := stage(t, s, data)
	want := filepath.Join(tmpDir, st.Ref)
	if !containsPath(synced, want) {
		t.Errorf("synced %v, want %s among them", synced, want)
	}
}

func TestNewSyncsCreatedDirs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var synced []string
	_, err := open(dir, func(f *os.File) error {
		synced = append(synced, f.Name())
		return f.Sync()
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, want := range []string{dir, filepath.Join(dir, uploadsDirName)} {
		if !containsPath(synced, want) {
			t.Errorf("synced %v, want %s among them", synced, want)
		}
	}
}

func TestStageSyncErrorKeepsNoFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	boom := errors.New("sync failed")
	s.sync = func(*os.File) error { return boom }

	if _, err := s.Stage(strings.NewReader("data"), 100); !errors.Is(err, boom) {
		t.Fatalf("Stage err = %v, want the sync error", err)
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want nothing", names)
	}
}

func TestPublishCreatesFinalName(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("first file")
	st, created := publish(t, s, data)
	if !created {
		t.Error("created = false, want true")
	}

	final := finalPath(dir, st.Hash)
	got, err := os.ReadFile(final) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("final file = %q, want %q", got, data)
	}
	if got := permOf(t, final); got != 0o600 {
		t.Errorf("final file mode = %#o, want 0600", got)
	}
	if got := permOf(t, filepath.Dir(final)); got != 0o700 {
		t.Errorf("hash dir mode = %#o, want 0700", got)
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v after Publish, want nothing", names)
	}
}

func TestPublishSyncsDirectories(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("dir sync")
	hash := hashHex(data)
	final := finalPath(dir, hash)
	root := filepath.Join(dir, uploadsDirName)
	hashDir := filepath.Dir(final)
	var synced []string
	s.sync = func(f *os.File) error {
		synced = append(synced, f.Name())
		_, err := os.Lstat(final)
		switch filepath.Clean(f.Name()) {
		case root:
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("final name present (err %v) when uploads/ is synced, want it absent", err)
			}
		case hashDir:
			if err != nil {
				t.Errorf("final name absent (err %v) when <hh> is synced, want it present", err)
			}
		}
		return f.Sync()
	}
	publish(t, s, data)
	for _, want := range []string{hashDir, root} {
		if !containsPath(synced, want) {
			t.Errorf("synced %v, want %s among them", synced, want)
		}
	}
}

func TestPublishSyncsExistingHashDir(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	// Two contents in one <hh> directory: the second Publish finds it.
	a, b := sameHashDirPair()
	publish(t, s, a)
	hashDir := filepath.Dir(finalPath(dir, hashHex(b)))
	var synced []string
	s.sync = func(f *os.File) error {
		synced = append(synced, f.Name())
		return f.Sync()
	}
	if _, created := publish(t, s, b); !created {
		t.Fatal("created = false, want true")
	}
	if !containsPath(synced, hashDir) {
		t.Errorf("synced %v, want the existing %s", synced, hashDir)
	}
}

func TestPublishCreatedIsAccurateOnError(t *testing.T) {
	t.Parallel()
	boom := errors.New("sync failed")
	cases := []struct {
		name        string
		failOn      func(dir, hash string) string
		wantCreated bool
		wantFinal   bool
	}{
		{"hash dir sync", func(dir, hash string) string { return filepath.Dir(finalPath(dir, hash)) }, true, true},
		{"upload folder sync", func(dir, _ string) string { return filepath.Join(dir, uploadsDirName) }, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, dir := newStore(t)
			st := stage(t, s, []byte("created on error"))
			fail := tc.failOn(dir, st.Hash)
			s.sync = func(f *os.File) error {
				if filepath.Clean(f.Name()) == fail {
					return boom
				}
				return f.Sync()
			}
			created, err := s.Publish(st)
			if !errors.Is(err, boom) {
				t.Fatalf("Publish err = %v, want the sync error", err)
			}
			if created != tc.wantCreated {
				t.Errorf("created = %v, want %v", created, tc.wantCreated)
			}
			_, statErr := os.Lstat(finalPath(dir, st.Hash))
			if gotFinal := statErr == nil; gotFinal != tc.wantFinal {
				t.Errorf("final name present = %v (err %v), want %v", gotFinal, statErr, tc.wantFinal)
			}
			if names := tmpEntries(t, dir); len(names) != 0 {
				t.Errorf("tmp dir holds %v, want the temp file removed", names)
			}
		})
	}
}

func TestPublishSizeMismatch(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	st := stage(t, s, []byte("sized"))
	st.Size++
	if _, err := s.Publish(st); err == nil {
		t.Fatal("Publish with a wrong size succeeded, want an error")
	}
	if _, err := os.Lstat(finalPath(dir, st.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("final name exists (err %v), want none", err)
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want the temp file removed", names)
	}
}

func TestPublishRefusesUnexpectedFinalName(t *testing.T) {
	t.Parallel()
	data := []byte("real bytes")
	cases := map[string]func(t *testing.T, final string){
		"other size": func(t *testing.T, final string) {
			if err := os.WriteFile(final, []byte("not the same size"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, final string) {
			if err := os.Mkdir(final, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, final string) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, bytes.Repeat([]byte{'x'}, len(data)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, final); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := newStore(t)
			st := stage(t, s, data)
			final := finalPath(dir, st.Hash)
			if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
				t.Fatal(err)
			}
			plant(t, final)
			before, err := os.Lstat(final)
			if err != nil {
				t.Fatal(err)
			}

			created, err := s.Publish(st)
			if err == nil {
				t.Fatal("Publish succeeded, want an error")
			}
			if created {
				t.Error("created = true, want false")
			}
			after, err := os.Lstat(final)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(before, after) {
				t.Error("final name replaced, want it untouched")
			}
			if names := tmpEntries(t, dir); len(names) != 0 {
				t.Errorf("tmp dir holds %v, want the temp file removed", names)
			}
		})
	}
}

func TestPublishSameBytesTwiceKeepsFirstFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("same bytes")
	st1, _ := publish(t, s, data)
	final := finalPath(dir, st1.Hash)
	before, err := os.Stat(final)
	if err != nil {
		t.Fatal(err)
	}

	st2 := stage(t, s, data)
	created, err := s.Publish(st2)
	if err != nil {
		t.Fatalf("second Publish: %v", err)
	}
	if created {
		t.Error("second Publish created = true, want false")
	}
	after, err := os.Stat(final)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("final name points to a new file, want the first one untouched")
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Error("final file changed")
	}
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want the second temp file removed", names)
	}
}

func TestPublishNeverOverwritesFinalName(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("real bytes")
	st := stage(t, s, data)
	final := finalPath(dir, st.Hash)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := bytes.Repeat([]byte{'m'}, len(data)) // same size, other bytes
	if err := os.WriteFile(final, marker, 0o600); err != nil {
		t.Fatal(err)
	}

	created, err := s.Publish(st)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if created {
		t.Error("created = true, want false")
	}
	got, err := os.ReadFile(final) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, marker) {
		t.Errorf("final file = %q, want it untouched (%q)", got, marker)
	}
}

func TestPublishMissingTempFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	st := stage(t, s, []byte("gone"))
	s.Discard(st)
	if _, err := s.Publish(st); err == nil {
		t.Fatal("Publish of a discarded upload succeeded, want an error")
	}
	if _, err := os.Lstat(finalPath(dir, st.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("final name exists (err %v), want none", err)
	}
}

func TestDiscardIsIdempotent(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	st := stage(t, s, []byte("discard me"))
	s.Discard(st)
	s.Discard(st)
	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v, want nothing", names)
	}
}

func TestDiscardAfterPublishKeepsFinalFile(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("published then discarded")
	st, _ := publish(t, s, data)
	s.Discard(st)
	s.Discard(st)
	got, err := os.ReadFile(finalPath(dir, st.Hash))
	if err != nil {
		t.Fatalf("final file: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("final file = %q, want %q", got, data)
	}
}

func TestDiscardIgnoresBadRef(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range badRefs(victim) {
		s.Discard(knowledge.Staged{Hash: hashHex(nil), Ref: ref})
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("victim file: %v, want it kept", err)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	st, _ := publish(t, s, []byte("remove me"))
	if err := s.Remove(st.Hash); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(finalPath(dir, st.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("final name still there (err %v)", err)
	}
	if err := s.Remove(st.Hash); err != nil {
		t.Errorf("Remove of a missing file: %v, want nil", err)
	}
}

func TestRemoveMissingNeverPublished(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if err := s.Remove(hashHex([]byte("never"))); err != nil {
		t.Errorf("Remove: %v, want nil", err)
	}
}

func TestPublishAfterRemove(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	data := []byte("again")
	st, _ := publish(t, s, data)
	if err := s.Remove(st.Hash); err != nil {
		t.Fatal(err)
	}
	if _, created := publish(t, s, data); !created {
		t.Error("created = false after Remove, want true")
	}
}

func TestOpenReturnsBytes(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	data := []byte("open me")
	st, _ := publish(t, s, data)
	rc, err := s.Open(st.Hash)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	if cerr := rc.Close(); cerr != nil {
		t.Errorf("Close: %v", cerr)
	}
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("Open read %q, want %q", got, data)
	}
}

func TestOpenMissing(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if _, err := s.Open(hashHex([]byte("absent"))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open err = %v, want fs.ErrNotExist", err)
	}
}

// Open refuses anything but a regular file at a final name: a symlink is
// not followed, even to a regular file of the same bytes, and a directory
// is not opened.
func TestOpenRefusesNonRegularFinalName(t *testing.T) {
	t.Parallel()
	data := []byte("open me")
	cases := map[string]func(t *testing.T, final string){
		"symlink": func(t *testing.T, final string) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, final); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, final string) {
			if err := os.Mkdir(final, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := newStore(t)
			hash := hashHex(data)
			final := finalPath(dir, hash)
			if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
				t.Fatal(err)
			}
			plant(t, final)

			rc, err := s.Open(hash)
			if err == nil {
				_ = rc.Close()
				t.Fatal("Open succeeded, want an error")
			}
			if !strings.Contains(err.Error(), "not a regular file") {
				t.Errorf("Open err = %v, want a not-a-regular-file error", err)
			}
			if errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Open err = %v, want it not to read as missing", err)
			}
		})
	}
}

// Open does not follow a symlink that replaces the final name after its
// Lstat: the open fails with ELOOP and no byte of the target is read.
func TestOpenRefusesSymlinkSwap(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("open me")
	st, _ := publish(t, s, data)
	final := finalPath(dir, st.Hash)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("secret target bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	var hooked []string
	s.beforeOpen = func(path string) {
		hooked = append(hooked, path)
		if err := os.Remove(path); err != nil {
			t.Errorf("remove final name: %v", err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Errorf("plant symlink: %v", err)
		}
	}

	rc, err := s.Open(st.Hash)
	if err == nil {
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		t.Fatalf("Open succeeded and read %q, want an error", got)
	}
	if rc != nil {
		t.Errorf("Open returned a reader with err = %v, want nil", err)
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("Open err = %v, want ELOOP", err)
	}
	if len(hooked) != 1 || hooked[0] != final {
		t.Errorf("beforeOpen calls = %q, want [%q]", hooked, final)
	}
}

// Open does not hang on a FIFO that replaces the final name after its
// Lstat: it opens without waiting for a writer and refuses the FIFO as
// not a regular file.
func TestOpenRefusesFIFOSwap(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	data := []byte("open me")
	st, _ := publish(t, s, data)
	final := finalPath(dir, st.Hash)
	s.beforeOpen = func(path string) {
		if err := os.Remove(path); err != nil {
			t.Errorf("remove final name: %v", err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Errorf("plant FIFO: %v", err)
		}
	}

	type result struct {
		rc  io.ReadCloser
		err error
	}
	done := make(chan result, 1)
	go func() {
		rc, err := s.Open(st.Hash)
		done <- result{rc, err}
	}()
	var res result
	select {
	case res = <-done:
	case <-time.After(time.Second):
		res = releaseFIFOReader(final, done)
		if res.rc != nil {
			_ = res.rc.Close()
		}
		t.Fatalf("Open blocked on a FIFO for over 1s (then err = %v), want an error at once", res.err)
	}
	if res.err == nil {
		_ = res.rc.Close()
		t.Fatal("Open succeeded on a FIFO, want an error")
	}
	if res.rc != nil {
		t.Errorf("Open returned a reader with err = %v, want nil", res.err)
	}
	if !strings.Contains(res.err.Error(), "is not a regular file") {
		t.Errorf("Open err = %v, want a not-a-regular-file error", res.err)
	}
	if errors.Is(res.err, fs.ErrNotExist) {
		t.Errorf("Open err = %v, want it not to read as missing", res.err)
	}
}

// releaseFIFOReader unblocks an open of the FIFO at path waiting for a
// writer, and returns what done then delivers. It opens a writer without
// blocking every 10 ms until done delivers: the open fails with ENXIO
// while no reader has the FIFO open, and never blocks if the reader has
// already returned.
func releaseFIFOReader[T any](path string, done <-chan T) T {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: test path
		if err == nil {
			_ = w.Close()
		}
		select {
		case r := <-done:
			return r
		case <-tick.C:
		}
	}
}

// badHashes are names that are not ^[0-9a-f]{64}$.
var badHashes = []string{
	"",
	"abc",
	strings.Repeat("A", 64),
	strings.Repeat("a", 63),
	strings.Repeat("a", 65),
	strings.Repeat("g", 64),
	strings.Repeat("a", 63) + "\n",
	"../" + strings.Repeat("a", 61),
	"../../victim" + strings.Repeat("0", 52),
	"/etc/passwd" + strings.Repeat("0", 53),
}

func TestInvalidHashIsRefusedWithoutFileAccess(t *testing.T) {
	t.Parallel()
	for _, h := range badHashes {
		t.Run(h, func(t *testing.T) {
			t.Parallel()
			s, dir := newStore(t)
			st := stage(t, s, []byte("staged"))
			// With the upload folder gone, any file system access would
			// fail with an error other than ErrInvalidHash.
			uploads := filepath.Join(dir, uploadsDirName)
			if err := os.Rename(uploads, uploads+".moved"); err != nil {
				t.Fatal(err)
			}

			if _, err := s.Open(h); !errors.Is(err, ErrInvalidHash) {
				t.Errorf("Open err = %v, want ErrInvalidHash", err)
			}
			if err := s.Remove(h); !errors.Is(err, ErrInvalidHash) {
				t.Errorf("Remove err = %v, want ErrInvalidHash", err)
			}
			if _, err := s.Publish(knowledge.Staged{Hash: h, Size: st.Size, Ref: st.Ref}); !errors.Is(err, ErrInvalidHash) {
				t.Errorf("Publish err = %v, want ErrInvalidHash", err)
			}

			if err := os.Rename(uploads+".moved", uploads); err != nil {
				t.Fatal(err)
			}
			if names := tmpEntries(t, dir); len(names) != 1 || names[0] != st.Ref {
				t.Errorf("tmp dir holds %v, want only %s untouched", names, st.Ref)
			}
		})
	}
}

func TestPublishRefusesBadRef(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range badRefs(victim) {
		st := knowledge.Staged{Hash: hashHex([]byte("keep")), Size: 4, Ref: ref}
		if _, err := s.Publish(st); !errors.Is(err, errInvalidRef) {
			t.Errorf("Publish with Ref %q: err = %v, want errInvalidRef", ref, err)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("victim: %v, want it kept", err)
	}
	if _, err := os.Lstat(finalPath(dir, hashHex([]byte("keep")))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("final name exists (err %v), want none", err)
	}
}

func TestSweep(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	live, _ := publish(t, s, []byte("live file"))
	dead, _ := publish(t, s, []byte("dead file"))
	pending := stage(t, s, []byte("pending upload"))

	tmp := filepath.Join(dir, uploadsDirName, tmpDirName)
	if err := os.MkdirAll(filepath.Join(tmp, "leftover-dir", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Names that are not final names stay where they are.
	stray := filepath.Join(dir, uploadsDirName, live.Hash[:2], "not-a-hash")
	if err := os.WriteFile(stray, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	misplacedHash := hashHex([]byte("misplaced"))
	misplaced := filepath.Join(dir, uploadsDirName, otherPrefix(misplacedHash), misplacedHash)
	if err := os.MkdirAll(filepath.Dir(misplaced), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(misplaced, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, uploadsDirName, "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var asked []string
	err := s.Sweep(func(hash string) bool {
		asked = append(asked, hash)
		return hash == live.Hash
	})
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	if names := tmpEntries(t, dir); len(names) != 0 {
		t.Errorf("tmp dir holds %v after Sweep, want nothing", names)
	}
	if got := permOf(t, tmp); got != 0o700 {
		t.Errorf("tmp dir mode = %#o, want 0700", got)
	}
	if _, err := os.Stat(finalPath(dir, live.Hash)); err != nil {
		t.Errorf("live file: %v, want it kept", err)
	}
	if _, err := os.Lstat(finalPath(dir, dead.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dead file still there (err %v)", err)
	}
	for _, p := range []string{stray, misplaced, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v, want it kept", p, err)
		}
	}
	for _, h := range asked {
		if h == pending.Hash {
			t.Errorf("Sweep asked live() about a temp file's hash")
		}
		if h == misplacedHash {
			t.Errorf("Sweep asked live() about a misplaced name")
		}
	}
	if len(asked) != 2 {
		t.Errorf("Sweep asked about %v, want the two final names", asked)
	}
}

func TestSweepEmpty(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if err := s.Sweep(func(string) bool { return false }); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
}

func TestSweepLeavesSymlinkTargets(t *testing.T) {
	t.Parallel()
	s, dir := newStore(t)
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, uploadsDirName, tmpDirName, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, uploadsDirName, "ab")); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(func(string) bool { return false }); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("file behind a symlink: %v, want it kept", err)
	}
}

// badRefs returns Refs that Stage cannot have made; victim is an absolute
// path the test plants.
func badRefs(victim string) []string {
	return []string{
		"", ".", "..", "../../victim", victim, "/" + victim, "a/b",
		"upload-x/../../../victim",
		"upload-/../../victim",
		"upload-..\\x",
	}
}

// sameHashDirPair returns two contents whose hashes share their first two
// characters, so their final names share one <hh> directory.
func sameHashDirPair() (a, b []byte) {
	seen := map[string][]byte{}
	for i := 0; ; i++ {
		c := []byte(fmt.Sprintf("content %d", i))
		p := hashHex(c)[:2]
		if prev, ok := seen[p]; ok {
			return prev, c
		}
		seen[p] = c
	}
}

// otherPrefix returns a two-character directory name that is not hash[:2].
func otherPrefix(hash string) string {
	if hash[:2] == "00" {
		return "01"
	}
	return "00"
}

// containsPath reports whether paths holds want, comparing cleaned paths.
func containsPath(paths []string, want string) bool {
	for _, p := range paths {
		if filepath.Clean(p) == filepath.Clean(want) {
			return true
		}
	}
	return false
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// infiniteReader returns 'z' forever.
type infiniteReader struct{}

func (infiniteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	return len(p), nil
}

// errReader fails every read with err.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
