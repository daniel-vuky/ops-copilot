# Install and run Ops Copilot on a host

These notes take you from an empty Linux host to a running Ops Copilot, and out of each state the updater can stop in. The reasons behind the design are in [ADR 0028](decisions/0028-set-conventions-for-the-host-install-and-the-updater.md); for the Claude CLI they are in [ADR 0029](decisions/0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md), and for the Anthropic API in [ADR 0033](decisions/0033-set-conventions-for-the-api-investigator.md).

- [What you get](#what-you-get)
- [What the host needs](#what-the-host-needs)
- [Install](#install)
- [The proxy in front](#the-proxy-in-front)
- [Alert sources](#alert-sources)
- [Settings](#settings)
- [What the updater does](#what-the-updater-does)
- [When something is wrong](#when-something-is-wrong)
- [Backups](#backups)
- [Remove the install](#remove-the-install)

Run every command as root, in a root shell (`sudo -i`). The notes use the default install directory, `/opt/ops-copilot`, and `ops.example.org` as the public host name.

## What you get

One container, `ops-copilot`, and a systemd timer that keeps it on the newest image of the `main` branch. Every 5 minutes the timer looks for a new image, installs it, and goes back to the previous image and its database when the new one does not answer.

So whoever can push to `main`, or publish the images, runs code on this host within minutes. No signature is checked.

Everything is in `/opt/ops-copilot`:

| Path | What it is |
|---|---|
| `ops-copilot.env` | The configuration of Ops Copilot, **secrets included**. Yours to edit |
| `.env` | What Docker Compose fills into `compose.yaml`: image, registry, address. No secrets: every user of the host can read it |
| `compose.override.yaml` | Your own changes to the container, if you need any. You make this file |
| `compose.yaml`, `update.sh`, `snapshots.sh` | Replaced by every run of `install.sh`. Do not edit them |
| `data/` | The database, the uploads, the daily backups and the snapshots |
| `claude/` | The credential of the Claude CLI, **a secret**, see [below](#sign-the-claude-cli-in). Empty unless you use `cli` mode. Never delete the directory itself, see [below](#run-installsh-again) |
| `state/` | The notes the updater keeps for itself, see [below](#the-files-in-state) |

The units `ops-copilot-update.timer` and `ops-copilot-update.service` are in `/etc/systemd/system`. `install.sh` replaces them too.

## What the host needs

- Linux on amd64 (`uname -m` prints `x86_64`), run by systemd.
- Docker Engine, and Docker Compose 2.30 or later as the plugin `docker compose`.
- `bash`, `curl`, `flock` and `setpriv` (both from util-linux), and the usual GNU tools. `install.sh` names what is missing. You also need `git` to get the repository.
- Docker and these tools in a directory systemd looks in: `/usr/local/sbin`, `/usr/local/bin`, `/usr/sbin` or `/usr/bin`. The updater runs with systemd's default `PATH`, not the one of your shell. A `docker` in `/snap/bin`, for example, passes the installer's check, and then the updater does not find it.
- Access to `ghcr.io`, where the images are, and to Google for sign-in.

These hosts are **not supported**:

- rootless Docker, or Docker with `userns-remap`: the files in `data/` and `claude/` would belong to the wrong user;
- arm64 and every other architecture: there are no images for them;
- hosts without systemd: nothing would start the updater.

`install.sh` checks for these before it writes anything. Hosts that enforce SELinux are not supported either, and it does not check for that: the unit and the container may be denied access to the install directory.

## Install

1. **Make an OAuth client in the Google Cloud console**, of the type "Web application". Its redirect URI is your public address followed by `/oauth/google/callback`:

   ```text
   https://ops.example.org/oauth/google/callback
   ```

2. **Get the repository and run the installer.** Without settings it writes the files, says what to fill in and starts nothing.

   ```sh
   cd /root
   git clone https://github.com/daniel-vuky/ops-copilot.git
   /root/ops-copilot/deploy/install.sh
   ```

   To install somewhere else, add `--dir /srv/ops-copilot`, and give the same `--dir` on every later run. Every directory above it must let all users pass (`chmod o+x`), so a home directory does not do.

3. **Fill in `/opt/ops-copilot/ops-copilot.env`.** The file explains each variable. These are required:

   | Variable | Value |
   |---|---|
   | `PUBLIC_URL` | The address people open, `https://ops.example.org`. It is the address of the proxy, with `https` and no path |
   | `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | From step 1 |
   | `ALLOWED_EMAILS` or `ALLOWED_DOMAINS` | Who may sign in |

   Set `ADMIN_EMAILS` as well, or nobody can create the webhook URLs. Each admin must also be in `ALLOWED_EMAILS`. Behind a proxy, set `TRUSTED_IP_HEADER` too, see [below](#trusted_ip_header).

4. **Run the installer again.** It turns the timer on and runs the first update, which can take some minutes.

   ```sh
   /root/ops-copilot/deploy/install.sh
   ```

5. **Check that it answers.** This prints `ok`:

   ```sh
   curl http://127.0.0.1:8080/healthz
   ```

6. **Set up [the proxy](#the-proxy-in-front)**, open `https://ops.example.org` and sign in. Then connect [the alert sources](#alert-sources).

If step 4 fails, see [The first install failed](#the-first-install-failed).

### Run install.sh again

You can run it at any time. It never changes `ops-copilot.env`, `.env`, `compose.override.yaml` or what is in `data/` and `claude/`. When one of these two directories is missing, it makes it.

Never delete `claude/` itself, also not in `api` mode: the container does not start without it. A container that runs goes on, but the updater refuses every update and says that `claude` `is missing or not a directory`. If it is gone, run `install.sh` again. To remove only the credential, see [Sign the Claude CLI in](#sign-the-claude-cli-in).

The container that runs still has the deleted `claude/`, and `docker compose up -d` does not change that. In `api` mode you need to do nothing more. In `cli` mode the credential is gone, and no investigation works until you restart the container. Then [sign the Claude CLI in](#sign-the-claude-cli-in) again, not before:

```sh
docker restart ops-copilot
```

If it is `data/` that is gone, do **not** run `install.sh` yet: read [The data directory is missing](#the-data-directory-is-missing).

Changes to `compose.yaml`, the scripts or the units reach the host only this way, because the updater replaces the image and nothing else. When a release says so:

```sh
cd /root/ops-copilot && git pull
/root/ops-copilot/deploy/install.sh
```

When it ended with `done`, and only then, run:

```sh
cd /opt/ops-copilot && docker compose up -d
```

If `install.sh` says `an update is not finished` or `the update failed`, read [When something is wrong](#when-something-is-wrong) first, and never run `docker compose up -d` while `/opt/ops-copilot/state/update` is there: the database may be half restored.

This second step matters. When the image is unchanged, `install.sh` alone leaves the old container running, with the old `compose.yaml` and the old settings.

A run with complete settings also turns the timer on and runs an update, **even if you had disabled the timer**.

## The proxy in front

Ops Copilot speaks plain HTTP on `127.0.0.1:8080`. TLS belongs to the proxy in front of it, and `PUBLIC_URL` is the proxy's external `https` address, not the address of the container.

The proxy must:

- **not log paths under `/hooks/`**, in the access log or the error log. The last part of such a path is a secret token: whoever reads it can send false alerts;
- let uploads through. The largest document is 20 MB unless you raise `DOCUMENT_MAX_FILE_MB`;
- send the client's address in a header of its own, for `TRUSTED_IP_HEADER`.

This block for nginx is an example to adapt, not a finished configuration: the names, the certificate paths and the TLS settings are yours to choose.

```nginx
server {
    listen 443 ssl;
    server_name ops.example.org;
    ssl_certificate     /etc/ssl/ops.example.org.pem;
    ssl_certificate_key /etc/ssl/ops.example.org.key;

    # A little more than DOCUMENT_MAX_FILE_MB. The default of nginx is 1m.
    client_max_body_size 25m;

    proxy_set_header Host      $host;
    # Replaces whatever the client sent under this name. A location that sets
    # a header of its own must repeat both lines: nginx inherits them only
    # into a level that has no proxy_set_header.
    proxy_set_header X-Real-IP $remote_addr;

    location / {
        proxy_pass http://127.0.0.1:8080;
    }

    # The path holds a secret token: no access log and no error log. Keep
    # proxy_pass without a path, and add no error_page here: it would end the
    # request in another location, which logs it.
    location ^~ /hooks/ {
        access_log off;
        error_log  /dev/null;
        proxy_pass http://127.0.0.1:8080;
    }
}
```

With this example, set `TRUSTED_IP_HEADER=X-Real-IP`. If another server block answers for the same name on port 80, keep `/hooks/` out of its logs too.

If the proxy runs on another machine or in a container, it cannot reach `127.0.0.1` of this host. Set `OPS_COPILOT_BIND` in `.env` to an address the proxy can reach, and let nothing else reach that port: the connection is not encrypted. Do not count on `ufw` for that, because ports published by Docker pass around its rules.

### TRUSTED_IP_HEADER

Ops Copilot limits how often one address may try to sign in or connect. Behind a proxy every request comes from the proxy's address, so without this setting all people share one limit, and one busy caller can lock everybody out. While it is empty, Ops Copilot logs a warning at each start; without a proxy you can ignore it.

Set it to the name of the header in which your proxy sends the client's address, such as `CF-Connecting-IP` behind a Cloudflare Tunnel. Two rules:

- Name only a header the proxy **always sets itself**. If it passes on what the client sent, a client can choose its own address and avoid the limits.
- The header must hold exactly one address. A list, as `X-Forwarded-For` often is, is ignored.

## Alert sources

An admin creates the webhook URLs in Ops Copilot, under Settings, "Webhooks". Each URL is shown once. "Rotate token" makes a new one and stops the old one at once.

| Source | URL | What to set there |
|---|---|---|
| New Relic | `https://ops.example.org/hooks/newrelic/<token>` | In the workflow's webhook, keep the default payload template. Ops Copilot reads `id`, `priority`, `state`, `title` and `impactedEntities` |
| Azure Monitor | `https://ops.example.org/hooks/azure/<token>` | In the action group's webhook, enable the common alert schema. The payload then says `"schemaId": "azureMonitorCommonAlertSchema"`; any other format is refused |

What the source gets back:

| Answer | Meaning |
|---|---|
| `202` | Accepted |
| `400` | Wrong format. The alert is **not retried and is lost**: fix the template or the schema setting |
| `404` | Wrong or old token, or no URL was created for this source |
| `413` | The payload is larger than 256 KiB |
| `503` | Busy or not ready; the source should send it again |

Send a test alert from each source after you set it up. When its format is refused, `docker logs ops-copilot` says why.

## Settings

There are two files, and the installer never overwrites either.

- **`ops-copilot.env`** configures Ops Copilot and holds **all the secrets**. It belongs to root with mode `0600`; keep it so. `docker inspect ops-copilot` and `docker compose config` print every value of it: do not paste their output anywhere. The comments in the file explain every variable. A newer version can know more variables than your file lists: they are in `deploy/.env.example` of the repository.
- **`.env`** holds three values for Docker Compose and the updater. Never put a secret in it.

  | Variable | Default | Meaning |
  |---|---|---|
  | `OPS_COPILOT_IMAGE` | empty | The image that runs. The updater writes this line; leave it alone |
  | `OPS_COPILOT_REGISTRY` | `ghcr.io/daniel-vuky` | Where the updater looks for images |
  | `OPS_COPILOT_BIND` | `127.0.0.1:8080` | The IPv4 address **and** port the proxy connects to |

In both files everything after `=` is the value: no quotes, no blanks around it and no comment behind it.

### Apply a change

A change in `ops-copilot.env`, `.env`, `compose.yaml` or `compose.override.yaml` reaches the container only with this command. `docker restart` is not enough.

```sh
cd /opt/ops-copilot && docker compose up -d
```

Then check it:

```sh
docker logs --tail 50 ops-copilot
curl http://127.0.0.1:8080/healthz
```

With a wrong value the program does not start, and its log names the variable. Do not leave a change unapplied: the next update applies it, and a mistake in it then looks like a bad image.

### Switch the investigator mode

`INVESTIGATOR` in `ops-copilot.env` also picks the image: `cli` runs `ops-copilot-cli`, `api` or empty runs `ops-copilot`.

For `api` the key comes first: with `INVESTIGATOR=api` and no valid `ANTHROPIC_API_KEY` the program does not start, in either image. Set both in one edit, as [Use the Anthropic API](#use-the-anthropic-api) says: when the mode changes the image, the timer applies a saved change within 5 minutes.

After changing the mode, let the updater replace the image instead of running `docker compose up -d` yourself:

```sh
systemctl start ops-copilot-update.service
```

Between `api` and empty the image stays the same, so the updater has nothing to replace. There `cd /opt/ops-copilot && docker compose up -d` is the right command.

In `cli` mode the Claude CLI investigates the alerts. It needs three things: a container made from the current `compose.yaml`, a sign-in, and a direct route to the internet (see [the next section](#a-proxy-for-outgoing-traffic)).

**On a host installed before `claude/` existed**, [run `install.sh` again](#run-installsh-again), and when it ended with `done`, run `cd /opt/ops-copilot && docker compose up -d`. Do this before you sign in, and only once the image of the release that brings `claude/` is published. An older image would otherwise stay on a read-only root, where deleting or indexing a larger document fails.

The updater replaces only the image, so without `install.sh` the new image runs with the old `compose.yaml`: in `cli` mode the check below then fails with the reason `root_writable`, and no alert is investigated. Everything else works.

#### Sign the Claude CLI in

Do this once, when the container runs in `cli` mode. The command prints a link and then asks for a code. Open the link in a browser on your own machine, sign in, and paste the code it shows:

```sh
docker exec -it ops-copilot env -i HOME=/home/ops-copilot PATH=/usr/local/bin:/usr/bin:/bin CLAUDE_CONFIG_DIR=/home/ops-copilot/.claude TMPDIR=/home/ops-copilot/.claude claude auth login
```

Copy the whole line. `env -i` keeps the secrets of `ops-copilot.env` from the CLI.

No restart is needed: the next investigation uses the new credential. If an investigation ends while you sign in, the sign-in can fail; then run the command again. Run it again also when the admins get the message `The Claude CLI must sign in again`.

The credential lies **unencrypted** in `/opt/ops-copilot/claude/`. Root and the container's user, uid 65532, can read it. It is not in the backups.

To remove it, empty the directory and keep the directory itself. Investigations then fail until you sign in again:

```sh
find /opt/ops-copilot/claude -mindepth 1 -delete
```

#### Check the investigator

At every start in `cli` mode the program checks the Claude CLI. This can take a little more than a minute, and only investigations wait for it. This shows how it ended:

```sh
docker logs ops-copilot 2>&1 | grep -E 'investigator (ready|disabled)' | tail -n 1
```

The log also holds the lines of earlier starts of the same container, so the last line counts. Until the check has ended, that is still the line of the start before.

- `investigator ready`: the check passed. It does not say that the CLI is signed in: only the first investigation shows that. With `LOG_LEVEL` at `warn` or `error` this line is not logged.
- `investigator disabled`: the check failed, or an investigation found a fault later. The line holds the `reason`. When email or Google Chat is set up, the admins also get the message `Investigations are disabled`. Until the next start whose check passes, alerts still arrive, but each investigation fails with `the investigator is off or disabled on this server`.

To see every start whose check passed, but not whether the investigator was disabled since:

```sh
docker logs ops-copilot 2>&1 | grep 'investigator ready'
```

| `reason` | Meaning | What to do |
|---|---|---|
| `lock_broken` | The CLI did not keep to the read-only tools, or is not the pinned version. An investigation can find this too, long after the start | Do not work around it. The line `the lock of the Claude CLI is broken` in the log says of what `kind` it is: `tool`, `server`, `version` or `order`. It needs a corrected image, which the updater installs by itself when there is one |
| `runs_as_root` | The program runs as root | Remove the `user` setting from `compose.override.yaml`, then run `docker compose up -d` |
| `root_writable` | The root file system of the container is writable: the container was made from an old `compose.yaml`, or `compose.override.yaml` changes `read_only` | Run `install.sh` again, then `docker compose up -d`, as described above |
| `cli_not_started` | The CLI did not start, or did not reach the internal tools of Ops Copilot | Run `install.sh` again, which also corrects the owner of `claude/`. Then run `docker restart ops-copilot`, which checks again |

#### Use the Anthropic API

In `api` mode Ops Copilot asks the Anthropic API itself. The alerts, documents, New Relic data and company code an investigation reads go there, so check first that your company's contract with Anthropic covers them.

There is no sign-in. Keep the directory `claude/` all the same: the container does not start without it.

1. Make an API key in the Claude Console, in your company's organisation.
2. Set both lines in `ops-copilot.env`, in one edit: the timer can run between two edits, and with `api` and no key neither image starts. A file from an older install has no line for the key: add it.

   ```sh
   INVESTIGATOR=api
   ANTHROPIC_API_KEY=<the key>
   ```

3. Coming from `cli`, let the updater replace the image: `systemctl start ops-copilot-update.service`. Coming from empty, run `cd /opt/ops-copilot && docker compose up -d`. If the updater fails, the journal says why; after a mistake in the key it is [The previous image failed as well](#the-previous-image-failed-as-well).
4. Open Settings. The Investigator row of the server configuration says `api · Anthropic Go SDK`.
5. If you came from `cli` and do not go back, remove the credential of the Claude CLI now, see [Sign the Claude CLI in](#sign-the-claude-cli-in).

The row in Settings does not say that the key works: the start checks only its form. The first investigation is the first use of the key. When a request to the API fails, the log says why:

```sh
docker logs ops-copilot 2>&1 | grep 'the Anthropic API request failed' | tail -n 5
```

With `LOG_LEVEL` at `error` this line is not logged. It holds the `run_id`, a `kind` and, when known, the `status` of the HTTP response, the `error_type`, the `category` of a refusal and the `request_id`, which Anthropic's support can ask for. It never holds the message of the API. The lines of the same `run_id` that say how the run ended also hold its `investigation_id`; with `LOG_LEVEL` at `warn` they are not logged.

One line is one failed attempt. After most failures Ops Copilot tries again, up to 3 attempts for an investigation. It does not try again after a `refusal`, or after a `status` from 400 to 499 other than 408, 409 and 429: the investigation then fails at once, with `the investigator stopped with an error`.

| `kind` | `status` | Likely meaning | What to do |
|---|---|---|---|
| `status` | 401 or 403 | The key is wrong or revoked, or may not do this | Check the key in the Claude Console, and replace it as below |
| `status` | 404 | The API does not know the model, or the key may not use it | Correct `MODEL` |
| `status` | 400 | The API does not accept the request: the schema of a tool in `COMPANY_MCP_TOOLS`, a prompt that is too long, or a `MODEL` that gives fewer than 32,000 output tokens; or, with a new organisation, no credit: check the billing in the Claude Console | If every investigation fails since `MODEL` was changed, choose another. If investigations of projects with repositories fail at their first request, before any step, take the tools out of `COMPANY_MCP_TOOLS`, then put them back one by one to find the one; each change needs `docker compose up -d`. If they fail after many steps, lower `INVESTIGATION_MAX_TOKENS` |
| `status` | 429 | A limit of your organisation is reached | Wait. If it comes back, lower `INVESTIGATION_CONCURRENCY`, or have the limit raised |
| `status` | 408, 409, or 500 and above | An outage or an overload of the API | Wait. If it lasts, look at Anthropic's status page |
| `status` | another one from 400 to 499 | The API refuses the request for another reason | Look at the `error_type`: with `billing_error`, check the billing in the Claude Console. Otherwise ask Anthropic's support, with the `request_id` |
| `connection` | none, or 200 | The API was not reached, or the connection broke off or went silent | Check the network of the host and [its proxy](#a-proxy-for-outgoing-traffic). The container must reach `https://api.anthropic.com` |
| `not_a_stream` | below 400 | Something other than the answer of the API came back, such as a redirect or a page | Look for a proxy or a filter between the host and the API that answers in its place |
| `stream`, `incomplete` or `too_large` | 200 | The answer reported an error, ended too early or was larger than 16 MiB | Wait, as for an outage. If it stays, ask Anthropic's support, with the `request_id` |
| `refusal` | 200 | The model refused to answer. An alert that reads like an attack can cause it | Look into this alert yourself. If it happens often, try another `MODEL` |
| `cut` | 200 | The answer reached a length limit before it could be used | If it happens only in long investigations, lower `INVESTIGATION_MAX_TOKENS`. Otherwise, if it stays, try another `MODEL` |
| `unexpected` | 200 | The answer ended in a way this version does not know, or asked for a tool with an input that cannot be used | If it stays, try another `MODEL`; if that does not help, it needs a corrected image, which the updater installs by itself when there is one |

To replace the key, change it in `ops-copilot.env`, then run:

```sh
cd /opt/ops-copilot && docker compose up -d
```

Revoke the old key in the Claude Console after that, not before.

### A proxy for outgoing traffic

`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` in `ops-copilot.env` are for the container only. Images are pulled by Docker itself, which has its own proxy settings.

In `api` mode the requests to the Anthropic API use these variables.

The Claude CLI does not get these variables, because they can hold a password. So `cli` mode needs a direct route to the internet: on a host that has only a proxy, it does not work.

## What the updater does

See what it did, and when it runs next:

```sh
journalctl -u ops-copilot-update.service -n 50
systemctl list-timers ops-copilot-update.timer
```

Each run does this:

1. It takes a lock. If another run holds it, this one ends.
2. It finishes an update that was cut off, if there is one.
3. It looks at the container (table below). Unless it leaves the container alone or fails, it then checks that `data/` and `claude/` are there, before it starts or pulls anything. Without them the container could not start again, so the run fails with nothing changed.
4. It pulls the newest image and compares it with the one that runs. If they are the same, it says `up to date` and ends.
5. It checks that Docker Compose accepts the files with the new image. If not, nothing is changed.
6. It starts the new image and asks `/healthz` every 2 seconds, for at most 60 seconds.
7. If `/healthz` answers `ok`, the update is done. The image it replaced stays on the host; the one before that is removed.
8. If not, it goes back, see [A new image failed](#a-new-image-failed).

Every update restarts the container. An alert that arrives in that moment is lost unless its source sends it again.

What it does with the container it finds depends on its state, which `docker inspect -f '{{.State.Status}}' ops-copilot` prints:

| State of the container | The updater |
|---|---|
| running or restarting | Goes on to look for a new image. A container that crashes and restarts again and again **counts as running**, so `up to date` does not mean healthy. Let your monitoring ask `https://ops.example.org/healthz` |
| exited or paused | Leaves it alone: someone stopped it |
| no container | Installs one if `.env` names no image. Otherwise leaves it alone: someone removed it |
| created | Starts it, then goes on |
| anything else, such as dead | Fails and says how to remove the container |

### The files in state

The directory `state/` holds at most these files. All but `state/failed` are the updater's own business.

| File | Meaning |
|---|---|
| `state/lock` | Locked while a run is in progress. The file itself is always there |
| `state/update` | An update is not finished. The next run finishes it. Its `phase` is `start` (the new image is being started), `rollback` (it failed, and the database may be half restored) or `restored` (the database is back, the previous image comes next) |
| `state/failed` | The image that failed last. It is not tried again while this file is there |
| `state/previous` | The image before the one that runs |

### Stop and start updates

```sh
systemctl disable --now ops-copilot-update.timer
```

A run already in progress still goes on to its end. To turn updates on again:

```sh
systemctl enable --now ops-copilot-update.timer
```

A run of `install.sh` turns them on again as well.

### Stop the container

`docker stop ops-copilot` is safe: the updater does not start it again. Start it with `cd /opt/ops-copilot && docker compose up -d`.

## When something is wrong

Start with these. The last lines of the journal say what happened, and mostly what to run.

```sh
systemctl status ops-copilot-update.service
journalctl -u ops-copilot-update.service -n 50
docker ps --all --filter name=ops-copilot
ls /opt/ops-copilot/state
docker logs --tail 50 ops-copilot
```

Start a run by hand instead of waiting for the timer:

```sh
systemctl start ops-copilot-update.service
```

### The first install failed

The journal says `is the first image, so there is nothing to go back to, and it stays`. Mostly a setting is wrong.

1. Find the reason: `docker logs --tail 50 ops-copilot`.
2. Fix `/opt/ops-copilot/ops-copilot.env`.
3. Apply it: `cd /opt/ops-copilot && docker compose up -d`.
4. Check it: `curl http://127.0.0.1:8080/healthz`.

The timer is already on, so there is nothing else to do. Do not trust the unit here: the next run finds a container that keeps restarting, counts it as running, says `up to date` and ends well.

**When the log speaks of a failed migration, or says `already failed 3 times in the last hour`:** before it changes the database, the program writes a copy of it to `data/snapshots/`. After 3 such copies for the same change within an hour it refuses to start, even when the cause is fixed. After a failed first install nothing removes them. On a new install with no data of yours, remove them before you try again:

```sh
docker stop ops-copilot
rm -rf /opt/ops-copilot/data/snapshots
cd /opt/ops-copilot && docker compose up -d
```

If you had put an older database in `data/`, those copies may be the only good ones here: move the directory away instead of deleting it.

### A new image failed

The updater went back by itself. The journal shows the last lines of the failed container's log and then `back on` the previous image. The lines of the container start with `container:`. More users of the host may read the journal than Docker's logs. It has:

- stopped the new image;
- if that image had begun to change the database, put back the copy made just before. **Everything written since that copy is lost**: alerts, investigations, settings. The journal then says `restored`, and `what was written since then is gone`;
- started the previous image, and deleted the copies the failed update made once that image answered;
- kept the name of the failed image in `state/failed`.

The unit now **stays failed until a newer image arrives**, so `systemctl --failed` lists it. That is on purpose. The newer image is installed by itself.

What to do:

1. Read the log lines in the journal to see why it failed.
2. If the database was restored, revoke again what was revoked since the copy: sessions, OAuth tokens and API keys are valid again.
3. If the image was not to blame, for example because of a wrong setting, fix the cause, run `docker compose up -d` in `/opt/ops-copilot`, and have the same image tried again:

   ```sh
   rm /opt/ops-copilot/state/failed
   systemctl start ops-copilot-update.service
   ```

An image that needs more than 60 seconds to answer counts as failed too.

### The previous image failed as well

The journal says `failed too; it stays in place`, or that the previous image `was not started`. Then the cause is mostly a change in `ops-copilot.env` or `compose.override.yaml` that both images meet.

1. Look at `docker logs --tail 50 ops-copilot`, and fix the file.
2. Run `cd /opt/ops-copilot && docker compose up -d`, and check `/healthz`.
   If this says `bind source path does not exist`, `data/` or `claude/` is missing: see [Other messages of the updater](#other-messages-of-the-updater).
3. To have the new image tried again, delete `state/failed` as above. The copies in `data/snapshots/` were kept this time. If there are 3 or more from the last hour, wait until the hour is over, or the new image refuses to start.

If the log says that the database schema `is newer than this binary knows`, the updater found no copy to put back, for example because the host's clock was set back. The journal of that update then says `the failed image made no snapshot`. Restore the copy by hand with [the restore steps](restore-a-backup.md): do "Before you start" and steps 1 and 2, in step 3 use this line in place of the first `cp -p` line, leave out step 4, and do step 5.

```sh
cp -p "${DATA_DIR:?}/snapshots/<snapshot>" "${DATA_DIR:?}/ops-copilot.db.restore"
```

The names are `pre-migration-v<from>-to-v<to>-<UTC time>.db`. Look at those written since the failed image started: `ls -l` shows when each was written, and the journal line `new image` shows the start. Of them take the one with the lowest `<from>`, and of these the earliest.

### The updater could not finish going back

The journal says `cannot stop the container` or `the database was not restored`, and `state/update` is there. Do **not** start the container: the database may be half restored. Fix the reason in the journal and start a run by hand; it goes on where the last one stopped.

- `no room to restore`: free some room on the volume. Leave `data/snapshots/` alone.
- `is later than the clock`: the host's clock is wrong. Correct it.
- `cannot stop the container`: run the `docker stop` command of the message to see why.
- `is not a directory`, for `/opt/ops-copilot/data`: `data/` is gone. If you still have it, put it back; the next run, within 5 minutes, then goes on by itself. If not, make an empty one:

  ```sh
  mkdir -m 0700 /opt/ops-copilot/data && chown 65532:65532 /opt/ops-copilot/data
  ```

  The next run then starts the previous image **on an empty database**. After it, [restore a backup](restore-a-backup.md) from another machine.

### An update was cut off

A reboot, a kill or the limit of 15 minutes can cut an update off. The next run finishes it, or goes back. You need to do nothing.

That run also removes a container that an interrupted `docker compose up` left under a temporary name, `<12 hex>_ops-copilot`: 12 digits or letters from a to f before the real name.

**When there is no `state/update`**, because you ran `docker compose up` yourself and it was cut off, the updater does not remove that container. Look at the list first:

```sh
docker ps --all --filter name=ops-copilot
```

If it shows a `<12 hex>_ops-copilot`, remove that one, then start the right one:

```sh
docker rm -f <id of the container with the temporary name>
cd /opt/ops-copilot && docker compose up -d
```

Nothing is lost with it: the data is in `data/`.

What the journal says in this case depends on what else is there:

- With only the temporary container left, or after the updater tried to start an `ops-copilot` in the state `created` beside it, it says `a docker compose up was cut off` and names the same commands.
- With the old `ops-copilot` still there but stopped, it says only `someone stopped the container`. So look at the list before you follow that message.

### The data directory is missing

The journal says that `/opt/ops-copilot/data` `is missing or not a directory`. Nothing was changed. If the container runs, it goes on, but it cannot start again. **Do not stop or restart it, and do not run `install.sh`, before you have read this section**: a deleted database still exists as long as the program has it open.

**If you moved or renamed `data/` on the same disk**, the program still writes to it. Stop the container and move the directory back. If there is an empty `data/` by now, move that one away first, or yours ends up inside it. If `claude/` is missing as well, run `install.sh` after the `mv` and before you start the container: it leaves the stopped container alone. If it says `the update failed`, go on all the same.

```sh
docker stop ops-copilot
mv <where it is now> /opt/ops-copilot/data
cd /opt/ops-copilot && docker compose up -d
```

**If it was deleted, or moved to another disk**, save the database first. A directory on another disk is a copy: its database lacks what was written since.

1. **Copy the database out of the running program.** This works only as long as the container has not stopped or restarted since. Otherwise go on with step 2.

   ```sh
   mkdir -m 0700 /root/ops-copilot-saved
   docker pause ops-copilot
   pid=$(docker inspect -f '{{.State.Pid}}' ops-copilot)
   for name in ops-copilot.db ops-copilot.db-wal; do
     for fd in /proc/"$pid"/fd/*; do
       if [ "$(readlink "$fd")" = "/data/$name (deleted)" ]; then
         cp "$fd" "/root/ops-copilot-saved/$name"
         break
       fi
     done
   done
   ls -l /root/ops-copilot-saved
   ```

   The list must show **both** files: `ops-copilot.db` alone lacks the latest changes, and can even be empty. If one is missing, look for it with `ls -l /proc/"$pid"/fd`, and leave the container paused until you have both. The program has the same file open several times, and any of them will do. You do not need `ops-copilot.db-shm`.

2. **Stop the container.** What the program had open is gone after this. It runs for a moment while it stops: an alert it takes in then is not in your copy, and is lost unless its source sends it again.

   ```sh
   docker unpause ops-copilot && docker stop ops-copilot
   ```

   If it had stopped already, there is nothing to do here.

3. **Make `data/` again.** If you moved it to another disk, move it back: it has the uploads and the backups. If there is an empty `data/` by now, move that one away first.

   ```sh
   mv <where it is now> /opt/ops-copilot/data
   ```

   If `claude/` is missing as well, run `install.sh` after that.

   If it was deleted, make an empty one:

   ```sh
   /root/ops-copilot/deploy/install.sh
   ```

   This turns the timer on, and leaves the stopped container alone. If it says `the update failed`, that is because `state/failed` is there. Do not run `docker compose up -d` yet, also when it tells you to.

4. **Put the database back**, if you saved it. If you did not, change nothing here: a `data/` you moved back starts with its own database.

   ```sh
   rm -f /opt/ops-copilot/data/ops-copilot.db-wal /opt/ops-copilot/data/ops-copilot.db-shm
   install -o 65532 -g 65532 -m 0600 /root/ops-copilot-saved/ops-copilot.db /root/ops-copilot-saved/ops-copilot.db-wal /opt/ops-copilot/data/
   ```

5. **Restore from a backup**, if `data/` was deleted. The backups in `data/backups/` are gone too, so copy the newest one from the other machine; `<name>` is its directory, such as `20261218T200000Z`. Give it to the container's user, or no daily backup works any more:

   ```sh
   mkdir -p /opt/ops-copilot/data/backups
   rsync -aH backup.example.org:/srv/ops-copilot-backups/<name> /opt/ops-copilot/data/backups/
   chown -R 65532:65532 /opt/ops-copilot/data/backups
   chmod -R u=rwX,go= /opt/ops-copilot/data/backups
   ```

   Then follow [Restore a backup](restore-a-backup.md) up to its step 4. If you put the saved database back in step 4 here, **leave out its steps 2 and 3**, which would replace it: you need only the uploads. With no backup, go on. A document uploaded after the backup, or any document when there is none, does not open: upload it again.

6. **Start the container** and check that `curl http://127.0.0.1:8080/healthz` prints `ok`:

   ```sh
   cd /opt/ops-copilot && docker compose up -d
   ```

   After a deletion, without a saved database and without a backup, it starts empty. Look at your data in the browser. If the database now comes from a backup, or is the one that was in a directory you moved back from another disk, read [After a restore](restore-a-backup.md#after-a-restore): sessions, OAuth tokens and API keys revoked since then are valid again, so revoke them again.

   Then start the timer again and delete the copy, which holds all that the database holds:

   ```sh
   systemctl start ops-copilot-update.timer
   rm -r /root/ops-copilot-saved
   ```

### Other messages of the updater

| The journal says | What to do |
|---|---|
| `is missing or not a directory` | `data/` or `claude/` is gone, and nothing was changed. A container that runs goes on, but it could not start again. For `data`, see [The data directory is missing](#the-data-directory-is-missing) before you do anything else. For `claude`, see [Run install.sh again](#run-installsh-again). If something else has that name, move it away first |
| `cannot pull` | Nothing was changed, and the next run tries again. Run the `docker pull` command of the message to see the reason: the network, the registry or a full disk |
| `commands are missing` | Install them, or link them into `/usr/local/bin`: systemd's `PATH` is not the one of your shell |
| `Docker Compose does not accept the files` | Run the command of the message to see why, and fix `ops-copilot.env`, `.env` or `compose.override.yaml`. Do not paste its output anywhere: it can hold a secret |
| `must be`, with `INVESTIGATOR`, `OPS_COPILOT_BIND`, `OPS_COPILOT_REGISTRY` or `OPS_COPILOT_IMAGE` | Correct that line. Mostly there is a quote or a blank in it |
| `someone stopped the container`, `someone removed the container` | If it was not on purpose, look for a [container with a temporary name](#an-update-was-cut-off), then run `cd /opt/ops-copilot && docker compose up -d`. If that says `bind source path does not exist`, `data/` or `claude/` is missing: go on as for `is missing or not a directory` above |
| `the container is in the state` | `docker rm -f ops-copilot`, then `cd /opt/ops-copilot && docker compose up -d` |
| `is damaged` | A file of `state/` cannot be read. If the container runs and answers, delete that file. If it is `state/update` and the container is stopped, the database may be half restored: check it or [restore a backup](restore-a-backup.md) before you start the container. In both cases delete `state/update` first, because the updater does nothing while it cannot read it |
| `cannot delete the snapshots` | The previous image runs. Delete the files in `data/snapshots/` the message speaks of, or a corrected image may be refused for an hour |

### install.sh refuses

It says why, and what to do. The ones that need a word more:

- **`an update is not finished`**: run `systemctl start ops-copilot-update.service`, then `install.sh` again. If the run fails, look for its message above.
- **`can be changed by someone other than root`**: `.env` or a Compose override file belongs to another user, or others may write to it. Docker Compose reads these files as root, so whoever can change them can take over the host. Read the file first and remove what you did not write. Then, for the file the message names:

  ```sh
  chown root:root /opt/ops-copilot/.env && chmod go-w /opt/ops-copilot/.env
  ```

- **`does not belong to root`**, for a file of `state/`: someone else owns it. Delete it and run `install.sh` again. If it is `state/update`, first check that the container runs and answers.
- **`must be a directory, and not a symlink`** or **`must be a regular file, and not a symlink`**: put the real directory or file there. To keep the data on another disk, mount the disk at `/opt/ops-copilot/data`.
- **`holds other files and is not an install of Ops Copilot`**: choose an empty directory with `--dir`.

It only warns when `ops-copilot.env` can be read by others. Run the command it prints: the file holds your secrets.

## Backups

Every day the program writes a backup to `/opt/ops-copilot/data/backups/` and keeps it 14 days. They are on the same disk as the database, so **copy them to another machine**, for example every day with:

```sh
rsync -aH --exclude='*.tmp' /opt/ops-copilot/data/backups/ backup.example.org:/srv/ops-copilot-backups/
```

The copies hold your documents and alerts, so protect them as you protect the host. Nothing deletes old copies there. `ops-copilot.env` is not in a backup: keep a copy of it where you keep other secrets. `claude/` is not in a backup either, and needs no copy: on a new host, [sign the Claude CLI in](#sign-the-claude-cli-in) again.

To restore one, follow [Restore a backup](restore-a-backup.md).

## Remove the install

The last command deletes the database, the uploads, the credential in `claude/` **and the backups**. It cannot be undone, so copy what you want to keep first. Run the lines one by one. Before the last one, `docker ps --all --filter name=ops-copilot` must list nothing: if `docker compose down` failed, remove what it lists with `docker rm -f`.

```sh
systemctl disable --now ops-copilot-update.timer
systemctl stop ops-copilot-update.service
cd /opt/ops-copilot && docker compose down
rm /etc/systemd/system/ops-copilot-update.timer /etc/systemd/system/ops-copilot-update.service
systemctl daemon-reload
cd / && rm -rf /opt/ops-copilot
```

If `systemctl --failed` still lists the unit, run `systemctl reset-failed ops-copilot-update.service`.

List the images that are left, and remove them with `docker image rm`:

```sh
docker image ls --digests | grep ops-copilot
```

Then remove the site from the proxy, the webhooks from New Relic and Azure, and the OAuth client from Google.
