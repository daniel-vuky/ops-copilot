package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// run is the platform.backup handler (ADR 0025 decision 3). In order it
// removes leftover .tmp directories, runs retention, checks whether the
// period's backup is done, checks free space, builds the backup and runs
// retention again. Only a failed first listing returns at once; every
// other failure is kept, the second retention still runs, and the run
// returns them all joined. A repeated delivery finds the backup done and
// builds nothing (ADR 0006 §1).
func (s *Service) run(ctx context.Context, job jobs.Job) error {
	if job.PeriodAt == nil {
		return jobs.Permanent(ErrNoPeriod)
	}
	name := formatName(*job.PeriodAt)
	now := s.clock.Now()
	start := time.Now()

	entries, err := s.files.ListBackups()
	if err != nil {
		return fmt.Errorf("backup %s: list backups: %w", name, err)
	}
	leftoverErrs, buildErr := s.removeLeftovers(name, entries)
	prune1 := s.prune(ctx, name, now)
	if buildErr == nil {
		buildErr = s.ensure(ctx, name, start)
	}
	prune2 := s.prune(ctx, name, now)

	errs := make([]error, 0, len(leftoverErrs)+3)
	errs = append(errs, buildErr)
	errs = append(errs, leftoverErrs...)
	errs = append(errs, prune1, prune2)
	return errors.Join(errs...)
}

// removeLeftovers removes every real directory in entries whose name is a
// backup time plus TmpSuffix (ADR 0025 decision 3). A failure on the
// run's own name+TmpSuffix is returned as buildErr, since the build cannot
// start over it; any other failure is collected and the loop goes on.
func (s *Service) removeLeftovers(name string, entries []Entry) (errs []error, buildErr error) {
	for _, e := range entries {
		if !e.Dir {
			continue
		}
		base, ok := strings.CutSuffix(e.Name, TmpSuffix)
		if !ok {
			continue
		}
		if _, ok := parseName(base); !ok {
			continue
		}
		if err := s.files.RemoveDir(e.Name); err != nil {
			err = fmt.Errorf("backup %s: remove leftover %s: %w", name, e.Name, err)
			if base == name {
				buildErr = err
			} else {
				errs = append(errs, err)
			}
		}
	}
	return errs, buildErr
}

// ensure builds the backup name unless it is already done (ADR 0025
// decision 3), after the free-space check of decision 7, and logs
// "backup written" (decision 8). start is when the run began. A done
// backup gets backups/ synced again: the attempt that renamed it may have
// failed on that sync. So when a previous attempt's Finish failed past the
// rename, the retry syncs backups/ and succeeds without logging "backup
// written", since the done path has no size or link count to log.
func (s *Service) ensure(ctx context.Context, name string, start time.Time) error {
	entries, err := s.files.ListBackups()
	if err != nil {
		return fmt.Errorf("backup %s: done check: %w", name, err)
	}
	for _, e := range entries {
		if e.Name == name && e.Complete {
			if err := s.files.SyncBackups(); err != nil {
				return fmt.Errorf("backup %s: sync backups: %w", name, err)
			}
			return nil
		}
	}

	free, err := s.files.FreeBytes()
	if err != nil {
		return fmt.Errorf("backup %s: free space: %w", name, err)
	}
	need, err := s.files.LiveBytes()
	if err != nil {
		return fmt.Errorf("backup %s: free space: %w", name, err)
	}
	if free < need {
		return fmt.Errorf("backup %s: free space: %d bytes available, %d needed", name, free, need)
	}

	size, linked, err := s.build(ctx, name)
	if err != nil {
		return err
	}
	s.log.InfoContext(ctx, "backup written",
		slog.String("name", name),
		slog.Int64("size_bytes", size),
		slog.Int("linked_files", linked),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return nil
}

// build writes the backup name in name+TmpSuffix and moves it to its final
// name (ADR 0025 decisions 3 to 5): the uploads are linked once before the
// database copy and once after. It returns the copy's size and the files
// linked by both passes. A failed step removes name+TmpSuffix before build
// returns.
func (s *Service) build(ctx context.Context, name string) (size int64, linked int, err error) {
	fail := func(step string, err error) error {
		err = fmt.Errorf("backup %s: %s: %w", name, step, err)
		if rmErr := s.files.RemoveDir(name + TmpSuffix); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("backup %s: remove partial: %w", name, rmErr))
		}
		return err
	}

	dbPath, err := s.files.Begin(name)
	if err != nil {
		return 0, 0, fail("begin", err)
	}
	first, err := s.files.LinkUploads(ctx, name)
	if err != nil {
		return 0, 0, fail("link uploads", err)
	}
	size, err = s.snaps.Snapshot(ctx, dbPath)
	if err != nil {
		return 0, 0, fail("snapshot", err)
	}
	second, err := s.files.LinkUploads(ctx, name)
	if err != nil {
		return 0, 0, fail("link uploads again", err)
	}
	if err := s.files.Finish(name); err != nil {
		return 0, 0, fail("finish", err)
	}
	return size, first + second, nil
}

// prune is retention (ADR 0025 decision 6, ADR 0005 decision 4). It
// retires every real directory under backups/ whose whole name is a time
// before now minus 14 days, except own and the newest complete backup, and
// removes every pre-migration snapshot whose name time is before that cut.
// Names that do not parse, future times and other entries are left. A
// failed listing or delete is collected and does not stop the rest; it
// logs "backups pruned" only when it deleted something.
func (s *Service) prune(ctx context.Context, own string, now time.Time) error {
	cut := now.Add(-keep)
	var errs []error
	var backups, snapshots int

	entries, err := s.files.ListBackups()
	if err != nil {
		errs = append(errs, fmt.Errorf("backup %s: retention: list backups: %w", own, err))
	}
	newest, hasNewest := newestComplete(entries, now)
	for _, e := range entries {
		if !e.Dir || e.Name == own || (hasNewest && e.Name == newest) {
			continue
		}
		t, ok := parseName(e.Name)
		if !ok || !t.Before(cut) {
			continue
		}
		if err := s.files.Retire(e.Name); err != nil {
			errs = append(errs, fmt.Errorf("backup %s: retention: delete backup %s: %w", own, e.Name, err))
			continue
		}
		backups++
	}

	names, err := s.files.ListSnapshots()
	if err != nil {
		errs = append(errs, fmt.Errorf("backup %s: retention: list snapshots: %w", own, err))
	}
	for _, n := range names {
		t, ok := parseSnapshotName(n)
		if !ok || !t.Before(cut) {
			continue
		}
		if err := s.files.RemoveSnapshot(n); err != nil {
			errs = append(errs, fmt.Errorf("backup %s: retention: delete snapshot %s: %w", own, n, err))
			continue
		}
		snapshots++
	}

	if backups > 0 || snapshots > 0 {
		s.log.InfoContext(ctx, "backups pruned",
			slog.Int("backups", backups),
			slog.Int("snapshots", snapshots))
	}
	return errors.Join(errs...)
}

// newestComplete returns the name of the complete backup in entries whose
// name parses to the latest time not after now (ADR 0025 decision 6). ok
// is false when there is none.
func newestComplete(entries []Entry, now time.Time) (name string, ok bool) {
	var latest time.Time
	for _, e := range entries {
		if !e.Complete {
			continue
		}
		t, parsed := parseName(e.Name)
		if !parsed || t.After(now) {
			continue
		}
		if !ok || t.After(latest) {
			name, latest, ok = e.Name, t, true
		}
	}
	return name, ok
}
