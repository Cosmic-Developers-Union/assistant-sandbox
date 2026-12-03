PREFIX ?= $(HOME)/.local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || printf dev)
CLI_OUTPUT ?= assistant-sandbox
NANO_OUTPUT ?= dist/assistant-nano$(shell go env GOEXE)
GOLANGCI_LINT_VERSION := v2.14.0
CARGO ?= cargo
SDK_TARGET := x86_64-unknown-linux-gnu
SDK_BIN_DIR := rust/target/$(SDK_TARGET)/release

HOST_NODE ?= node
HOST_PYTHON ?= python3
PERF_OUTPUT ?= native-performance.json
PERF_TRANSCRIPTS ?= native-performance-transcripts

.PHONY: build guest-assets rootfs install release windows nano nano-web clean lint test test-sdks toolchain offline-check getting-started perf-native

build: guest-assets
	@set -e; output=$$(mktemp "$(CLI_OUTPUT).tmp.XXXXXX"); trap 'rm -f "$$output"' EXIT; \
		CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o "$$output" ./cmd/assistant-sandbox; \
		python3 tools/pack-bundle.py "$$output" "$(SDK_BIN_DIR)/assistant-sandbox-core" "$(SDK_BIN_DIR)/assistant-sandbox-guest-agent"; \
		chmod 0755 "$$output"; mv -f "$$output" "$(CLI_OUTPUT)"

guest-assets:
	@sh guest/hostroot/build-assets.sh
	@CARGO_TARGET_DIR="$(CURDIR)/rust/target" RUSTFLAGS='-C target-feature=+crt-static' \
		$(CARGO) build --release --locked --workspace --manifest-path rust/Cargo.toml --target $(SDK_TARGET)
	@python3 tools/generate-sdk.py "$(SDK_BIN_DIR)/assistant-sandbox-core"

rootfs:
	sh guest/hostroot/build-uml-root.sh

install: build
	install -d "$(PREFIX)/bin"
	install -m 0755 assistant-sandbox "$(PREFIX)/bin/assistant-sandbox"

release:
	sh tools/release/build-release.sh dist "$(VERSION)"

# Build a self-contained Windows amd64 executable from Linux.
windows: guest-assets
	@CARGO_TARGET_DIR="$(CURDIR)/rust/target" RUSTFLAGS='-C target-feature=+crt-static' $(CARGO) xwin build --release --locked \
		--manifest-path rust/Cargo.toml --target x86_64-pc-windows-msvc -p assistant-sandbox-core
	@mkdir -p dist
	@set -e; stage=$$(mktemp -d dist/.windows.XXXXXX); trap 'rm -rf "$$stage"' EXIT; \
		sh tools/release/pack-qemu-windows.sh "$$stage/qemu.tar.gz"; \
		CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-X main.version=$(VERSION)" \
		-o "$$stage/assistant-sandbox.exe" ./cmd/assistant-sandbox; \
		python3 tools/pack-bundle.py "$$stage/assistant-sandbox.exe" \
		rust/target/x86_64-pc-windows-msvc/release/assistant-sandbox-core.exe \
		"$(SDK_BIN_DIR)/assistant-sandbox-guest-agent" --qemu "$$stage/qemu.tar.gz"; \
		mv -f "$$stage/assistant-sandbox.exe" dist/assistant-sandbox-windows-amd64.exe

nano:
	mkdir -p "$(dir $(NANO_OUTPUT))"
	CGO_ENABLED=0 go build -trimpath -o "$(NANO_OUTPUT)" ./cmd/assistant-nano

nano-web:
	mkdir -p dist/nano-web
	GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -trimpath -o dist/nano-web/nano.wasm ./cmd/assistant-nano-web
	cp nano/web/index.html nano/web/worker.js "$$(go env GOROOT)/lib/wasm/wasm_exec.js" dist/nano-web/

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
	npm ci --prefix sdk/typescript --ignore-scripts --no-audit --no-fund
	npm run build --prefix sdk/typescript
	ASSISTANT_SANDBOX_BUNDLE="$(abspath $(CLI_OUTPUT))" PYTHONPATH=sdk/python/src \
		$(HOST_PYTHON) -m unittest discover -s sdk/python/tests
	ASSISTANT_SANDBOX_BUNDLE="$(abspath $(CLI_OUTPUT))" npm test --prefix sdk/typescript
	@set -e; output=$$(go run ./sdk/go/examples/shell "$(abspath $(CLI_OUTPUT))"); test "$$output" = 'hello from /tmp'
	@set -e; output=$$(PYTHONPATH=sdk/python/src $(HOST_PYTHON) sdk/python/examples/shell.py "$(abspath $(CLI_OUTPUT))"); test "$$output" = 'hello from /tmp'
	@set -e; output=$$($(HOST_NODE) sdk/typescript/examples/shell.ts "$(abspath $(CLI_OUTPUT))"); test "$$output" = 'hello from /tmp'

toolchain:
	@expected=$$(sed -n 's/^go \([0-9.]*\)$$/\1/p' go.mod); actual=$$(go version | sed 's/^go version go//; s/ .*//'); if [ "$$actual" != "$$expected" ]; then echo "Go $$actual, want $$expected" >&2; exit 1; fi; echo "Go $$actual, golangci-lint $(GOLANGCI_LINT_VERSION)"

offline-check: build
	PATH=/nonexistent ./assistant-sandbox -c 'printf sandbox-ok' | grep -q sandbox-ok

getting-started: build
	./assistant-sandbox --dir "$$(pwd)" -c 'printf getting-started-ok' | grep -q getting-started-ok
	./assistant-sandbox -c 'python3 --version && node --version'

perf-native: build
	python3 tests/acceptance/perf-node-check.py ./assistant-sandbox \
		--host-node "$(HOST_NODE)" --host-python "$(HOST_PYTHON)" \
		--output "$(PERF_OUTPUT)" --transcript-dir "$(PERF_TRANSCRIPTS)"
