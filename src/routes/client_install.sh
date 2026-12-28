#!/bin/sh
# Links this computer to a Restic Browser server:
#   curl -fsSL https://SERVER/api/client/install.sh | sh -s -- https://SERVER TOKEN
# It downloads one program and runs its "install", which puts it in this
# user's own folder and starts it. Nothing needs root.
set -eu

main() {
	server="${1:-}"
	token="${2:-}"
	if [ -z "$server" ] || [ -z "$token" ]; then
		echo "Copy the whole command from the Clients screen." >&2
		exit 1
	fi
	case "$( uname -s ) $( uname -m )" in
		"Darwin arm64")                      system=macos-arm64 ;;
		"Darwin x86_64")
			# A terminal under Rosetta says x86_64 on an Apple processor.
			if [ "$( sysctl -n sysctl.proc_translated 2>/dev/null || true )" = 1 ]; then system=macos-arm64; else system=macos-intel; fi ;;
		"Linux x86_64"|"Linux amd64")        system=linux ;;
		"Linux aarch64"|"Linux arm64")       system=linux-arm64 ;;
		*) echo "There is no client for this computer: $( uname -s ) $( uname -m )." >&2; exit 1 ;;
	esac
	folder="$( mktemp -d )"
	trap 'rm -rf "$folder"' EXIT
	program="${folder}/restic-client"
	echo "Downloading the client..."
	# The token goes in on standard input, where no list of processes shows it.
	printf 'header = "X-Restic-Client: %s"\n' "$token" \
		| curl -fsS -K - -o "$program" "${server}/api/client/programs/${system}" \
		|| { echo "The download failed. If the command is over 15 minutes old, make a new one." >&2; exit 1; }
	chmod 700 "$program"
	"$program" install "$server" "$token"
}

main "$@"
