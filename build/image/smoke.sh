#!/bin/sh
# Smoke test for one release image (ADR 0001 §15; ADR 0003 §4 for the cli
# image; ADR 0029 decision 12; ADR 0033 decision 13), run by `make
# smoke-images` after `make images`. The server starts as deploy/compose.yaml
# starts it: on a read-only root, where only /data and the credential
# directory of the Claude CLI can be written. Docker only: the HTTP probes and
# the distroless stat run in the toolchain image, so the host needs no HTTP
# client.
#
# Environment:
#   IMAGE            image to test, e.g. ops-copilot:local (required)
#   KIND             app or cli (required)
#   VERSION          expected version and revision label (required)
#   TOOLCHAIN_IMAGE  toolchain image with curl and stat (required)
#   STORE_CHECK      absolute path of the store's compiled test binary (required)
#   CLI_CHECK        absolute path of the cli investigator's compiled test binary
#                    (required when KIND=cli)
#   CLAUDE_VERSION   expected Claude CLI version (required when KIND=cli)
#
# Exits 0 when every check passes. On failure it prints the reason and the
# logs of the server containers on stderr and exits non-zero. These are
# always removed with their anonymous volumes: the server container, the app
# image's one more with INVESTIGATOR=api (oc-smoke-<pid>-api), the cli image's
# two more with INVESTIGATOR=cli, and the in-image check's. So are the extract
# child's container and the temporary file that holds the child's stderr, once
# the running `docker run` returns.
#
# Some checks match texts or constants; keep them in step with
# cmd/ops-copilot/main.go ("web UI not embedded"),
# cmd/ops-copilot/runs.go (msgNoInvestigator, "investigations: no
# investigator"),
# internal/platform/adapters/sqlite/sqlite.go ("data dir is accessible by
# group or others"), internal/knowledge/errors.go ("cannot be parsed"),
# internal/knowledge/adapters/childproc/childproc.go (childEnv, childDir,
# exitRefused), internal/investigations/check.go ("investigations:
# investigator ready", "investigations: investigator disabled", and
# checkTries, checkPause and checkTimeout, which must fit in the 90 s of
# wait_check), internal/investigations/investigator.go (CheckRootWritable) and
# internal/investigations/adapters/claudecli (defaultCredentialDir, keptFiles).
set -eu

: "${IMAGE:?IMAGE is required}"
: "${KIND:?KIND is required (app or cli)}"
: "${VERSION:?VERSION is required}"
: "${TOOLCHAIN_IMAGE:?TOOLCHAIN_IMAGE is required}"
: "${STORE_CHECK:?STORE_CHECK is required}"
case "$KIND" in
app | cli) ;;
*)
	echo "smoke: KIND must be app or cli, not $KIND" >&2
	exit 2
	;;
esac
if [ "$KIND" = cli ]; then
	: "${CLI_CHECK:?CLI_CHECK is required when KIND=cli}"
	: "${CLAUDE_VERSION:?CLAUDE_VERSION is required when KIND=cli}"
fi

name="oc-smoke-$$"
errfile=""

# Prints the logs of a failed run, then removes every container and its
# anonymous volumes (-v). Runs on every exit, including INT and TERM; a second
# signal or a failing command cannot skip the docker rm.
cleanup() {
	status=$?
	trap '' INT TERM
	set +e
	if [ -n "$errfile" ]; then rm -f "$errfile"; fi
	docker rm -f "$name-extract" >/dev/null 2>&1 || true
	docker rm -fv "$name-check" >/dev/null 2>&1 || true
	for server in "$name" "$name-api" "$name-cli" "$name-old"; do
		if [ "$status" -ne 0 ] && docker container inspect "$server" >/dev/null 2>&1; then
			echo "--- logs of $server ($IMAGE) ---" >&2
			docker logs "$server" >&2 2>&1 || true
			echo "--- end of logs ---" >&2
		fi
		docker rm -fv "$server" >/dev/null 2>&1 || true
	done
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
	printf '%s\n' "smoke: $IMAGE: FAIL: $*" >&2
	exit 1
}

