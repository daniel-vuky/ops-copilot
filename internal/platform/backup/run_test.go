package backup

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// TestBackupKind checks ADR 0025 decision 2: the kind's name, its 24 h
// period starting at 03:00 in the display zone, one running slot and the
// default attempts and limit.
func TestBackupKind(t *testing.T) {
	t.Parallel()

	hcm, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	for _, tc := range []struct {
		loc  *time.Location
		want time.Duration
	}{
		{hcm, 20 * time.Hour},
		{time.UTC, 3 * time.Hour},
		{time.FixedZone("minus5", -5*3600), 8 * time.Hour},
	} {
		t.Run(tc.loc.String(), func(t *testing.T) {
			t.Parallel()
			f := newFakeFiles()
			s, err := New(Deps{
				Snapshots: &fakeSnapshotter{files: f},
				Files:     f,
				Clock:     fixedClock(clockTime),
				Location:  tc.loc,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			k := s.BackupKind()
			if k.Name != "platform.backup" || k.Every != 24*time.Hour || k.Offset != tc.want ||
				k.Concurrency != 1 || k.Timeout != 0 || k.Retry != nil || k.NoRetry ||
				k.MaxWaiting != 0 || k.OnFailed != nil || k.PeriodKey != "" || k.Handler == nil {
				t.Errorf("BackupKind = %+v, want offset %v", k, tc.want)
			}
		})
	}
}

// TestNewRefusesMissingDeps checks that every required dependency is
// required, so a wiring mistake fails at start.
func TestNewRefusesMissingDeps(t *testing.T) {
	t.Parallel()

	full := func() Deps {
		f := newFakeFiles()
		return Deps{Snapshots: &fakeSnapshotter{files: f}, Files: f, Location: time.UTC}
	}
	for name, mutate := range map[string]func(*Deps){
		"snapshots": func(d *Deps) { d.Snapshots = nil },
		"files":     func(d *Deps) { d.Files = nil },
		"location":  func(d *Deps) { d.Location = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := full()
			mutate(&d)
			if _, err := New(d); err == nil {
				t.Errorf("New without %s: no error", name)
			}
		})
	}
	if _, err := New(full()); err != nil {
		t.Errorf("New with default clock and logger: %v", err)
	}
}

// ctxKey marks the job's ctx so the test can see it reach the ports.
type ctxKey struct{}

// TestRunOrder checks ADR 0025 decision 3's run order and decision 8's
// "backup written" line on a run with nothing to remove or delete.
func TestRunOrder(t *testing.T) {
	t.Parallel()

	f := newFakeFiles()
	f.free, f.live = 100, 10
	f.links = []int{2, 1}
	e := newEnv(t, f, clockTime)
	ctx := context.WithValue(t.Context(), ctxKey{}, "job")

	if err := e.svc.run(ctx, jobAt(period)); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := []string{
		"ListBackups",
		"ListBackups", "ListSnapshots",
		"ListBackups",
		"FreeBytes", "LiveBytes",
		"Begin(" + ownName + ")",
		"LinkUploads(" + ownName + ")",
		"Snapshot(" + fakeDBPath(ownName) + ")",
		"LinkUploads(" + ownName + ")",
		"Finish(" + ownName + ")",
		"ListBackups", "ListSnapshots",
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls =\n%q\nwant\n%q", f.calls, want)
	}
	if e.snap.path != fakeDBPath(ownName) {
		t.Errorf("Snapshot path = %q, want %q", e.snap.path, fakeDBPath(ownName))
	}
	if e.snap.ctx == nil || e.snap.ctx.Value(ctxKey{}) != "job" {
		t.Errorf("Snapshot did not get the job's ctx")
	}
	if len(f.linkCtx) != 2 {
		t.Errorf("LinkUploads got %d ctxs, want 2", len(f.linkCtx))
	}
	for i, c := range f.linkCtx {
		if c == nil || c.Value(ctxKey{}) != "job" {
			t.Errorf("LinkUploads call %d did not get the job's ctx", i+1)
		}
	}

	lines := e.logLines(t, "backup written")
	if len(lines) != 1 {
		t.Fatalf("backup written lines = %d, want 1 (log %s)", len(lines), e.logs)
	}
	l := lines[0]
	if l["name"] != ownName || l["size_bytes"] != float64(e.snap.size) || l["linked_files"] != float64(3) {
		t.Errorf("backup written = %v, want name %s, size_bytes %d, linked_files 3", l, ownName, e.snap.size)
	}
	if _, ok := l["duration_ms"].(float64); !ok {
		t.Errorf("backup written has no numeric duration_ms: %v", l)
	}
	if got := e.logLines(t, "backups pruned"); len(got) != 0 {
		t.Errorf("backups pruned logged with nothing deleted: %v", got)
	}
}

// TestRunWithoutPeriodIsPermanent checks ADR 0025 decision 3: a job
// without a period start fails for good and touches nothing.
func TestRunWithoutPeriodIsPermanent(t *testing.T) {
	t.Parallel()

	f := newFakeFiles()
	e := newEnv(t, f, clockTime)
	err := e.svc.run(t.Context(), jobs.Job{ID: 1, Kind: KindBackup, Attempt: 1, MaxAttempts: 3})
	if !reflect.DeepEqual(err, jobs.Permanent(ErrNoPeriod)) {
		t.Errorf("run = %v, want jobs.Permanent(ErrNoPeriod)", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %q, want none", f.calls)
	}
}

// TestRunSkipsDoneBackup checks ADR 0025 decision 3's done check: a
// complete backup under the run's name is not built again, an incomplete
// one is not taken as done.
func TestRunSkipsDoneBackup(t *testing.T) {
	t.Parallel()

	t.Run("complete", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles(Entry{Name: ownName, Dir: true, Complete: true})
		e := newEnv(t, f, clockTime)
		if err := e.svc.run(t.Context(), jobAt(period)); err != nil {
			t.Fatalf("run: %v", err)
		}
		for _, c := range []string{"FreeBytes", "LiveBytes", "Begin", "Snapshot", "LinkUploads", "Finish"} {
			if f.has(c) {
				t.Errorf("calls hold %s: %q", c, f.calls)
			}
		}
		if n := f.count("ListSnapshots"); n != 2 {
			t.Errorf("retention ran %d times, want 2", n)
		}
		if got := e.logLines(t, "backup written"); len(got) != 0 {
			t.Errorf("backup written logged for a done backup: %v", got)
		}
		// The done check's listing is the third; backups/ is synced right
		// after it, in case the attempt that renamed the backup failed to.
		if i := f.index("SyncBackups"); i < 1 || f.calls[i-1] != "ListBackups" || f.count("SyncBackups") != 1 {
			t.Errorf("calls = %q, want one SyncBackups right after the done check", f.calls)
		}
	})
	t.Run("sync fails", func(t *testing.T) {
		t.Parallel()
		errSync := errors.New("fake sync failure")
		f := newFakeFiles(Entry{Name: ownName, Dir: true, Complete: true})
		f.fail["SyncBackups"] = errSync
		e := newEnv(t, f, clockTime)
		err := e.svc.run(t.Context(), jobAt(period))
		prefix := "backup " + ownName + ": sync backups: "
		if !errors.Is(err, errSync) || !strings.HasPrefix(err.Error(), prefix) {
			t.Errorf("run = %v, want it to start %q and wrap the fake error", err, prefix)
		}
		if f.has("Begin") || f.has("RemoveDir") || f.has("Retire") {
			t.Errorf("a failed sync touched the backup: %q", f.calls)
		}
		if n := f.count("ListSnapshots"); n != 2 {
			t.Errorf("retention ran %d times, want 2", n)
		}
	})
	t.Run("not complete", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles(Entry{Name: ownName, Dir: true})
		e := newEnv(t, f, clockTime)
		_ = e.svc.run(t.Context(), jobAt(period))
		if f.count("Begin("+ownName+")") != 1 {
			t.Errorf("Begin not called for an incomplete backup: %q", f.calls)
		}
	})
}

