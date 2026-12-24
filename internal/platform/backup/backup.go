package backup

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// KindBackup is the daily backup job kind (ADR 0025 decision 2).
const KindBackup = "platform.backup"

// TmpSuffix is appended to a backup's name while it is built or deleted
// (ADR 0025 decisions 3 and 6).
const TmpSuffix = ".tmp"

// ErrNoPeriod is the permanent error of a backup job without a period
// start: the backup's name is its period start (ADR 0025 decision 3).
var ErrNoPeriod = errors.New("backup: job has no period start")

// The platform.backup schedule, retention and name layout (ADR 0025
// decisions 2, 3 and 6).
const (
	every      = 24 * time.Hour
	startHour  = 3 * time.Hour
	keep       = 14 * 24 * time.Hour
	nameLayout = "20060102T150405Z"
)

// Snapshotter writes a copy of the database (ADR 0025 decisions 1 and 4).
type Snapshotter interface {
	// Snapshot writes the database to path, which must not exist, with
	// VACUUM INTO and returns the copy's size in bytes. It refuses to run
	// inside a Write. On error the caller removes what it made.
	Snapshot(ctx context.Context, path string) (int64, error)
}

// Entry is one entry directly under backups/.
type Entry struct {
	// Name is the entry's name.
	Name string
	// Dir is true for a real directory, not a symlink.
	Dir bool
	// Complete is true when Dir is and the directory holds a regular (not
	// symlink) file ops-copilot.db.
	Complete bool
}

// Files does the file work of a backup under DATA_DIR (ADR 0025 decision
// 1). Every name is an entry name directly under backups/ or snapshots/;
// the domain never builds a path. An implementation refuses a name that is
// empty, ".", ".." or contains a path separator.
type Files interface {
	// ListBackups creates backups/ with mode 0700 (and syncs DATA_DIR) when
	// missing, sets it to 0700 when present (Lstat first, Chmod only a real
	// directory), refuses it unless it is a real directory, and returns
	// every entry in it.
	ListBackups() ([]Entry, error)
	// RemoveDir removes backups/<name> and everything in it when it is a
	// real directory; a missing entry is not an error; anything else fails.
	RemoveDir(name string) error
	// Retire renames the real directory backups/<name> to <name>+TmpSuffix,
	// syncs backups/, then removes that directory.
	Retire(name string) error
	// ListSnapshots returns the names of the regular files in snapshots/;
	// a missing snapshots/ is nil, nil; anything but a real directory fails.
	ListSnapshots() ([]string, error)
	// RemoveSnapshot removes the regular file snapshots/<name>.
	RemoveSnapshot(name string) error
	// FreeBytes is the space available to the process on the filesystem
	// that holds backups/.
	FreeBytes() (int64, error)
	// LiveBytes is the size of <DATA_DIR>/ops-copilot.db plus its -wal file
	// (0 when the -wal file is missing); both read with Lstat.
	LiveBytes() (int64, error)
	// Begin refuses when backups/<name> or backups/<name>.tmp exists,
	// creates backups/<name>.tmp/ and backups/<name>.tmp/uploads/ (0700) and
	// returns the absolute path backups/<name>.tmp/ops-copilot.db, which it
	// does not create.
	Begin(name string) (dbPath string, err error)
	// LinkUploads hard-links into backups/<name>.tmp/uploads/ every regular
	// file uploads/<hh>/<hash> not linked yet (ADR 0025 decision 5) and
	// returns how many it linked in this call. A destination that exists
	// is skipped; a not-exist error is skipped only when Lstat shows the
	// source is gone; every other error fails.
	LinkUploads(ctx context.Context, name string) (linked int, err error)
	// Finish syncs, in this order, backups/<name>.tmp/ops-copilot.db (a
	// regular file), each uploads/<hh>/ of the backup, its uploads/ and
	// backups/<name>.tmp/; refuses when backups/<name> exists; renames
	// <name>.tmp to <name>; syncs backups/. When that last sync fails it
	// returns the error with the rename done, so the backup is under
	// <name>.
	Finish(name string) error
	// SyncBackups syncs backups/. The done path calls it, so a backup
	// whose Finish failed after the rename is on disk before a run counts
	// it done.
	SyncBackups() error
}

// Deps are what a Service is built from.
type Deps struct {
	// Snapshots copies the database; required.
	Snapshots Snapshotter
	// Files does the file work under DATA_DIR; required.
	Files Files
	// Clock gives the run's time for retention; nil means clock.System.
	Clock clock.Clock
	// Location is DISPLAY_TZ, which places the daily start at 03:00 (ADR
	// 0025 decision 2); required.
	Location *time.Location
	// Logger receives the lines of ADR 0025 decision 8; nil means
	// slog.Default().
	Logger *slog.Logger
}

// Service runs the daily backup job (ADR 0025).
type Service struct {
	snaps  Snapshotter
	files  Files
	clock  clock.Clock
	offset time.Duration
	log    *slog.Logger
}

// New returns a Service on d. It refuses a missing Snapshots, Files or
// Location. The daily start's offset is fixed from Location's UTC offset
// at d.Clock.Now() (ADR 0025 decision 2, ADR 0006 §5).
func New(d Deps) (*Service, error) {
	switch {
	case d.Snapshots == nil:
		return nil, errors.New("backup: nil snapshots")
	case d.Files == nil:
		return nil, errors.New("backup: nil files")
	case d.Location == nil:
		return nil, errors.New("backup: nil location")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		snaps:  d.Snapshots,
		files:  d.Files,
		clock:  d.Clock,
		offset: dailyOffset(d.Clock.Now(), d.Location),
		log:    d.Logger,
	}, nil
}

// dailyOffset returns the offset from the Unix epoch that starts a 24 h
// period at 03:00 in loc, with loc's UTC offset at now (ADR 0025 decision
// 2, ADR 0006 §5): 20 h for Asia/Ho_Chi_Minh, 3 h for UTC.
func dailyOffset(now time.Time, loc *time.Location) time.Duration {
	_, secs := now.In(loc).Zone()
	off := (startHour - time.Duration(secs)*time.Second) % every
	if off < 0 {
		off += every
	}
	return off
}

// BackupKind returns the platform.backup job kind (ADR 0025 decision 2):
// every 24 h at 03:00 in the display time zone, one at a time, with the
// default attempts, delays and limit of ADR 0006 §4. Register it before
// the scheduler's Recover.
func (s *Service) BackupKind() jobs.Kind {
	return jobs.Kind{
		Name:        KindBackup,
		Handler:     s.run,
		Concurrency: 1,
		Every:       every,
		Offset:      s.offset,
	}
}
