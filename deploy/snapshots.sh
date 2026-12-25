#!/usr/bin/env bash
# Restores or clears the pre-migration snapshots of one update (ADR 0005
# decision 3, ADR 0028 decisions 7 to 9). It is the only script that touches
# the data directory. update.sh runs it as the container's user, in an
# environment that holds only PATH; it refuses to run as root, because the
# container can plant a symlink in that directory.
#
#   snapshots.sh restore <data dir> <started>
#   snapshots.sh clear   <data dir> <started>
#
# <started> is the UTC second at which the new image was first started, as
# `date -u +%Y%m%dT%H%M%SZ` prints it. A snapshot belongs to the update when
# the time in its name is at or after <started>.
#
# restore puts the oldest schema among those snapshots back as the database
# and prints the name of the snapshot; with no snapshot it changes and prints
# nothing. The container must be stopped. A restore that failed can be run
# again: the snapshot is copied, never moved.
#
# clear deletes those snapshots, so that a corrected image does not meet the
# binary's limit on failed migrations, and any copy a killed restore left.
#
# Exit status: 0 done, 1 refused or failed (the reason is on stderr), 2 wrong
# usage.
set -euo pipefail
umask 077
# Fixed ranges and order in patterns, and messages in one language.
export LC_ALL=C

# The snapshot names the store writes. A version has at most 18 digits, so it
# fits the shell's integers.
readonly name_pattern='^pre-migration-v(0|[1-9][0-9]{0,17})-to-v(0|[1-9][0-9]{0,17})-([0-9]{8}T[0-9]{6}Z)\.db$'

say() {
	printf 'ops-copilot-snapshots: %s\n' "$*" >&2
}

die() {
	say "$*"
	exit 1
}

usage() {
	say 'usage: snapshots.sh restore|clear <data dir> <started>'
	exit 2
}

# is_time <text>: true for a real UTC time in the form of <started>. Times in
# this form sort as text.
is_time() {
	[[ $1 =~ ^([0-9]{4})([0-9]{2})([0-9]{2})T([0-9]{2})([0-9]{2})([0-9]{2})Z$ ]] || return 1
	local -i year=10#${BASH_REMATCH[1]} month=10#${BASH_REMATCH[2]} day=10#${BASH_REMATCH[3]}
	local -i hour=10#${BASH_REMATCH[4]} minute=10#${BASH_REMATCH[5]} second=10#${BASH_REMATCH[6]}
	local -i days=31
	case $month in
	4 | 6 | 9 | 11) days=30 ;;
	2) days=$((year % 4 == 0 && (year % 100 != 0 || year % 400 == 0) ? 29 : 28)) ;;
	esac
	((month >= 1 && month <= 12 && day >= 1 && day <= days && hour < 24 && minute < 60 && second < 60))
}

# is_file <path>: true for a regular file that is not a symlink.
is_file() {
	[[ -f $1 && ! -L $1 ]]
}

# parse_name <name>: true for a snapshot name; sets snapshot_from and
# snapshot_at.
parse_name() {
	[[ $1 =~ $name_pattern ]] || return 1
	snapshot_from=${BASH_REMATCH[1]}
	snapshot_at=${BASH_REMATCH[3]}
	is_time "$snapshot_at"
}

# check_data: fails unless the data directory, snapshots/ and the database
# are what the store makes, or the last two are absent. Without the access
# checks, a directory that cannot be read would look empty.
check_data() {
	[[ -d $data && ! -L $data ]] || die "$data is not a directory"
	[[ -r $data && -w $data && -x $data ]] || die "no access to $data"
	if [[ -e $snapshots || -L $snapshots ]]; then
		[[ -d $snapshots && ! -L $snapshots ]] || die "$snapshots is not a directory"
		[[ -r $snapshots && -x $snapshots ]] || die "no access to $snapshots"
	fi
	if [[ -e $database || -L $database ]]; then
		is_file "$database" || die "$database is not a regular file"
	fi
}

