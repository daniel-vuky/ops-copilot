# 25. Set conventions for daily backups

Date: 2026-12-19

## Status

Accepted

Applies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §4, [0005](0005-set-conventions-for-the-sqlite-store.md) decision 4, [0006](0006-set-conventions-for-the-job-scheduler.md) §1, §4 and §5 and [0008](0008-set-conventions-for-documents.md) §1 ("Backups") without changing them. Settles the choice [0005](0005-set-conventions-for-the-sqlite-store.md) decision 2 leaves to this ticket: which connection runs the backup's `VACUUM INTO`. Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §3 and [0005](0005-set-conventions-for-the-sqlite-store.md) decision 1: the backup connection is a sixth, short-lived connection (the fifth that reads) that serves no request, binds no time and is in neither pool. Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §4: while no newer complete backup exists, the newest one is kept past 14 days.

## Context

0001 §4 makes backups a daily `VACUUM INTO` snapshot of the database plus a copy of the upload folder made with hard links, both kept 14 days on the volume. Copying the file of a running WAL database is not a backup, and moving backups off the machine is the host's job. 0005 decision 4 has the same job delete pre-migration snapshots whose name time is older than 14 days, and it says only this job deletes them. 0008 §1 says backups copy `uploads/` without `.tmp/`. 0006 makes delivery at least once, so the job must be idempotent.

