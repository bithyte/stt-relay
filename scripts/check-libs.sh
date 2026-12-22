#!/usr/bin/env bash
# check-libs.sh DIR
# Checks that every program and library in an unpacked archive finds the
# libraries it asks for, in DIR or in the OS, and on macOS that its signature is
# intact and that it runs on macOS 14.0. On Windows it needs dumpbin, so run it from a prompt where
# vcvars64.bat ran. On Linux running the engine shows the same.
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: $0 DIR" >&2; exit 2; }
dir=$1
bad=0 checked=0

missing() {
	echo "$1 needs $2, which wasn't found" >&2
	bad=1
}

check_macos() {
	local file=$1 libs lib listed=0 minos
	codesign -v "$file" || bad=1
	minos=$(otool -l "$file" | awk '$1 == "minos" { print $2 }')
	echo "$file is for macOS ${minos:-unknown} and newer"
	if ! awk -v v="$minos" 'BEGIN { split(v, n, "."); exit !(v != "" && n[1] * 100 + n[2] <= 1400) }'; then
		echo "$file has to run on macOS 14.0" >&2
		bad=1
	fi
	libs=$(otool -L "$file")
	echo "$libs"
	while read -r lib; do
		listed=$((listed + 1))
		case $lib in
		/usr/lib/* | /System/Library/*) ;;
		@rpath/*) [ -e "$dir/${lib#@rpath/}" ] || missing "$file" "$lib" ;;
		*) missing "$file" "$lib" ;;
		esac
	done < <(sed -n 's/^[[:space:]]\{1,\}\([^ ]*\) (.*/\1/p' <<<"$libs")
	[ "$listed" -gt 0 ] || missing "$file" "at least one library"
}

check_windows() {
	local file=$1 out lib system listed=0
	system=$(cygpath -u "${SYSTEMROOT:?}")/System32
	# A dash, as Git Bash would take /dependents for a path.
	out=$(dumpbin -nologo -dependents "$file" | tr -d '\r')
	echo "$out"
	while read -r lib; do
		listed=$((listed + 1))
		[ ! -e "$dir/$lib" ] || continue
		case $lib in
		# The driver brings it, and install wants it there.
		nvcuda.dll) [ -e "$system/$lib" ] || echo "NOTE: $lib isn't on this machine, so $file can't start here" ;;
		# Names that Windows maps to its own libraries.
		api-ms-win-* | ext-ms-*) ;;
		# This machine has them from Visual Studio, others may not.
		msvcp* | vcruntime* | vccorlib* | concrt* | vcomp* | vcamp* | mfc* | atl*) missing "$file" "$lib" ;;
		*) [ -e "$system/$lib" ] || missing "$file" "$lib" ;;
		esac
	done < <(sed -n 's/^    \([^ ]*\.[dD][lL][lL]\)$/\1/p' <<<"$out" | tr '[:upper:]' '[:lower:]')
	[ "$listed" -gt 0 ] || missing "$file" "at least one library"
}

for file in "$dir"/*; do
	case $(uname -s) in
	Darwin)
		case $(file -b "$file") in Mach-O*) ;; *) continue ;; esac
		check_macos "$file"
		;;
	MINGW* | MSYS*)
		case $file in *.exe | *.dll) ;; *) continue ;; esac
		check_windows "$file"
		;;
	*) echo "nothing to check on $(uname -s)" >&2; exit 2 ;;
	esac
	checked=$((checked + 1))
done
[ "$checked" -gt 0 ] || { echo "$dir has no programs or libraries" >&2; exit 1; }
[ "$bad" -eq 0 ] || exit 1
echo "libraries ok: $checked files"
