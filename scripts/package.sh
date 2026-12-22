#!/usr/bin/env bash
# package.sh ARCHIVE LIBDIR FILE...
# Writes a flat .tar.gz of the files and of the shared libraries that they
# need and LIBDIR has. Each library is a regular file with the name it is
# looked up by. LIBDIR is "" if there are none, or if they are among the files,
# as they have to be on Windows. The same input gives the same archive.
set -euo pipefail

[ $# -ge 3 ] || { echo "usage: $0 ARCHIVE LIBDIR FILE..." >&2; exit 2; }
archive=$1 libdir=$2
shift 2

# needed prints the names of the libraries that a file asks for.
needed() {
	case $(uname -s) in
	Linux) readelf -d "$1" | sed -n 's/.*(NEEDED).*\[\(.*\)\]$/\1/p' ;;
	Darwin) otool -L "$1" | sed -n 's|^[[:space:]]*@rpath/\([^ ]*\) (.*|\1|p' ;;
	*) echo "don't know how to list the libraries of $1 on $(uname -s)" >&2; return 1 ;;
	esac
}

stage=$(mktemp -d)
trap 'rm -rf "${stage:?}"' EXIT

add_libs_of() {
	local lib libs
	libs=$(needed "$1")
	for lib in $libs; do
		if [ -e "$libdir/$lib" ] && [ ! -e "$stage/$lib" ]; then
			cp -L "$libdir/$lib" "$stage/$lib"
			add_libs_of "$stage/$lib"
		fi
	done
}

for file in "$@"; do
	cp -L "$file" "$stage/"
	if [ -n "$libdir" ] && [ -x "$file" ]; then
		add_libs_of "$file"
	fi
done

for file in "$stage"/*; do
	if [ -x "$file" ]; then chmod 755 "$file"; else chmod 644 "$file"; fi
	TZ=UTC touch -t 200001010000 "$file"
done
case $(tar --version) in
bsdtar*) owner="--uid 0 --gid 0 --uname= --gname=" ;;
*) owner="--owner=0 --group=0 --numeric-owner" ;;
esac
mkdir -p "$(dirname "$archive")"
# The glob sorts, and COPYFILE_DISABLE keeps macOS from adding ._ files.
# shellcheck disable=SC2086
(cd "$stage" && LC_ALL=C && COPYFILE_DISABLE=1 tar --format=ustar $owner -cf - -- *) | gzip -9n >"$archive.part"
mv "$archive.part" "$archive"
echo "wrote $archive"
