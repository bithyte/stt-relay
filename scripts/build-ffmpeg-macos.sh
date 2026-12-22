#!/usr/bin/env bash
# build-ffmpeg-macos.sh OUTDIR
# Builds the pinned ffmpeg on an ARM Mac with Xcode's command line tools and
# writes OUTDIR/ffmpeg-darwin-arm64-VERSION.tar.gz with ffmpeg alone, its
# license and where it came from. The configuration has no GPL parts. It leaves
# OUTDIR/build-ffmpeg-darwin-arm64 behind, and stops if that is there already.
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: $0 OUTDIR" >&2; exit 2; }
scripts=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$1"
outdir=$(cd "$1" && pwd)
# shellcheck source=versions.env
. "$scripts/versions.env"

version=$FFMPEG_MACOS_VERSION
work=$outdir/build-ffmpeg-darwin-arm64
mkdir "$work" || { echo "remove what an earlier build left there" >&2; exit 1; }
"$scripts/download.sh" "$FFMPEG_MACOS_URL" "$FFMPEG_MACOS_SHA256" "$work/ffmpeg.tar.xz"
tar -xJf "$work/ffmpeg.tar.xz" -C "$work"
cd "$work/ffmpeg-$version"

flags=(--disable-autodetect --enable-zlib --disable-doc --disable-ffplay --disable-ffprobe --disable-network)
export MACOSX_DEPLOYMENT_TARGET=14.0
./configure "${flags[@]}"
make -j "$(getconf _NPROCESSORS_ONLN)" ffmpeg

printf '%s\n' "ffmpeg $version" "$FFMPEG_MACOS_URL" "sha256 $FFMPEG_MACOS_SHA256" \
	"configure ${flags[*]}" >"$work/SOURCE"
"$scripts/package.sh" "$outdir/ffmpeg-darwin-arm64-$version.tar.gz" "" \
	ffmpeg COPYING.LGPLv2.1 "$work/SOURCE"