// TestRunRemovesLeftoverTmp checks ADR 0025 decision 3: real directories
// named a time plus .tmp are removed first, nothing else is, and a failed
// removal fails the run without stopping it, unless it is the run's own.
func TestRunRemovesLeftoverTmp(t *testing.T) {
	t.Parallel()

	t.Run("removes only leftovers", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles(
			Entry{Name: "20261201T200000Z.tmp", Dir: true},
			Entry{Name: "notes.tmp", Dir: true},
			Entry{Name: "20261202T200000Z.tmp"},
			Entry{Name: "20261203T200000Z.tmpx", Dir: true},
		)
		e := newEnv(t, f, clockTime)
		if err := e.svc.run(t.Context(), jobAt(period)); err != nil {
			t.Fatalf("run: %v", err)
		}
		var removed []string
		for _, c := range f.calls {
			if strings.HasPrefix(c, "RemoveDir(") {
				removed = append(removed, c)
			}
		}
		if want := []string{"RemoveDir(20261201T200000Z.tmp)"}; !slices.Equal(removed, want) {
			t.Errorf("removed = %q, want %q", removed, want)
		}
		if f.index("RemoveDir(20261201T200000Z.tmp)") != 1 {
			t.Errorf("leftover not removed right after the first listing: %q", f.calls)
		}
		for _, n := range []string{"notes.tmp", "20261202T200000Z.tmp", "20261203T200000Z.tmpx"} {
			if _, ok := f.entries[n]; !ok {
				t.Errorf("%s was removed", n)
			}
		}
	})

	t.Run("another leftover fails", func(t *testing.T) {
		t.Parallel()
		errRemove := errors.New("remove failed")
		f := newFakeFiles(
			Entry{Name: "20261201T200000Z.tmp", Dir: true},
			Entry{Name: "20261202T200000Z.tmp", Dir: true},
		)
		f.fail["RemoveDir(20261201T200000Z.tmp)"] = errRemove
		e := newEnv(t, f, clockTime)
		err := e.svc.run(t.Context(), jobAt(period))
		if !errors.Is(err, errRemove) || !strings.Contains(err.Error(), "backup "+ownName+": remove leftover 20261201T200000Z.tmp: ") {
			t.Errorf("run = %v, want it to wrap the remove error of 20261201T200000Z.tmp", err)
		}
		if f.count("RemoveDir(20261202T200000Z.tmp)") != 1 {
			t.Errorf("leftover after a failed one not removed: %q", f.calls)
		}
		if f.count("Begin("+ownName+")") != 1 || f.count("Finish("+ownName+")") != 1 {
			t.Errorf("backup not built: %q", f.calls)
		}
		if n := f.count("ListSnapshots"); n != 2 {
			t.Errorf("retention ran %d times, want 2", n)
		}
	})

	t.Run("own leftover fails", func(t *testing.T) {
		t.Parallel()
		errRemove := errors.New("remove failed")
		f := newFakeFiles(Entry{Name: ownName + ".tmp", Dir: true})
		f.fail["RemoveDir("+ownName+".tmp)"] = errRemove
		e := newEnv(t, f, clockTime)
		err := e.svc.run(t.Context(), jobAt(period))
		if !errors.Is(err, errRemove) || !strings.Contains(err.Error(), "backup "+ownName+": remove leftover "+ownName+".tmp: ") {
			t.Errorf("run = %v, want it to wrap the remove error of %s.tmp", err, ownName)
		}
		if f.has("Begin") || f.has("FreeBytes") {
			t.Errorf("run went on to build: %q", f.calls)
		}
		if n := f.count("ListSnapshots"); n != 2 {
			t.Errorf("retention ran %d times, want 2", n)
		}
	})
}

