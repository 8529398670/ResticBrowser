# Shared by the docker/*.sh scripts. Sourced, not run, from the
# project root -- which is also the build context.
#
# build_image gets the image -- the one docker/ship.sh sent for this commit, or
# else a build of its own -- and then reads config.yaml *through it*: the
# binary inside is the YAML parser, so these scripts get exactly the defaults
# and validation the server uses, and the host needs nothing but Docker. That
# ordering is also why the image name -- which lives in config.yaml like
# everything else -- is applied as a tag after the build rather than passed to
# it.
#
# Afterwards these are set: IMAGE_ID, CONFIG_FILE, SECRET_FILE, VERSION,
# DOCKER_SETTINGS (the assignments below, as text), and every docker_* /
# server_* value printed by `config shell docker` (see
# server/config/command.go for the list), including docker_url.

CONFIG_FILE="$( pwd )/config/config.yaml"
SECRET_FILE="$( pwd )/config/secret.key"
DOCKERFILE="docker/Dockerfile"

# How the app is run inside the container, for `docker exec`: so a script that
# talks to a running container (docker/login.sh) reads the same in every
# webserver template.
APP_IN_CONTAINER=( /app/server )

# The container sees them here (server/config/layout_container.go): config.yaml
# writable, so the owner's Settings screen can save it; secret.key read-only.
CONTAINER_CONFIG="/app/config/config.yaml"
CONTAINER_SECRET="/app/config/secret.key"

# Images built on another machine and sent here by docker/ship.sh, tagged with
# the full id of the commit they were built from.
SHIPPED_IMAGE="restic-browser-shipped"

# Whether this is a checkout that autodeploy made, on the deployment computer.
# Compiling this app there overloads it, so an unattended deploy there runs
# shipped images only.
in_autodeploy() {
	case "$PWD/" in */autodeploy/worktrees/*) return 0 ;; esac
	return 1
}

# config_dir_run runs the binary with the project's config/ folder mounted at
# /work, as the invoking user: for the commands that create or rewrite files
# there (init, secret, migrate). Mounting the folder rather than single files
# is what lets them create a file, and replace config.yaml by renaming a new
# copy over it, so a failure half way leaves the old file whole.
config_dir_run() {
	docker run --rm --network none --read-only --cap-drop ALL \
		--user "$( id -u ):$( id -g )" \
		-v "$( dirname "$CONFIG_FILE" ):/work" \
		"$IMAGE_ID" config "$@"
}

# config_run runs the freshly built binary in a throwaway container that can do
# nothing but read config.yaml: no network, read-only, no capabilities. It runs
# as the invoking user, so a 0600 config.yaml owned by that user is readable on
# Linux as well as macOS.
#
# The file is only mounted when it exists. Mounting a missing file makes Docker
# create an empty *directory* in its place, which then breaks every later run.
config_run() {
	local mount=()
	if [ -f "$CONFIG_FILE" ]; then
		mount=( -v "${CONFIG_FILE}:${CONTAINER_CONFIG}:ro" )
	fi
	docker run --rm --network none --read-only --cap-drop ALL \
		--user "$( id -u ):$( id -g )" \
		${mount[@]+"${mount[@]}"} \
		"$IMAGE_ID" config "$@"
}

# require_docker stops unless there is a docker daemon to talk to.
require_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		echo "ERROR: docker is not on PATH. Install Docker (or colima) and re-run." >&2
		exit 1
	fi
	if ! docker info >/dev/null 2>&1; then
		echo "ERROR: docker is installed but its daemon is not answering (docker info failed)." >&2
		echo "       Start Docker Desktop, or \`colima start\`, and re-run." >&2
		exit 1
	fi
}

# compile_image <context> runs docker build on that directory, and sets
# IMAGE_ID and VERSION.
compile_image() {
	local context="$1"
	local commit build_date id_file skill skill_commit

	# Version metadata, stamped into the binary exactly as build.sh does, so
	# `docker exec <name> /app/server version` is as informative as a portable
	# binary's (scripts/build.sh).
	# The version is the UTC build time (2026.10.23-1412): it sorts, it says
	# when, and the commit hash is stamped separately alongside it.
	VERSION="$( date -u +%Y.%m.%d-%H%M )"
	commit="$( git rev-parse --short HEAD 2>/dev/null || echo "unknown" )"
	build_date="$( date -u +%Y-%m-%dT%H:%M:%SZ )"
	# The skill and commit this app was scaffolded from, for /api/me. Empty
	# without .skill-origin.yaml.
	skill="$( sed -n 's/^skill:[[:space:]]*//p' .skill-origin.yaml 2>/dev/null | head -n 1 | tr -d "\"' \r" )"
	skill_commit="$( sed -n 's/^commit:[[:space:]]*//p' .skill-origin.yaml 2>/dev/null | head -n 1 | tr -d "\"' \r" )"

	id_file="$( mktemp )"
	echo "Building the image from ${DOCKERFILE}, version ${VERSION} (commit ${commit})"
	echo ""
	if ! docker build \
	       --file "${context}/${DOCKERFILE}" \
	       --iidfile "$id_file" \
	       --build-arg "VERSION=${VERSION}" \
	       --build-arg "COMMIT=${commit}" \
	       --build-arg "BUILD_DATE=${build_date}" \
	       --build-arg "SKILL=${skill}" \
	       --build-arg "SKILL_COMMIT=${skill_commit}" \
	       --label "org.opencontainers.image.version=${VERSION}" \
	       "$context"; then
		rm -f "$id_file"
		echo "" >&2
		echo "ERROR: docker build failed (above). Nothing was started or replaced." >&2
		exit 1
	fi
	IMAGE_ID="$( cat "$id_file" )"
	rm -f "$id_file"
}

