#!/usr/bin/env bash
# Prepares a host for Ops Copilot, or brings the files of an installed host up
# to date (ADR 0028 decisions 1, 2, 5 and 10, ADR 0029 decision 9). Run it as
# root from a checkout of the repository. It can be run again at any time.
#
# It checks the host before it writes anything. Then it replaces compose.yaml,
# update.sh, snapshots.sh and the systemd units, and makes ops-copilot.env,
# .env, data/ and claude/ when they are missing. It never changes the two files
# or what is in the two directories after that. Once ops-copilot.env is filled
# in, it enables the timer and runs the first update.
#
# Exit status: 0 done, also when ops-copilot.env is still to be filled in;
# 1 refused or failed (the reason is on stderr); 2 wrong usage.
set -euo pipefail
set +x # A trace would print the values of ops-copilot.env.
export LC_ALL=C
# With a CDPATH of the admin's shell, cd could go somewhere else.
unset CDPATH

source_dir=.
if [[ ${BASH_SOURCE[0]} == */* ]]; then
	source_dir=${BASH_SOURCE[0]%/*}/
fi
source_dir=$(cd -- "$source_dir" && pwd -P)

# Its first part holds the functions both scripts use. Its main does not run.
# shellcheck source=deploy/update.sh
source "$source_dir/update.sh"
log_prefix=ops-copilot-install

readonly service=ops-copilot-update.service timer=ops-copilot-update.timer
# The files replaced on every run.
readonly -a scripts=(update.sh snapshots.sh) units=("$service" "$timer")
# Every command the three scripts use.
readonly -a commands=(
	bash cat chmod chown cp curl date df dirname docker env flock head id mkdir
	mktemp mv rm setpriv sleep stat sync systemctl test tr uname
)

die() {
	say "$*"
	exit 1
}

wrong_usage() {
	say "$*. See install.sh --help"
	exit 2
}

usage() {
	printf '%s\n' \
		'usage: install.sh [--dir DIR] [--unit-dir DIR]' \
		'' \
		'Installs Ops Copilot on this host, or updates the files of an install.' \
		'Run it as root. It keeps your settings and data.' \
		'' \
		'  --dir DIR       the install directory (default /opt/ops-copilot)' \
		'  --unit-dir DIR  where the systemd units go (default /etc/systemd/system);' \
		'                  only the tests need another one' \
		'  --help          show this text'
}

# --- Checks: nothing here changes the host ----------------------------------

check_commands() {
	local name missing=''
	for name in "${commands[@]}"; do
		type -P "$name" >/dev/null || missing+=" $name"
	done
	[[ -z $missing ]] || die "commands are missing:$missing. Install them, then run install.sh again"
}

# exists <path>: also true for a symlink to nothing.
exists() {
	[[ -e $1 || -L $1 ]]
}

check_docker() {
	local info version major minor
	# Without a daemon the version is empty.
	if ! info=$(run_docker info --format '{{.ServerVersion}} {{.SecurityOptions}}' 2>/dev/null) ||
		[[ $info != [0-9]* ]]; then
		die "Docker does not answer; see 'systemctl status docker'"
	fi
	if [[ $info =~ name=(rootless|userns)([],\ ]|$) ]]; then
		die 'Docker runs rootless or with userns-remap, which is not supported: the files in data/ and claude/ would belong to another user'
	fi

	version=$(COMPOSE_IMAGE='' compose / version --short 2>/dev/null) || version=''
	if [[ $version =~ ^v?([0-9]{1,6})\.([0-9]{1,6})([^0-9]|$) ]]; then
		major=$((10#${BASH_REMATCH[1]})) minor=$((10#${BASH_REMATCH[2]}))
		if ((major > 2 || (major == 2 && minor >= 30))); then
			return 0
		fi
		die "Docker Compose 2.30 or later is needed; this is $major.$minor"
	fi
	die 'Docker Compose 2.30 or later is needed, as the plugin "docker compose"'
}

# holds_only_ours <dir>: true when an install can start in the directory: it
# is empty but for state/ and what an admin may put there first: data/, from
# a backup, claude/ and compose.override.yaml.
holds_only_ours() (
	shopt -s nullglob dotglob
	for path in "$1"/*; do
		case ${path##*/} in
		data | claude | state | compose.override.yaml) ;;
		*) exit 1 ;;
		esac
	done
)

