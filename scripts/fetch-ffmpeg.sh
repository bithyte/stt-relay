#!/usr/bin/env bash
# fetch-ffmpeg.sh OSARCH OUTDIR
# Downloads the pinned ffmpeg build and writes
# OUTDIR/ffmpeg-OSARCH-VERSION.tar.gz with ffmpeg alone, its license and where
# it came from.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 OSARCH OUTDIR" >&2; exit 2; }
osarch=$1 outdir=$2
scripts=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=versions.env
. "$scripts/versions.env"

case $osarch in
linux-x64) asset=$FFMPEG_LINUX_X64 sha256=$FFMPEG_LINUX_X64_SHA256 binary=ffmpeg ;;
windows-x64) asset=$FFMPEG_WINDOWS_X64 sha256=$FFMPEG_WINDOWS_X64_SHA256 binary=ffmpeg.exe ;;
*) echo "no ffmpeg is pinned for $osarch" >&2; exit 2 ;;
esac

work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT
"$scripts/download.sh" "$FFMPEG_URL/$asset" "$sha256" "$work/$asset"
case $asset in
*.zip)
	dir=${asset%.zip}
	unzip -q "$work/$asset" "$dir/bin/$binary" "$dir/LICENSE.txt" -d "$work"
	;;
*)
	dir=${asset%.tar.xz}
	tar -xJf "$work/$asset" -C "$work" "$dir/bin/$binary" "$dir/LICENSE.txt"
	;;
esac
printf '%s\n' "ffmpeg $FFMPEG_VERSION" "$FFMPEG_URL/$asset" "sha256 $sha256" >"$work/SOURCE"
"$scripts/package.sh" "$outdir/ffmpeg-$osarch-$FFMPEG_VERSION.tar.gz" "" \
	"$work/$dir/bin/$binary" "$work/$dir/LICENSE.txt" "$work/SOURCE"
