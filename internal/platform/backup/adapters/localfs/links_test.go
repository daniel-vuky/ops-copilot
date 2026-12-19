package localfs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/blobfs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
)

// Made-up upload hashes: 64 lower-case hex characters.
var (
	hashA = "ab" + strings.Repeat("1", 62)
	hashB = "ab" + strings.Repeat("2", 62)
	hashC = "cd" + strings.Repeat("3", 62)
)

// putUpload writes uploads/<hh>/<name> in dir and returns its path.
func putUpload(t *testing.T, dir, hh, name string, b []byte) string {
	t.Helper()
	d := filepath.Join(dir, uploadsDirName, hh)
	mkdir(t, d, 0o700)
	p := filepath.Join(d, name)
	writeFile(t, p, b)
	return p
}

// begin starts the backup testName and returns its .tmp directory.
func begin(t *testing.T, f *Files, dir string) string {
	t.Helper()
	if _, err := f.Begin(testName); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	return filepath.Join(dir, backupsDirName, testName+backup.TmpSuffix)
}

// sameFile reports whether a and b are the same file.
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Lstat(a)
	if err != nil {
		t.Fatalf("lstat %s: %v", a, err)
	}
	fb, err := os.Lstat(b)
	if err != nil {
		t.Fatalf("lstat %s: %v", b, err)
	}
	return os.SameFile(fa, fb)
}

func TestLinkUploadsLayout(t *testing.T) {
	f, dir := newReady(t)
	src := putUpload(t, dir, "ab", hashA, []byte("a"))
	putUpload(t, dir, ".tmp", "upload-1", []byte("t"))
	putUpload(t, dir, "ab", hashC, []byte("c")) // cd... under ab/
	putUpload(t, dir, "ab", "short", []byte("s"))
	other := filepath.Join(t.TempDir(), "other")
	writeFile(t, other, []byte("o"))
	symlink(t, other, filepath.Join(dir, uploadsDirName, "ab", hashB))
	writeFile(t, filepath.Join(dir, uploadsDirName, "README"), []byte("r"))
	putUpload(t, dir, "zz", hashA, []byte("z"))
	// An upper-case <hh> with no lower-case sibling, so the test also holds
	// on a case-insensitive file system.
	putUpload(t, dir, "CD", hashC, []byte("C"))
	// An <hh> with nothing to link gets no directory in the backup.
	putUpload(t, dir, "ef", "short", []byte("e"))
	tmp := begin(t, f, dir)

	n, err := f.LinkUploads(context.Background(), testName)
	if err != nil {
		t.Fatalf("LinkUploads: %v", err)
	}
	if n != 1 {
		t.Errorf("LinkUploads = %d, want 1", n)
	}
	dst := filepath.Join(tmp, uploadsDirName, "ab", hashA)
	if !sameFile(t, src, dst) {
		t.Error("linked file is not the same file as its source")
	}
	if perm := permOf(t, filepath.Join(tmp, uploadsDirName, "ab")); perm != dirMode {
		t.Errorf("backup uploads/ab mode = %04o, want %04o", perm, dirMode)
	}
	for _, rel := range []string{".tmp", "zz", "CD", "ef", "README", filepath.Join("ab", hashC), filepath.Join("ab", "short"), filepath.Join("ab", hashB)} {
		if exists(t, filepath.Join(tmp, uploadsDirName, rel)) {
			t.Errorf("backup holds uploads/%s, want it skipped", rel)
		}
	}
}

func TestLinkUploadsFailures(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"hh is a regular file": func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, uploadsDirName, "ef"), []byte("x"))
		},
		"hh is a symlink to a directory": func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "ef")
			mkdir(t, target, 0o700)
			writeFile(t, filepath.Join(target, "ef"+strings.Repeat("4", 62)), []byte("x"))
			symlink(t, target, filepath.Join(dir, uploadsDirName, "ef"))
		},
		"uploads is a symlink": func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "uploads")
			mkdir(t, target, 0o700)
			if err := os.Remove(filepath.Join(dir, uploadsDirName)); err != nil {
				t.Fatalf("remove uploads: %v", err)
			}
			symlink(t, target, filepath.Join(dir, uploadsDirName))
		},
		"uploads is missing": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, uploadsDirName)); err != nil {
				t.Fatalf("remove uploads: %v", err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f, dir := newReady(t)
			mkdir(t, filepath.Join(dir, uploadsDirName), 0o700)
			setup(t, dir)
			begin(t, f, dir)
			if _, err := f.LinkUploads(context.Background(), testName); err == nil {
				t.Fatal("LinkUploads = nil error, want an error")
			}
		})
	}
}