# check_inside <dir>: fails when data/, claude/, state/ or a file of state/ is
# a symlink or of another type, because root is about to change or write them.
check_inside() {
	local name
	for name in data claude state; do
		if exists "$1/$name" && [[ -L $1/$name || ! -d $1/$name ]]; then
			die "$1/$name must be a directory, and not a symlink"
		fi
	done
	for name in lock update failed previous; do
		if exists "$1/state/$name" && [[ -L $1/state/$name || ! -f $1/state/$name ]]; then
			die "$1/state/$name must be a regular file, and not a symlink"
		fi
	done
}

# check_paths <dir> <unit dir>
check_paths() {
	local name
	for name in compose.yaml .env.example "${scripts[@]}" "${units[@]/#/systemd/}"; do
		[[ -f $source_dir/$name && -r $source_dir/$name ]] || die "$source_dir/$name is missing; run install.sh from a whole checkout"
	done
	[[ -d $2 ]] || die "$2 is not a directory; install.sh needs a host with systemd"

	exists "$1" || return 0
	[[ -d $1 ]] || die "$1 is not a directory"
	# Its owner and mode are about to change, so it must not be /tmp.
	[[ -e $1/ops-copilot.env || -e $1/state/lock ]] || holds_only_ours "$1" ||
		die "$1 holds other files and is not an install of Ops Copilot; choose another directory with --dir"
	check_inside "$1"
}

check_host() {
	local user machine system
	check_commands
	user=$(id -u) || die 'cannot tell which user this is'
	[[ $user == 0 ]] || die 'must run as root'
	machine=$(uname -m) || die 'cannot tell the architecture'
	[[ $machine == x86_64 ]] || die 'the images are for amd64 only'
	# Its exit status is not 0 on a host with a failed unit, which is fine.
	system=$(systemctl is-system-running 2>/dev/null) || true
	[[ -n $system && $system != offline ]] || die 'systemd does not run this host, so nothing would start the updater'
	check_paths "$1" "$2"
	check_docker
}

# --- Files ------------------------------------------------------------------

# set_owner <path> <owner> <mode>: not recursive.
set_owner() {
	if ! chown "$2" -- "$1" || ! chmod "$3" -- "$1"; then
		die "cannot set the owner and mode of $1"
	fi
}

# take_over <dir>: makes the install directory and state/ when they are
# missing, and root's when they are not. Until the directory is root's, its
# owner can swap what is in it, so the checks of before count only when
# repeated after that.
take_over() {
	[[ -d $1 ]] || (umask 022 && mkdir -p -- "$1") || die "cannot make $1"
	set_owner "$1" root:root 0755
	check_inside "$1"
	prepare_state "$1" || die "cannot make $1/state"
	set_owner "$1/state" root:root 0700
	check_inside "$1"
	check_owners "$1"
}

