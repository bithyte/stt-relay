#!/usr/bin/env bash
# smoke-engine.sh ENGINE_DIR FFMPEG_DIR
# Transcribes a clip on the CPU with the whisper-server in an unpacked archive,
# and checks that word times are right after a silence that VAD cut out, which
# they aren't without our patch. It needs curl and jq. The models are kept in
# dist/cache.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 ENGINE_DIR FFMPEG_DIR" >&2; exit 2; }
engine_dir=$(cd "$1" && pwd)
ffmpeg_dir=$(cd "$2" && pwd)
scripts=$(cd "$(dirname "$0")" && pwd)
cache=$scripts/../dist/cache
# shellcheck source=versions.env
. "$scripts/versions.env"
read -r vad_url vad_sha256 < <(awk '$1 == "vad" { print $3, $4 }' "$scripts/../internal/lock/models.lock")

"$scripts/download.sh" "$TINY_MODEL_URL" "$TINY_MODEL_SHA256" "$cache/ggml-tiny.bin"
"$scripts/download.sh" "$vad_url" "$vad_sha256" "$cache/vad.bin"
"$scripts/download.sh" "$JFK_URL" "$JFK_SHA256" "$cache/jfk.wav"

work=$(mktemp -d)
pid=""
cleanup() {
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "${work:?}"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

fail() {
	echo "smoke FAILED: $1" >&2
	tail -n 30 "$work/server.log" >&2 || true
	exit 1
}

export PATH="$ffmpeg_dir:$PATH"
ffmpeg -nostdin -loglevel error -i "$cache/jfk.wav" -af adelay=20000:all=1 "$work/late.wav"

# start runs the server on a port that nothing listens on. It returns 1 if the
# server exits, as it does if something else took the port first.
start() {
	port=$((20000 + RANDOM % 20000))
	while (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; do
		port=$((20000 + RANDOM % 20000))
	done
	"$engine_dir/whisper-server" -ng -m "$cache/ggml-tiny.bin" --vad -vm "$cache/vad.bin" \
		--convert --tmp-dir "$work" -ml 100000 -nlp -l en \
		--host 127.0.0.1 --port "$port" >"$work/server.log" 2>&1 &
	pid=$!
	local i
	for ((i = 0; i < 240; i++)); do
		if ! kill -0 "$pid" 2>/dev/null; then
			wait "$pid" 2>/dev/null || true
			pid=""
			return 1
		fi
		curl -fs -m 5 -o /dev/null "http://127.0.0.1:$port/health" && return
		sleep 0.5
	done
	fail "the server isn't ready after 2 minutes"
}
start || start || start || fail "the server exited"

# transcribe FILE prints the reply.
transcribe() {
	curl -fsS -m 300 -F "file=@$1" -F response_format=verbose_json "http://127.0.0.1:$port/inference"
}

transcribe "$cache/jfk.wav" >"$work/reply.json" || fail "no transcript"
jq -e '[.segments[].text] | join("") | contains("country")' "$work/reply.json" >/dev/null ||
	fail "wrong text: $(cat "$work/reply.json")"

transcribe "$work/late.wav" >"$work/reply.json" || fail "no transcript of the late clip"
jq -e '.segments[0].words[0].start >= 20' "$work/reply.json" >/dev/null ||
	fail "the first word should start at 20 s or later: $(jq -c '.segments[0].words[0]' "$work/reply.json")"
echo "smoke ok"
