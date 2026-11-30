#!/bin/sh
# Publishes the images built by `make images` to GHCR (ADR 0001 §15). Run by
# .github/workflows/images.yml on a push to main, after `docker login
# ghcr.io`; the workflow logs in and out, this script only tags and pushes.
#
# Environment:
#   SHA      the commit the images were built from, 40 hex (required)
#   REPO     the GitHub repository, owner/name (required)
#   OWNER    the registry namespace, lower-cased here (required)
#   DRY_RUN  1 prints each docker command instead of running it
#
# 1. Tags ops-copilot:local and ops-copilot-cli:local as
#    ghcr.io/<owner>/ops-copilot:<SHA> and ghcr.io/<owner>/ops-copilot-cli:<SHA>
#    and pushes them: every push to main keeps its own tags (a push of
#    several commits publishes only its head). Before the first tag, both
#    local images must carry SHA as their org.opencontainers.image.revision
#    label, so a stale local image is never published under SHA.
# 2. Tip guard: reads the tip of main from the public repository (up to 3
#    attempts, 2 s apart) and fails unless it gets one 40-hex SHA. Only
#    when that tip is SHA does it push the moving tags ops-copilot:main and
#    ops-copilot-cli:main-cli; otherwise a newer commit owns them and its own
#    run moves them.
#
# Residual risk (accepted): a run that reads the tip just before a newer
# commit lands can push its moving tags after the newer run; the next commit
# on main fixes it.
set -eu

: "${SHA:?SHA is required}"
: "${REPO:?REPO is required (owner/name)}"
: "${OWNER:?OWNER is required}"
DRY_RUN=${DRY_RUN:-0}

fail() {
	echo "publish: FAIL: $*" >&2
	exit 1
}

# is_sha <value>: true when value is exactly 40 lower-case hex digits.
is_sha() {
	case "$1" in
	*[!0-9a-f]*) return 1 ;;
	esac
	[ "${#1}" -eq 40 ]
}

is_sha "$SHA" || fail "SHA must be 40 lower-case hex digits, not '$SHA'"
case "$REPO" in
*[!A-Za-z0-9._/-]* | /* | */ | */*/* | *..*) fail "REPO must be owner/name, not '$REPO'" ;;
*/*) ;;
*) fail "REPO must be owner/name, not '$REPO'" ;;
esac
case "$OWNER" in
'' | *[!A-Za-z0-9-]*) fail "OWNER must be a GitHub account name, not '$OWNER'" ;;
esac

registry="ghcr.io/$(printf '%s' "$OWNER" | tr '[:upper:]' '[:lower:]')"

# docker_ <args>: runs docker, or prints the command when DRY_RUN=1.
docker_() {
	if [ "$DRY_RUN" = 1 ]; then
		echo "+ docker $*"
	else
		docker "$@"
	fi
}

# publish <local image> <remote image>
publish() {
	docker_ tag "$1" "$2"
	docker_ push "$2"
}

# The images must be the ones built from SHA. Under DRY_RUN=1 nothing is
# inspected, like every other docker call.
if [ "$DRY_RUN" != 1 ]; then
	for image in ops-copilot:local ops-copilot-cli:local; do
		rev=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image") ||
			fail "docker image inspect $image failed"
		[ "$rev" = "$SHA" ] || fail "$image was built from '$rev', not $SHA"
	done
fi

# 1. The SHA tags.
publish ops-copilot:local "$registry/ops-copilot:$SHA"
publish ops-copilot-cli:local "$registry/ops-copilot-cli:$SHA"
echo "publish: pushed the $SHA tags"

# 2. The tip guard. No credentials and no prompt: the repository is public,
#    and a missing one must fail, not wait for a username. A network blip
#    gets two more attempts, 2 s apart, before the run fails.
attempt=1
until out=$(GIT_TERMINAL_PROMPT=0 git -c credential.helper= ls-remote "https://github.com/$REPO" refs/heads/main); do
	[ "$attempt" -lt 3 ] || fail "git ls-remote https://github.com/$REPO failed after $attempt attempts"
	echo "publish: git ls-remote attempt $attempt failed; retrying in 2 s" >&2
	attempt=$((attempt + 1))
	sleep 2
done
tab=$(printf '\t')
tip=${out%%"$tab"*}
ref=${out#*"$tab"}
if [ "$ref" != refs/heads/main ] || ! is_sha "$tip"; then
	fail "git ls-remote did not print one 40-hex SHA for refs/heads/main: '$out'"
fi

if [ "$tip" = "$SHA" ]; then
	publish ops-copilot:local "$registry/ops-copilot:main"
	publish ops-copilot-cli:local "$registry/ops-copilot-cli:main-cli"
	echo "publish: main is at $SHA; pushed the moving tags main and main-cli"
else
	echo "publish: main is at $tip, not $SHA; a newer commit owns the moving tags, skip moving tags"
fi