# find_snapshots: sets candidates to the names of the update's snapshots.
find_snapshots() {
	local path name
	candidates=()
	for path in "$snapshots"/pre-migration-v*.db; do
		name=${path##*/}
		if is_file "$path" && parse_name "$name" && [[ ! $snapshot_at < $started ]]; then
			candidates+=("$name")
		fi
	done
}

# choose_snapshot: sets chosen to the candidate with the lowest <from>, then
# the earliest time: the only one sure to hold the previous image's schema.
# Fails when a candidate is named later than the clock, since the times then
# say nothing about the order.
choose_snapshot() {
	local now name from='' at=''
	now=$(date -u +%Y%m%dT%H%M%SZ) || die 'cannot read the clock'
	is_time "$now" || die 'cannot read the clock'
	chosen=''
	for name in "${candidates[@]}"; do
		parse_name "$name"
		[[ ! $snapshot_at > $now ]] || die "$name is later than the clock, $now: not choosing a snapshot"
		if [[ -z $chosen ]] || ((snapshot_from < from)) ||
			{ ((snapshot_from == from)) && [[ $snapshot_at < $at ]]; }; then
			chosen=$name from=$snapshot_from at=$snapshot_at
		fi
	done
}

# check_room: fails unless the volume has room for a copy of the chosen
# snapshot, once the copies that killed runs left are gone.
check_room() {
	local need free links usage path
	need=$(stat -c %s -- "$snapshots/$chosen") || die "cannot read the size of $chosen"
	free=$(df -B1 --output=avail -- "$data") || die "cannot read the free room of $data"
	free=${free##*[!0-9]}
	[[ -n $free ]] || die "cannot read the free room of $data"
	for path in "${leftovers[@]}"; do
		# Allocated blocks and their size: what deleting the file gives back,
		# unless it has a second name.
		usage=$(stat -c '%h %b*%B' -- "$path" 2>/dev/null) || die 'cannot read the size of a leftover copy'
		links=${usage%% *}
		if ((links == 1)); then
			free=$((free + ${usage#* }))
		fi
	done
	((need <= free)) || die "no room to restore $chosen: it needs $need bytes, $free are free"
}

# find_leftovers: sets leftovers to the copies that killed restores left.
find_leftovers() {
	local path
	leftovers=()
	for path in "$database".restore.*; do
		if is_file "$path"; then
			leftovers+=("$path")
		fi
	done
}

remove_leftovers() {
	((${#leftovers[@]} > 0)) || return 0
	# Its own message would print names that anyone could have chosen.
	rm -f -- "${leftovers[@]}" 2>/dev/null || die 'cannot remove a leftover copy'
}

restore() {
	find_snapshots
	((${#candidates[@]} > 0)) || return 0
	choose_snapshot
	[[ -r $snapshots/$chosen ]] || die "cannot read $chosen"

	find_leftovers
	check_room
	remove_leftovers

	# From here on the database is not usable until the rename. The -wal goes
	# first: SQLite would replay it into the restored database.
	rm -f -- "$database-wal" "$database-shm" || die 'cannot remove the -wal and -shm files'
	copy=$(mktemp -- "$database.restore.XXXXXX") || die "cannot make a file in $data"
	cp -- "$snapshots/$chosen" "$copy" || die "cannot copy $chosen"
	chmod 0600 -- "$copy" || die 'cannot set the mode of the copy'
	sync -- "$copy" || die 'cannot write the copy to disk'
	mv -fT -- "$copy" "$database" || die 'cannot put the copy in place'
	copy=''
	sync -- "$data" || die "cannot write $data to disk"
	printf '%s\n' "$chosen"
}

clear_snapshots() {
	local name
	local -a paths=()
	find_leftovers
	remove_leftovers
	find_snapshots
	((${#candidates[@]} > 0)) || return 0
	# Not a pattern substitution: it would change an & in the directory.
	for name in "${candidates[@]}"; do
		paths+=("$snapshots/$name")
	done
	rm -f -- "${paths[@]}" || die 'cannot delete a snapshot'
	sync -- "$snapshots" || die "cannot write $snapshots to disk"
}

# remove_copy: on exit, removes the copy of a restore that failed.
remove_copy() {
	if [[ -n $copy ]]; then
		rm -f -- "$copy" || say 'cannot remove the copy; the next restore will'
	fi
}

main() {
	(($# == 3)) || usage
	[[ $1 == restore || $1 == clear ]] || usage
	# Bash keeps an EUID it finds in the environment, and then the variable is
	# not read-only.
	[[ ${EUID@a} == *r* ]] || die 'EUID must not be set in the environment'
	((EUID != 0)) || die 'must not run as root'

	# A slash at the end would make a symlink look like its directory.
	data=$2
	while [[ $data == ?*/ ]]; do
		data=${data%/}
	done
	started=$3
	is_time "$started" || die '<started> is not a time as 20060102T150405Z'
	database=$data/ops-copilot.db
	snapshots=$data/snapshots
	copy=''
	trap remove_copy EXIT
	shopt -s nullglob

	check_data
	case $1 in
	restore) restore ;;
	clear) clear_snapshots ;;
	esac
}

main "$@"
