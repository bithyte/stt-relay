#!/usr/bin/env bash
# download.sh URL SHA256 FILE
# Downloads a file, which gets its name only once its hash matches. One that is
# there already and matches is kept.
set -euo pipefail

[ $# -eq 3 ] || { echo "usage: $0 URL SHA256 FILE" >&2; exit 2; }
url=$1 want=$2 file=$3

sha256() {
	if command -v sha256sum >/dev/null; then
		sha256sum <"$1" | cut -c1-64
	else
		shasum -a 256 <"$1" | cut -c1-64
	fi
}

check() {
	local got
	got=$(sha256 "$1")
	[ "$got" = "$want" ] || { echo "$2 has sha256 $got, want $want" >&2; exit 1; }
}

if [ -e "$file" ]; then
	check "$file" "$file"
	exit
fi
mkdir -p "$(dirname "$file")"
part=$(mktemp "$file.part.XXXXXX")
trap 'rm -f "$part"' EXIT
curl -fsSL --retry 3 -o "$part" "$url"
check "$part" "$url"
mv "$part" "$file"
