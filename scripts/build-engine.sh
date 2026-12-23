#!/usr/bin/env bash
# build-engine.sh TARGET OUTDIR
# Builds whisper-server, and parakeet-server except on Windows, from the pinned
# sources and writes OUTDIR/ENGINE-TARGET-VERSION.tar.gz. It needs git, cmake, a
# C++ compiler, for Vulkan glslc and the Vulkan headers, and for parakeet Go. On
# Windows it runs in Git Bash, started from a prompt where vcvars64.bat ran, and
# needs Ninja and what install-cuda.ps1 installs.
# JOBS sets how many compilers run at once.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 TARGET OUTDIR" >&2; exit 2; }
target=$1
scripts=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$2"
outdir=$(cd "$2" && pwd)
# shellcheck source=versions.env
. "$scripts/versions.env"
jobs=${JOBS:-${NUMBER_OF_PROCESSORS:-$(getconf _NPROCESSORS_ONLN)}} # Windows sets the second

# shellcheck disable=SC2016
rpath='$ORIGIN'
case $target in
linux-x64-cpu) flags=() ;;
linux-x64-vulkan) flags=(-DGGML_VULKAN=ON) ;;
darwin-arm64-metal)
	flags=(-DGGML_METAL=ON -DGGML_METAL_EMBED_LIBRARY=ON)
	export MACOSX_DEPLOYMENT_TARGET=14.0 # for cmake, and for cgo in parakeet-server
	rpath=@loader_path
	;;
windows-x64-cuda12)
	flags=(-G Ninja -DGGML_CUDA=ON -DCMAKE_C_COMPILER=cl -DCMAKE_CXX_COMPILER=cl)
	cl=$(command -v cl) || { echo "no cl on PATH, run vcvars64.bat first" >&2; exit 1; }
	PATH=$(dirname "$cl"):$PATH # Git Bash has a link of its own
	cuda=$(cygpath -u "${CUDA_PATH:?}")
	crt=$(cygpath -u "${VCToolsRedistDir:?}")/x64/Microsoft.VC143.CRT
	;;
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
# On Windows a file may still be held open. That mustn't fail a finished build.
trap 'rm -rf "${work:?}" || true' EXIT
whisper=$work/whisper.cpp
parakeet=$work/parakeet-server

checkout "$WHISPER_REPO" "$WHISPER_COMMIT" "$whisper"
git -C "$whisper" apply "$scripts/../patches/whisper-server-vad-word-times.patch"

# With this set, ggml would leave out AVX and all after it.
unset SOURCE_DATE_EPOCH
# Without GGML_CCACHE=OFF it would use any ccache that is on PATH.
# ${flags[@]+...} because bash 3.2 takes an empty array for unset.
cmake -S "$whisper" -B "$whisper/build" \
	-DCMAKE_BUILD_TYPE=Release \
	-DBUILD_SHARED_LIBS=ON \
	-DGGML_NATIVE=OFF \
	-DGGML_OPENMP=OFF \
	-DGGML_CCACHE=OFF \
	-DWHISPER_BUILD_TESTS=OFF \
	-DCMAKE_BUILD_WITH_INSTALL_RPATH=ON \
	-DCMAKE_INSTALL_RPATH="$rpath" \
	${flags[@]+"${flags[@]}"}
cmake --build "$whisper/build" --config Release -j "$jobs" --target whisper-server

libs=$whisper/build/bin
archive=$outdir/whisper-$target-$WHISPER_VERSION.tar.gz
cp "$whisper/LICENSE" "$work/LICENSE.whisper.cpp"
case $target in
windows-*)
	cp "$cuda/LICENSE" "$work/LICENSE.cuda"
	"$scripts/package.sh" "$archive" "" "$libs/whisper-server.exe" "$libs"/*.dll \
		"$cuda/bin/cudart64_12.dll" "$cuda/bin/cublas64_12.dll" "$cuda/bin/cublasLt64_12.dll" \
		"$crt"/*.dll "$work/LICENSE.whisper.cpp" "$work/LICENSE.cuda"
	;;
*) "$scripts/package.sh" "$archive" "$libs" "$libs/whisper-server" "$work/LICENSE.whisper.cpp" ;;
esac

case $target in windows-*) exit 0 ;; esac # no parakeet-server there yet
cmake --build "$whisper/build" --config Release -j "$jobs" --target parakeet
checkout "$PARAKEET_REPO" "$PARAKEET_COMMIT" "$parakeet"
# make wants $$ for a $.
make -C "$parakeet" build WHISPER_CPP_DIR="$whisper" RPATH="${rpath/\$/\$\$}"
# It uses whisper.cpp's libraries, so it carries both licenses.
cp "$parakeet/LICENSE" "$work/LICENSE.parakeet-server"
"$scripts/package.sh" "$outdir/parakeet-$target-$PARAKEET_VERSION.tar.gz" "$libs" \
	"$parakeet/bin/parakeet-server" "$work/LICENSE.parakeet-server" "$work/LICENSE.whisper.cpp"
