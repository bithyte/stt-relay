.PHONY: build test fmt

VERSION ?= dev

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/stt-relay$(shell go env GOEXE) ./cmd/stt-relay

test:
	CGO_ENABLED=0 go vet ./... && CGO_ENABLED=0 go test ./...

fmt:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi
