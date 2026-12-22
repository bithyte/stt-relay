# stt-relay design

2026-12-22. Status: draft, waiting on the user's approval.

## Why

I want timestamped speech-to-text I can run on whichever machine is free or fastest (a Mac, a Linux box with an
integrated GPU, maybe a Windows PC with an NVIDIA card) and call from another one. Setting an engine up by hand on
every machine and OS is the part to get rid of. A lot of the audio is long-form Romanian (lectures, talks), but it's meant
as a general tool, not a one-off.

## Goals

- One Go binary, `stt-relay`, per OS. It does three things:
  - `stt-relay transcribe FILE...`: on-demand local run. It starts the engine, transcribes, and stops the engine.
  - `stt-relay serve`: starts the engine and keeps it loaded behind an HTTP API.
  - `stt-relay transcribe --server URL FILE...`: the same command, sent to a remote `serve` instance.
- Timestamped output: segments with start and end times always, word timings where the engine gives them.
- The tool fetches what it needs. `stt-relay install` downloads the engine build for this OS/GPU, the model and ffmpeg,
  all pinned by URL and sha256. Nothing to install by hand besides `stt-relay` itself (and a GPU driver).
- Targets: linux-x64 Vulkan, linux-x64 CPU, darwin-arm64 Metal, windows-x64 CUDA 12. Windows is "maybe": it's built and
  published, but the Mac and Linux targets come first.

## Non-goals

- More than one engine per instance. One instance runs one engine with one model. Need both? Run two `serve` instances on two
  ports.
- Spreading a batch across several servers, queues, retries across machines. Possible later as a layer on top of the client.
- Model hot-swapping, diarization, translation, streaming or live mic input, a GUI.
- Building engines on the target machine.
- Running as a background service (systemd, launchd, Windows service). `serve` runs in the foreground for now.
- Migrating any existing transcripts or matching another tool's output format.

## Anti-goals

- Silently returning garbage: looped whisper text, or an empty transcript for speech, delivered as if it were fine.
- Unpinned downloads: anything fetched without a sha256 match.
- A different install procedure on each OS.

## Constraints

- Engines:
  - `whisper` = whisper.cpp `whisper-server`. It runs on all four targets.
  - `parakeet` = `github.com/bithyte/parakeet-server`, which is Linux only today (Vulkan or CPU) and builds from source only.
    I filed https://github.com/bithyte/parakeet-server/issues/3 asking for prebuilt archives for all four targets. Until
    macOS and Windows support exists upstream, `parakeet` is a Linux-only engine.
- whisper.cpp's own release assets don't cover what we need: a Windows CUDA 12.4 zip exists, the Ubuntu tarball is CPU only
  (no Vulkan lib), and there's no macOS binary. So we build the engines ourselves (see Approaches).
- Both engines need `ffmpeg` at runtime to decode uploads (`whisper-server --convert`, parakeet-server always).
  parakeet-server only looks on PATH.
- Known whisper behaviour on long Romanian audio: large-v3 without VAD loops, repeating one invented line (a YouTube-style
  "like and subscribe" outro is typical) dozens to thousands of times. In an earlier test on 10 of the worst files,
  `--vad` with the silero model plus `-mc 0` removed every loop.
- Numbers from my own benchmark (FLEURS Romanian WER, on Linux): whisper large-v3 7.7 %, turbo ~8 %, Parakeet q8_0
  11.8 %. Parakeet is ~20x real time on the iGPU and never drops text; whisper large-v3 on the iGPU is 1.5-2.7x.
- `parakeet-cli` alone breaks on long input (memory grows quadratically; 1800 s came back empty with exit 0).
  parakeet-server chunks at silences, so that's handled upstream.
- Code style: follow `parakeet-server` (Go, stdlib only, `cmd/` + `internal/`, Makefile targets).

## Approaches

How the tool gets engine builds for each OS/GPU:

1. **Our own release builds (picked).** A GitHub Actions workflow in this repo builds `whisper-server` for each target, plus
   `parakeet-server` for Linux until upstream publishes builds. It uploads them as release assets with an `engines.lock`
   (target, engine, version, URL, sha256). The tool only downloads pinned, hash-checked archives, the same flow everywhere.
   Cost: we maintain the CI matrix, and the Mac and Windows CUDA jobs are slow.
2. Mixed upstream sources: the upstream Windows zip, `brew install whisper-cpp` on the Mac, binaries pulled out of the
   official whisper.cpp Vulkan container image on Linux. No CI of our own, but three install paths, a podman dependency,
   and no pinning on Homebrew.
3. Build from source on each machine: always matches the hardware, but every machine needs a compiler and a GPU SDK
   (Visual Studio plus the CUDA toolkit on Windows). Fragile, and it's exactly what the tool should hide.

The user picked 1 on 2026-12-22.

## Decided by the user

- Go.
- One engine per instance; multiple engines means multiple servers.
- The tool fetches engines and models (not bring-your-own).
- Approach 1 for engine builds.
- Open an issue on parakeet-server for prebuilt binaries (done, #3).
- Release repo: public, `github.com/bithyte/stt-relay` (also the Go module path).
- ffmpeg is fetched by the tool, not a prerequisite.
- Scope is the tool only.
- `serve` runs in the foreground; no service installation for now.

## Design

### Pieces

- `stt-relay` (Go, stdlib only), cross-compiled for the four targets and shipped in the same releases as the engine archives.
- The engine runs as a child process bound to `127.0.0.1` on a free port. `stt-relay` waits for its health check, then
  proxies to it. The engine is never exposed directly. That gives one API and one auth check whatever the engine, and lets
  `stt-relay` apply its own defaults and checks.
- Local on-demand mode is the same code: start the child, send the file over loopback, write output, stop the child.

### Install and config

- `stt-relay install --engine whisper|parakeet --model NAME` resolves this machine's target (OS, arch, and GPU: CUDA if an
  NVIDIA driver is present on Windows, Metal on darwin-arm64, else Vulkan if a Vulkan device is present on Linux,
  else CPU; overridable with `--target`). My call: there's no linux-x64 CUDA target, so an NVIDIA card on Linux gets Vulkan. It downloads the engine archive and the model, checks sha256, unpacks into the
  data dir, and writes a config file. It never overwrites a file whose hash doesn't match; it stops and says so.
- ffmpeg: `install` also fetches a pinned ffmpeg for the target. My call: LGPL static builds (decoding is all we need,
  and LGPL keeps redistribution simple), mirrored into our own release assets by CI so the pins don't rot when upstream
  prunes old builds (BtbN's FFmpeg-Builds for linux-x64 and windows-x64; a macOS arm64 build from a source the builder
  picks, or built in CI). `stt-relay` prepends the ffmpeg dir to the child's PATH, which covers both engines.
- The lock files (`engines.lock` with engines and ffmpeg, `models.lock`) are embedded in the binary at build time, so a given `stt-relay` version always installs
  the same bytes.
- Models in `models.lock` to start: whisper `large-v3`, `large-v3-turbo`, `large-v3-turbo-q5_0`; silero VAD (installed
  with any whisper model); Parakeet TDT 0.6B v3 `q8_0`. URLs pinned to a Hugging Face commit.
- Data dir: `$XDG_DATA_HOME/stt-relay` (Linux), `~/Library/Application Support/stt-relay` (macOS),
  `%LOCALAPPDATA%\stt-relay` (Windows). The config file lives in the matching config dir. A `--config` flag overrides it.
- My call: one config file per engine (`whisper.json`, `parakeet.json`) so two `serve` instances on one machine don't
  clash; `serve --engine NAME` picks one, `--config` points at any file.
- Config holds: engine, model path, engine binary path, host, port, threads, GPU on/off and device, token (optional),
  whisper defaults (below).
- `stt-relay doctor` checks the installed files' hashes, that `ffmpeg` is on PATH, which GPU backend the engine actually
  picked up (both engines log it at start), and runs a 1 s self-test.

### API (`serve`)

- `POST /v1/audio/transcriptions`, OpenAI-shaped multipart: `file`, `response_format` (`json`, `text`, `verbose_json`,
  `srt`, `vtt`), `timestamp_granularities[]`, `language`. `model` is accepted and ignored (one model per instance).
  Any OpenAI-compatible client works, not only ours.
- `verbose_json` has the same shape for both engines: `task`, `language`, `duration`, `text`, `segments[]` (`id`, `start`,
  `end`, `text`), optional `words[]`, plus `engine` and `model` so a result says what produced it.
  `stt-relay` translates whisper-server's `/inference` response into this shape. parakeet-server already returns it.
- `GET /health` and `GET /v1/info`: the engine, model, target, versions and whether the GPU is in use.
- One transcription at a time per instance. Others wait in a small queue; a full queue answers 503 with `Retry-After`.
- Binds `127.0.0.1` by default. `--host 0.0.0.0` (or a LAN IP) to serve the LAN. If a token is set, requests need
  `Authorization: Bearer TOKEN`.

### Whisper defaults

- `--vad` with the silero model and `-mc 0`, always on unless the config turns them off. Beam size 5. `language` comes from
  the request, or from the config default when the request doesn't set it.

### Loop and empty check

- After every transcription, `stt-relay` checks the segments: N or more consecutive identical segments (default 5) or one
  segment text making up an outsized share of the transcript counts as a suspected loop. Long audio with speech but
  (almost) no words counts as suspected empty.
- It doesn't fail the request. The result carries `warnings[]` in `verbose_json`, and the client prints them and exits
  non-zero for that file unless `--allow-warnings` is given. Real repetition (breathing exercises) is why it's a warning and
  not an error.
- My call: the client runs the same check on what it receives, so a plain OpenAI-compatible server gets
  warnings too.

### Client (`transcribe`)

- `stt-relay transcribe [--server URL] [--token T] [--language ro] [--format json,srt,txt] [--out DIR] FILE...`
- Without `--server`, it runs locally with the installed engine.
- It writes `NAME.json` (`verbose_json`), `NAME.srt` and `NAME.txt` next to each input, or into `--out`. It skips files
  whose output already exists unless `--force` is given, so an interrupted run can be resumed.
- Files go one at a time, in order. A failed file is reported, and the run continues and exits non-zero at the end.

### Builds and releases

- GitHub Actions matrix: whisper-server at a pinned whisper.cpp tag (v1.9.6 to start) for the four targets with shared libs
  bundled; parakeet-server at a pinned commit for linux-x64 Vulkan and CPU; `stt-relay` itself for all four. The release
  holds the archives, `SHA256SUMS`, and the lock files the binary embeds.
- When bithyte/parakeet-server publishes its own builds (#3), `engines.lock` points at those instead and our parakeet build
  jobs go away.
- CI runners have no GPU, so CI can only build and run CPU smoke tests. GPU paths are checked by hand on the real machines
  with `stt-relay doctor`.

## Left to the builder

- Internal package layout, flag parsing, and how the child process is supervised and restarted.
- Exact GPU detection probes.
- Loop and empty thresholds (5 consecutive identical segments flagged every real loop in the earlier test).
- Archive format per OS and how rpath and DLL search paths are set up.
- Test strategy: unit tests without engines (as parakeet-server's `make test` does), plus an integration target that
  needs an installed engine.

## Open

- The `bithyte/stt-relay` GitHub repo doesn't exist yet; creating it is a step the user confirms when the plan gets there.
