# Restore a backup

This runbook restores one daily backup of Ops Copilot ([ADR 0025](decisions/0025-set-conventions-for-daily-backups.md), decision 9). Restoring a pre-migration snapshot after a failed update follows [ADR 0005](decisions/0005-set-conventions-for-the-sqlite-store.md) decision 3 instead.

## What a backup is

Every day at 03:00 `DISPLAY_TZ` the binary writes a backup to `<DATA_DIR>/backups/<UTC time>/`: a copy of the database, `ops-copilot.db`, and `uploads/`, a hard-link copy of the upload folder. Backups are kept 14 days on the same volume; the newest complete backup is kept longer, so one is always left. Copying backups off the host is the host's job, not the binary's. The name time is the period start, 03:00 `DISPLAY_TZ` written in UTC (for example `20261218T200000Z` for `Asia/Ho_Chi_Minh`), not the moment of the snapshot, which can be later. A directory whose name ends in `.tmp` is not a backup: it is one being built or deleted. Pick a directory without `.tmp` that holds `ops-copilot.db`.

The image is distroless and has no shell, so the commands below run on the host, against the volume's directory, or in a helper container that mounts the volume. Each command writes the data directory as `"${DATA_DIR:?}"`, so it stops when the variable is not set. Set `DATA_DIR` to where the volume is seen (on the host, its directory; in a helper container, its mount point), and replace `<container>` with the Ops Copilot container and `<name>` with the backup's directory name, such as `20261218T200000Z`.

A helper container needs a shell and GNU coreutils (`cp -al`, `chown --reference`), for example:

```sh
docker run --rm -it -v <volume>:/data -e DATA_DIR=/data <image with a shell and GNU coreutils> sh
```

Run the commands as root (on the host, with `sudo`).

On a host set up by `install.sh` ([deployment notes](deploy.md)), the container is `ops-copilot` and the data directory is `/opt/ops-copilot/data`, unless you chose another directory with `--dir`. Open a root shell with `sudo -i` and set it there:

```sh
export DATA_DIR=/opt/ops-copilot/data
```

## Before you start

On a host set up by `install.sh`, first stop the timer, so that no update starts while you restore. An update that is already running must have ended too: the second command waits for it, at most 15 minutes. The third must say that there is no such file.

```sh
systemctl stop ops-copilot-update.timer
flock /opt/ops-copilot/state/lock true
ls /opt/ops-copilot/state/update
```

If `state/update` is there, an update was cut off, and the next run could put a snapshot over the backup you restore. Finish it first with `systemctl start ops-copilot-update.service`, then run the `ls` again, and go on only when the file is gone. The run ends as failed whenever it went back to the previous image, also when it finished; what it did, and what to do when the file stays, is in [the deployment notes](deploy.md#when-something-is-wrong).

Check that the backup holds `ops-copilot.db` and that the volume has room for one more copy of it. Step 2 removes the live database's `-wal` file, which can hold its latest changes, before step 3 copies the backup; if step 3 then fails, those changes are lost and the backup is not in place.

```sh
ls -l "${DATA_DIR:?}/backups/<name>/ops-copilot.db"
df -h "${DATA_DIR:?}"
```

## Steps

1. Stop the container. Nothing may write to `DATA_DIR` while you restore.

   ```sh
   docker stop <container>
   ```

2. Remove the database's `-wal` and `-shm` files. They belong to the database you replace and must not be applied to the backup.

   ```sh
   rm -f "${DATA_DIR:?}/ops-copilot.db-wal" "${DATA_DIR:?}/ops-copilot.db-shm"
   ```

3. Copy the backup's `ops-copilot.db` to a temporary name in `DATA_DIR`, then rename it over the database. Copy, do not move: the backup stays whole. `cp -p` keeps the backup's mode `0600` from the moment the copy is created. The new file has the owner of the database it replaces and mode `0600`.

   ```sh
   cp -p "${DATA_DIR:?}/backups/<name>/ops-copilot.db" "${DATA_DIR:?}/ops-copilot.db.restore"
   chown --reference="${DATA_DIR:?}/ops-copilot.db" "${DATA_DIR:?}/ops-copilot.db.restore"
   chmod 0600 "${DATA_DIR:?}/ops-copilot.db.restore"
   mv "${DATA_DIR:?}/ops-copilot.db.restore" "${DATA_DIR:?}/ops-copilot.db"
   ```

   If the database is gone, give the file the user the container runs as (`65532:65532` in the published images) with `chown 65532:65532` instead of `--reference`.

4. Replace `uploads/` with a hard-link copy of the backup's `uploads/`. For a backup brought from another machine, use a plain copy (`cp -a` in place of `cp -al`). `uploads/` and each `<hh>/` in it must be real directories with mode `0700` and the database's owner.

   ```sh
   rm -rf "${DATA_DIR:?}/uploads"
   cp -al "${DATA_DIR:?}/backups/<name>/uploads" "${DATA_DIR:?}/uploads"
   find "${DATA_DIR:?}/uploads" -type d -exec chmod 0700 {} +
   find "${DATA_DIR:?}/uploads" -type f -exec chmod 0600 {} +
   chown -R --reference="${DATA_DIR:?}/ops-copilot.db" "${DATA_DIR:?}/uploads"
   ```

   Each file must have mode `0600` ([ADR 0008](decisions/0008-set-conventions-for-documents.md) §1). After `cp -al` the file `chmod` and the `chown -R` change nothing, since the links already have that mode and the database's owner; they are needed after `cp -a`.

   The binary recreates `.tmp/`.

5. Start the container. If you restore to get back what retention deleted, first set the longer period and start the container with `docker compose up -d` instead, as described in [After a restore](#after-a-restore).

   ```sh
   docker start <container>
   ```

   It opens the restored database and applies any migration the image has and the backup lacks, after writing a pre-migration snapshot.

## After a restore

- On a host set up by `install.sh`, start the timer again once the container answers `/healthz`: `systemctl start ops-copilot-update.timer`.
- The backup's name time is its period start, not the moment of the snapshot. The snapshot can be later (a host that was down at 03:00, a retried run), so changes made after the name time may be in it.
- Jobs that were queued in the backup run again, so a notification may be sent twice.
- Retention deletes from the restored database again whatever is older than its period ([ADR 0032](decisions/0032-set-conventions-for-retention.md)): right after the first start, or at the next 02:00 `DISPLAY_TZ` when the backup already holds the current day's run. To keep the rows you want back, set their period in `ops-copilot.env` **before you start the container**, to more days than the rows are old: `INVESTIGATION_RETENTION_DAYS`, `WEBHOOK_PAYLOAD_RETENTION_DAYS` or `TOKEN_RETENTION_DAYS`. `docker start` does not read that file again, so in step 5 run `cd /opt/ops-copilot && docker compose up -d` instead.
- Revocations made after the backup must be made again: sessions, OAuth tokens and API keys revoked since then are valid again ([ADR 0005](decisions/0005-set-conventions-for-the-sqlite-store.md), Consequences). Revoke them again.
- A backup with a schema newer than the image is refused at start ([ADR 0001](decisions/0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §3). Run the image that wrote the backup, or a newer one.
- A document uploaded while the backup ran may have no file in it ([ADR 0025](decisions/0025-set-conventions-for-daily-backups.md), Consequences). Opening that document fails; upload it again.
