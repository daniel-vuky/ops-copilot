# 35. Refuse an update when data/ or claude/ is missing

Date: 2026-12-26

## Status

Accepted

Amends [0028](0028-set-conventions-for-the-host-install-and-the-updater.md) decision 6 (one more reason for a run to fail with nothing changed). Applies 0028 decisions 1, 2, 7 and 10 and [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) decision 9 without changing them.

## Context

The compose file mounts `data/` and `claude/` with `create_host_path: false`, so Docker does not make a missing one as root (for `claude/`, 0029 decision 9; `compose.yaml` does the same for `data/`). Then `docker compose up -d` fails with `bind source path does not exist`, while `docker compose config --quiet` accepts the files. A container that already runs keeps running, on the directory it was started with, until something restarts it.

The updater looks at neither directory. When an admin has deleted one, for example the empty `claude/` of an `api` install, the next new image goes wrong:

1. `docker compose up -d` fails, so the updater blames the image and writes `state/failed` (0028 decision 7).
2. The rollback stops the container that was running.
3. The previous image cannot start either, for the same reason. With `data/` missing the restore fails first, and the container stays stopped.

So a directory nobody uses takes the service down until someone looks at the host. [SU-40 #112](https://github.com/daniel-vuky/ops-copilot/issues/112) asks the updater to refuse before it changes anything.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-26).

### Option A: check on every run that goes on past the container's state (chosen)

- Pro: the unit fails within 5 minutes of the deletion, while the container still runs. The next reboot would stop the service too, with or without a new image.
- Con: the unit stays failed, and no image is installed, until the admin acts.

### Option B: check only when there is a new image

- Pro: a host that is up to date stays green.
- Con: it is green while its container cannot start again.

### Option C: the updater makes the directory

- Pro: nothing for the admin to do.
- Con: a second script would own the owner and mode of these directories (0028 decision 1, 0029 decision 9). An empty `data/` made silently would start the service on an empty database and hide that the real one is gone.

## Decision

1. **The refusal.** 0028 decision 6 step 3 gains a check, made once the container's state is read: when the container is `running`, `restarting` or `created`, or it is the first install, and `data/` or `claude/` in the install directory is not a directory, the run fails with nothing changed. It pulls nothing, starts and stops no container, and changes no file: not `.env`, and nothing in `state/` but the lock every run takes. Every run that gets this far fails so until the directories are there; the next run then goes on as usual.
   - The states in which the updater leaves the container alone or fails (`exited`, `paused`, removed, `dead`, a container without its name) come first and keep their messages and exit status. The check comes before a `created` container is started and before the pull.
   - It tests the two paths of `compose.yaml` with the shell's `-d`: a directory, or a symlink to one, passes, as it does for Docker. Owner, mode and symlinks stay the business of `install.sh`.
2. **The message.** One line for each directory that fails the check. It names the path, says that the container cannot start without it, that nothing was changed, and that `install.sh` makes the directory again. For `data/` it says first to put the directory back, what it held (the database, the uploads and the daily backups), and that the one `install.sh` makes is empty.
3. **A pending update** is finished first, without this check, as 0028 decision 6 step 2 and its table say. A refusal there would leave an update half done, and `install.sh`, the way out it would name, refuses while an update is pending. When the update is finished with success, the same run goes on to the check.

## Consequences

**Easier:**

- A deleted directory no longer turns a good image into a failed one or stops a running container.
- The admin learns of it from `systemctl --failed` before the next restart needs the directory.

**Harder:**

- A missing `claude/` blocks updates in `api` mode too, where nothing uses it. The one compose file serves both images (0028 decision 3).
- Two gaps stay, and each ends as before this decision:
  - A directory deleted between the check and `docker compose up -d` of the same run, or while an update is pending: where there is a previous image, the new one is blamed and the rollback stops the container. With `claude/` missing, or once the database is restored, that ends as "the previous image failed too". With `data/` missing before the restore, the update stays pending, because the restore refuses, and so does `install.sh`; the admin puts the directory back or makes it by hand, as the notes say.
  - A container that is not running, after a reboot for example: Docker cannot start it and leaves it `exited`. The updater says that someone stopped it and fails only while `state/failed` exists, and `docker compose up -d` names the missing path.
- A container that runs while its directory is deleted keeps the deleted one, also after `install.sh` made a new one: `docker compose up -d` does not replace a container whose configuration did not change; `docker restart` does mount the new one. Until then nothing can be created in it. In `cli` mode no investigation runs and no sign-in works. With `data/`, what the program writes is lost when the container stops, and the next start or update is on an empty database. The notes say what to do in each case.
- The check looks at `data/` and `claude/` in the install directory, also when `compose.override.yaml` mounts something else in their place.
- The change reaches a host only when `install.sh` runs there again (0028, Consequences). That run also makes a missing directory.
