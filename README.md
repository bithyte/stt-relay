# stt-relay

Speech-to-text with timestamps on your own machine. `stt-relay` is one Go binary that installs a pinned engine
(whisper.cpp's `whisper-server` or [parakeet-server](https://github.com/bithyte/parakeet-server)), ffmpeg and a model,
and transcribes files with them, either directly or through a `stt-relay serve` running on another machine.

| target | runs on | engines |
|---|---|---|
| `linux-x64-vulkan` | Linux x86-64, GPU through Vulkan | whisper, parakeet |
| `linux-x64-cpu` | Linux x86-64 | whisper, parakeet |
| `darwin-arm64-metal` | macOS on Apple silicon | whisper, parakeet |
| `windows-x64-cuda12` | Windows x86-64 with an NVIDIA card | whisper |

There's no parakeet build for Windows here yet, and `install` refuses it.

## Status

Tested on Linux, with an Intel Arc integrated GPU (Vulkan) and on the CPU. On macOS both engines have only transcribed
short clips in CI, on the CPU, so Metal is untested on a real GPU. The Windows build has never run: it needs an NVIDIA
driver, which CI doesn't have, so only its libraries are checked there. Also not tried yet: the `large-v3` model,
`serve` across a LAN, and a lecture of several hours.

## Install

Download the binary for your OS and `SHA256SUMS` from
[the releases page](https://github.com/bithyte/stt-relay/releases), check it, and put it on your `PATH` as `stt-relay`.

Linux:

```sh
sha256sum -c --ignore-missing SHA256SUMS
chmod +x stt-relay-linux-x64
mkdir -p ~/.local/bin
mv stt-relay-linux-x64 ~/.local/bin/stt-relay
```

If the shell doesn't find `stt-relay`, log out and in again: many distributions add `~/.local/bin` to the `PATH` only
if it exists at login.

macOS 14 or newer. A binary downloaded with a browser is quarantined, and `xattr` lifts that. It reports an error if
there was no quarantine, which is fine:

```sh
shasum -a 256 -c --ignore-missing SHA256SUMS
chmod +x stt-relay-darwin-arm64
xattr -d com.apple.quarantine stt-relay-darwin-arm64
sudo mkdir -p /usr/local/bin
sudo mv stt-relay-darwin-arm64 /usr/local/bin/stt-relay
```

Windows (PowerShell). The two hashes have to be the same (case doesn't matter):

```powershell
(Get-FileHash .\stt-relay-windows-x64.exe).Hash
Select-String stt-relay-windows-x64.exe SHA256SUMS
Rename-Item stt-relay-windows-x64.exe stt-relay.exe
```

Run it from that directory as `.\stt-relay.exe`, or put it on your `PATH`, which new terminals pick up:

```powershell
$dir = "$env:LOCALAPPDATA\Programs\stt-relay"
New-Item -ItemType Directory -Force $dir | Out-Null
Move-Item stt-relay.exe $dir
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
```

Then install an engine and a model. ffmpeg comes with it. What you need to have already is a GPU driver and a few
libraries, see [Limits](#limits). On Linux without `libvulkan1` you get the CPU build, and `install` doesn't say why.

```sh
stt-relay install --engine whisper --model large-v3
```

| engine | `--model` | download |
|---|---|---|
| whisper | `large-v3` | 2951 MiB |
| whisper | `large-v3-turbo` | 1549 MiB |
| whisper | `large-v3-turbo-q5_0` | 547 MiB |
| parakeet | `tdt-0.6b-v3-q8_0` (the default) | 637 MiB |

A whisper install also gets the silero VAD model (under 1 MiB). Every download is checked against a sha256 built into
the binary.

| OS | engines, ffmpeg and models | config files |
|---|---|---|
| Linux | `$XDG_DATA_HOME/stt-relay` (`~/.local/share/stt-relay`) | `$XDG_CONFIG_HOME/stt-relay` (`~/.config/stt-relay`) |
| macOS | `~/Library/Application Support/stt-relay` | the same directory |
| Windows | `%LOCALAPPDATA%\stt-relay` | `%AppData%\stt-relay` |

## Commands

Flags are listed by `stt-relay COMMAND -h`. With both engines installed, `doctor`, `serve` and a local `transcribe`
need `--engine whisper` or `--engine parakeet` (or `--config FILE`).

### install

```sh
stt-relay install --engine whisper                      # lists the models
stt-relay install --engine parakeet
stt-relay install --engine whisper --model large-v3-turbo --target linux-x64-cpu
```

The target is detected the first time: on Linux, Vulkan if there's a GPU device, a Vulkan driver and `libvulkan.so.1`,
else CPU. Running `install` again, for another model say, keeps the target and your other config settings. To change
the target, pass `--target`.

After an upgrade the old engine and ffmpeg stay in `engines` and `ffmpeg` in the data directory. You can delete the
ones that no config names.

### doctor

```sh
stt-relay doctor --engine whisper
```

Checks the installed files against their hashes, starts the engine, says which GPU it picked up and transcribes a
second of silence. One `ok` or `FAIL` line per check.

### transcribe

A Romanian lecture, on this machine:

```sh
stt-relay transcribe --engine whisper --language ro lecture.mp4
```

This writes `lecture.json`, `lecture.srt` and `lecture.txt` next to the input. The same through a server, with only the
subtitles, into another directory:

```sh
export STT_RELAY_TOKEN=...                              # PowerShell: $env:STT_RELAY_TOKEN = "..."
stt-relay transcribe --server http://SERVER:8765 --language ro --format srt --out subs lecture.mp4
```

These containers work, with audio alone or with video: MP4, M4A, MOV and 3GP, Matroska and WebM, MP3, WAV and W64, Ogg
and Opus, FLAC, AAC, AC-3 and E-AC-3, AVI, MPEG and MPEG-TS, ASF (WMA, WMV), FLV, AMR, AIFF, CAF, AU and WavPack. The
content counts, not the file name, and of several audio tracks the first is used. Everything else is refused, above all
playlists (`.m3u8`, `.mpd`), since they can point to any other file on the machine.

Files are done one at a time. `--server` also takes another server with OpenAI's API, with `--model` if it has several,
as long as it answers `verbose_json` with segments.

The language is `--language`, else the config's, else `auto`. It takes codes and English names (`ro`, `Romanian`).
parakeet detects the language by itself; what you pass is only echoed in the result.

### serve

```sh
stt-relay serve --engine whisper                        # 127.0.0.1:8765, parakeet: 8766
STT_RELAY_TOKEN=... stt-relay serve --engine whisper --host SERVER
```

`SERVER` stands for the name or address of the machine that runs `serve`. In PowerShell, set the token first, with
`$env:STT_RELAY_TOKEN = "..."`.

Loads the model once and answers until Ctrl-C. The engine itself only listens on `127.0.0.1`. The token is `--token`,
else `STT_RELAY_TOKEN`, else the config's. A flag shows up in the process list, so prefer the other two.

## Warnings, exit codes and reruns

Two things are flagged, on both ends:

- `suspected loop`: 5 or more identical segments in a row, or one text in at least 10 segments and 25 % of them.
- `suspected empty`: under 5 words a minute in 2 minutes or more of audio. A long, really silent file gets it too.

The transcript is still written; real audio can repeat itself.

`transcribe` exits:

| code | meaning |
|---|---|
| 0 | every file is done, without warnings (or with `--allow-warnings`) |
| 1 | a file failed, has warnings, or wasn't reached before you stopped it; or the config couldn't be loaded |
| 2 | wrong flags, both engines installed and no `--engine`, two inputs with the same output names (`x.mp3` and `x.mp4` side by side), or an output that would replace an input |

The other commands exit 0, 1 on failure and 2 on wrong flags.

Running the same command again resumes:

- A file whose requested outputs all exist is skipped. Warnings stored in its `NAME.json` still count.
- If only some exist, the file is transcribed again and only the missing ones are written.
- `--force` transcribes again and replaces the requested outputs. Formats you didn't ask for stay as they are, except a
  `NAME.json` that stt-relay wrote, which is updated so it doesn't keep old warnings.
- `NAME.json` is also written when you didn't ask for it if there are warnings, so a later run still knows.
- A `NAME.json` that stt-relay didn't write is left alone unless you ask for `json` with `--force`. The warnings aren't
  kept then, so a rerun that skips the file can't report them.

## Config

One JSON file per engine, `whisper.json` and `parakeet.json`. Unknown keys are an error. `install` writes it, and you
can edit it.

| key | default | meaning |
|---|---|---|
| `engine` | | `whisper` or `parakeet` |
| `target`, `version` | set by `install` | the engine build |
| `engine_dir`, `engine_bin`, `ffmpeg_dir` | set by `install` | where the engine and ffmpeg are |
| `model_name`, `model` | set by `install` | model name and file |
| `vad_model` | set by `install` | whisper's VAD model file |
| `host` | `127.0.0.1` | address `serve` binds |
| `port` | 8765, parakeet 8766 | port `serve` binds |
| `token` | none | token `serve` requires |
| `threads` | 8, or the CPU count if lower | CPU threads |
| `gpu` | `true` | `false` runs on the CPU |
| `gpu_device` | 0 | GPU index |
| `language` | none (`auto`) | language when a request names none |
| `max_upload_mb` | 4096 | largest upload, in MiB |
| `max_queue` | 4 | requests that may wait |
| `whisper.vad` | `true` | skip silence with the VAD model |
| `whisper.max_context` | 0 | whisper's `-mc`; -1 is no limit |
| `whisper.beam_size` | 5 | beam search width |

VAD and `max_context` 0 are there to keep whisper from looping on long audio.

## API

`POST /v1/audio/transcriptions` takes OpenAI-style `multipart/form-data`:

| field | handling |
|---|---|
| `file` | required |
| `response_format` | `json` (default), `text`, `verbose_json`, `srt`, `vtt` |
| `language` | code or English name; empty is the config's |
| `timestamp_granularities[]` | `word` adds `words` to `verbose_json` |

Other fields, `model` among them, are ignored.

```sh
curl -sD - http://SERVER:8765/v1/audio/transcriptions \
    -H "Authorization: Bearer $STT_RELAY_TOKEN" \
    -F file=@lecture.mp4 -F language=ro -F response_format=srt
```

In PowerShell it's `curl.exe`, on one line without the backslashes, with `$env:STT_RELAY_TOKEN`.

`verbose_json` has `task`, `language`, `duration`, `text`, `segments` (`id`, `start`, `end`, `text`), `engine`, `model`,
and `words` and `warnings` when there are any. It's the same for both engines.

A transcript with warnings is still a 200. For every format the first 20 are also in the `X-Stt-Relay-Warnings` header,
as a JSON array in ASCII.

`GET /health` answers `{"status":"ok"}` without a token. `GET /v1/info` needs it and gives `engine`, `model`, `target`,
`version`, `engine_version`, `gpu` and `gpu_device`.

One transcription runs at a time and `max_queue` more may wait. After that it's 503 with `Retry-After`;
`transcribe --server` doesn't retry, the file fails and the next run picks it up. Errors look like
`{"error":{"message":"...","type":"..."}}`: 400 for a bad request or audio that can't be decoded, 401 for the token,
411 without a length or chunked encoding, 413 for an empty or too large upload, 500 if the engine failed. If the
engine dies, the next request starts another; after 3 failed starts `serve` exits.

## Limits

- The Linux builds are made on Ubuntu 24.04 and need glibc 2.39 or newer. The Vulkan build also needs `libvulkan1` and a
  Vulkan driver for the GPU.
- The x86-64 builds need a CPU with AVX2.
- A `stt-relay` that is killed (not stopped with Ctrl-C, SIGTERM or a closed terminal) can leave the engine running.
  Stop `whisper-server` or `parakeet-server` yourself then.
- No TLS. Outside loopback, set a token, and only do it on a LAN you trust.
- Uploads wait in the system temp directory, up to (`max_queue` + 1) times `max_upload_mb`, which is 20 GiB with the
  defaults. The file being worked on is converted to WAV there too, also by a local `transcribe`: 115 MB per hour of
  audio, and twice that with parakeet. If `/tmp` is in RAM, set `TMPDIR` (`TMP` on Windows).
- Audio longer than 37 hours is refused.
- With whisper, segments are split at pauses of 2 s or more, and a bit of 0.3 s or less that the engine puts before a
  pause, without ending a sentence, is moved after it, so a short word really said right before a long pause may show
  after it.

## Building from source

You need Go 1.24 or newer and make. The engines for Linux are built with podman, those for macOS on an ARM Mac.

```sh
make build test                             # bin/stt-relay; the tests need no engine or model
make engines TARGET=linux-x64-vulkan        # or linux-x64-cpu; builds in a podman container, into dist/
```

On a Mac, with Xcode's command line tools and cmake, this builds the engines and ffmpeg:

```sh
scripts/build-engine.sh darwin-arm64-metal dist
scripts/build-ffmpeg-macos.sh dist
```

A source build has no engine pins until `internal/lock/engines.lock` is filled, so `install` needs `--engines-lock`.
The pins of the engines and of ffmpeg then come from that file, not from the binary. To make it from your own builds
(the first line is for Linux, where ffmpeg isn't built):

```sh
scripts/fetch-ffmpeg.sh linux-x64 dist
scripts/make-lock.sh "file://$PWD/dist" dist > dist/engines.lock
bin/stt-relay install --engine whisper --model large-v3-turbo-q5_0 --engines-lock dist/engines.lock
```

If you built only `linux-x64-cpu`, add `--target linux-x64-cpu`.

`make integration ENGINE=whisper` (or `parakeet`) runs the tests against a real engine. It wants that engine installed
under `dist/xdg`, not in your own directories:

```sh
x=$PWD/dist/xdg
HOME=$x/home XDG_DATA_HOME=$x/data XDG_CONFIG_HOME=$x/config \
    bin/stt-relay install --engine whisper --model large-v3-turbo-q5_0 --engines-lock dist/engines.lock
make integration ENGINE=whisper RO_CLIP=clip.wav
```

`RO_CLIP` is a recording in Romanian that you supply, for the test that whisper doesn't translate it. Without it that
test is skipped.

## License

MIT, see [LICENSE](LICENSE). The engines and ffmpeg keep their own licenses, which are in their archives.