// TestRetention checks ADR 0025 decision 6: what is deleted and what is
// left under backups/ and snapshots/, and the "backups pruned" line.
func TestRetention(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	f := newFakeFiles(
		Entry{Name: "20261205T195959Z", Dir: true, Complete: true}, // 14 d + 1 s: deleted
		Entry{Name: "20261129T200000Z", Dir: true},                 // incomplete, 20 d: deleted
		Entry{Name: "20261205T200000Z", Dir: true, Complete: true}, // exactly 14 d: kept
		Entry{Name: "20261225T200000Z", Dir: true, Complete: true}, // future: kept
		Entry{Name: "20261218T200000Z", Dir: true, Complete: true}, // newer complete
		Entry{Name: ownName, Dir: true},                            // own: kept
		Entry{Name: "20261101T200000Z"},                            // not a directory: kept
		Entry{Name: "junk", Dir: true},                             // does not parse: kept
	)
	f.snaps = []string{
		"pre-migration-v1-to-v2-20261204T200000Z.db",     // 15 d: deleted
		"pre-migration-v2-to-v3-20261205T200000Z.db",     // exactly 14 d: kept
		"pre-migration-v3-to-v4-20261225T200000Z.db",     // future: kept
		"pre-migration-v1-to-v2-20261101T000000Z.db.tmp", // does not parse: kept
	}
	e := newEnv(t, f, now)

	if err := e.svc.prune(t.Context(), ownName, now); err != nil {
		t.Fatalf("prune: %v", err)
	}
	var deleted []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "Retire(") || strings.HasPrefix(c, "RemoveSnapshot(") || strings.HasPrefix(c, "RemoveDir(") {
			deleted = append(deleted, c)
		}
	}
	want := []string{
		"Retire(20261129T200000Z)",
		"Retire(20261205T195959Z)",
		"RemoveSnapshot(pre-migration-v1-to-v2-20261204T200000Z.db)",
	}
	if !slices.Equal(deleted, want) {
		t.Errorf("deleted = %q, want %q", deleted, want)
	}
	lines := e.logLines(t, "backups pruned")
	if len(lines) != 1 || lines[0]["backups"] != float64(2) || lines[0]["snapshots"] != float64(1) {
		t.Errorf("backups pruned lines = %v, want one with backups=2 snapshots=1", lines)
	}

	if err := e.svc.prune(t.Context(), ownName, now); err != nil {
		t.Fatalf("second prune: %v", err)
	}
	if got := e.logLines(t, "backups pruned"); len(got) != 1 {
		t.Errorf("backups pruned lines after a prune with nothing to delete = %d, want still 1", len(got))
	}
}

