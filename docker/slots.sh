#!/usr/bin/env bash
# Put drives in the numbered slots the container sees, and take them out,
# while it runs. The owner then adds the repos on them on the Repos screen.
#
#   docker/slots.sh list
#   docker/slots.sh mount <1-10> <device or folder> [--keep]
#   docker/slots.sh unmount <1-10>
#
# A slot is a folder in docker.slots_dir. Everything is mounted read-only: a
# read-only container mount does not make a drive that is mounted later
# read-only, so it has to be done here. --keep adds a line to /etc/fstab, by the
# drive's UUID, so it comes back to its slot after a restart or when it is
# plugged in again. unmount takes that line out.
#
# Mounting needs root: the script runs sudo for those commands alone.
set -euo pipefail
cd "$( dirname "${BASH_SOURCE[0]}" )/.."

FSTAB="/etc/fstab"

usage() {
	sed -n '5,7s/^# *//p' "${BASH_SOURCE[0]}" >&2
	exit 1
}

fail() {
	echo "ERROR: $*" >&2
	exit 1
}

source docker/lib.sh
[ -f .run/docker.last ] || fail "no deployment from this checkout yet. Start one with docker/run.sh first."
# Written on the host and never mounted into the container, unlike config.yaml.
eval "$( cat .run/docker.last )"
find_slots_dir
[ -n "$SLOTS_DIR" ] || fail "slots are off: docker.slots_dir in config/config.yaml is empty."
[ "$( uname -s )" = "Linux" ] || fail "drives are mounted in slots on Linux only. Here, put a folder in ${SLOTS_DIR}/<number> and run docker/restart.sh."

slot_folder() { # slot_folder <number>
	case "$1" in
		[1-9]|10) printf '%s/%s\n' "$SLOTS_DIR" "$1" ;;
		*) fail "a slot is a number from 1 to 10, not $1" ;;
	esac
}

is_kept() { # is_kept <folder>
	awk -v folder="$1" '$1 !~ /^#/ && $2 == folder { found = 1 } END { exit !found }' "$FSTAB"
}

backup_fstab() {
	local copy
	copy="${FSTAB}.slots-$( date -u +%Y%m%d-%H%M%S )"
	sudo cp -p "$FSTAB" "$copy"
	echo "  copied ${FSTAB} to ${copy}"
}

list() {
	local number folder facts note
	for number in 1 2 3 4 5 6 7 8 9 10; do
		folder="$( slot_folder "$number" )"
		note=""
		is_kept "$folder" && note=", kept"
		if mountpoint -q "$folder"; then
			facts="$( findmnt -n -o SOURCE,FSTYPE,SIZE --mountpoint "$folder" | tail -n 1 | tr -s ' ' )"
			case ",$( findmnt -n -o OPTIONS --mountpoint "$folder" | tail -n 1 )," in
				*,ro,*) note="read-only${note}" ;;
				*)      note="WRITABLE${note}" ;;
			esac
			printf '%3s  %s (%s)\n' "$number" "$facts" "$note"
		else
			printf '%3s  empty%s\n' "$number" "$note"
		fi
	done
}

# The user the container runs as, for drives that keep no owners.
owner_options() {
	local user="${docker_user:-10001:10001}"
	printf 'uid=%s,gid=%s,umask=0077' "${user%%:*}" "${user##*:}"
}

