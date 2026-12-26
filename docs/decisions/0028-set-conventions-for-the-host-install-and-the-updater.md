# 28. Set conventions for the host install and the updater

Date: 2026-12-24

## Status

Amended by [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) and [0035](0035-refuse-an-update-when-data-or-claude-is-missing.md)

Applies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §1, §2, §3, §14 and §15, [0005](0005-set-conventions-for-the-sqlite-store.md) decision 3 ("Which one to restore", "How to restore"), [0006](0006-set-conventions-for-the-job-scheduler.md) §8, [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) decision 1 and [0024](0024-set-conventions-for-investigation-runs.md) decision 3 without changing them. Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §15: what "pinned by SHA" and "the running image" mean, and what happens when there is no previous image. Clarifies [0025](0025-set-conventions-for-daily-backups.md) decision 9: on a host set up by `install.sh`, the restore runbook first stops the update timer. Amends [0005](0005-set-conventions-for-the-sqlite-store.md) decisions 3 and 4: after a rollback the updater, too, deletes pre-migration snapshots (decision 8).

## Context

[0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §15 says that `deploy/install.sh` prepares a host and installs a systemd timer that follows a moving image tag and rolls back when `/healthz` does not answer within 60 s. [0005](0005-set-conventions-for-the-sqlite-store.md) decision 3 says which pre-migration snapshot a rollback restores and how. [SU-11 #26](https://github.com/daniel-vuky/ops-copilot/issues/26) builds them. The ADRs leave open:

1. where the files live on the host, and what a second run of the installer may change;
2. how the image is chosen from the investigator mode, and in what form it is pinned;
3. what the updater does when it is interrupted, when there is no previous image, or when someone stopped the container on purpose;
4. how a rollback clears the restart bound of 0005 decision 3, which 0005 leaves to this ticket;
5. which user does the restore. The updater runs as root, and the data directory is writable by the container's user, so a symlink planted there could turn a root copy into a write anywhere on the host.

Later tickets build on these choices: [UC-22 #39](https://github.com/daniel-vuky/ops-copilot/issues/39) adds the `cli` container's read-only root and credential mount to the compose file, and every ticket that adds a variable extends the env template.

### Option A: Shell scripts around `docker compose` (chosen)

- Pro: the host needs nothing but Docker with Compose, `bash`, `curl`, util-linux and systemd. The admin can read the whole updater and run each step by hand.
- Con: shell needs care with errors and quoting. `shellcheck` and tests that run the real scripts against a fake `docker` cover that.

### Option B: An updater subcommand in the Go binary

- Pro: typed code and Go tests.
- Con: the binary ships inside the image it replaces. The host would need its own copy, with its own update path and access to the Docker socket.

### Option C: A ready-made updater container (Watchtower)

- Pro: nothing to write.
- Con: it knows nothing of `/healthz`, the snapshot restore or the restart bound, it needs the Docker socket, and it is a second running container.

Daniel approved the recommended choices for this ticket, and the changes its review proposed, in advance.

## Decision

1. **Files on the host.** Everything lives in one install directory, by default `/opt/ops-copilot` (`install.sh --dir` changes it), owned by root with mode `0755`:

   | Path | Owner, mode | Written by |
   |---|---|---|
   | `compose.yaml`, `update.sh`, `snapshots.sh` | root, `0644` / `0755` | every run of `install.sh`, which replaces them |
   | `ops-copilot.env` | root, `0600` | `install.sh` only when missing, from `deploy/.env.example`; then the admin |
   | `.env` | root, `0644` | `install.sh` only when missing; then the admin, except the `OPS_COPILOT_IMAGE` line, which the updater writes |
   | `data/` | `65532:65532`, `0700` | the container; it is the data volume, mounted at `/data` |
   | `state/` | root, `0700` | the updater (decision 6) |

   - `ops-copilot.env` holds the binary's configuration, secrets included. `.env` holds only what Compose fills into `compose.yaml` and no secret: `OPS_COPILOT_IMAGE` (the pinned image), `OPS_COPILOT_REGISTRY` (default `ghcr.io/daniel-vuky`) and `OPS_COPILOT_BIND` (an IPv4 address and a port, default `127.0.0.1:8080`).
   - Changes of the admin to the container go in `compose.override.yaml`, which Compose reads by itself and `install.sh` never touches.
   - Every file a script writes in the install directory or `state/` is written to a temporary file beside it, synced and renamed, so it is never half written and a running script is never overwritten in place.
   - The units `ops-copilot-update.service` and `ops-copilot-update.timer` go in `/etc/systemd/system`. The timer fires every 5 minutes. The service needs `docker.service` and is stopped after 15 minutes, so a hung pull cannot block later runs.
2. **The installer** runs as root from a checkout of the repository and can be run again at any time.
   - It first checks what it needs and changes nothing when something is missing: Docker, neither rootless nor with `userns-remap`; Compose 2.30 or later; `bash`, `curl`, `flock`, `setpriv` and `systemctl`; an amd64 host.
   - It takes the updater's lock, waiting for a running update, and stops with a message while an update is pending (decision 6).
   - It does not judge the configuration beyond this: while `PUBLIC_URL`, `GOOGLE_CLIENT_ID` or `GOOGLE_CLIENT_SECRET` is empty, or both `ALLOWED_EMAILS` and `ALLOWED_DOMAINS` are, it writes the files, says what to fill in and does not start the timer. Run again with them set, it checks the files with `docker compose config --quiet`, with the moving tag as the image when `.env` names none. Then it releases the lock, enables the timer and starts the service once with `systemctl start`, so the first update runs as every later one does, and reports its result.
3. **The compose file** has one service with the fixed container name `ops-copilot`, so a second container cannot start beside it (0001 §1).
   - The configuration is read with `env_file` in `format: raw`, so a `$` or a quote in a secret reaches the binary unchanged. `DATA_DIR` and `LISTEN_ADDR` are fixed by the compose file, because the mount and the published port depend on them.
   - The port is published on `127.0.0.1` by default. TLS stays with the proxy in front (0001 §2).
   - The container has no capabilities, `no-new-privileges`, `restart: unless-stopped`, the default 10 s stop grace (0006 §8) and size-limited logs.
   - Both images use this one file. A setting that only one image needs is applied to both and must be harmless for the other; a compose file per mode needs a new ADR.
4. **The env template** is `deploy/.env.example`. It lists every variable `config.Load` reads, plus the standard proxy variables, each optional one commented out with its default, and no secret value. `DATA_DIR` and `LISTEN_ADDR` are listed as fixed by `compose.yaml`, and a note says that `MCPGODEBUG` stays unset (0014 decision 1). A test compares the template with `config.Load`, so a ticket that adds a variable must extend it.
5. **Which image.** The updater derives it from `INVESTIGATOR` in `ops-copilot.env`: `cli` gives `ops-copilot-cli:main-cli`; `api` or empty gives `ops-copilot:main`; any other value stops the run with nothing changed. So a mode is changed in one place, and the next run replaces the image.
   - The scripts read a value as Compose does in `format: raw`: whitespace before the key is dropped; the value is everything after the first `=`, with quotes, `$`, `#` and trailing blanks kept and a trailing carriage return dropped; the last line with the key wins; a line without `=` sets nothing. They never `source` an env file.
   - "Pinned by SHA" means by the SHA-256 digest of the image manifest: `<registry>/<name>@sha256:<64 hex>`. The commit SHA tag names the same image, but a tag can be moved and a digest cannot. The updater logs the commit from the image's revision label when that is 40 hex characters.
   - "The running image" is the image reference the container `ops-copilot` was created with, and it is the previous image of the next update.
6. **One update.**
   1. **Lock.** A run takes the lock or, when another run holds it, ends with success.
   2. **Pending update.** If `state/update` exists, the run finishes that update first, as the table below says. A state file that does not parse stops the run with nothing changed.
   3. **Container state.** `exited` or `paused` means someone stopped it, for example to restore a backup: the updater does nothing, and the run fails only while `state/failed` exists. No container while `.env` names an image means someone removed it: the same. `created` means a failed start: the updater runs `docker compose up -d` again, fails unless `/healthz` answers, and goes on if it does. `dead` means Docker could not remove it: the run fails. No container and no image in `.env` is the first install.
   4. **Compare.** It pulls the moving tag and reads the digest from the pull. If the running image has it, the run ends with success. If `state/failed` names it, the run logs one line and fails, so the unit stays failed until a good image arrives or the admin deletes that file.
   5. **Prepare.** It pulls the image again by digest, so the image stays on the host under its own reference when the tag moves on. It runs `docker compose config --quiet` with the new image; if that fails, the env or compose file is wrong and not the image, so the run fails with nothing changed.
   6. **Start.** It writes `state/update`, sets `OPS_COPILOT_IMAGE`, runs `docker compose up -d` and asks `http://<OPS_COPILOT_BIND>/healthz` every 2 s, each time for at most 2 s, until it answers `200` with exactly `ok`. After 30 requests, or 60 s of the host's uptime since `up -d` returned, whichever is first, the image has failed. The time it took is logged.
   7. **Success.** It removes the images named in `state/previous` and `state/failed`, except the one now running and the one just replaced, records the replaced image in `state/previous`, and removes `state/failed`, then `state/update`. An image that cannot be removed is only logged.

   `state/update` holds the phase, the new image, the previous image (or none) and the UTC second at which the new image was first started, the time 0005 decision 3 compares snapshot names with. A resumed run keeps that second.

   | Phase | Written | A run that finds it |
   |---|---|---|
   | `start` | before `.env` changes | sets the new image, runs `up -d`, waits for `/healthz`; then success or rollback |
   | `rollback` | right after `state/failed`, before the container is stopped | stops the container and restores; safe to repeat, since nothing runs meanwhile |
   | `restored` | after the restore, or after finding no snapshot, and before the previous image starts | starts the previous image and waits; it never restores again |

   `state/update` is removed when the new image answers, when the previous image has answered or failed to answer once, and when there is no previous image. Only a stop or a restore that failed leaves it for the next run. It is always the last file of an update to go: in a rollback, after the snapshots are cleared (decision 8).

   **No previous image.** When the first image does not answer, there is nothing to go back to. The updater leaves it in place, says so and fails; `state/failed` is not written. The admin fixes the configuration and runs `docker compose up -d`.
7. **Rollback.** When the new image does not answer in time, or `docker compose up` fails, the updater:
   1. writes the last 50 lines of the container's log to its own output;
   2. writes `state/failed` (the image and the time), then the phase `rollback`;
   3. stops the container; no container counts as stopped. If it cannot, the run ends there and touches no file in `data/`;
   4. restores the snapshot 0005 decision 3 selects, if there is one, in the way that decision says, and writes the phase `restored`;
   5. starts the previous image and waits for `/healthz` as before;
   6. fails, whatever the previous image answered.

   A restore first checks that the volume has room for the copy. It refuses when a candidate's name time is later than the host's clock, because the times can then not be trusted. A restore that fails leaves the container stopped, because the database may be half restored; the next run tries again.
8. **Clearing the restart bound (amends 0005 decisions 3 and 4).** Once the previous image answers `/healthz` in a rollback, the updater deletes every pre-migration snapshot whose name time is at or after the recorded start of the failed image, the restored one included. The live database began as the content of the restored one, and the others hold a schema only the failed image knew. So a corrected image with the same versions starts with a clear count. If the previous image does not answer, every snapshot is kept for the admin.
9. **The restore runs as the container's user.** `snapshots.sh` does every read and write inside `data/`. The updater runs it as `65532:65532` with no supplementary groups and no new privileges (`setpriv`), in an environment that holds only `PATH`; it refuses to run as root. So a symlink planted in `data/` gives nothing that uid 65532 on the host could not already reach. It also requires `data/` to be a real directory, `snapshots/` to be one or absent (then there is nothing to restore) and the database to be a regular file or absent, and it copies into a new file from `mktemp`. No script opens a file inside `data/` as root.
10. **No secret in output.** The scripts never print a value from `ops-copilot.env`, never trace, call `docker compose config` only with `--quiet` and `docker inspect` only with a format, and never print the body of a `/healthz` answer. `docker compose` gets an environment that holds only `PATH` and `HOME`, plus `OPS_COPILOT_IMAGE` for the check of decisions 2 and 6.5, because Compose lets a shell variable win over `.env`.
11. **Checks.** `make lint` runs `shellcheck`, pinned in the toolchain image (0001 §14), on every shell script of the repository. The tests run the real scripts with fake `docker`, `curl`, `systemctl`, `setpriv` and `sleep` commands, and check the rollback against snapshots the real store wrote. No test reaches a registry or systemd; the real `setpriv` and Docker are exercised by hand in docker-in-docker.

## Consequences

**Easier:**

- One directory holds the deployment. Switching between the POC and production is one line in `ops-copilot.env`.
- An update cut off by a reboot or a kill is finished or rolled back by the next run, never forgotten.
- A corrected image can ship minutes after a failed migration.
- A rollback needs no registry: the previous image stays on the host under its digest.
- After a rollback, `systemctl --failed` lists the unit until a good image arrives.

**Harder:**

- Whoever can push to `main` or write the GHCR packages runs code on the host within 5 minutes; no signature is checked. This is 0001 §15.
- An image that needs more than 60 s from its start to `/healthz` is rolled back. The 60 s covers the pre-migration snapshot, the migrations and all other start-up work, the `cli` start-up check of 0003 §4 included, and it shrinks as the database grows.
- An image that answers once and crashes later counts as good. An older image published late is installed as a downgrade when its schema is the same; with an older schema it refuses to start and is rolled back.
- Every update restarts the container. Running investigations go back to the queue, and a webhook that arrives in the gap is lost unless its sender retries.
- A bad edit of `ops-copilot.env` that nobody applied shows up at the next update: the new image fails, and so does the previous one, which reads the same file. After fixing the file the admin starts the container and deletes `state/failed`, or waits for the next image.
- A first image whose migrations fail leaves its snapshots, because there is no rollback. The admin removes `data/snapshots/` before trying again within the hour.
- A clock that steps back between the start of an image and its snapshot hides that snapshot from the rollback. The previous image then refuses the newer schema, and the admin restores by hand.
- Changes to `compose.yaml`, the units or the scripts reach a host only when `install.sh` runs there again from a newer checkout. A ticket that changes them says so in its pull request, and its binary checks at start what it relies on.
- After a rollback with a restore, the only copies of the database are the live file and the daily backups. What the failed image wrote is gone (0001, Consequences), and revocations made in that window must be made again (0005, Consequences).
- The last log lines of a failed container reach the systemd journal, which more host users may read than Docker's logs.
- Rootless Docker and `userns-remap` map uid 65532 to another host uid, so they are not supported.