# use_shipped_image sets IMAGE_ID and VERSION from the image docker/ship.sh
# sent for the commit checked out here, and fails if there is none. A checkout
# with edited files never uses one: the image was built from the commit alone.
# Untracked files are ignored, because autodeploy links data/ into its worktree.
use_shipped_image() {
	local commit
	commit="$( git rev-parse --verify --quiet HEAD 2>/dev/null )" || return 1
	[ -z "$( git status --porcelain --untracked-files=no 2>/dev/null )" ] || return 1
	IMAGE_ID="$( docker image inspect -f '{{.Id}}' "${SHIPPED_IMAGE}:${commit}" 2>/dev/null )" || return 1
	VERSION="$( docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$IMAGE_ID" )" || return 1
}

# prune_shipped_images removes the shipped images older than the one in use.
# A newer one is for a push that is about to be deployed, so it stays.
prune_shipped_images() {
	local commit old
	commit="$( git rev-parse --verify --quiet HEAD 2>/dev/null )" || return 0
	docker image inspect "${SHIPPED_IMAGE}:${commit}" >/dev/null 2>&1 || return 0
	old="$( docker image ls --filter "before=${SHIPPED_IMAGE}:${commit}" \
	       --format '{{.Repository}}:{{.Tag}}' "$SHIPPED_IMAGE" )" || return 0
	[ -z "$old" ] || printf '%s\n' "$old" | xargs docker image rm >/dev/null 2>&1 || true
}

# build_image [extra-tag]
build_image() {
	local extra_tag="${1:-}"
	local assignments

	require_docker

	local mounted
	for mounted in "$CONFIG_FILE" "$SECRET_FILE"; do
		if [ -d "$mounted" ]; then
			echo "ERROR: ${mounted} is a directory. Docker creates one when asked to" >&2
			echo "       mount a file that does not exist. Remove it and re-run." >&2
			exit 1
		fi
	done

	if use_shipped_image; then
		echo "Using the image shipped for commit $( git rev-parse --short HEAD ), version ${VERSION}. Nothing is built here."
	elif in_autodeploy && [ ! -t 0 ]; then
		echo "ERROR: no image was shipped for commit $( git rev-parse --short HEAD ), and this computer does not" >&2
		echo "       compile the app unattended. Nothing was started or replaced. Run" >&2
		echo "       docker/ship.sh on the development machine, then deploy again." >&2
		exit 1
	else
		compile_image .
	fi

	# With no config.yaml yet this reads the defaults, which is all a CI build
	# needs to name the image. docker/run.sh creates the real file before it
	# starts anything.
	#
	# Assigned before it is eval'd so that a validation error stops the script:
	# `eval "$( failing )"` would quietly eval nothing and carry on.
	assignments="$( config_run shell docker )"
	eval "$assignments"
	DOCKER_SETTINGS="$assignments"

	# Before anything acts on docker.*: the tag below, and whatever the calling
	# script does with the container name, data_dir and ports.
	confirm_docker_changes

	docker tag "$IMAGE_ID" "${docker_image}:latest"
	if [ -n "$extra_tag" ]; then
		docker tag "$IMAGE_ID" "${docker_image}:${extra_tag}"
		echo "Also tagged ${docker_image}:${extra_tag}"
	fi
	echo "Tagged ${docker_image}:latest (${VERSION}, image ${IMAGE_ID#sha256:})"
}

