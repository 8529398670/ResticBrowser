#!/usr/bin/env bash
# Build the client for linked computers (client/) into dist/clients, where a
# server run from this checkout hands it out. The Docker image has its own.
#
#   scripts/build_client.sh         for this computer's own system, with cargo
#   scripts/build_client.sh --all   for every system, with Docker
#
# Each needs a restic to go with it: --all downloads the pinned release, and
# without it the one installed here is used.
set -euo pipefail
cd "$( dirname "${BASH_SOURCE[0]}" )/.."

OUT="dist/clients"
mkdir -p "$OUT"

if [ "${1:-}" = "--all" ] && [ $# -eq 1 ]; then
	docker build -f docker/Dockerfile --target clients --output "type=local,dest=${OUT}" .
	ls -l "$OUT"
	exit 0
fi
if [ $# -gt 0 ]; then
	sed -n '5,6s/^# *//p' "${BASH_SOURCE[0]}" >&2
	exit 1
fi

case "$( uname -s ) $( uname -m )" in
	"Darwin arm64")   SYSTEM="macos-arm64" ;;
	"Darwin x86_64")  SYSTEM="macos-intel" ;;
	"Linux x86_64")   SYSTEM="linux" ;;
	"Linux aarch64")  SYSTEM="linux-arm64" ;;
	*) echo "ERROR: no client for this system. Use --all." >&2; exit 1 ;;
esac
RESTIC="$( command -v restic || true )"
if [ -z "$RESTIC" ]; then
	echo "ERROR: restic is not installed here. Install it, or use --all." >&2
	exit 1
fi
cargo build --release -p restic-client
cp target/release/restic-client "${OUT}/restic-client-${SYSTEM}"
gzip -n -c "$RESTIC" > "${OUT}/restic-${SYSTEM}.gz"
ls -l "$OUT"
