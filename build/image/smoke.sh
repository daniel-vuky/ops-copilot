#!/bin/sh
# Smoke test for one release image (ADR 0001 §15; ADR 0003 §4 for the cli
# image), run by `make smoke-images` after `make images`. Docker only: the
# HTTP probes and the distroless stat run in the toolchain image, so the host
# needs no HTTP client.
#
# Environment:
#   IMAGE            image to test, e.g. ops-copilot:local (required)
#   KIND             app or cli (required)
#   VERSION          expected version and revision label (required)
#   TOOLCHAIN_IMAGE  toolchain image with curl and stat (required)
#   CLAUDE_VERSION   expected Claude CLI version (required when KIND=cli)
#
# Exits 0 when every check passes. On failure it prints the reason and the
# container logs on stderr and exits non-zero. The container and its
# anonymous /data volume are always removed.
#
# Two checks match log lines by text; keep them in step with
# cmd/ops-copilot/main.go ("web UI not embedded") and
# internal/platform/adapters/sqlite/sqlite.go ("data dir is accessible by
# group or others").
set -eu

: "${IMAGE:?IMAGE is required}"
: "${KIND:?KIND is required (app or cli)}"
: "${VERSION:?VERSION is required}"
: "${TOOLCHAIN_IMAGE:?TOOLCHAIN_IMAGE is required}"
case "$KIND" in
app | cli) ;;
*)
	echo "smoke: KIND must be app or cli, not $KIND" >&2
	exit 2
	;;
esac
if [ "$KIND" = cli ]; then
	: "${CLAUDE_VERSION:?CLAUDE_VERSION is required when KIND=cli}"
fi

name="oc-smoke-$$"
started=0

# Prints the logs of a failed run, then removes the container and its
# anonymous volume (-v). Runs on every exit, including INT and TERM; a second
# signal or a failing command cannot skip the docker rm.
cleanup() {
	status=$?
	trap '' INT TERM
	set +e
	if [ "$started" = 1 ]; then
		if [ "$status" -ne 0 ]; then
			echo "--- logs of $name ($IMAGE) ---" >&2
			docker logs "$name" >&2 2>&1 || true
			echo "--- end of logs ---" >&2
		fi
		docker rm -fv "$name" >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
	echo "smoke: $IMAGE: FAIL: $*" >&2
	exit 1
}

pass() {
	echo "smoke: $IMAGE: ok: $*"
}

# probe <path>: GET http://127.0.0.1:8080<path> from inside the container's
# network namespace and print the body.
probe() {
	docker run --rm --pull=never --cap-drop ALL --security-opt no-new-privileges \
		--network "container:$name" "$TOOLCHAIN_IMAGE" \
		curl -fsS --max-time 5 "http://127.0.0.1:8080$1"
}

# 1. Start as the image's own user, with no capabilities, on a fresh
#    anonymous volume, so the image's /data ownership is what gets tested.
#    Zero Wire is off: the scheduler queues the day's cve.scan at start,
#    and no test may fetch the feed (ADR 0018 decision 13, ADR 0020
#    decision 23). With no stack the scan makes no OSV query.
started=1
docker run -d --pull=never --name "$name" \
	--cap-drop ALL --security-opt no-new-privileges \
	-v /data \
	-e ZERO_WIRE_ENABLED=false \
	-e PUBLIC_URL=https://ops.example.test \
	-e GOOGLE_CLIENT_ID=smoke \
	-e GOOGLE_CLIENT_SECRET=smoke \
	-e ALLOWED_EMAILS=smoke@example.test \
	"$IMAGE" >/dev/null

# 2. Wait up to 60 s for /healthz to answer ok; stop early if the container
#    exits.
deadline=$(($(date +%s) + 60))
while :; do
	# Compare stdout only; a timeout probes once more to show the error.
	if body=$(probe /healthz 2>/dev/null) && [ "$body" = ok ]; then break; fi
	running=$(docker container inspect -f '{{.State.Running}}' "$name" 2>/dev/null || echo false)
	if [ "$running" != true ]; then
		fail "the container stopped before /healthz answered ok"
	fi
	if [ "$(date +%s)" -ge "$deadline" ]; then
		fail "/healthz did not answer ok within 60 s; last probe: $(probe /healthz 2>&1 || true)"
	fi
	sleep 2
done
pass "/healthz answers ok"

# 3. The binary embeds the built SPA, not the placeholder page.
index=$(probe /) || fail "GET / failed"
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
#    hard link survived), and the runtime user cannot change the CLI or the
#    binary.
if [ "$KIND" = cli ]; then
	got=$(docker run --rm --pull=never --entrypoint claude "$IMAGE" --version) || fail "claude --version failed"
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
fi

echo "smoke: $IMAGE: PASS"
