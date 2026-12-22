#!/usr/bin/env bash
# build-engine.sh TARGET OUTDIR
# Builds whisper-server, and parakeet-server on Linux, from the pinned sources
# and writes OUTDIR/ENGINE-TARGET-VERSION.tar.gz. It needs git, cmake, a C++
# compiler, for Vulkan glslc and the Vulkan headers, and for parakeet Go.
# JOBS sets how many compilers run at once.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 TARGET OUTDIR" >&2; exit 2; }
target=$1
scripts=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$2"
outdir=$(cd "$2" && pwd)
# shellcheck source=versions.env
. "$scripts/versions.env"
jobs=${JOBS:-$(getconf _NPROCESSORS_ONLN)}

case $target in
linux-x64-cpu) flags=() ;;
linux-x64-vulkan) flags=(-DGGML_VULKAN=ON) ;;
*) echo "can't build for $target" >&2; exit 2 ;;
esac

# checkout REPO COMMIT DIR
checkout() {
	git init -q "$3"
	git -C "$3" config core.autocrlf false
	git -C "$3" fetch -q --depth 1 "$1" "$2"
	git -C "$3" -c advice.detachedHead=false checkout -q FETCH_HEAD
	local head
	head=$(git -C "$3" rev-parse HEAD)
	[ "$head" = "$2" ] || { echo "$1 is at $head, want $2" >&2; exit 1; }
}

# The paths end up in the binaries, so they are the same each time.
work=$outdir/build-$target
mkdir "$work" || { echo "another build is running, or one was killed and left it behind" >&2; exit 1; }
trap 'rm -rf "${work:?}"' EXIT
whisper=$work/whisper.cpp
parakeet=$work/parakeet-server

checkout "$WHISPER_REPO" "$WHISPER_COMMIT" "$whisper"
git -C "$whisper" apply "$scripts/../patches/whisper-server-vad-word-times.patch"

# With this set, ggml would leave out AVX and all after it.
unset SOURCE_DATE_EPOCH
# ${flags[@]+...} because bash 3.2 takes an empty array for unset.
# shellcheck disable=SC2016
cmake -S "$whisper" -B "$whisper/build" \
	-DCMAKE_BUILD_TYPE=Release \
	-DBUILD_SHARED_LIBS=ON \
	-DGGML_NATIVE=OFF \
	-DGGML_OPENMP=OFF \
	-DWHISPER_BUILD_TESTS=OFF \
	-DCMAKE_BUILD_WITH_INSTALL_RPATH=ON \
	-DCMAKE_INSTALL_RPATH='$ORIGIN' \
	${flags[@]+"${flags[@]}"}
cmake --build "$whisper/build" --config Release -j "$jobs" --target whisper-server parakeet

checkout "$PARAKEET_REPO" "$PARAKEET_COMMIT" "$parakeet"
# shellcheck disable=SC2016
make -C "$parakeet" build WHISPER_CPP_DIR="$whisper" RPATH='$$ORIGIN'

libs=$whisper/build/bin
# Both archives carry whisper.cpp's libraries, and so its license.
cp "$whisper/LICENSE" "$work/LICENSE.whisper.cpp"
cp "$parakeet/LICENSE" "$work/LICENSE.parakeet-server"
"$scripts/package.sh" "$outdir/whisper-$target-$WHISPER_VERSION.tar.gz" "$libs" \
	"$libs/whisper-server" "$work/LICENSE.whisper.cpp"
"$scripts/package.sh" "$outdir/parakeet-$target-$PARAKEET_VERSION.tar.gz" "$libs" \
	"$parakeet/bin/parakeet-server" "$work/LICENSE.parakeet-server" "$work/LICENSE.whisper.cpp"