func TestLinkUploadsTwoPasses(t *testing.T) {
	f, dir := newReady(t)
	putUpload(t, dir, "ab", hashA, []byte("a"))
	tmp := begin(t, f, dir)

	if n, err := f.LinkUploads(context.Background(), testName); err != nil || n != 1 {
		t.Fatalf("pass 1 = %d, %v; want 1, nil", n, err)
	}
	putUpload(t, dir, "ab", hashB, []byte("b"))
	if n, err := f.LinkUploads(context.Background(), testName); err != nil || n != 1 {
		t.Fatalf("pass 2 = %d, %v; want 1, nil", n, err)
	}
	for _, h := range []string{hashA, hashB} {
		if !exists(t, filepath.Join(tmp, uploadsDirName, "ab", h)) {
			t.Errorf("backup lacks %s", h[:8])
		}
	}
}

func TestLinkUploadsSkipsVanishedAndFailsCrossDevice(t *testing.T) {
	t.Run("vanished source", func(t *testing.T) {
		f, dir := newReady(t)
		putUpload(t, dir, "ab", hashA, []byte("a"))
		begin(t, f, dir)
		f.link = func(oldname, newname string) error {
			if err := os.Remove(oldname); err != nil {
				t.Fatalf("remove source: %v", err)
			}
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.ENOENT}
		}
		n, err := f.LinkUploads(context.Background(), testName)
		if err != nil || n != 0 {
			t.Fatalf("LinkUploads = %d, %v; want 0, nil", n, err)
		}
	})
	t.Run("not-exist with the source present", func(t *testing.T) {
		f, dir := newReady(t)
		putUpload(t, dir, "ab", hashA, []byte("a"))
		begin(t, f, dir)
		f.link = func(string, string) error { return syscall.ENOENT }
		if _, err := f.LinkUploads(context.Background(), testName); err == nil {
			t.Fatal("LinkUploads = nil error, want an error")
		}
	})
	t.Run("cross-device", func(t *testing.T) {
		f, dir := newReady(t)
		src := putUpload(t, dir, "ab", hashA, []byte("a"))
		begin(t, f, dir)
		f.link = func(string, string) error { return syscall.EXDEV }
		_, err := f.LinkUploads(context.Background(), testName)
		if !errors.Is(err, syscall.EXDEV) {
			t.Fatalf("LinkUploads error = %v, want EXDEV", err)
		}
		if !strings.Contains(err.Error(), src) {
			t.Errorf("error %q does not name the source path", err)
		}
	})
	t.Run("cross-device link error", func(t *testing.T) {
		f, dir := newReady(t)
		src := putUpload(t, dir, "ab", hashA, []byte("a"))
		begin(t, f, dir)
		f.link = func(oldname, newname string) error {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
		}
		_, err := f.LinkUploads(context.Background(), testName)
		if !errors.Is(err, syscall.EXDEV) {
			t.Fatalf("LinkUploads error = %v, want EXDEV", err)
		}
		if !strings.Contains(err.Error(), src) {
			t.Errorf("error %q does not name the source path", err)
		}
	})
}

func TestLinkUploadsHonoursContext(t *testing.T) {
	f, dir := newReady(t)
	putUpload(t, dir, "ab", hashA, []byte("a"))
	tmp := begin(t, f, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := f.LinkUploads(ctx, testName)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("LinkUploads error = %v, want context.Canceled", err)
	}
	if n != 0 || exists(t, filepath.Join(tmp, uploadsDirName, "ab")) {
		t.Errorf("LinkUploads linked %d files after the context ended, want 0", n)
	}
}

// TestPublishedUploadIsInBackup publishes a file through the uploads store
// and finds it in a backup (ADR 0025 decision 5).
func TestPublishedUploadIsInBackup(t *testing.T) {
	dir := t.TempDir()
	store, err := blobfs.New(dir)
	if err != nil {
		t.Fatalf("blobfs.New: %v", err)
	}
	content := []byte("runbook (test)")
	st, err := store.Stage(bytes.NewReader(content), 1<<20)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if _, err := store.Publish(st); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	f, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := f.ListBackups(); err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	dbPath, err := f.Begin(testName)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if n, err := f.LinkUploads(context.Background(), testName); err != nil || n != 1 {
		t.Fatalf("LinkUploads = %d, %v; want 1, nil", n, err)
	}
	writeFile(t, dbPath, []byte("db"))
	if err := f.Finish(testName); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	got := filepath.Join(dir, backupsDirName, testName, uploadsDirName, st.Hash[:2], st.Hash)
	b, err := os.ReadFile(got) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatalf("read backup copy: %v", err)
	}
	if !bytes.Equal(b, content) {
		t.Errorf("backup copy = %q, want %q", b, content)
	}
	if !sameFile(t, filepath.Join(dir, uploadsDirName, st.Hash[:2], st.Hash), got) {
		t.Error("backup copy is not a hard link of the upload")
	}
}
