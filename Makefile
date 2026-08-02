# Local builds. The whole cross-build takes a couple of seconds because the
# binary is static and free of cgo — the same property that makes deploying to
# a Raspberry Pi a single file copy.
#
#   make            build for this machine into dist/
#   make dist       cross-build every target into dist/, with checksums
#   make check      what the pre-push hook runs
#   make clean

BIN     := sterna
PKG     := ./cmd/sterna
DIST    := dist
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# goos/goarch/goarm, matching the release workflow so a local build and a
# released one differ only in where they were produced.
TARGETS := \
	linux/amd64/ \
	linux/arm64/ \
	linux/arm/7 \
	windows/amd64/ \
	darwin/arm64/ \
	darwin/amd64/

.PHONY: all dist check clean

all:
	@mkdir -p $(DIST)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BIN) $(PKG)
	@echo "$(DIST)/$(BIN)  $(VERSION)"

dist:
	@mkdir -p $(DIST)
	@for t in $(TARGETS); do \
		os=$${t%%/*}; rest=$${t#*/}; arch=$${rest%%/*}; arm=$${rest#*/}; \
		out="$(DIST)/$(BIN)-$$os-$$arch$$arm"; \
		[ "$$os" = windows ] && out="$$out.exe"; \
		GOOS=$$os GOARCH=$$arch GOARM=$$arm CGO_ENABLED=0 \
			go build -trimpath -ldflags "$(LDFLAGS)" -o "$$out" $(PKG) || exit 1; \
		echo "  $$out"; \
	done
	@cd $(DIST) && shasum -a 256 $(BIN)-* > SHA256SUMS 2>/dev/null || sha256sum $(BIN)-* > SHA256SUMS
	@echo "$(DIST)/SHA256SUMS written; version $(VERSION)"

# The same checks the pre-push hook runs, for when you want them on demand.
check:
	@gofmt -l . | tee /dev/stderr | (! read)
	go vet ./...
	go test ./...

clean:
	rm -rf $(DIST)