pass() {
	echo "smoke: $IMAGE: ok: $*"
}

# probe <container name> <path>: GET http://127.0.0.1:8080<path> from inside
# the container's network namespace and print the body.
probe() {
	docker run --rm --pull=never --cap-drop ALL --security-opt no-new-privileges \
		--network "container:$1" "$TOOLCHAIN_IMAGE" \
		curl -fsS --max-time 5 "http://127.0.0.1:8080$2"
}

# 1. Start as the image's own user, with no capabilities, on a read-only
#    root and fresh anonymous volumes, so the image's ownership of the two
#    directories is what gets tested. The app image has no credential
#    directory; Docker makes the mount point, as it does on a host.
#    Zero Wire is off: the scheduler queues the day's cve.scan at start,
#    and no test may fetch the feed (ADR 0018 decision 13, ADR 0020
#    decision 23). With no stack the scan makes no OSV query.
# serve <container name> <docker run option>...
serve() {
	serve_name=$1
	shift
	serve_old "$serve_name" --read-only -v /home/ops-copilot/.claude "$@"
}
# serve_old <container name> <docker run option>...: the same, but as a
# compose file from before ADR 0029 does it: with a writable root, and nothing
# mounted at the credential directory.
serve_old() {
	serve_name=$1
	shift
	docker run -d --pull=never --name "$serve_name" \
		--cap-drop ALL --security-opt no-new-privileges \
		-v /data \
		-e ZERO_WIRE_ENABLED=false \
		-e PUBLIC_URL=https://ops.example.test \
		-e GOOGLE_CLIENT_ID=smoke \
		-e GOOGLE_CLIENT_SECRET=smoke \
		-e ALLOWED_EMAILS=smoke@example.test \
		"$@" "$IMAGE" >/dev/null
}
serve "$name"

# 2. The server answers.
#
# wait_healthy <container name>: wait up to 60 s for /healthz to answer ok;
# stop early if the container exits.
wait_healthy() {
	deadline=$(($(date +%s) + 60))
	while :; do
		# Compare stdout only; a timeout probes once more to show the error.
		if body=$(probe "$1" /healthz 2>/dev/null) && [ "$body" = ok ]; then break; fi
		running=$(docker container inspect -f '{{.State.Running}}' "$1" 2>/dev/null || echo false)
		if [ "$running" != true ]; then
			fail "$1 stopped before /healthz answered ok"
		fi
		if [ "$(date +%s)" -ge "$deadline" ]; then
			fail "/healthz of $1 did not answer ok within 60 s; last probe: $(probe "$1" /healthz 2>&1 || true)"
		fi
		sleep 2
	done
}
wait_healthy "$name"
pass "/healthz answers ok"

# 3. The binary embeds the built SPA, not the placeholder page.
index=$(probe "$name" /) || fail "GET / failed"
case "$index" in
*'<div id="root">'*) pass 'GET / serves the SPA' ;;
*) fail 'GET / does not contain <div id="root"> (placeholder page?)' ;;
esac
logs=$(docker logs "$name" 2>&1)
case "$logs" in
*'web UI not embedded'*) fail "the logs say the web UI is not embedded" ;;
esac
case "$logs" in
*'data dir is accessible by group or others'*) fail "the store says /data is open to group or others" ;;
esac
pass "no UI or data dir warning in the logs"
# This server has no INVESTIGATOR, so its log must hold the text that step 12
# wants absent: a text that changed cannot make that check pass.
case "$logs" in
*'investigations: no investigator'*) ;;
*) fail "a server without INVESTIGATOR does not log 'investigations: no investigator', the text step 12 looks for" ;;
esac
pass "without INVESTIGATOR the log says that there is no investigator"

