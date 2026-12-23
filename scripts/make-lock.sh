#!/usr/bin/env bash
# make-lock.sh BASE_URL DIR
# Prints an engines.lock for the archives in DIR, which are to be found at
# BASE_URL. They are named NAME-TARGET-VERSION.tar.gz.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 BASE_URL DIR" >&2; exit 2; }
base=${1%/} dir=$2

sha256() {
	if command -v sha256sum >/dev/null; then
		sha256sum <"$1" | cut -c1-64
	else
		shasum -a 256 <"$1" | cut -c1-64
	fi
}

# Targets and versions have dashes too, so a name can't just be split.
known="whisper-linux-x64-vulkan whisper-linux-x64-cpu whisper-darwin-arm64-metal whisper-windows-x64-cuda12
parakeet-linux-x64-vulkan parakeet-linux-x64-cpu parakeet-darwin-arm64-metal
ffmpeg-linux-x64 ffmpeg-darwin-arm64 ffmpeg-windows-x64"

lines="" seen=" "
for path in "$dir"/*.tar.gz; do
	[ -e "$path" ] || { echo "$dir has no archives" >&2; exit 1; }
	file=${path##*/}
	build=""
	for k in $known; do
		case $file in "$k"-?*.tar.gz) build=$k ;; esac
	done
	[ -n "$build" ] || { echo "$file is not NAME-TARGET-VERSION.tar.gz with a known name and target" >&2; exit 1; }
	case $seen in *" $build "*) echo "$dir has more than one $build" >&2; exit 1 ;; esac
	seen="$seen$build "
	version=${file#"$build-"}
	version=${version%.tar.gz}
	sum=$(sha256 "$path")
	lines="$lines${build%%-*} ${build#*-} $version $base/$file $sum
"
done
printf '# NAME TARGET VERSION URL SHA256\n%s' "$lines"
