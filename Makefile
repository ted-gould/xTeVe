# Go variables
GO = go
GOCMD = $(GO) build -v
BINS = xteve xteve-inactive xteve-status
BINDIR = bin

GOBIN_DIR := $(shell $(GO) env GOBIN)
ifeq ($(GOBIN_DIR),)
GOBIN_DIR := $(shell $(GO) env GOPATH)/bin
endif

# Default target
all: build

# TypeScript variables
TS_SRC = $(wildcard ts/*.ts)
JS_DIR = src/html/js

# Video variables
VIDEO_SRC = src/html/img/stream-limit.jpg
VIDEO_TARGET = src/html/video/stream-limit.bin

# Build targets
generate:
	@echo "--- Generating code ---"
	$(GO) install github.com/CAFxX/regexp2go@latest
	$(GO) get github.com/CAFxX/bytespool
	export PATH=$(PATH):$(GOBIN_DIR) && $(GO) generate ./src/internal/m3u-parser/

build: $(JS_DIR) $(VIDEO_TARGET) generate
	@echo "--- Building Go commands ---"
	@mkdir -p $(BINDIR)
	$(GOCMD) -o ./$(BINDIR)/xteve .
	$(GOCMD) -o ./$(BINDIR)/xteve-inactive ./cmd/xteve-inactive
	$(GOCMD) -o ./$(BINDIR)/xteve-status ./cmd/xteve-status
	@echo "--- Build complete ---"

$(JS_DIR): $(TS_SRC)
	@echo "--- Compiling TypeScript ---"
	@mkdir -p $(JS_DIR)
	(npm install && cd ts && npx tsc)
	@touch $(JS_DIR)

$(VIDEO_TARGET): $(VIDEO_SRC)
	@echo "--- Generating video asset ---"
	@mkdir -p src/html/video
	@bash build/generate_video.sh

# Test and lint targets
test: $(JS_DIR) $(VIDEO_TARGET) generate
	@echo "--- Running Go tests ---"
	$(GO) test ./...

lint: generate
	@echo "--- Running golangci-lint ---"
	$(GO) install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	$(GOBIN_DIR)/golangci-lint run

# Fuzz every target for FUZZTIME each; go test fuzzes one target per run.
# Entries are package:FuzzTarget.
FUZZTIME ?= 60s
FUZZ_TARGETS = \
	./src:FuzzParseM3U8 ./src:FuzzParseSegmentDuration ./src:FuzzGetM3U8Bandwidth \
	./src:FuzzRedactURL ./src:FuzzSummarizeM3U8 ./src:FuzzContentDispositionFilename \
	./src:FuzzSanitizeM3UValue ./src:FuzzExtractGZIP ./src:FuzzBlockedIPReason \
	./src:FuzzDownloadFileFromServer ./src:FuzzHandleHLSStream ./src:FuzzHandleTSStream \
	./src/mpegts:FuzzParser ./src/mpegts:FuzzExtractPCR \
	./src/internal/imgcache:FuzzImageExt ./src/internal/imgcache:FuzzDownload \
	./src/internal/m3u-parser:FuzzMakeInterfaceFromM3U ./src/internal/m3u-parser:FuzzSplitChannelBlocks

fuzz_pkg = $(word 1,$(subst :, ,$(1)))
fuzz_name = $(word 2,$(subst :, ,$(1)))

# Every target runs even if an earlier one fails; failures are listed at the
# end. The generated corpus lives in $(go env GOCACHE)/fuzz and is reused by
# later runs (CI caches that folder).
fuzz: $(JS_DIR) $(VIDEO_TARGET) generate
	@failed=""; \
	$(foreach t,$(FUZZ_TARGETS),echo "--- Fuzzing $(call fuzz_name,$(t)) for $(FUZZTIME) ---"; \
		$(GO) test $(call fuzz_pkg,$(t)) -run '^$$' -fuzz '^$(call fuzz_name,$(t))$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10s \
		|| failed="$$failed $(call fuzz_name,$(t))";) \
	if [ -n "$$failed" ]; then echo "--- Fuzz failures:$$failed ---"; exit 1; fi

e2e-test: build
	@echo "--- Running E2E tests ---"
	$(GO) run cmd/ci-test/main.go

otel-test: build
	@echo "--- Running OTEL integration tests ---"
	$(GO) run cmd/otel-test/main.go

e2e-streaming-test: build build-streamer
	@echo "--- Running E2E streaming tests ---"
	$(GO) run cmd/e2e-streaming-test/main.go

timestamp-test: build
	@echo "--- Running Timestamp Integration Test ---"
	$(GO) run cmd/timestamp-test/main.go

build-streamer:
	@echo "--- Building E2E streamer ---"
	$(GO) build -o streamer_binary ./cmd/e2e-streaming-test/streamer

# Formatting checks. Generated Go files (regexp2go_*.go) are excluded.
GOFMT = $(shell $(GO) env GOROOT)/bin/gofmt
GOFMT_FILES = $(shell find . -name '*.go' -not -path './node_modules/*' -not -path './bin/*' -not -path './build/*' -not -path './dist/*' -not -name 'regexp2go_*.go')

gofmt-check:
	@echo "--- Checking Go formatting (gofmt) ---"
	@unformatted="$$($(GOFMT) -l $(GOFMT_FILES))"; \
	if [ -n "$$unformatted" ]; then echo "Not gofmt-formatted (fix with gofmt -w):"; echo "$$unformatted"; fi; \
	test -z "$$unformatted"

prettier-check:
	@echo "--- Checking JS/TS formatting (prettier) ---"
	npx prettier --check "**/*.{js,ts}"

format-check: gofmt-check prettier-check

# Snap target
snap: build
	@echo "--- Building snap ---"
	snapcraft --destructive-mode

# Clean target
clean:
	@echo "--- Cleaning up ---"
	@rm -rf $(BINDIR)
	@rm -f $(VIDEO_TARGET)
	@rm -rf $(JS_DIR)

.PHONY: all build test lint fuzz e2e-test gofmt-check prettier-check format-check snap clean