// TestRetentionKeepsOwnBackup checks ADR 0025 decision 6: a run never
// deletes its own backup, however old its name.
func TestRetentionKeepsOwnBackup(t *testing.T) {
	t.Parallel()

	old := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	own := "20261120T200000Z"
	f := newFakeFiles(
		Entry{Name: own, Dir: true, Complete: true},
		Entry{Name: "20261218T200000Z", Dir: true, Complete: true},
	)
	e := newEnv(t, f, time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC))
	if err := e.svc.run(t.Context(), jobAt(old)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if f.has("Retire(" + own + ")") {
		t.Errorf("own backup retired: %q", f.calls)
	}
	if n := f.count("ListSnapshots"); n != 2 {
		t.Errorf("retention ran %d times, want 2", n)
	}
}

// TestRetentionKeepsNewestComplete checks ADR 0025 decision 6: the newest
// complete backup stays past 14 days until a newer one is complete.
func TestRetentionKeepsNewestComplete(t *testing.T) {
	t.Parallel()

	f := newFakeFiles(
		Entry{Name: "20261101T200000Z", Dir: true, Complete: true},
		Entry{Name: "20261120T200000Z", Dir: true, Complete: true},
		Entry{Name: "20261210T200000Z", Dir: true},
		Entry{Name: "20261225T200000Z", Dir: true, Complete: true}, // future
	)
	e := newEnv(t, f, clockTime)
	if err := e.svc.run(t.Context(), jobAt(period)); err != nil {
		t.Fatalf("run: %v", err)
	}
	begin := f.index("Begin(" + ownName + ")")
	finish := f.index("Finish(" + ownName + ")")
	if begin < 0 || finish < 0 {
		t.Fatalf("backup not built: %q", f.calls)
	}
	if i := f.index("Retire(20261101T200000Z)"); i < 0 || i > begin {
		t.Errorf("old backup not retired by the first retention: %q", f.calls)
	}
	if i := f.index("Retire(20261120T200000Z)"); i < finish {
		t.Errorf("newest complete backup retired before a newer one was complete: %q", f.calls)
	}
	if f.has("Retire(20261210T200000Z)") {
		t.Errorf("recent incomplete backup retired: %q", f.calls)
	}
	if f.has("Retire(20261225T200000Z)") {
		t.Errorf("future backup retired: %q", f.calls)
	}
}

