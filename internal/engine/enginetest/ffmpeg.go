package enginetest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ffmpegDir has the test binary under the name ffmpeg. Main makes it.
var ffmpegDir string

// Decoded is what the fake ffmpeg puts before the input to make its output.
const Decoded = "decoded: "

// FFmpegRan is an environment variable that names a file. The fake ffmpeg
// writes its own path there.
const FFmpegRan = "STT_FFMPEG_RAN"

// SetFFmpeg sets what the fake ffmpeg does from now on:
//
//	""        converts, see Decoded
//	garbage   can't read the input, and goes on about it
//	playlist  finds a format that isn't allowed
//	noaudio   finds no audio in the input
//	full      finds the disk full
//	broken    doesn't start, for lack of a library
//	killed    is killed; on Windows, where nobody is, it crashes
//	hang      starts to write its output and doesn't end
func SetFFmpeg(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("STT_FAKE_FFMPEG", mode)
}

func isFFmpeg() bool {
	return strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "ffmpeg"
}

// makeFFmpeg returns a new dir with the test binary as ffmpeg.
func makeFFmpeg() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "stt-fake-ffmpeg-")
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		return dir, os.Symlink(self, filepath.Join(dir, "ffmpeg"))
	}
	src, err := os.Open(self) // a symlink takes a privilege there
	if err != nil {
		return dir, err
	}
	defer src.Close()
	dst, err := os.Create(filepath.Join(dir, "ffmpeg.exe"))
	if err != nil {
		return dir, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return dir, err
	}
	return dir, dst.Close()
}

func fakeFFmpeg(mode string, args []string) int {
	if mark := os.Getenv(FFmpegRan); mark != "" {
		self, _ := os.Executable() // os.Args[0] may be a bare name
		os.WriteFile(mark, []byte(self), 0o644)
	}
	if mode == "broken" {
		fmt.Fprintln(os.Stderr, "ffmpeg: error while loading shared libraries: libavcodec.so")
		return 127
	}
	if len(args) == 1 && args[0] == "-version" {
		fmt.Println("ffmpeg version n7.1-test Copyright (c) the FFmpeg developers\nbuilt with gcc")
		return 0
	}
	var in, out string
	for i, arg := range args {
		if arg == "-i" && i+1 < len(args) {
			in, _ = strings.CutPrefix(args[i+1], "file:")
		}
		out, _ = strings.CutPrefix(arg, "file:") // the last one
	}
	// What n8.1.3 prints, and how it exits.
	switch mode {
	case "garbage":
		fmt.Fprintln(os.Stderr, "[in#0 @ 0x5ae0] moov atom not found")
		fmt.Fprint(os.Stderr, strings.Repeat("[aac @ 0x5b10] channel element 2.2 is not allocated\n", 3000))
		fmt.Fprintln(os.Stderr, "[in#0 @ 0x5a00] Error opening input: Invalid data found when processing input")
		return 183
	case "playlist":
		fmt.Fprintln(os.Stderr, "[in#0 @ 0x5ae0] Format not on whitelist 'mov,mp4'\n"+
			"[in#0 @ 0x5a00] Error opening input: Invalid argument")
		return 234
	case "noaudio":
		fmt.Fprintln(os.Stderr, "Stream map '' matches no streams.\nTo ignore this, add a trailing '?' to the map.")
		return 234
	case "full":
		fmt.Fprintln(os.Stderr, "[aost#0:0/pcm_s16le @ 0x5c30] Error submitting a packet to the muxer: No space left on device\n"+
			"[out#0/wav @ 0x5c00] Error writing trailer: No space left on device")
		return 228
	case "killed":
		return dieAbruptly()
	}

	// The real one opens the output last, too.
	content, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[in#0 @ 0x5a00] Error opening input: %v\n", err)
		return 254
	}
	if err := os.WriteFile(out, append([]byte(Decoded), content...), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "[out#0/wav @ 0x5c00] Error opening output file: %v\n", err)
		return 254
	}
	if mode == "hang" {
		select {}
	}
	return 0
}

// dieAbruptly ends the process as a crash would.
func dieAbruptly() int {
	if runtime.GOOS == "windows" {
		return 0xC0000005 - 1<<32 // an access violation
	}
	self, _ := os.FindProcess(os.Getpid())
	self.Kill()
	select {}
}
