package engine

import (
	"testing"

	"github.com/bithyte/stt-relay/internal/engine/enginetest"
)

func TestParseGPU(t *testing.T) {
	const parakeet = "parakeet-server: 2026/12/22 10:00:00 libparakeet 1.9.6, "
	const mac = "devices [MTL0 (Apple Paravirtual device) BLAS (Accelerate) CPU (Apple M1 (Virtual))]"
	tests := []struct {
		name, engine, log, want string
	}{
		{"whisper", "whisper", enginetest.WhisperLog, "Vulkan0"},
		{"whisper CRLF", "whisper", "whisper_backend_init_gpu: using CUDA0 backend\r\n", "CUDA0"},
		{"whisper without a using line", "whisper", "whisper_backend_init_gpu: no GPU found\n", ""},
		{"whisper, nothing logged", "whisper", "", ""},
		// The accelerator lines have nearly the same prefix.
		{"whisper on BLAS", "whisper", "whisper_backend_init_gpu: no GPU found\nwhisper_backend_init: using BLAS backend\n", ""},
		{"whisper falls back to the CPU", "whisper", "whisper_backend_init_gpu: using Vulkan0 backend\n" +
			"whisper_backend_init_gpu: failed to initialize Vulkan0 backend\n", ""},
		{"parakeet", "parakeet", "loading\n" + parakeet +
			"gpu=on device=0, devices [Vulkan0 (AMD Radeon Graphics (RADV RENOIR)) CPU (AMD Ryzen 7)], n_audio_ctx 5000, loaded in 1.20 s\n", "Vulkan0"},
		{"parakeet second GPU", "parakeet", parakeet +
			"gpu=on device=1, devices [Vulkan0 (Intel(R) Arc) Vulkan1 (NVIDIA) CPU (x)], n_audio_ctx 5000\n", "Vulkan1"},
		{"parakeet, no such GPU", "parakeet", parakeet + "gpu=on device=1, devices [Vulkan0 (a) CPU (x)], n_audio_ctx 5000\n", ""},
		{"parakeet with only a CPU", "parakeet", parakeet + "gpu=on device=0, devices [CPU (x)], n_audio_ctx 5000\n", ""},
		// The first is the line of a GitHub runner, the other two are made from it.
		{"parakeet on Metal", "parakeet", parakeet + "gpu=on device=0, " + mac + ", n_audio_ctx 5000, loaded in 28.18 s\n", "MTL0"},
		{"parakeet on a Mac, no such GPU", "parakeet", parakeet + "gpu=on device=1, " + mac + ", n_audio_ctx 5000\n", ""},
		{"parakeet on a Mac without Metal", "parakeet", parakeet +
			"gpu=on device=0, devices [BLAS (Accelerate) CPU (Apple M1 (Virtual))], n_audio_ctx 5000\n", ""},
		{"parakeet with the GPU off", "parakeet", parakeet + "gpu=off, devices [Vulkan0 (a) CPU (x)], n_audio_ctx 5000\n", ""},
		{"parakeet, no devices", "parakeet", parakeet + "gpu=on device=0, devices [], n_audio_ctx 5000\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseGPU(tt.engine, tt.log); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