// TestRetentionFailureDoesNotStopBuild checks ADR 0025 decision 6: a
// failed delete or listing does not stop the build, and the run fails with
// it after the second retention.
func TestRetentionFailureDoesNotStopBuild(t *testing.T) {
	t.Parallel()

	errFake := errors.New("fake failure")
	oldSnap := "pre-migration-v1-to-v2-20261101T000000Z.db"
	for _, tc := range []struct {
		name   string
		inject string
		want   string
	}{
		{"retire", "Retire", "backup " + ownName + ": retention: delete backup 20261101T200000Z: "},
		{"list backups", "ListBackups#2", "backup " + ownName + ": retention: list backups: "},
		{"list snapshots", "ListSnapshots", "backup " + ownName + ": retention: list snapshots: "},
		{"remove snapshot", "RemoveSnapshot", "backup " + ownName + ": retention: delete snapshot " + oldSnap + ": "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeFiles(
				Entry{Name: "20261101T200000Z", Dir: true, Complete: true},
				Entry{Name: "20261102T200000Z", Dir: true, Complete: true},
				Entry{Name: "20261218T200000Z", Dir: true, Complete: true},
			)
			f.snaps = []string{oldSnap}
			f.fail[tc.inject] = errFake
			e := newEnv(t, f, clockTime)
			err := e.svc.run(t.Context(), jobAt(period))
			if !errors.Is(err, errFake) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("run = %v, want it to wrap the fake error and contain %q", err, tc.want)
			}
			for _, c := range []string{"Begin", "LinkUploads", "Snapshot", "Finish"} {
				if !f.has(c) {
					t.Errorf("calls lack %s: %q", c, f.calls)
				}
			}
			if n := f.count("ListSnapshots"); n != 2 {
				t.Errorf("retention ran %d times, want 2", n)
			}
			if tc.name == "retire" {
				for _, c := range []string{"Retire(20261101T200000Z)", "Retire(20261102T200000Z)"} {
					if f.count(c) != 2 {
						t.Errorf("%s called %d times, want once per retention: %q", c, f.count(c), f.calls)
					}
				}
			}
			if tc.name == "remove snapshot" {
				lines := e.logLines(t, "backups pruned")
				if len(lines) == 0 {
					t.Fatalf("no backups pruned line (log %s)", e.logs)
				}
				for _, l := range lines {
					if l["snapshots"] != float64(0) {
						t.Errorf("backups pruned = %v, want snapshots 0 after a failed delete", l)
					}
				}
			}
		})
	}
}

// TestFreeSpace checks ADR 0025 decision 7: the build needs free space of
// at least the live database plus its -wal file.
func TestFreeSpace(t *testing.T) {
	t.Parallel()

	t.Run("short", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles()
		f.free, f.live = 9, 10
		e := newEnv(t, f, clockTime)
		err := e.svc.run(t.Context(), jobAt(period))
		if err == nil || !strings.Contains(err.Error(), "backup "+ownName+": free space: 9 bytes available, 10 needed") {
			t.Errorf("run = %v, want the free space error", err)
		}
		if f.has("Begin") {
			t.Errorf("Begin called without free space: %q", f.calls)
		}
		if n := f.count("ListSnapshots"); n != 2 {
			t.Errorf("retention ran %d times, want 2", n)
		}
	})
	t.Run("exact", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles()
		f.free, f.live = 10, 10
		e := newEnv(t, f, clockTime)
		if err := e.svc.run(t.Context(), jobAt(period)); err != nil {
			t.Errorf("run: %v", err)
		}
		if !f.has("Begin") {
			t.Errorf("Begin not called with exactly enough space: %q", f.calls)
		}
	})
}

