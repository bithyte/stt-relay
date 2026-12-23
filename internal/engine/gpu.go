package engine

import (
	"strconv"
	"strings"
)

// ParseGPU returns the name of the GPU that an engine's log says it runs on,
// or "" if that is the CPU.
func ParseGPU(engineName, logText string) string {
	switch engineName {
	case "whisper":
		return whisperGPU(logText)
	case "parakeet":
		return parakeetGPU(logText)
	}
	return ""
}

// whisperGPU goes by the first choice in the log. The later ones are for other
// contexts: the VAD model always runs on the CPU and says "no GPU found".
func whisperGPU(logText string) string {
	gpu := ""
	for line := range strings.Lines(logText) {
		_, msg, ok := strings.Cut(line, "whisper_backend_init_gpu: ")
		if !ok {
			continue
		}
		msg = strings.TrimSpace(msg)
		if gpu != "" {
			if msg == "failed to initialize "+gpu+" backend" {
				return "" // it goes on without
			}
			return gpu
		}
		if msg == "no GPU found" {
			return ""
		}
		if name, ok := strings.CutPrefix(msg, "using "); ok {
			gpu = strings.TrimSuffix(name, " backend")
		}
	}
	return gpu
}

// parakeetGPU looks up the device number among the listed GPUs. "gpu=on" alone
// only says that a GPU was asked for.
func parakeetGPU(logText string) string {
	for line := range strings.Lines(logText) {
		_, rest, ok := strings.Cut(line, "gpu=on device=")
		if !ok {
			continue
		}
		number, list, ok := strings.Cut(rest, ", devices [")
		n, err := strconv.Atoi(number)
		if !ok || err != nil {
			continue
		}
		for _, name := range deviceNames(list) {
			if name == "CPU" || name == "BLAS" { // BLAS is Accelerate on macOS, on the CPU
				continue
			}
			if n == 0 {
				return name
			}
			n--
		}
		return ""
	}
	return ""
}

// deviceNames reads "Vulkan0 (description) CPU (description)]". Descriptions
// can have parentheses of their own.
func deviceNames(list string) []string {
	var names []string
	start, depth := 0, 0
	for i, r := range list {
		switch {
		case r == '(':
			if depth == 0 {
				names = append(names, strings.TrimSpace(list[start:i]))
			}
			depth++
		case r == ')' && depth > 0:
			depth--
			start = i + 1
		case r == ']' && depth == 0:
			return names
		}
	}
	return names
}
