#!/usr/bin/env bash
# Puts Ops Copilot on the newest image and undoes an image that does not
# answer /healthz, together with its database (ADR 0028 decisions 5 to 10,
# ADR 0035).
# The timer ops-copilot-update.timer runs it as root every 5 minutes, from the
# install directory and with no argument.
#
# What it keeps in state/:
#
#   lock      held by the run in progress
#   update    the update in progress, removed last:
#               phase=start      the new image is being started
#               phase=rollback   it failed; the database may be half restored
#               phase=restored   the database is back, the previous image next
#   failed    the image that failed last; it is not tried again
#   previous  the image before the one that runs
#
# A run that finds state/update finishes that update first, so a run can be
# killed at any point. To try a failed image again, delete state/failed.
#
# Exit status: 0 done, or nothing to do; 1 failed (the reason is on stderr);
# 2 wrong usage.
#
# install.sh sources this file for the functions of the first part. They take
# the install directory as an argument.
set +x # A trace would print the values of ops-copilot.env.
set -euo pipefail

log_prefix=ops-copilot-update

# --- Shared with install.sh -------------------------------------------------

say() {
	printf '%s: %s\n' "$log_prefix" "$*" >&2
}

# env_value <file> <key>: prints the value as Compose reads it from an
# env_file in raw format: the last line with the key wins, nothing after the
# first = is interpreted, and a byte order mark at the start is dropped.
# Prints nothing when there is none. Fails when the file cannot be read.
env_value() {
	local LC_ALL=C line value='' mark=$'\xef\xbb\xbf'
	[[ -f $1 && -r $1 ]] || return 1
	while IFS= read -r line || [[ -n $line ]]; do
		line=${line#"$mark"} mark=''
		line=${line#"${line%%[![:space:]]*}"}
		if [[ $line == "$2="* ]]; then
			value=${line#*=}
			value=${value%$'\r'}
		fi
	done <"$1"
	printf '%s' "$value"
}

# write_file <path> <mode>: writes stdin to the path, whole or not at all,
# also when the host loses power.
write_file() {
	local temporary
	temporary=$(mktemp -- "$1.tmp.XXXXXX") || return 1
	if cat >"$temporary" && chmod -- "$2" "$temporary" && sync -- "$temporary" &&
		mv -fT -- "$temporary" "$1" && sync -- "$(dirname -- "$1")"; then
		return 0
	fi
	rm -f -- "$temporary"
	say "cannot write $1"
	return 1
}

# moving_tag <dir>: prints the tag to follow, which depends on INVESTIGATOR.
# Its value is not printed when it is wrong: it may be a misplaced secret.
moving_tag() {
	local LC_ALL=C investigator registry
	investigator=$(env_value "$1/ops-copilot.env" INVESTIGATOR) || {
		say "cannot read $1/ops-copilot.env"
		return 1
	}
	registry=$(env_value "$1/.env" OPS_COPILOT_REGISTRY) || {
		say "cannot read $1/.env"
		return 1
	}
	registry=${registry:-ghcr.io/daniel-vuky}
	if ! [[ $registry =~ ^[a-z0-9]([a-z0-9._:/-]*[a-z0-9])?$ ]]; then
		say "OPS_COPILOT_REGISTRY in $1/.env must be like ghcr.io/daniel-vuky, with no quote or blank"
		return 1
	fi
	case $investigator in
	cli) printf '%s\n' "$registry/ops-copilot-cli:main-cli" ;;
	api | '') printf '%s\n' "$registry/ops-copilot:main" ;;
	*)
		say "INVESTIGATOR in $1/ops-copilot.env must be cli, api or empty, with no quote or blank"
		return 1
		;;
	esac
}