[SU-10 #25](https://github.com/daniel-vuky/ops-copilot/issues/25) builds the job. The ADRs leave open:

1. where the code lives and when the job runs;
2. the folder layout and names on the volume, and how a partial backup is kept from looking complete;
3. which connection runs `VACUUM INTO`: 0005 decision 2 rules out a `Write`, and the four readers are opened with `query_only`, which SQLite refuses for `VACUUM INTO` ("attempt to write a readonly database");
4. how the upload copy stays consistent with the snapshot without the one uploads lock of 0008 §1, which belongs to the knowledge domain;
5. when old backups and snapshots are deleted, and what happens when backups keep failing or the volume is full;
6. what is logged, and where the restore steps live.

### Option A: Run `VACUUM INTO` on the writer connection, outside a `Write`

This is what the pre-migration snapshot does.

- Pro: no new connection; the same code path as the snapshot.
- Con: the one writer is held for the whole copy. Every `Write` waits up to 30 s and then fails with `ErrWriterBusy`, and alert ingest, which has 5 s (0015), answers 503 for the length of the backup. The database can reach several hundred MB (0010, Consequences).

### Option B: A dedicated read-only connection for each backup (chosen)

- Pro: in WAL mode a read transaction does not block the writer, so writes go on during the backup; the snapshot is the database at one commit. A connection opened with `mode=ro` and without `query_only` accepts `VACUUM INTO`. This was checked against the pinned `modernc.org/sqlite` while another connection held an open write transaction, and the copy did not hold the uncommitted row. SQLite clears the read-only flag for the attached target and keeps `query_only`, which is why a pool reader refuses it.
- Con: a sixth connection beside the writer and the four readers. While the backup runs, a checkpoint cannot pass its read snapshot, so the WAL file grows until the backup ends.

### Option C: Take the uploads lock for the whole backup

- Pro: the upload copy and the snapshot match exactly.
- Con: the lock is the knowledge domain's (0008 §1). The platform would import a domain, or the domain would export its lock, and every upload and delete would wait for the backup. Rejected for two link passes (decision 5), with the residual stated in the Consequences.

## Decision

1. **Code.**
   - The job lives in `internal/platform/backup`. It orchestrates names, order and retention against two ports.
   - The snapshot port is `Snapshot(ctx, path string) (sizeBytes int64, err error)`, implemented by `internal/platform/adapters/sqlite` (decision 4).
   - The file port does the file work under `DATA_DIR` and is implemented by `internal/platform/backup/adapters/localfs`.
   - `internal/platform/backup` imports neither adapter.

2. **Schedule.**
   - The job kind is `platform.backup`. It is recurring with a 24 h period starting at 03:00 in `DISPLAY_TZ`, using that zone's UTC offset at start (0006 §5).
   - It has one running slot, the default attempts and delays (3 attempts, 30 s then 2 min apart), and the default 15 min limit (0006 §4).
   - It cannot be queued by hand; no route or button starts it.

3. **Layout and names.**
   - Backups live in `<DATA_DIR>/backups/`, created with mode `0700` and set to `0700` when it exists.
   - Each backup is one directory `backups/<UTC time as 20060102T150405Z>/`, mode `0700`. It holds `ops-copilot.db` (mode `0600`) and `uploads/<hh>/<hash>`, with directories at mode `0700`.
   - The name time is the job's period start (`PeriodAt`). A job without one fails with a permanent error and writes nothing.
   - A name parses only when formatting its time again gives the same name.
   - A run that finds a real directory (not a symlink) under its final name, holding a regular `ops-copilot.db`, treats that backup as done and skips to retention. So a repeated delivery never writes a second backup for one period (0006 §1).
   - A backup is built in `backups/<name>.tmp/`. When it is complete, the database file and the backup's directories are synced, the directory is renamed to its final name, and `backups/` is synced. So a directory under a final name is always a whole backup.
   - Every run first removes any real directory under `backups/` whose name is a time plus `.tmp`. A failure to remove one other than the run's own does not stop the build; the run fails with that error after it has built its backup and run retention again. A run that fails removes its own `.tmp` directory before it returns; that also removes a `-journal` file `VACUUM INTO` left. A `.tmp` directory left by a crash stays until the next run, which can be up to a day after the attempts are used up.
   - `backups/`, `snapshots/`, `uploads/` and each `<hh>/` are checked without following symlinks; anything but a real directory fails the run. A missing `snapshots/` is not an error. An entry of `uploads/` named like an `<hh>` that is not a real directory fails the run; other entries are skipped.
   - A run does, in order: remove leftover `.tmp` directories, retention, the done check, the free-space check, the build, retention again.
   - The live database file and its `-wal` and `-shm` files are never copied.

4. **Snapshot connection (settles 0005 decision 2).**
   - `VACUUM INTO` runs on a connection opened for that one backup and closed after it.
   - The connection is opened read-only (`mode=ro`), with `busy_timeout` 5 s, and sets nothing else. It has no `query_only`.
   - It is never the writer, never a pool reader, and never inside a `Write`. It runs one constant statement, `VACUUM INTO ?`, with the path as a bound parameter, and it never leaves the adapter.
   - `Snapshot` refuses a path that exists. Otherwise it creates the file empty with mode `0600`, opens the connection and runs `VACUUM INTO`. It then syncs the file, closes the connection and returns the file's size.
   - On error the caller removes the `.tmp` directory.

5. **Uploads copy (applies 0008 §1).**
   - Uploads are copied by hard link, never by copying contents.
   - Only regular files whose path under `uploads/` is `<hh>/<hash>` are linked: `<hash>` is 64 lower-case hex characters and `<hh>` is its first two. `.tmp/` and anything else are skipped.
   - The layout is restated from 0008 §1. A test publishes a file through the uploads store and finds it in a backup.
   - The copy is made in two passes, one before `VACUUM INTO` and one after. Every file that a document live in the snapshot uses is in the copy, unless it was published after the first pass and removed before the second.
   - A name already linked by the first pass is skipped, and so is a file that disappears between listing and linking. Any other link error fails the backup, including the cross-device error of a `backups/` on another filesystem.
   - The uploads lock is not taken.

6. **Retention (applies 0001 §4 and 0005 decision 4).**
   - Retention runs at the start of every run, before the backup is built. It runs again after the backup is complete or a build fails.
   - It deletes backup directories under `backups/` and pre-migration snapshots under `snapshots/` whose name time is earlier than 14 × 24 h before the run's clock time.
   - It never deletes the newest complete backup, whatever its age: the real directory with the latest name time not after the run's clock time that holds a regular `ops-copilot.db`. A run never deletes its own backup. Pre-migration snapshots are deleted by name time alone.
   - Under `backups/` only real directories whose whole name is a time are deleted; under `snapshots/` only regular files with the 0005 decision 3 name. A name that does not parse, a name time in the future and every other entry are left alone. No symlink is followed.
   - A backup is deleted by renaming it to `<name>.tmp` first and then removing that directory. A leftover is removed by the next run (decision 3).
   - A failed delete does not stop the build. The run builds its backup, runs retention again, and then fails with that error. The retry finds the backup complete and deletes again.

7. **Free space.** A build fails before writing anything when the space available to the process on the filesystem that holds `backups/` is below the size of the live database file plus its `-wal` file. The reason is logged and retried like any failure. Retention has already run by then (decision 6).

8. **Logs and errors.**
   - A written backup logs `backup written` with its name, the database size in bytes, the number of linked files and the duration in ms.
   - Retention logs `backups pruned`, with the number of backups and snapshots deleted, only when it deleted something.
   - Errors are returned to the scheduler, which logs, stores and retries them (0006 §4 and §7). Each error is wrapped with the step and the backup name, so the reason survives the scrubber. Error text names paths under `DATA_DIR` and nothing else from the files: no upload content and no database rows.

9. **Restore.** The steps are written in `docs/restore-a-backup.md`:
   1. Stop the container.
   2. Remove the database's `-wal` and `-shm` files.
   3. Copy the backup's `ops-copilot.db` to a temporary name in `DATA_DIR`. Rename it over the database, owned by the user that owned the database it replaces, with mode `0600` (as 0005 decision 3).
   4. Replace `uploads/` with a hard-link copy of the backup's `uploads/`, or a plain copy when the backup comes from another machine. `uploads/` and each `<hh>/` must be real directories with mode `0700` and that owner. The binary recreates `.tmp/`.
   5. Start the container.

   The document also says:
   - A backup's name time is its period start, not the moment of the snapshot.
   - Jobs queued in the backup run again, so a notification may be sent twice.
   - Revocations made after the backup must be made again (0005, Consequences).
   - A backup with a schema newer than the image is refused at start (0001 §3).

   A test restores a backup this way and opens it with the store.

## Consequences

**Easier:**

- Writes, alert ingest and uploads go on while a backup runs.
- A repeated or retried delivery never leaves two backups for one day, and no partial backup sits under a final name.
- A full volume recovers: expired backups are deleted before the next one is built, and the newest complete backup always stays.
- Restoring is a directory copy plus a database copy, with written steps and a test.

**Harder:**

- Each backup holds a full copy of the database: up to 14 copies on the volume, since expired ones are deleted before a run builds its backup (15 only when that delete fails). At the 600 MB of text of 0010 that is about 8.4 GB, plus pre-migration snapshots. Linked uploads cost no extra data, but a file deleted from the library stays on disk until the last backup that links it is deleted.
- If backups fail for more than 14 days, only the newest complete backup is left.
- The WAL file can grow while a backup runs. It is cut back to `journal_size_limit` at the first write after a checkpoint that completes once the backup has ended.
- A document uploaded between the first link pass and the start of `VACUUM INTO`, then deleted or replaced before the second pass, is live in the snapshot with no file in the copy. Opening it after a restore fails, and the person uploads it again.
- `backups/` must be on the same filesystem as `uploads/`, which holds when both are under `DATA_DIR` on one volume. A bind mount that splits them makes every backup fail with a logged reason.
- A forward clock jump of more than 14 days makes one run delete every backup and snapshot but its own backup (0006 §5). That run's own backup has a future name, so it is left alone until real time passes it by 14 days, or it is removed by hand.
- A host down at 03:00 runs that day's backup when it comes back. A host down a whole day loses that day's backup (0006 §5).