// TestRunStepErrors checks ADR 0025 decision 8's error prefix for the
// steps before the build, and that only the first listing returns at once.
func TestRunStepErrors(t *testing.T) {
	t.Parallel()

	errFake := errors.New("fake failure")
	for _, tc := range []struct {
		name   string
		inject string
		prefix string
	}{
		{"done check", "ListBackups#3", "backup " + ownName + ": done check: "},
		{"free bytes", "FreeBytes", "backup " + ownName + ": free space: "},
		{"live bytes", "LiveBytes", "backup " + ownName + ": free space: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeFiles()
			f.fail[tc.inject] = errFake
			e := newEnv(t, f, clockTime)
			err := e.svc.run(t.Context(), jobAt(period))
			if !errors.Is(err, errFake) || !strings.HasPrefix(err.Error(), tc.prefix) {
				t.Errorf("run = %v, want it to start %q and wrap the fake error", err, tc.prefix)
			}
			if f.has("Begin") {
				t.Errorf("Begin called: %q", f.calls)
			}
			if n := f.count("ListSnapshots"); n != 2 {
				t.Errorf("retention ran %d times, want 2", n)
			}
		})
	}

	t.Run("first listing", func(t *testing.T) {
		t.Parallel()
		f := newFakeFiles()
		f.fail["ListBackups#1"] = errFake
		e := newEnv(t, f, clockTime)
		err := e.svc.run(t.Context(), jobAt(period))
		prefix := "backup " + ownName + ": list backups: "
		if !errors.Is(err, errFake) || !strings.HasPrefix(err.Error(), prefix) {
			t.Errorf("run = %v, want it to start %q and wrap the fake error", err, prefix)
		}
		if want := []string{"ListBackups"}; !slices.Equal(f.calls, want) {
			t.Errorf("calls = %q, want %q", f.calls, want)
		}
	})
}

// TestBuildFailureRemovesTmp checks ADR 0025 decisions 3, 4 and 8: a
// failed build step removes the run's .tmp directory right after it, the
// error names the step, and retention still runs again.
func TestBuildFailureRemovesTmp(t *testing.T) {
	t.Parallel()

	errFake := errors.New("fake failure")
	tmp := "RemoveDir(" + ownName + ".tmp)"
	for _, tc := range []struct {
		step   string
		failed string // the failing call as logged
		inject func(f *fakeFiles, s *fakeSnapshotter)
	}{
		{"begin", "Begin(" + ownName + ")", func(f *fakeFiles, _ *fakeSnapshotter) { f.fail["Begin"] = errFake }},
		{"link uploads", "LinkUploads(" + ownName + ")", func(f *fakeFiles, _ *fakeSnapshotter) { f.fail["LinkUploads#1"] = errFake }},
		{"snapshot", "Snapshot(" + fakeDBPath(ownName) + ")", func(_ *fakeFiles, s *fakeSnapshotter) { s.err = errFake }},
		{"link uploads again", "LinkUploads(" + ownName + ")", func(f *fakeFiles, _ *fakeSnapshotter) { f.fail["LinkUploads#2"] = errFake }},
		{"finish", "Finish(" + ownName + ")", func(f *fakeFiles, _ *fakeSnapshotter) { f.fail["Finish"] = errFake }},
	} {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			f := newFakeFiles()
			e := newEnv(t, f, clockTime)
			tc.inject(f, e.snap)
			err := e.svc.run(t.Context(), jobAt(period))
			prefix := "backup " + ownName + ": " + tc.step + ": "
			if !errors.Is(err, errFake) || !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("run = %v, want it to start %q and wrap the fake error", err, prefix)
			}
			i := slices.Index(f.calls, tmp)
			if i < 1 || f.calls[i-1] != tc.failed {
				t.Errorf("calls = %q, want %s right after %s", f.calls, tmp, tc.failed)
			}
			if f.count(tmp) != 1 {
				t.Errorf("%s called %d times, want 1", tmp, f.count(tmp))
			}
			if n := f.count("ListSnapshots"); n != 2 {
				t.Errorf("retention ran %d times, want 2", n)
			}
			if got := e.logLines(t, "backup written"); len(got) != 0 {
				t.Errorf("backup written logged for a failed build: %v", got)
			}
		})
	}

	t.Run("snapshot and cleanup fail", func(t *testing.T) {
		t.Parallel()
		errRemove := errors.New("fake remove failure")
		f := newFakeFiles()
		f.fail[tmp] = errRemove
		e := newEnv(t, f, clockTime)
		e.snap.err = errFake
		err := e.svc.run(t.Context(), jobAt(period))
		if !errors.Is(err, errFake) || !errors.Is(err, errRemove) {
			t.Errorf("run = %v, want it to wrap both fake errors", err)
		}
		if err == nil || !strings.Contains(err.Error(), "snapshot: ") || !strings.Contains(err.Error(), "remove partial: ") {
			t.Errorf("run = %v, want it to name snapshot and remove partial", err)
		}
	})
}