# 4. Runtime user and revision label.
user=$(docker image inspect -f '{{.Config.User}}' "$IMAGE")
[ "$user" = 65532:65532 ] || fail "Config.User is '$user', want 65532:65532"
pass "Config.User is 65532:65532"
revision=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$IMAGE")
[ "$revision" = "$VERSION" ] || fail "image revision $revision != VERSION $VERSION; rebuild with make images"
pass "revision label is $VERSION"

# 5. The binary reports the same version.
got=$(docker run --rm --pull=never "$IMAGE" version) || fail "ops-copilot version failed"
[ "$got" = "ops-copilot $VERSION" ] || fail "version printed '$got', want 'ops-copilot $VERSION'"
pass "version prints ops-copilot $VERSION"

# 6. Owner and mode of the directories the runtime user writes. The
#    distroless image has no stat, so the toolchain reads its /data volume;
#    the cli image checks itself.
if [ "$KIND" = app ]; then
	want='/data 65532:65532 700'
	got=$(docker run --rm --pull=never --volumes-from "$name" "$TOOLCHAIN_IMAGE" stat -c '%n %u:%g %a' /data) || fail "stat /data failed"
else
	want=$(printf '%s\n' '/ 0:0 755' '/home 0:0 755' '/data 65532:65532 700' '/home/ops-copilot 65532:65532 700' '/home/ops-copilot/.claude 65532:65532 700')
	got=$(docker run --rm --pull=never --volumes-from "$name" --entrypoint stat "$IMAGE" -c '%n %u:%g %a' / /home /data /home/ops-copilot /home/ops-copilot/.claude) || fail "stat failed"
fi
[ "$got" = "$want" ] || fail "directory owner or mode: got
$got
want
$want"
pass "directories are 65532:65532 700 (and, in the cli image, / and /home stay root 755)"

# 7. cli image: the pinned CLI runs, its ~370 MB binary is stored once (the
#    hard link survived), the runtime user cannot change the CLI or the
#    binary, and the image brings no managed settings, which the CLI would
#    obey (ADR 0029, Context 8).
if [ "$KIND" = cli ]; then
	got=$(docker run --rm --pull=never --network none --entrypoint claude "$IMAGE" --version) || fail "claude --version failed"
	case "$got" in
	*"$CLAUDE_VERSION"*) pass "claude --version is $got" ;;
	*) fail "claude --version printed '$got', want $CLAUDE_VERSION" ;;
	esac
	big=$(docker run --rm --pull=never --entrypoint find "$IMAGE" /opt/claude-cli -type f -size +100M -links 1) || fail "find failed"
	[ -z "$big" ] || fail "the CLI binary is stored more than once (hard link lost): $big"
	pass "the CLI binary is stored once"
	docker run --rm --pull=never --entrypoint sh "$IMAGE" -c '
		for p in /opt/claude-cli /usr/local/bin/claude /usr/local/bin/ops-copilot; do
			test -e "$p" || exit 1
		done
		test ! -w / && test ! -w /home &&
			test ! -w /usr/local/bin && test ! -w /opt/claude-cli &&
			test ! -w /usr/local/bin/claude && test ! -w /usr/local/bin/ops-copilot' ||
		fail "/opt/claude-cli, /usr/local/bin/claude or /usr/local/bin/ops-copilot is missing, or the runtime user can write it, /, /home or /usr/local/bin"
	pass "the CLI, the binary, / and /home are read-only for the runtime user"
	docker run --rm --pull=never --entrypoint sh "$IMAGE" -c 'test ! -e /etc/claude-code && test ! -L /etc/claude-code' ||
		fail "/etc/claude-code exists in the image"
	pass "the image holds no managed settings for the CLI"
fi