# bind_address <dir>: prints the address and port the container is published
# on. A port alone is refused: Compose would publish it on every interface.
bind_address() {
	local LC_ALL=C bind
	local number='(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])'
	bind=$(env_value "$1/.env" OPS_COPILOT_BIND) || {
		say "cannot read $1/.env"
		return 1
	}
	bind=${bind:-127.0.0.1:8080}
	if ! [[ $bind =~ ^($number\.){3}$number:[1-9][0-9]{0,4}$ ]] || ((${bind##*:} > 65535)); then
		say "OPS_COPILOT_BIND in $1/.env must be an IPv4 address and a port, like 127.0.0.1:8080, with no quote or blank"
		return 1
	fi
	printf '%s\n' "$bind"
}

# prepare_state <dir>: makes state/ when it is missing.
prepare_state() {
	# Asked again after a failure: another run may have made it meanwhile.
	[[ -d $1/state ]] || mkdir -m 0700 -- "$1/state" || [[ -d $1/state ]]
}

# run_docker <args...>: runs docker without the variables of the caller. One
# such as DOCKER_HOST would name another daemon, and one named
# OPS_COPILOT_IMAGE would win over .env. Compose alone gets COMPOSE_IMAGE under
# that name, when it is set.
run_docker() {
	local -a variables=(PATH="$PATH" HOME="${HOME:-/root}")
	if [[ $1 == compose && -n ${COMPOSE_IMAGE:-} ]]; then
		variables+=(OPS_COPILOT_IMAGE="$COMPOSE_IMAGE")
	fi
	env -i "${variables[@]}" docker "$@"
}

# compose <dir> <args...>: runs docker compose in the install directory.
compose() (
	cd -- "$1" || exit 1
	shift
	run_docker compose "$@"
)

# compose_check <dir> <image>: fails when Compose does not accept its files,
# with the image given or, when empty, the one of .env. What Compose prints is
# dropped: it can quote a line of ops-copilot.env.
compose_check() {
	if COMPOSE_IMAGE=$2 compose "$1" config --quiet >/dev/null 2>&1; then
		return 0
	fi
	say "Docker Compose does not accept the files in $1. The reason is not shown here, because it can hold a secret. To see it, run: cd $1 && ${2:+OPS_COPILOT_IMAGE=$2 }docker compose config --quiet"
	return 1
}

# compose_up <dir>: starts the image of .env. The check comes first, so the
# output shown is only about the container. Returns 2 when Compose does not
# accept its files, so nothing was started, and 1 when the start failed.
compose_up() {
	compose_check "$1" '' || return 2
	if COMPOSE_IMAGE='' compose "$1" up -d >&2; then
		return 0
	fi
	say 'docker compose up -d failed'
	return 1
}

# --- The updater ------------------------------------------------------------
#
# errexit does not work in a function called from a condition, so every
# command that matters is checked where it is called.

# Image references: any the container can have been created with, and one
# pinned by digest.
readonly image_pattern='[A-Za-z0-9][A-Za-z0-9._:/@-]*'
readonly pinned_pattern='[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}'
readonly time_pattern='[0-9]{8}T[0-9]{6}Z'

# read_state_file <path> <pattern>: matches the whole file, without the
# newline at its end, against the pattern. The groups are in BASH_REMATCH.
read_state_file() {
	local content
	if [[ -f $1 ]] && content=$(<"$1") && [[ $content =~ ^$2$ ]]; then
		return 0
	fi
	say "$1 is damaged; nothing was changed. See which image runs with 'docker ps', then delete that file"
	return 1
}

# warn_half_restored <dir>: for a state/update that cannot be read.
warn_half_restored() {
	say "before you start a stopped container: it may have been stopped to undo an update, and $1/data may hold a half restored database. Check the database, or restore a backup, first"
}

# read_state <dir>: sets phase, new, previous and started of the pending
# update, and failed_image and previous_image; each is empty without its file.
read_state() {
	local LC_ALL=C state=$1/state newline=$'\n'
	phase='' new='' previous='' started='' failed_image='' previous_image=''
	if [[ -e $state/update ]]; then
		read_state_file "$state/update" "phase=(start|rollback|restored)${newline}new=($pinned_pattern)${newline}previous=($image_pattern)?${newline}started=($time_pattern)" || {
			warn_half_restored "$1"
			return 1
		}
		phase=${BASH_REMATCH[1]} new=${BASH_REMATCH[2]} previous=${BASH_REMATCH[3]} started=${BASH_REMATCH[4]}
		if [[ $phase != start && -z $previous ]]; then
			say "$state/update has no image to go back to; nothing was changed. See which image runs with 'docker ps', then delete that file"
			warn_half_restored "$1"
			return 1
		fi
	fi
	if [[ -e $state/failed ]]; then
		read_state_file "$state/failed" "image=($pinned_pattern)${newline}at=$time_pattern" || return 1
		failed_image=${BASH_REMATCH[1]}
	fi
	if [[ -e $state/previous ]]; then
		read_state_file "$state/previous" "($image_pattern)" || return 1
		previous_image=${BASH_REMATCH[1]}
	fi
}

# write_phase <dir> <phase>: records how far the update is.
write_phase() {
	printf 'phase=%s\nnew=%s\nprevious=%s\nstarted=%s\n' "$2" "$new" "$previous" "$started" |
		write_file "$1/state/update" 0600
}

# remove_state <dir> <name>: removes a file of state/.
remove_state() {
	if rm -f -- "$1/state/$2" && sync -- "$1/state"; then
		return 0
	fi
	say "cannot remove $1/state/$2"
	return 1
}

# mark_failed <dir>: records that the new image failed.
mark_failed() {
	local now
	now=$(date -u +%Y%m%dT%H%M%SZ) || return 1
	printf 'image=%s\nat=%s\n' "$new" "$now" | write_file "$1/state/failed" 0600
}

# set_image <dir> <image>: sets OPS_COPILOT_IMAGE in .env and keeps every
# other line as it is.
set_image() {
	local LC_ALL=C line content='' newline=$'\n' found=''
	if ! [[ -f $1/.env && -r $1/.env ]]; then
		say "cannot read $1/.env"
		return 1
	fi
	while [[ -n $newline ]]; do
		IFS= read -r line || newline=''
		if [[ ${line#"${line%%[![:space:]]*}"} == OPS_COPILOT_IMAGE=* ]]; then
			line=OPS_COPILOT_IMAGE=$2
			found=yes
		fi
		content+=$line$newline
	done <"$1/.env"
	if [[ -z $found ]]; then
		if [[ -n $content && $content != *$'\n' ]]; then
			content+=$'\n'
		fi
		content+=OPS_COPILOT_IMAGE=$2$'\n'
	fi
	printf '%s' "$content" | write_file "$1/.env" 0644
}

# The labels Compose gives every container of the service.
readonly -a service_labels=(label=com.docker.compose.project=ops-copilot label=com.docker.compose.service=ops-copilot)

# list_containers <filter...>: prints the ids of the containers that match,
# one on a line, stopped ones included.
list_containers() {
	local -a filters=()
	local LC_ALL=C filter ids newline=$'\n'
	for filter in "$@"; do
		filters+=(--filter "$filter")
	done
	if ! ids=$(run_docker ps --all --quiet --no-trunc "${filters[@]}" 2>/dev/null); then
		say "Docker does not answer; see 'systemctl status docker'"
		return 1
	fi
	if ! [[ $newline$ids =~ ^(${newline}[0-9a-f]{64})*${newline}?$ ]]; then
		say 'docker ps printed something other than container ids'
		return 1
	fi
	printf '%s' "$ids"
}

# read_container: sets container_ids to the containers of the service, the
# one named ops-copilot first; container_named to yes when there is one with
# that name; and container_status and container_image to those of the first.
# Everything is empty when there is no container.
#
# The name alone is not enough. Compose makes the new container under a
# temporary name and renames it last, so a run killed in between leaves one
# that has the labels of the service and not its name.
read_container() {
	local LC_ALL=C named labelled id state
	container_ids=() container_named='' container_status='' container_image=''
	named=$(list_containers 'name=^/?ops-copilot$') || return 1
	labelled=$(list_containers "${service_labels[@]}") || return 1
	if [[ -n $named ]]; then
		container_named=yes
		container_ids=("$named")
	fi
	for id in $labelled; do
		if [[ $id != "$named" ]]; then
			container_ids+=("$id")
		fi
	done
	((${#container_ids[@]} > 0)) || return 0
	if ! state=$(run_docker inspect --type container -f '{{.State.Status}} {{.Config.Image}}' "${container_ids[0]}" 2>/dev/null) ||
		! [[ $state =~ ^([a-z]+)\ ($image_pattern)$ ]]; then
		say "cannot read the state of the container ${container_ids[0]}"
		return 1
	fi
	container_status=${BASH_REMATCH[1]} container_image=${BASH_REMATCH[2]}
}

# find_container <dir>: as read_container, but fails when the only container
# is one that lost its name. One made by docker compose run has the labels of
# the service too; it counts as none here, and only a rollback stops it.
find_container() {
	local lost
	read_container || return 1
	[[ -n $container_status && -z $container_named ]] || return 0
	lost=$(list_containers "${service_labels[@]}" label=com.docker.compose.oneoff=False) || return 1
	if [[ -z $lost ]]; then
		container_status='' container_image=''
		return 0
	fi
	say "a docker compose up was cut off and left its container without the name ops-copilot, so nothing is updated. Run: docker rm -f ${lost//$'\n'/ }, then run: cd $1 && docker compose up -d"
	return 1
}

# remove_unnamed: removes the container that a docker compose up cut off left
# under its temporary name. Compose would start it as it is, and it would never
# get its name. Nothing is lost with it: the data is in data/.
remove_unnamed() {
	local id named lost
	named=$(list_containers 'name=^/?ops-copilot$') || return 1
	lost=$(list_containers "${service_labels[@]}" label=com.docker.compose.oneoff=False) || return 1
	for id in $lost; do
		if [[ $id == "$named" ]]; then
			continue
		fi
		say "removing the container $id, which an interrupted docker compose up left without its name"
		if ! run_docker stop "$id" >/dev/null 2>&1 || ! run_docker rm "$id" >/dev/null 2>&1; then
			say "cannot remove it. The next run tries again; to see the reason, run: docker rm -f $id"
			return 1
		fi
	done
}

# host_uptime: prints how long the host is up, in hundredths of a second.
# Unlike the time of day it never jumps.
host_uptime() {
	local up
	read -r up _ </proc/uptime || return 1
	printf '%s\n' "$((10#${up/./}))"
}

# answers <address>: true when /healthz answers 200 with exactly "ok". The
# answer is cut short and never printed.
answers() {
	local answer
	# --disable: no .curlrc may change what the options say.
	answer=$(curl --disable --noproxy '*' --silent --max-time 2 --output - --write-out '\n%{http_code}' \
		"http://$1/healthz" 2>/dev/null | head -c 16 | tr '\0' '.') || return 1
	[[ $answer == $'ok\n200' ]]
}

# wait_healthy <dir> <image>: asks every 2 s until the image answers. Fails
# after 30 requests or 60 s, whichever comes first.
wait_healthy() {
	local bind begin now request
	bind=$(bind_address "$1") && begin=$(host_uptime) || return 1
	for ((request = 1; ; request++)); do
		if answers "$bind"; then
			now=$(host_uptime) || return 1
			say "$2 answered /healthz after $(((now - begin) / 100)) s"
			return 0
		fi
		((request < 30)) || break
		sleep 2 || return 1
		now=$(host_uptime) || return 1
		((now - begin < 6000)) || break
	done
	now=$(host_uptime) || return 1
	say "$2 did not answer /healthz with ok; gave up after $request requests and $(((now - begin) / 100)) s"
	return 1
}

# snapshots <restore|clear> <dir>: runs snapshots.sh as the container's user,
# so that a symlink the container planted in data/ gives it nothing.
snapshots() {
	env -i PATH="$PATH" setpriv --reuid=65532 --regid=65532 --clear-groups --no-new-privs \
		"$2/snapshots.sh" "$1" "$2/data" "$started"
}

# show_log: prints the last lines the container logged, marked so that none
# reads like a message of this script.
show_log() {
	local line
	read_container || return 0
	if [[ -z $container_status ]]; then
		say 'there is no container, so there is no log'
		return 0
	fi
	say "the last lines of the container's log ($container_image, $container_status):"
	run_docker logs --tail 50 "${container_ids[0]}" 2>&1 | while IFS= read -r line || [[ -n $line ]]; do
		printf 'container: %s\n' "$line" >&2
	done || say 'cannot read the log'
}

# finish_update <dir>: finishes the pending update from its phase on. Succeeds
# when the new image runs. state/update is the last file to go.
finish_update() {
	case $phase in
	start) start_new "$1" ;;
	rollback) roll_back "$1" ;;
	restored) start_previous "$1" ;;
	esac
}

# start_new <dir>: starts the new image and keeps it, or goes back.
start_new() {
	local status=0
	# When one of these fails the image is not to blame, so the update stays
	# pending.
	set_image "$1" "$new" && remove_unnamed || return 1
	compose_up "$1" || status=$?
	if ((status == 0)) && wait_healthy "$1" "$new"; then
		keep_new "$1"
		return
	fi
	if ((status == 2)); then
		verdict='could not be started'
	fi
	show_log
	if [[ -z $previous ]]; then
		remove_state "$1" update || return 1
		if ((status == 2)); then
			say "$new could not be started, because Docker Compose does not accept the files. Fix $1/ops-copilot.env or $1/compose.yaml, then run: cd $1 && docker compose up -d"
			return 1
		fi
		say "$new is the first image, so there is nothing to go back to, and it stays. Fix $1/ops-copilot.env, then run: cd $1 && docker compose up -d"
		return 1
	fi
	# The mark comes first: once the phase says rollback, no run writes it.
	mark_failed "$1" && write_phase "$1" rollback && roll_back "$1"
}

# keep_new <dir>: ends an update that succeeded. The replaced image stays; the
# one before it goes, and so does the failed one.
keep_new() {
	local image
	for image in "$previous_image" "$failed_image"; do
		if [[ -z $image || $image == "$new" || $image == "$previous" ]]; then
			continue
		fi
		run_docker image rm "$image" >/dev/null 2>&1 ||
			say "did not remove the old image $image: it is gone already, or in use"
	done
	if [[ -n $previous ]]; then
		printf '%s\n' "$previous" | write_file "$1/state/previous" 0600 || return 1
	else
		remove_state "$1" previous || return 1
	fi
	remove_state "$1" failed && remove_state "$1" update || return 1
	say "now on $new"
}

# roll_back <dir>: stops the container and restores the database. Until the
# phase says restored nothing runs, so doing it again loses nothing.
roll_back() {
	local restored
	say "going back from $new to $previous"
	read_container || return 1
	if [[ -n $container_status ]] && ! run_docker stop "${container_ids[@]}" >/dev/null 2>&1; then
		say "cannot stop the container, so the database was not touched. The next run tries again; to see the reason, run: docker stop ${container_ids[*]}"
		return 1
	fi
	if ! restored=$(snapshots restore "$1"); then
		say 'the database was not restored, so the container stays stopped. Fix the reason above; the next run tries again'
		return 1
	fi
	if [[ -z $restored ]]; then
		say 'the failed image made no snapshot, so the database stays as it is'
	elif [[ $restored =~ ^pre-migration-v[0-9]+-to-v[0-9]+-${time_pattern}\.db$ ]]; then
		say "restored $restored; what was written since then is gone"
	else
		say 'restored a snapshot; what was written since then is gone'
	fi
	write_phase "$1" restored && start_previous "$1"
}

# start_previous <dir>: starts the image from before the update. Always fails,
# because the update did.
start_previous() {
	local status=0
	set_image "$1" "$previous" && remove_unnamed || return 1
	compose_up "$1" || status=$?
	if ((status == 2)); then
		say "$new $verdict, and $previous was not started: Docker Compose does not accept the files. Fix $1/ops-copilot.env or $1/compose.yaml, then run: cd $1 && docker compose up -d. To have $new tried again, delete $1/state/failed. The snapshots in $1/data/snapshots were kept"
	elif ((status == 0)) && wait_healthy "$1" "$previous"; then
		if ! snapshots clear "$1"; then
			say "cannot delete the snapshots of $new. Delete those in $1/data/snapshots from $started on by hand, or a corrected image may be refused for an hour"
		fi
		say "$new $verdict; back on $previous. A newer image is installed by itself; to try the failed one again, delete $1/state/failed"
	else
		say "$new $verdict, and $previous failed too; it stays in place. See 'docker logs ops-copilot' and check $1/ops-copilot.env, then run: cd $1 && docker compose up -d. The snapshots in $1/data/snapshots were kept"
	fi
	remove_state "$1" update || true
	return 1
}

# leave_alone <dir> <what>: someone stopped or removed the container on
# purpose. Fails only while an image is marked as failed.
leave_alone() {
	say "$2, so nothing is updated. To start it: cd $1 && docker compose up -d"
	[[ -z $failed_image ]]
}

# pull_new <dir> <tag>: pulls the image the tag names and sets new to its
# pinned reference, or to nothing when it already runs.
pull_new() {
	local LC_ALL=C output digest newline=$'\n'
	new=''
	if ! output=$(run_docker pull "$2" 2>/dev/null); then
		say "cannot pull $2; nothing was changed. To see the reason, run: docker pull $2"
		return 1
	fi
	if ! [[ $newline$output$newline =~ ${newline}"Digest: "(sha256:[0-9a-f]{64})$newline ]]; then
		say "docker pull $2 did not say which digest it pulled; nothing was changed"
		return 1
	fi
	digest=${BASH_REMATCH[1]}
	if [[ ${container_image##*@} == "$digest" ]]; then
		say "up to date: $container_image"
		return 0
	fi
	if [[ ${failed_image##*@} == "$digest" ]]; then
		say "the newest image, $failed_image, failed before, so it is not installed. A newer image is installed by itself; to try this one again, delete $1/state/failed"
		return 1
	fi
	# Pulled by its digest too, the image stays when the tag moves on.
	new=${2%:*}@$digest
	if ! run_docker pull "$new" >/dev/null 2>&1; then
		say "cannot pull $new; nothing was changed. To see the reason, run: docker pull $new"
		return 1
	fi
}

# describe_new: logs the new image, with its commit when the label holds one.
describe_new() {
	local LC_ALL=C commit
	commit=$(run_docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$new" 2>/dev/null) || commit=''
	if [[ $commit =~ ^[0-9a-f]{40}$ ]]; then
		say "new image $new, commit $commit"
	else
		say "new image $new"
	fi
}

# check_tools: without one of these, a good image would seem to fail or a bad
# one could not be undone.
check_tools() {
	local name missing=''
	for name in docker curl setpriv; do
		type -P "$name" >/dev/null || missing+=" $name"
	done
	if [[ -n $missing ]]; then
		say "commands are missing:$missing; nothing was changed. Install them; the next run goes on"
		return 1
	fi
	if ! host_uptime >/dev/null 2>&1; then
		say 'cannot read /proc/uptime; nothing was changed'
		return 1
	fi
}

# check_mounts <dir>: fails unless the directories compose.yaml mounts are
# there (ADR 0035). Docker cannot start a container without them, and docker
# compose config does not notice, so an update would stop the container that
# runs and blame the new image. install.sh makes them, with their owner.
check_mounts() {
	local status=0 first='' what='is missing or not a directory, and the container cannot start without it; nothing was changed.'
	if [[ ! -d $1/data ]]; then
		say "$1/data $what It held the database, the uploads and the daily backups: put it back if you still have it. Before you stop the container or run install.sh, read \"The data directory is missing\" in docs/deploy.md: a container that still runs holds the last copy of the database. install.sh makes the directory again, but empty"
		status=1 first=', but deal with data/ first'
	fi
	if [[ ! -d $1/claude ]]; then
		say "$1/claude $what To make it again, run install.sh$first"
		status=1
	fi
	return "$status"
}

# update <dir>: one run, with the lock held.
update() {
	local dir=$1 tag env_image
	local phase new previous started failed_image previous_image
	local container_ids container_named container_status container_image
	# What the messages say of the new image. A resumed rollback knows no more
	# than that it failed.
	local verdict=failed

	check_tools || return 1
	read_state "$dir" || return 1
	bind_address "$dir" >/dev/null || return 1
	if [[ -n $phase ]]; then
		say "finishing the update to $new, which was cut off (phase $phase)"
		finish_update "$dir" || return 1
		read_state "$dir" || return 1
	fi

	if ! env_image=$(env_value "$dir/.env" OPS_COPILOT_IMAGE); then
		say "cannot read $dir/.env"
		return 1
	fi
	if ! [[ $env_image =~ ^($image_pattern)?$ ]]; then
		say "OPS_COPILOT_IMAGE in $dir/.env must be an image, with no quote or blank, or empty; nothing was changed. 'docker ps' shows the image that runs"
		return 1
	fi

	find_container "$dir" || return 1
	case $container_status in
	exited | paused)
		leave_alone "$dir" "someone stopped the container ($container_status)"
		return
		;;
	'')
		if [[ -n $env_image ]]; then
			leave_alone "$dir" 'someone removed the container'
			return
		fi
		;;
	created | running | restarting) ;;
	*)
		say "the container is in the state $container_status; nothing was changed. Remove it with 'docker rm -f ops-copilot', then run: cd $dir && docker compose up -d"
		return 1
		;;
	esac
	check_mounts "$dir" || return 1

	tag=$(moving_tag "$dir") || return 1
	if [[ $container_status == created ]]; then
		say 'the container was made but never started; starting it'
		if ! compose_up "$dir" || ! wait_healthy "$dir" "$container_image"; then
			say "the container does not run. See 'docker logs ops-copilot' and check $dir/ops-copilot.env"
			return 1
		fi
		find_container "$dir" || return 1
	fi

	pull_new "$dir" "$tag" || return 1
	[[ -n $new ]] || return 0
	describe_new
	if ! compose_check "$dir" "$new"; then
		say 'nothing was changed'
		return 1
	fi

	phase=start previous=$container_image
	started=$(date -u +%Y%m%dT%H%M%SZ) || return 1
	write_phase "$dir" start || return 1
	finish_update "$dir"
}

main() {
	local dir status=0
	if (($# != 0)); then
		say 'usage: update.sh (it takes no argument)'
		exit 2
	fi
	export LC_ALL=C
	umask 077
	dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
	prepare_state "$dir"

	# What the run starts inherits the lock: when only this script is killed,
	# the next run does not start beside a command that still works.
	exec 9>"$dir/state/lock"
	flock -n 9 || status=$?
	if ((status == 1)); then
		say 'another run holds the lock; nothing to do'
		exit 0
	elif ((status != 0)); then
		say "cannot lock $dir/state/lock"
		exit 1
	fi
	# What killed runs left half written.
	rm -f -- "$dir"/.env.tmp.?????? "$dir"/state/*.tmp.??????

	update "$dir"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