# confirm_docker_changes stops when the docker: section differs from the one
# the last start used, until someone at the host says yes. config.yaml is
# mounted writable so the Settings screen can save it, which means code inside
# a compromised container could rewrite docker.* -- the container name this
# script `docker rm -f`s, the address it publishes on, the image tag, the
# limits. The copy that counts is .run/docker.last: written here on the host,
# never mounted into the container. No copy yet (a first start) means nothing
# to compare, so it carries on. ACCEPT_DOCKER_CHANGES=true (docker/run.sh
# --accept-docker-changes) says yes without asking. A yes is recorded at once.
#
# A setting that is newer than the last start is not in that copy. With the
# value it is shipped with it counts as agreed; with any other it is asked for.
SHIPPED_SETTINGS=(
	"docker_rclone_dir='~/.config/rclone'"
	"docker_link_publish=''"
	"docker_restic_jobs_dir=''"
)

agreed_settings() { # agreed_settings <copy of the last start>
	cat "$1"
	local line
	for line in "${SHIPPED_SETTINGS[@]}"; do
		case "$DOCKER_SETTINGS" in *"${line%%=*}="*) ;; *) continue ;; esac
		grep -q "^${line%%=*}=" "$1" || printf '%s\n' "$line"
	done
}

confirm_docker_changes() {
	local last=".run/docker.last" agreed now
	[ -f "$last" ] || return 0
	agreed="$( agreed_settings "$last" | LC_ALL=C sort )"
	now="$( printf '%s\n' "$DOCKER_SETTINGS" | LC_ALL=C sort )"
	[ "$agreed" != "$now" ] || return 0
	echo "docker: settings changed since the last run (config/config.yaml):"
	# diff exits 1 when its inputs differ, which they always do here. Under
	# pipefail that would end the script silently, so the notice is made unable
	# to fail.
	diff <( printf '%s\n' "$agreed" ) <( printf '%s\n' "$now" ) \
		| sed -n 's/^< /  was  /p; s/^> /  now  /p' || true
	echo ""
	if [ "${ACCEPT_DOCKER_CHANGES:-false}" != "true" ]; then
		if [ ! -t 0 ]; then
			echo "ERROR: not applying changed docker: settings without a yes. config.yaml can" >&2
			echo "       be written from inside the container, so check them above, then run" >&2
			echo "       docker/run.sh --accept-docker-changes (or answer at a terminal)." >&2
			exit 1
		fi
		local answer=""
		read -r -p "Apply these docker: changes? [y/N] " answer || true
		case "$answer" in
			y|Y|yes|YES) ;;
			*)
				echo "Not applied. Nothing was started or replaced." >&2
				exit 1
				;;
		esac
	fi
	mkdir -p .run
	printf '%s\n' "$DOCKER_SETTINGS" > "$last"
	echo ""
}

# resolve_user sets APP_UID and APP_GID, the user the container runs as:
# docker.user, or the image's own, read back from the image so this keeps
# working if the Dockerfile ever changes it.
resolve_user() {
	if [ -n "$docker_user" ]; then
		APP_UID="${docker_user%%:*}"
		APP_GID="${docker_user##*:}"
	else
		APP_UID="$( docker run --rm --entrypoint sh "$IMAGE_ID" -c 'id -u app' )"
		APP_GID="$( docker run --rm --entrypoint sh "$IMAGE_ID" -c 'id -g app' )"
	fi
}