# 8. The extract child runs in the image (ADR 0008 §5): the image's own
#    entrypoint with `extract <type> <max text bytes>`, the file on stdin,
#    working directory / and GOMEMLIMIT=400MiB, as the runtime user on a
#    read-only root with no network. This covers the child's half only:
#    Docker also adds the image's own variables (PATH, HOME, HOSTNAME), so
#    the exact environment and directory stay covered by the childproc
#    tests, and the parent's half (os.Executable, the memory poll) is not
#    run here. No host timeout exists on macOS (ADR 0001 §14). A hung child
#    absorbs the first interrupt (the binary's signal handler); a second one,
#    or `docker rm -f oc-smoke-<pid>-extract`, ends it, and cleanup then
#    removes everything.
extract() {
	docker run --rm -i --pull=never --name "$name-extract" \
		--read-only --user 65532:65532 \
		--cap-drop ALL --security-opt no-new-privileges --network none \
		-w / -e GOMEMLIMIT=400MiB \
		"$IMAGE" extract "$1" 1048576
}
errfile=$(mktemp)
set +e
out=$(printf '# Smoke\n\nThe extract child runs in the image.\n' | extract markdown 2>"$errfile")
rc=$?
set -e
err=$(cat "$errfile")
[ "$rc" -eq 0 ] || fail "extract markdown exited $rc: $err"
case "$out" in
'{"pages":['*'The extract child runs in the image.'*) ;;
*) fail "extract markdown printed '$out', want the pages JSON" ;;
esac
[ -z "$err" ] || fail "extract markdown wrote to stderr: $err"
pass "extract markdown prints the pages JSON"
# A file that is not a PDF is refused with exit 3 and the fixed reason; keep
# the text in step with internal/knowledge/errors.go (ReasonUnparseable).
set +e
out=$(printf 'not a pdf\n' | extract pdf 2>"$errfile")
rc=$?
set -e
err=$(cat "$errfile")
[ "$rc" -eq 3 ] || fail "extract pdf of a garbage file exited $rc, want 3: $err"
[ "$err" = "cannot be parsed" ] || fail "extract pdf of a garbage file wrote '$err', want 'cannot be parsed'"
[ -z "$out" ] || fail "extract pdf of a garbage file printed '$out', want nothing"
pass "extract pdf refuses a garbage file with exit 3 and 'cannot be parsed'"

# 9. Checks that need code the binary does not carry (ADR 0029 decision 12):
#    Go test binaries compiled by `make smoke-images`, run inside the image
#    on a read-only root with no network, where only the volumes the caller
#    names are writable. The pass line is required, so a renamed or skipped
#    test cannot pass silently.
# image_check <test binary> <test name> <docker run option>...
image_check() {
	check_bin=$1
	check_test=$2
	shift 2
	set +e
	out=$(docker run --rm --pull=never --name "$name-check" \
		--read-only --user 65532:65532 \
		--cap-drop ALL --security-opt no-new-privileges --network none \
		-w / -e OC_IMAGE_CHECK=1 "$@" \
		--mount "type=bind,src=$check_bin,dst=/imagecheck.test,readonly" \
		--entrypoint /imagecheck.test \
		"$IMAGE" -test.v -test.run "^$check_test\$" -test.timeout 120s 2>&1)
	rc=$?
	set -e
	[ "$rc" -eq 0 ] || fail "$check_test exited $rc:
$out"
	printf '%s\n' "$out" | grep -q "^--- PASS: $check_test " || fail "$check_test did not run and pass:
$out"
	pass "$check_test passes on a read-only root"
}
# The store indexes, copies, sorts and deletes a large document with no
# directory for SQLite's temporary files (ADR 0029 decision 11).
image_check "$STORE_CHECK" TestImageLargeDocument -v /data -e DATA_DIR=/data
# The investigator plays a run with the real CLI, and the CLI reads no file
# for an @ in the prompt. The managed settings send it to the fake Messages
# API of the test, with a made-up key; the adapter knows nothing of them.
if [ "$KIND" = cli ]; then
	managed=$(cd "$(dirname "$0")" && pwd)/smoke-managed-settings.json
	for check in TestImageRootMount TestImageLockdown; do
		image_check "$CLI_CHECK" "$check" -v /home/ops-copilot/.claude \
			--mount "type=bind,src=$managed,dst=/etc/claude-code/managed-settings.json,readonly"
	done
