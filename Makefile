PREFIX ?= $(HOME)/.local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || printf dev)
CLI_OUTPUT ?= assistant-sandbox
GOLANGCI_LINT_VERSION := v2.14.0

HOST_NODE ?= node
HOST_PYTHON ?= python3
PERF_OUTPUT ?= native-performance.json
PERF_TRANSCRIPTS ?= native-performance-transcripts

.PHONY: build guest-assets rootfs install release clean lint test toolchain offline-check getting-started perf-native

build: guest-assets
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o "$(CLI_OUTPUT)" ./cmd/assistant-sandbox

guest-assets:
	@sh guest/hostroot/build-assets.sh
	@CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags '-s -w' \
		-o guest/hostroot/uml-work-amd64 ./guest/hostroot/work

rootfs:
	sh guest/hostroot/build-uml-root.sh

install: build
	install -d "$(PREFIX)/bin"
	install -m 0755 assistant-sandbox "$(PREFIX)/bin/assistant-sandbox"

release:
	sh testdata/release/build-release.sh dist "$(VERSION)"

clean:
	rm -f assistant-sandbox assistant-sandbox.exe
	rm -rf dist

lint: guest-assets
	golangci-lint run

test: guest-assets
	go test ./...

toolchain:
	@expected=$$(sed -n 's/^go \([0-9.]*\)$$/\1/p' go.mod); actual=$$(go version | sed 's/^go version go//; s/ .*//'); if [ "$$actual" != "$$expected" ]; then echo "Go $$actual, want $$expected" >&2; exit 1; fi; echo "Go $$actual, golangci-lint $(GOLANGCI_LINT_VERSION)"

offline-check: build
	PATH=/nonexistent ./assistant-sandbox -c 'printf sandbox-ok' | grep -q sandbox-ok

getting-started: build
	./assistant-sandbox --dir "$$(pwd)" -c 'printf getting-started-ok' | grep -q getting-started-ok
	./assistant-sandbox -c 'python3 --version && node --version'

perf-native: build
	python3 testdata/release/perf-node-check.py ./assistant-sandbox \
		--host-node "$(HOST_NODE)" --host-python "$(HOST_PYTHON)" \
		--output "$(PERF_OUTPUT)" --transcript-dir "$(PERF_TRANSCRIPTS)"