# resolve_repos sets REPO_MOUNTS, the -v arguments for every entry of
# restic.repos, each read-only, and stops if the container could not read one.
#
# A folder that is not there is refused before Docker sees it: Docker would
# create it, empty and owned by root, and on an unplugged drive's mount point
# that hides the mistake. The same check is then made from inside a container
# as its user, because a Docker VM shares only some of the host's folders, and
# because restic writes its files for their owner alone.
resolve_repos() {
	REPO_MOUNTS=()
	local name folder password
	while IFS=$'\t' read -r name folder password; do
		[ -n "$name" ] || continue
		if [ ! -f "${folder}/config" ]; then
			echo "ERROR: there is no restic repo for ${name} at ${folder}" >&2
			echo "       (no file named config in it). Is its drive connected? Nothing was" >&2
			echo "       started or replaced." >&2
			exit 1
		fi
		if [ ! -f "$password" ]; then
			echo "ERROR: the password file of ${name} is missing: ${password}" >&2
			echo "       Nothing was started or replaced." >&2
			exit 1
		fi
		local mounts=( -v "${folder}:/repos/${name}:ro" -v "${password}:/run/restic/${name}.pass:ro" )
		if ! docker run --rm --network none --user "${APP_UID}:${APP_GID}" "${mounts[@]}" --entrypoint sh "$IMAGE_ID" \
			-c "test -r '/repos/${name}/config' && ls '/repos/${name}/snapshots' '/repos/${name}/index' && test -r '/run/restic/${name}.pass'" >/dev/null 2>&1; then
			echo "ERROR: the container, running as ${APP_UID}:${APP_GID}, cannot read the repo ${name}" >&2
			echo "         ${folder}" >&2
			echo "         ${password}" >&2
			echo "       If only their owner may read them, set docker.user in config.yaml to" >&2
			echo "       that owner (id -u and id -g on this computer say who you are). If Docker" >&2
			echo "       runs in a VM, share the folder with it. Nothing was started or replaced." >&2
			exit 1
		fi
		REPO_MOUNTS+=( "${mounts[@]}" )
		echo "  repo    ${name}: ${folder} (read-only)"
	done <<< "$docker_repos"
}

# find_slots_dir sets SLOTS_DIR from docker.slots_dir, or to nothing when
# slots are off.
find_slots_dir() {
	case "${docker_slots_dir:-}" in
		"~/"*) SLOTS_DIR="${HOME}/${docker_slots_dir#"~/"}" ;;
		*)     SLOTS_DIR="${docker_slots_dir:-}" ;;
	esac
	SLOTS_DIR="${SLOTS_DIR%/}"
}