fi

# 10. cli image: the server itself, as installed, passes its start-up check
#     of the pinned CLI (ADR 0029 decisions 6 and 12). There is no network,
#     no credential and no managed settings. The check removes its files
#     before it logs the ready line, so the credential directory is read once.
#
# wait_check <container name>: wait for the end of the start-up check of a
# server with INVESTIGATOR=cli, and set check_line to the log line that says
# how it ended, after at most 3 tries of 20 s, 5 s apart.
wait_check() {
	deadline=$(($(date +%s) + 90))
	while :; do
		# The state first, so the log of a stopped container is complete.
		running=$(docker container inspect -f '{{.State.Running}}' "$1" 2>/dev/null || echo false)
		logs=$(docker logs "$1" 2>&1) || fail "the logs of $1 cannot be read: $logs"
		check_line=$(printf '%s\n' "$logs" | grep -e 'investigations: investigator ready' -e 'investigations: investigator disabled') && break
		if [ "$running" != true ]; then
			fail "$1, a server with INVESTIGATOR=cli, stopped before its start-up check ended"
		fi
		if [ "$(date +%s)" -ge "$deadline" ]; then
			fail "$1, a server with INVESTIGATOR=cli, did not log the end of its start-up check within 90 s"
		fi
		sleep 1
	done
}
if [ "$KIND" = cli ]; then
	serve "$name-cli" --network none -e INVESTIGATOR=cli
	wait_check "$name-cli"
	case "$check_line" in
	*'investigations: investigator ready'*) ;;
	*) fail "the start-up check of the Claude CLI failed: $check_line" ;;
	esac
	pass "the server's start-up check of the Claude CLI passes on a read-only root"
	left=$(docker exec "$name-cli" ls -A /home/ops-copilot/.claude) || fail "the credential directory cannot be listed"
	case "$left" in
	'' | .claude.json) pass "the check leaves nothing but .claude.json at most in the credential directory" ;;
	*)
		fail "the check left files in the credential directory:
$left"
		;;
	esac
fi

# 11. cli image: a host that took the new image but still has the old compose
#     file. The check refuses its writable root, and the server goes on (ADR
#     0029 decision 9).
if [ "$KIND" = cli ]; then
	serve_old "$name-old" --network none -e INVESTIGATOR=cli
	wait_check "$name-old"
	case "$check_line" in
	*'investigations: investigator disabled'*'"reason":"root_writable"'*) ;;
	*) fail "on a writable root the start-up check of the Claude CLI ended with '$check_line', want investigator disabled with the reason root_writable" ;;
	esac
	# Time for a server that ends because of the check to do so.
	sleep 2
	running=$(docker container inspect -f '{{.State.Running}}' "$name-old" 2>/dev/null || echo false)
	[ "$running" = true ] || fail "the server on a writable root stopped after its start-up check"
	pass "on a writable root the server disables the investigator (root_writable) and goes on"
fi

# 12. app image: the server starts with INVESTIGATOR=api and a key, has its
#     investigator, and does not log the key (ADR 0033 decision 13). The key is
#     made up and there is no network: the start asks nothing of the API.
if [ "$KIND" = app ]; then
	api_key=sk-ant-smoke-test-not-a-real-key
	serve "$name-api" --network none -e INVESTIGATOR=api -e ANTHROPIC_API_KEY="$api_key"
	wait_healthy "$name-api"
	logs=$(docker logs "$name-api" 2>&1) || fail "the logs of $name-api cannot be read: $logs"
	case "$logs" in
	*'investigations: no investigator'*) fail "a server with INVESTIGATOR=api and a key has no investigator" ;;
	*"$api_key"*) fail "a server with INVESTIGATOR=api logs its key" ;;
	esac
	pass "with INVESTIGATOR=api and a key /healthz answers ok, and the log does not hold the key"
fi

echo "smoke: $IMAGE: PASS"
