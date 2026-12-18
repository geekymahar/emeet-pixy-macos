# PIXY for macOS

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN     := bin

.PHONY: install uninstall build test vet fmt-check scan scan-history hooks probe clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/pixyd ./cmd/pixyd
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/pixyctl ./cmd/pixyctl

# Per-user install: no admin rights. See docs/usage/install.md.
install:
	scripts/install.sh

uninstall:
	scripts/uninstall.sh

test:
	go test -race -cover ./...

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (echo "run gofmt -w on:"; gofmt -l .; exit 1)

# Privacy and secret scans. Run before every commit (the hook does it too).
scan:
	scripts/security/privacy-scan.sh
	gitleaks dir --redact --no-banner .

scan-history:
	scripts/security/privacy-scan.sh --history
	gitleaks git --redact --no-banner .

hooks:
	git config core.hooksPath .githooks

# Hardware probe used for feasibility tests (needs a connected camera).
probe:
	clang -fobjc-arc -O1 -Wall -o $(BIN)/pixyprobe tests/hardware/pixyprobe/pixyprobe.m \
		-framework Foundation -framework IOKit -framework CoreMediaIO -framework CoreAudio

clean:
	rm -rf $(BIN)
