package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
)

// backupNameLayout is the layout of a backup's directory name (ADR 0025
// decision 3).
const backupNameLayout = "20060102T150405Z"

// TestRunWritesBackup checks the platform.backup job run() registers (ADR
// 0025 decisions 1 and 2): the first start writes the backup of the
// current period, named by its 03:00 DISPLAY_TZ start, holding a sound
// copy of the database and an uploads/ folder, with the modes of decision
// 3, and logs it.
func TestRunWritesBackup(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	backupsDir := filepath.Join(dataDir, "backups")

	var name string
	// Read before the start: the job's period start is not before
	// before-24h, even when a period boundary passes while run is up.
	before := time.Now()
	code, stdout, stderr := serveUntilHealthyThen(t, env, func(*http.Client) {
		// Allowed poll: the job runs on the scheduler's own goroutine.
		deadline := time.Now().Add(20 * time.Second)
		for name == "" {
			name = completeBackup(backupsDir)
			if name != "" {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("no complete backup in %s within 20s", backupsDir)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if name == "" {
		t.Fatalf("no backup written; stdout %q", stdout.String())
	}

	// The name is the period start: 03:00 in DISPLAY_TZ, at most 24 h ago.
	at, err := time.Parse(backupNameLayout, name)
	if err != nil {
		t.Fatalf("parse backup name %q: %v", name, err)
	}
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	if h, m, s := at.In(loc).Clock(); h != 3 || m != 0 || s != 0 {
		t.Errorf("backup %s starts at %02d:%02d:%02d Asia/Ho_Chi_Minh, want 03:00:00", name, h, m, s)
	}
	if now := time.Now(); at.After(now) || before.Sub(at) >= 24*time.Hour {
		t.Errorf("backup %s period start %v, want not after now (%v) and less than 24h before the start (%v)",
			name, at, now, before)
	}

	dir := filepath.Join(backupsDir, name)
	wantMode(t, backupsDir, fs.ModeDir|0o700)
	wantMode(t, dir, fs.ModeDir|0o700)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != sqlite.FileName+",uploads" {
		t.Errorf("backup %s holds %q, want exactly %q and %q", name, got, sqlite.FileName, "uploads")
	}
	copyPath := filepath.Join(dir, sqlite.FileName)
	wantMode(t, copyPath, 0o600)
	wantMode(t, filepath.Join(dir, "uploads"), fs.ModeDir|0o700)
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(copyPath + suffix); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("lstat %s%s: err = %v, want it not to exist", sqlite.FileName, suffix, err)
		}
	}

	livePath := filepath.Join(dataDir, sqlite.FileName)
	liveInfo, err := os.Stat(livePath)
	if err != nil {
		t.Fatalf("stat %s: %v", livePath, err)
	}
	copyInfo, err := os.Stat(copyPath)
	if err != nil {
		t.Fatalf("stat %s: %v", copyPath, err)
	}
	if os.SameFile(liveInfo, copyInfo) {
		t.Errorf("backup database is the live database file, want a copy")
	}

	// Opened only after the checks above: a read-only open of a WAL
	// database may create its -shm file.
	copyDB := openReadOnly(t, copyPath)
	var check string
	if err := copyDB.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&check); err != nil {
		t.Fatalf("integrity_check on the backup: %v", err)
	}
	if check != "ok" {
		t.Errorf("integrity_check on the backup = %q, want ok", check)
	}
	copyVersion := userVersion(t, copyDB)
	liveVersion := userVersion(t, openReadOnly(t, livePath))
	if liveVersion <= 0 || copyVersion != liveVersion {
		t.Errorf("user_version: backup %d, live %d; want equal and > 0", copyVersion, liveVersion)
	}

	lines := jsonLines(t, stdout)
	l, ok := findLine(lines, "backup written")
	switch {
	case !ok:
		t.Errorf("no %q line in stdout: %q", "backup written", stdout.String())
	default:
		if l["name"] != name {
			t.Errorf("backup written name = %v, want %q", l["name"], name)
		}
		if n, _ := l["size_bytes"].(float64); n <= 0 {
			t.Errorf("backup written size_bytes = %v, want > 0", l["size_bytes"])
		}
		if n, ok := l["linked_files"].(float64); !ok || n != 0 {
			t.Errorf("backup written linked_files = %v, want 0", l["linked_files"])
		}
	}
	succeeded := false
	for _, l := range lines {
		if l["msg"] == "job succeeded" && l["kind"] == backup.KindBackup {
			succeeded = true
		}
		if l["level"] == "ERROR" {
			t.Errorf("unexpected ERROR log line: %v", l)
		}
	}
	if !succeeded {
		t.Errorf("no %q line with kind %q in stdout: %q", "job succeeded", backup.KindBackup, stdout.String())
	}
	if _, ok := findLine(lines, "queued jobs of unregistered kinds"); ok {
		t.Errorf("unexpected %q line in stdout: %q", "queued jobs of unregistered kinds", stdout.String())
	}
}

// completeBackup returns the name of an entry of dir that is a backup
// name and holds the database file, or "".
func completeBackup(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if _, err := time.Parse(backupNameLayout, e.Name()); err != nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, e.Name(), sqlite.FileName)); err == nil {
			return e.Name()
		}
	}
	return ""
}

// wantMode checks that path (not followed) has exactly mode.
func wantMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Errorf("lstat %s: %v", path, err)
		return
	}
	if info.Mode() != mode {
		t.Errorf("%s mode = %v, want %v", path, info.Mode(), mode)
	}
}

// openReadOnly opens path in a mode=ro pool closed at cleanup.
func openReadOnly(t *testing.T, path string) *sql.DB {
	t.Helper()
	pool, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// userVersion returns PRAGMA user_version on db.
func userVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var v int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&v); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	return v
}

// TestScrubJobErrorKeepsBackupReason checks that a backup's stored job
// error keeps its step and reason through the scheduler's scrub (ADR 0025
// decision 8); the file hash may be redacted. The input has the shape the
// backup service gives a cross-device link failure: run.go's step prefix
// around localfs's linkError around the system error.
func TestScrubJobErrorKeepsBackupReason(t *testing.T) {
	const name = "20261219T200000Z"
	hash := "ab" + strings.Repeat("0123456789abcdef", 4)[:62]
	from := "/data/uploads/ab/" + hash
	to := "/data/backups/" + name + backup.TmpSuffix + "/uploads/ab/" + hash
	linkErr := fmt.Errorf("localfs: link %s to %s: backups and uploads are on different filesystems: %w",
		from, to, syscall.EXDEV)
	in := fmt.Errorf("backup %s: %s: %w", name, "link uploads", linkErr).Error()
	got := scrubJobError(in)
	for _, want := range []string{
		"backup " + name + ": link uploads: ",
		"backups and uploads are on different filesystems",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("scrubJobError(%q) = %q, want it to hold %q", in, got, want)
		}
	}
}