mount_drive() { # mount_drive <folder> <device> <keep>
	local folder="$1" device="$2" keep="$3" kind uuid options unit
	kind="$( sudo blkid -o value -s TYPE "$device" || true )"
	uuid="$( sudo blkid -o value -s UUID "$device" || true )"
	[ -n "$kind" ] || fail "there is no file system on ${device}. Name its partition, such as ${device}1 (lsblk -f lists them)."
	options="ro,nosuid,nodev,noexec"
	case "$kind" in
		exfat|vfat|ntfs|ntfs3) options="${options},$( owner_options )" ;;
	esac
	if [ "$keep" = "true" ]; then
		[ -n "$uuid" ] || fail "${device} has no UUID, so --keep cannot tell it from another drive."
		case "$folder" in *[[:space:]]*) fail "--keep needs a docker.slots_dir without spaces." ;; esac
		# Without wanted-by a drive that is plugged in again is not mounted. The
		# unit's name has a backslash in it, which fstab writes as \134.
		unit="$( systemd-escape -p --suffix=device "/dev/disk/by-uuid/${uuid}" | sed 's/\\/\\134/g' )"
		backup_fstab
		printf 'UUID=%s %s %s %s,nofail,x-systemd.device-timeout=10s,x-systemd.wanted-by=%s 0 0\n' \
			"$uuid" "$folder" "$kind" "$options" "$unit" | sudo tee -a "$FSTAB" >/dev/null
		sudo systemctl daemon-reload
	fi
	if ! sudo mount -t "$kind" -o "$options" "$device" "$folder"; then
		[ "$keep" = "true" ] && forget "$folder"
		fail "${device} was not mounted (above). If it is mounted somewhere else to write to, give that folder instead of the device."
	fi
}

# The read-only flag of a bind mount is set after it is made, and a change to a
# mount does not reach the container. So it is made and set to read-only aside,
# and what goes in the slot is a copy that is read-only from the start.
mount_folder() { # mount_folder <folder> <source>
	local folder="$1" source="$2" aside is_done=true
	aside="$( mktemp -d )"
	sudo mount --bind "$source" "$aside"
	sudo mount --make-private "$aside" \
		&& sudo mount -o remount,bind,ro,nosuid,nodev,noexec "$aside" \
		&& sudo mount --bind "$aside" "$folder" || is_done=false
	sudo umount "$aside"
	rmdir "$aside"
	[ "$is_done" = "true" ] || fail "${source} was not mounted (above)."
}

# Takes a slot's line out of fstab.
forget() { # forget <folder>
	is_kept "$1" || return 0
	local rest
	backup_fstab
	rest="$( mktemp )"
	awk -v folder="$1" '$1 ~ /^#/ || $2 != folder' "$FSTAB" > "$rest"
	# Into the file that is there, which keeps its owner and mode.
	sudo tee "$FSTAB" < "$rest" >/dev/null
	rm -f "$rest"
	sudo systemctl daemon-reload
	echo "  removed its line from ${FSTAB}"
}

COMMAND="${1:-}"
case "$COMMAND" in
	list)
		[ $# -eq 1 ] || usage
		list
		;;
	mount)
		KEEP=false
		if [ $# -eq 4 ] && [ "$4" = "--keep" ]; then KEEP=true; elif [ $# -ne 3 ]; then usage; fi
		FOLDER="$( slot_folder "$2" )"
		[ -d "$FOLDER" ] || fail "${FOLDER} is missing. docker/run.sh makes it."
		if mountpoint -q "$FOLDER"; then fail "slot $2 is taken. See docker/slots.sh list."; fi
		if is_kept "$FOLDER"; then fail "slot $2 is kept for a drive that is not connected. Free it with docker/slots.sh unmount $2."; fi
		if [ -b "$3" ]; then
			mount_drive "$FOLDER" "$3" "$KEEP"
		elif [ -d "$3" ]; then
			[ "$KEEP" = "false" ] || fail "--keep is for a drive: name its device (lsblk -f lists them), not a folder."
			mount_folder "$FOLDER" "$3"
		else
			fail "$3 is neither a drive nor a folder."
		fi
		echo "Slot $2 has $3, read-only. Add the repos on it on the Repos screen."
		;;
	unmount)
		[ $# -eq 2 ] || usage
		FOLDER="$( slot_folder "$2" )"
		if mountpoint -q "$FOLDER"; then
			sudo umount "$FOLDER" || fail "slot $2 is in use, maybe by a download or a scan. Try again in a moment."
		elif ! is_kept "$FOLDER"; then
			fail "slot $2 is empty."
		fi
		forget "$FOLDER"
		echo "Slot $2 is empty."
		;;
	*) usage ;;
esac
