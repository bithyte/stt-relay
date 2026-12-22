.PHONY: build test integration engines fmt

VERSION ?= dev
TARGET ?= linux-x64-vulkan
RO_CLIP ?=

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/stt-relay$(shell go env GOEXE) ./cmd/stt-relay

test:
	CGO_ENABLED=0 go vet ./... && CGO_ENABLED=0 go test ./...

# Needs an install in dist/xdg, made with HOME, XDG_DATA_HOME and XDG_CONFIG_HOME
# set as below: stt-relay install --engine $(ENGINE) --engines-lock dist/engines.lock
# RO_CLIP is a clip in Romanian; without it that test skips.
# On macOS only HOME counts. GOCACHE and GOPATH are set because they follow HOME.
integration: build
	@case "$(ENGINE)" in whisper|parakeet) ;; *) echo "set ENGINE to whisper or parakeet"; exit 1;; esac
	. scripts/versions.env && scripts/download.sh "$$JFK_URL" "$$JFK_SHA256" dist/cache/jfk.wav
	GOCACHE="$$(go env GOCACHE)" GOPATH="$$(go env GOPATH)" HOME="$(CURDIR)/dist/xdg/home" \
		XDG_DATA_HOME="$(CURDIR)/dist/xdg/data" XDG_CONFIG_HOME="$(CURDIR)/dist/xdg/config" \
		STT_RELAY_BIN="$(CURDIR)/bin/stt-relay" ENGINE=$(ENGINE) \
		STT_RELAY_JFK="$(CURDIR)/dist/cache/jfk.wav" STT_RELAY_RO="$(RO_CLIP)" \
		go test -count=1 -timeout 30m -v ./integration

# In a container, which has the compilers. JOBS limits how many run at once.
engines:
	podman build -t stt-relay-build - < scripts/Containerfile
	mkdir -p dist
	podman run --rm -e JOBS -v "$(CURDIR)":/src:ro -v "$(CURDIR)/dist":/src/dist -w /src \
		stt-relay-build scripts/build-engine.sh $(TARGET) dist

fmt:
	@out=$$(gofmt -l .) || exit 1; if [ -n "$$out" ]; then echo "$$out"; exit 1; fi