# unmarked_slots names the slots that can be written to from this host without
# docker/slots.sh --writable having mounted them so. That script leaves a mark
# with the drive's UUID. A mount below a slot counts too. A - means that it
# cannot be told. A slot that is a plain folder is not named: the container gets
# it read-only as part of the slots folder itself.
unmarked_slots() {
	local target uuid options number
	case "$SLOTS_DIR" in *[[:space:]\\]*) echo "-"; return 0 ;; esac
	if ! command -v findmnt >/dev/null 2>&1; then echo "-"; return 0; fi
	local real
	real="$( cd "$SLOTS_DIR" && pwd -P )"
	findmnt -r -n -o TARGET,OPTIONS | while read -r target options; do
		case "$target" in "${real}"/*) ;; *) continue ;; esac
		case ",${options}," in *,ro,*) continue ;; esac
		number="${target#"${real}"/}"
		uuid="$( findmnt -n -o UUID --mountpoint "$target" | tail -n 1 )"
		if [ -f "${real}/.writable-${number}" ] && [ "$( cat "${real}/.writable-${number}" )" = "$uuid" ]; then continue; fi
		printf '%s ' "${number%%/*}"
	done
}

# note_source writes down where the folder in a slot is on this host, for the
# app to show: a container cannot see it. A slot with a whole drive needs none.
note_source() { # note_source <number>
	local folder="${SLOTS_DIR}/$1" note="${SLOTS_DIR}/.source-$1" device top at root found=""
	command -v findmnt >/dev/null 2>&1 || return 0
	device="$( findmnt -n -o MAJ:MIN --mountpoint "$folder" 2>/dev/null | tail -n 1 | tr -d ' ' )" || true
	top="$( findmnt -n -o FSROOT --mountpoint "$folder" 2>/dev/null | tail -n 1 )" || true
	if [ -n "$device" ] && [ "$top" != "/" ]; then
		# Where the drive itself is mounted.
		while read -r at root; do
			if [ "$root" = "/" ]; then found="${at%/}${top}"; break; fi
		done < <( findmnt -r -n -o TARGET,FSROOT,MAJ:MIN | awk -v device="$device" '$3 == device { print $1 , $2 }' )
	fi
	if [ -n "$found" ]; then
		printf '%b\n' "$found" > "$note" 2>/dev/null || true
	else
		rm -f "$note" 2>/dev/null || true
	fi
}

# resolve_rclone sets RCLONE_MOUNT, for this host's own rclone config. The whole
# folder is mounted, read-only: rclone replaces the file when it changes it, and
# a file mounted by itself would stay the old one.
resolve_rclone() {
	RCLONE_MOUNT=()
	local folder="$docker_rclone_dir"
	case "$folder" in
		"~/"*) folder="${HOME}/${folder#"~/"}" ;;
	esac
	if [ -z "$folder" ] || [ ! -d "$folder" ]; then return 0; fi
	RCLONE_MOUNT=( -v "${folder}:/run/rclone:ro" )
	echo "  rclone  ${folder} (read-only)"
}

# resolve_restic_jobs sets JOBS_MOUNT, for the restic jobs that run on this host
# beside the app. Only what the screen shows is mounted, read-only.
resolve_restic_jobs() {
	JOBS_MOUNT=()
	local folder="${docker_restic_jobs_dir:-}" name
	[ -n "$folder" ] || return 0
	case "$folder" in
		"~/"*) folder="${HOME}/${folder#"~/"}" ;;
	esac
	for name in state defs; do
		if [ ! -d "${folder}/${name}" ]; then
			echo "  jobs    off: ${folder}/${name} is not there"
			JOBS_MOUNT=()
			return 0
		fi
		JOBS_MOUNT+=( -v "${folder}/${name}:/run/restic-jobs/${name}:ro" )
	done
	echo "  jobs    ${folder} (read-only)"
}

# resolve_link sets LINK_PORT, the argument that publishes the link port when
# docker.link_address is set.
resolve_link() {
	LINK_PORT=()
	[ -n "$docker_link_publish" ] || return 0
	LINK_PORT=( -p "$docker_link_publish" )
	echo "  links   ${docker_link_publish%:*} (TLS, for linked servers only)"
}

# host_addresses prints this host's name and its IPv4 addresses, which a
# container cannot see. Linked servers are told them. What Docker and virtual
# machines make for themselves is left out.
host_addresses() {
	echo "name $( hostname | sed 's/\.local$//' )"
	if command -v ip >/dev/null 2>&1; then
		ip -o -4 addr show 2>/dev/null \
			| awk '$2 !~ /^(lo|docker|br-|veth|virbr|cni|podman)/ { print "address " $4 }'
	elif command -v ifconfig >/dev/null 2>&1; then
		# macOS writes the mask as 0xfffffc00: count its bits.
		local address mask bits
		ifconfig | awk '/^[a-z]/ { name = $1 } /^[ \t]*inet / && name !~ /^(lo|bridge|vmnet|vmenet)/ {
				for ( i = 3; i < NF; i++ ) if ( $i == "netmask" ) print $2 , $( i + 1 )
			}' \
			| while read -r address mask; do
				bits=0
				mask=$(( mask ))
				while [ "$mask" -gt 0 ]; do bits=$(( bits + ( mask & 1 ) )); mask=$(( mask >> 1 )); done
				echo "address ${address}/${bits}"
			done
	fi
}

# resolve_drive_names sets NAMES_MOUNT: the names and models of the drives, as
# udev knows them. Anyone on this host may read them.
resolve_drive_names() {
	NAMES_MOUNT=()
	[ -d /run/udev/data ] && NAMES_MOUNT=( -v "/run/udev/data:/run/udev/data:ro" )
	return 0
}

# resolve_slots makes the slots folder, with 1 to 10 in it, and sets
# SLOTS_MOUNT, the argument for it.
#
# rslave is what lets a drive that is mounted in a slot later appear in the
# running container. It takes a Linux host whose mounts are shared, as systemd
# sets them up. Docker in a VM (Docker Desktop, colima) cannot do it; there the
# folder is mounted as it is at the start.
#
# The slots folder itself is always read-only. Docker would also make every
# drive that is in a slot at the start read-only, the writable ones included;
# bind-recursive=writable (Docker 25) leaves each drive as docker/slots.sh
# mounted it. It is only used while every writable drive has the script's mark.
resolve_slots() {
	SLOTS_MOUNT=()
	find_slots_dir
	[ -n "$SLOTS_DIR" ] || return 0
	local number how marked unmarked arguments
	for number in 1 2 3 4 5 6 7 8 9 10; do
		if ! mkdir -p "${SLOTS_DIR}/${number}"; then
			echo "ERROR: cannot make the slots folder ${SLOTS_DIR} (docker.slots_dir)." >&2
			echo "       Nothing was started or replaced." >&2
			exit 1
		fi
		note_source "$number"
	done
	unmarked="$( unmarked_slots )"
	marked="$( find "$SLOTS_DIR" -maxdepth 1 -name '.writable-*' | sed 's/.*-//' | sort -n | tr '\n' ' ' )"
	for how in "each" "ro,rslave" "ro"; do
		if [ "$how" = "each" ]; then
			[ -z "$unmarked" ] || continue
			case "$SLOTS_DIR" in *,*) continue ;; esac
			arguments=( --mount "type=bind,src=${SLOTS_DIR},dst=/slots,readonly,bind-propagation=rslave,bind-recursive=writable" )
		else
			arguments=( -v "${SLOTS_DIR}:/slots:${how}" )
		fi
		if docker run --rm --network none "${arguments[@]}" --entrypoint sh "$IMAGE_ID" \
			-c 'test -d /slots/10' >/dev/null 2>&1; then
			SLOTS_MOUNT=( "${arguments[@]}" )
			if [ "$how" = "each" ] && [ -n "$marked" ]; then
				echo "  slots   ${SLOTS_DIR} (read-only, but writable for slot ${marked% })"
			else
				echo "  slots   ${SLOTS_DIR} (read-only)"
			fi
			[ -n "${unmarked#-}" ] && echo "          Slot ${unmarked% } was not mounted by docker/slots.sh --writable, so every slot is read-only in the container."
			[ "$how" = "ro" ] && echo "          Docker cannot show new drives to a running container here: run docker/restart.sh after a change."
			return 0
		fi
	done
	echo "  slots   off: Docker cannot see ${SLOTS_DIR}"
}

# resolve_data_dir sets DATA_DIR. docker.data_dir is relative to the project
# directory, like every docker: path.
resolve_data_dir() {
	case "$docker_data_dir" in
		/*) DATA_DIR="$docker_data_dir" ;;
		*)  DATA_DIR="$( pwd )/${docker_data_dir#./}" ;;
	esac
	DATA_DIR="${DATA_DIR%/}"
}

# create_config writes config.yaml from the image's defaults, and a
# secret.key with a fresh key beside it unless one is there. Both are created
# as the invoking user, mode 0600, and neither ever replaces an existing file.
create_config() {
	mkdir -p "$( dirname "$CONFIG_FILE" )"
	config_dir_run init -dir /work >/dev/null
}

# create_secret writes secret.key alone: for a config.yaml copied from
# config.example.yaml.
create_secret() {
	config_dir_run secret -file /work/secret.key >/dev/null
}

# migrate_config moves server.secret_key out of a config.yaml written before
# secret.key existed. It prints only when it did something.
migrate_config() {
	config_dir_run migrate -dir /work
}

# load_last_deployment sets the docker_* values (docker_container, docker_url,
# ...) of the last successful docker/run.sh, from .run/docker.last: written on
# the host, never mounted into the container, so -- unlike config.yaml, which
# the container can write -- it is safe to act on without a rebuild. For the
# scripts that work on the running deployment rather than build one
# (docker/restart.sh, docker/logs.sh).
load_last_deployment() {
	local last=".run/docker.last"
	if [ ! -f "$last" ]; then
		echo "ERROR: no deployment from this checkout yet (no ${last})." >&2
		echo "       Start one with docker/run.sh first." >&2
		exit 1
	fi
	eval "$( cat "$last" )"
	if [ -z "$( docker ps -a -q --filter "name=^${docker_container}\$" )" ]; then
		echo "ERROR: there is no ${docker_container} container. Start it with docker/run.sh." >&2
		exit 1
	fi
}

# wait_healthy waits up to 3 minutes for the container to pass the image's
# own healthcheck (/app/server health). If it stops or never answers, it
# says which, shows the last log lines, and exits 1 instead of announcing a
# success that is not there.
wait_healthy() {
	local status="starting" state
	echo "Waiting for it to answer (up to 3 minutes)..."
	for _ in $( seq 1 360 ); do
		sleep 0.5
		state="$( docker inspect -f '{{.State.Status}}' "$docker_container" 2>/dev/null || echo "gone" )"
		if [ "$state" != "running" ]; then
			status="$state"
			break
		fi
		if docker exec "$docker_container" /app/server health >/dev/null 2>&1; then
			status="healthy"
			break
		fi
	done

	if [ "$status" != "healthy" ]; then
		echo "" >&2
		if [ "$status" = "starting" ]; then
			echo "ERROR: ${docker_container} is running but not answering after 3 minutes." >&2
		else
			echo "ERROR: ${docker_container} stopped (status: ${status}, exit code $( docker inspect -f '{{.State.ExitCode}}' "$docker_container" 2>/dev/null || echo "?" ))." >&2
		fi
		echo "       Its last log lines:" >&2
		echo "" >&2
		docker logs --tail 40 "$docker_container" 2>&1 | sed 's/^/         /' >&2
		exit 1
	fi
}