# check_owners <dir>: fails when someone other than root can still steer the
# updater through a file that was there before: a file of state/, or one that
# Docker Compose reads as root by itself. An override can mount the whole host.
check_owners() {
	local name mode
	for name in lock update failed previous; do
		if [[ -e $1/state/$name && ! -O $1/state/$name ]]; then
			die "$1/state/$name does not belong to root. Delete it, then run install.sh again"
		fi
	done
	for name in .env {compose,docker-compose}.override.{yaml,yml}; do
		exists "$1/$name" || continue
		mode=$(stat -L -c %a -- "$1/$name") || die "cannot read the mode of $1/$name"
		if [[ ! -O $1/$name ]] || (((8#$mode & 8#022) != 0)); then
			die "$1/$name can be changed by someone other than root, and Docker Compose reads it as root. Check what it holds, then run: chown root:root $1/$name && chmod go-w $1/$name"
		fi
	done
}

# lock <dir>: takes the updater's lock on fd 9, waiting for a running update.
lock() {
	local status=0
	exec 9>"$1/state/lock" || die "cannot open $1/state/lock"
	flock -n 9 || status=$?
	if ((status == 1)); then
		say 'waiting for the running update to end, which takes at most 15 minutes'
		status=0
		flock 9 || status=$?
	fi
	((status == 0)) || die "cannot lock $1/state/lock"
}

# write_settings <dir>: writes .env for the first time.
write_settings() {
	printf '%s\n' \
		'# What Docker Compose fills into compose.yaml. Keep secrets out of it: they' \
		'# go in ops-copilot.env. install.sh never changes this file. Write no quotes' \
		'# and no blanks. After a change, run "docker compose up -d" here.' \
		'' \
		'# The image that runs. update.sh writes this line.' \
		'OPS_COPILOT_IMAGE=' \
		'' \
		'# Where update.sh looks for new images.' \
		'OPS_COPILOT_REGISTRY=ghcr.io/daniel-vuky' \
		'' \
		'# The IPv4 address and port the proxy in front connects to.' \
		'OPS_COPILOT_BIND=127.0.0.1:8080' |
		write_file "$1/.env" 0644
}

# warn_exposed <file>: says when the admin's file is not root's alone. It is
# the admin's, so it stays as it is.
warn_exposed() {
	local mode why=''
	mode=$(stat -L -c %a -- "$1") || die "cannot read the mode of $1"
	[[ -O $1 ]] || why='does not belong to root'
	if (((8#$mode & 8#066) != 0)); then
		why+=${why:+ and }'can be read or changed by others'
	fi
	[[ -z $why ]] || say "$1 holds secrets and $why. To fix it, run: chown root:root $1 && chmod 0600 $1"
}

# write_files <dir> <unit dir>: with the lock held.
write_files() {
	local name unit did=installed
	if exists "$1/compose.yaml"; then
		did=replaced
	fi
	# What killed runs left half written.
	rm -f -- "$1"/{ops-copilot.env,.env,compose.yaml,update.sh,snapshots.sh}.tmp.?????? "$2/$service".tmp.?????? "$2/$timer".tmp.?????? ||
		die 'cannot remove an old temporary file'

	# Only the directories themselves: the container can plant a symlink in
	# them. They come before compose.yaml, which does not start without them.
	for name in data claude; do
		[[ -d $1/$name ]] || mkdir -m 0700 -- "$1/$name" || die "cannot make $1/$name"
		set_owner "$1/$name" 65532:65532 0700
	done

	if exists "$1/ops-copilot.env"; then
		warn_exposed "$1/ops-copilot.env"
	else
		write_file "$1/ops-copilot.env" 0600 <"$source_dir/.env.example" || die 'stopped'
		say "made $1/ops-copilot.env"
	fi
	if ! exists "$1/.env"; then
		write_settings "$1" || die 'stopped'
		say "made $1/.env"
	fi

	write_file "$1/compose.yaml" 0644 <"$source_dir/compose.yaml" || die 'stopped'
	for name in "${scripts[@]}"; do
		write_file "$1/$name" 0755 <"$source_dir/$name" || die 'stopped'
	done
	for name in "${units[@]}"; do
		unit=$(<"$source_dir/systemd/$name") || die "cannot read $source_dir/systemd/$name"
		printf '%s\n' "${unit//@DIR@/"$1"}" | write_file "$2/$name" 0644 || die 'stopped'
	done
	systemctl daemon-reload || die 'systemctl daemon-reload failed'
	say "$did compose.yaml and the scripts in $1, and the units in $2"
}

# check_reach <dir>: a rollback runs snapshots.sh as the container's user. When
# this user cannot get into the directory, no database could be restored.
check_reach() {
	env -i PATH="$PATH" setpriv --reuid=65532 --regid=65532 --clear-groups --no-new-privs \
		test -x "$1/snapshots.sh" >/dev/null 2>&1
}

# --- Start ------------------------------------------------------------------

# read_missing <file>: sets missing to the names of the required variables
# that are empty in the file.
read_missing() {
	local name value emails domains
	missing=''
	for name in PUBLIC_URL GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET; do
		value=$(env_value "$1" "$name") || die "cannot read $1"
		[[ -n $value ]] || missing+=", $name"
	done
	emails=$(env_value "$1" ALLOWED_EMAILS) || die "cannot read $1"
	domains=$(env_value "$1" ALLOWED_DOMAINS) || die "cannot read $1"
	[[ -n $emails$domains ]] || missing+=', ALLOWED_EMAILS or ALLOWED_DOMAINS'
	missing=${missing#, }
}

# check_settings <dir>: fails with a message when the updater or Compose would
# not accept the files. Sets bind, and image to the one .env names.
check_settings() {
	local tag
	tag=$(moving_tag "$1") || return 1
	bind=$(bind_address "$1") || return 1
	image=$(env_value "$1/.env" OPS_COPILOT_IMAGE) || return 1
	if [[ -n $image ]]; then
		tag=''
	fi
	compose_check "$1" "$tag"
}

main() {
	local dir=/opt/ops-copilot unit_dir=/etc/systemd/system again missing bind image
	local stopped='nothing was started' first='the first'
	again=$(printf '%q ' "$source_dir/install.sh" "$@")
	again=${again% }
	while (($# > 0)); do
		case $1 in
		--help)
			usage
			exit 0
			;;
		--dir | --unit-dir)
			(($# > 1)) || wrong_usage "$1 needs a directory"
			if [[ $1 == --dir ]]; then dir=$2; else unit_dir=$2; fi
			shift 2
			;;
		*) wrong_usage 'unknown argument' ;;
		esac
	done
	# The directory goes into a systemd unit and into messages as it is.
	while [[ $dir == */ ]]; do
		dir=${dir%/}
	done
	if ! [[ $dir =~ ^/[A-Za-z0-9._/-]+$ ]] || [[ $dir/ == */./* || $dir/ == */../* ]]; then
		wrong_usage '--dir must be an absolute path of letters, digits and . _ - / only, without . or .. as a part'
	fi
	[[ $unit_dir == /* ]] || wrong_usage '--unit-dir must be an absolute path'
	umask 077
	# As compose sets it for the updater, which systemd starts without one.
	export HOME=/root

	check_host "$dir" "$unit_dir"

	take_over "$dir"
	lock "$dir"
	if exists "$dir/state/update"; then
		die "an update is not finished ($dir/state/update), so nothing was changed. Finish it with: systemctl start $service. When that fails, see: journalctl -u $service. Then run: $again"
	fi
	if exists "$dir/compose.yaml"; then
		stopped='the files were replaced, but no update was run, and the timer stays as it was'
	fi
	write_files "$dir" "$unit_dir"
	if ! check_reach "$dir"; then
		say "$stopped. The user 65532, as whom the container runs, cannot run $dir/snapshots.sh, so a failed update could not be undone. Let all users pass every directory above it (chmod o+x), on a file system without noexec, then run: $again"
		exit 1
	fi

	read_missing "$dir/ops-copilot.env"
	if [[ -n $missing ]]; then
		say "$stopped. These are empty in $dir/ops-copilot.env: $missing"
		say "next: fill them in, then run: $again"
		exit 0
	fi
	if ! check_settings "$dir"; then
		say "$stopped. Fix the reason above, then run: $again"
		exit 1
	fi

	# The service takes the lock itself.
	exec 9>&-
	systemctl enable --now "$timer" || die "cannot enable $timer"
	if [[ -n $image ]]; then
		first=an
	fi
	say "the timer is on; running $first update now, which can take some minutes"
	if ! systemctl start "$service"; then
		die "the update failed. To see why, run: journalctl -u $service"
	fi
	say "done. The timer looks for a new image every 5 minutes. To see what it did, run: journalctl -u $service"
	if [[ -n $image ]]; then
		say "when only settings or compose.yaml changed, and not the image, the container still has the old ones. To apply them, run: cd $dir && docker compose up -d"
	else
		say "next: let the proxy in front connect to $bind"
	fi
}

main "$@"
