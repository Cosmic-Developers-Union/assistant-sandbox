PREFIX ?= $(HOME)/.local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || printf dev)
CLI_OUTPUT ?= assistant-sandbox
GOLANGCI_LINT_VERSION := v2.14.0
CARGO ?= cargo
SDK_TARGET := x86_64-unknown-linux-gnu
SDK_BIN_DIR := rust/target/$(SDK_TARGET)/release

HOST_NODE ?= node
HOST_PYTHON ?= python3
PERF_OUTPUT ?= native-performance.json
PERF_TRANSCRIPTS ?= native-performance-transcripts

.PHONY: build guest-assets rootfs install release clean lint test test-sdks toolchain offline-check getting-started perf-native

build: guest-assets
	@set -e; output=$$(mktemp "$(CLI_OUTPUT).tmp.XXXXXX"); trap 'rm -f "$$output"' EXIT; \
		CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o "$$output" ./cmd/assistant-sandbox; \
		python3 rust/pack.py "$$output" "$(SDK_BIN_DIR)/assistant-sandbox-core" "$(SDK_BIN_DIR)/assistant-sandbox-guest-agent"; \
		chmod 0755 "$$output"; mv -f "$$output" "$(CLI_OUTPUT)"

guest-assets:
	@sh guest/hostroot/build-assets.sh
	@CARGO_TARGET_DIR="$(CURDIR)/rust/target" RUSTFLAGS='-C target-feature=+crt-static' \
		$(CARGO) build --release --locked --workspace --manifest-path rust/Cargo.toml --target $(SDK_TARGET)
	@python3 sdk/generate.py "$(SDK_BIN_DIR)/assistant-sandbox-core"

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

test: build
	ASSISTANT_SANDBOX_BUNDLE="$(abspath $(CLI_OUTPUT))" go test ./...
	$(CARGO) test --locked --workspace --manifest-path rust/Cargo.toml
	$(MAKE) test-sdks CLI_OUTPUT="$(CLI_OUTPUT)"

test-sdks:
	ASSISTANT_SANDBOX_BUNDLE="$(abspath $(CLI_OUTPUT))" PYTHONPATH=sdk/python/src \
		python3 sdk/python/test_runtime.py
	ASSISTANT_SANDBOX_BUNDLE="$(abspath $(CLI_OUTPUT))" node --test sdk/typescript/test.ts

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
