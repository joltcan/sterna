# Local builds. The whole cross-build takes a couple of seconds because the
# binary is static and free of cgo — the same property that makes deploying to
# a Raspberry Pi a single file copy.
#
# darwin is the one exception. Its audio backend is native CoreAudio and needs
# cgo, because sox cannot address a sound card whose input and output share a
# name — an AIOC, for one. cgo cannot be cross-compiled to darwin without the
# macOS SDK, so the darwin targets are built with cgo only when this machine is
# a Mac; there, either architecture builds, because clang targets both. Built
# anywhere else they still produce a working binary, but it falls back to sox
# and says so. That is why the release workflow builds them on a macOS runner
# and not on Linux with the rest.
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

# Which machine is doing the building, so `dist` can enable cgo for the darwin
# targets when, and only when, this is a Mac.
HOSTOS := $(shell go env GOHOSTOS)

# cgo is for CoreAudio and nothing else, so `all` turns it on for a Mac and off
# for the rest. Left unset, a Linux machine with gcc would link its C library
# in through net, and a binary copied from a newer distro to an older Pi can
# then fail on the glibc version it finds there.
HOSTCGO := $(if $(filter darwin,$(HOSTOS)),1,0)

# The oldest macOS a cgo build is allowed to need. Without it the binary is
# stamped with the build machine's own macOS version and refuses to start on
# anything older. 13 is the oldest macOS Go 1.27 supports, which is the newest
# Go and so the one the release builds with (Go 1.26 was the last to run on
# macOS 12). The floor follows the toolchain: raise it when a Go release drops
# another macOS version. The release workflow passes the same flags.
MACOS_MIN := 13.0

# macOS: give the binary a bundle identifier and a microphone usage string.
#
# -sectcreate is passed to the *external* linker, so it only takes effect when
# one is used. Two silent failure modes, both verified by building and looking
# for the section: on a pure-Go package Go's internal linker ignores
# -extldflags entirely and the build succeeds with no section, and
# CGO_ENABLED=0 with -linkmode external fails outright. darwin+cgo already
# links externally, so the flag is enough on its own — and it is applied to
# exactly the cgo darwin builds, never to a cross-built one.
PLIST := $(CURDIR)/packaging/darwin/Info.plist
ifeq ($(HOSTOS),darwin)
PLISTFLAGS := -extldflags -Wl,-sectcreate,__TEXT,__info_plist,$(PLIST)
endif

# The identity `make sign` uses. A self-signed code-signing certificate from
# Keychain Access is enough — TCC cares that the certificate is stable, not
# that Apple issued it. Override for a Developer ID: make sign SIGN_ID="..."
SIGN_ID ?= sterna-dev

# goos/goarch/goarm, matching the release workflow so a local build and a
# released one differ only in where they were produced. (On a Mac that includes
# the darwin pair; on any other machine those two come out sox-only, as above.)
#
# The ARM pair is named `arm64` and `armv7`, not `arm64` and `arm7`. One
# character used to separate a 64-bit build from a 32-bit one, and a Raspberry
# Pi running 64-bit Raspberry Pi OS will happily execute the 32-bit binary — so
# picking the wrong file costs a third of the machine's speed and reports no
# error at all. The `v` makes them read as different things at a glance.
TARGETS := \
	linux/amd64/ \
	linux/arm64/ \
	linux/arm/7 \
	windows/amd64/ \
	darwin/arm64/ \
	darwin/amd64/

.PHONY: all dist check clean sign

all:
	@mkdir -p $(DIST)
	CGO_ENABLED=$(HOSTCGO) go build -trimpath -ldflags "$(LDFLAGS) $(PLISTFLAGS)" -o $(DIST)/$(BIN) $(PKG)
	@echo "$(DIST)/$(BIN)  $(VERSION)"

# Sign the macOS binary so its microphone grant survives a rebuild.
#
# The check at the end is the whole point and is not decoration. If the
# designated requirement still contains a cdhash then the signature is ad-hoc
# — the certificate was not found, or the plist did not make it in — and TCC
# will revoke the grant on the next build exactly as it did before. That
# failure is otherwise invisible: codesign exits 0 either way.
#
# Create the identity once, in Keychain Access: Certificate Assistant ->
# Create a Certificate, name it sterna-dev, type "Code Signing", self-signed
# root. `security find-identity -v -p codesigning` should then list it.
sign: all
	@codesign --force --sign "$(SIGN_ID)" $(DIST)/$(BIN)
	@codesign -d --verbose=2 $(DIST)/$(BIN) 2>&1 | grep -E '^(Identifier|Signature)' || true
	@if codesign -d -r- $(DIST)/$(BIN) 2>&1 | grep -q cdhash; then \
		echo; \
		echo "FAILED: the designated requirement is still a code hash, so this"; \
		echo "signature is ad-hoc and the microphone grant will not survive a"; \
		echo "rebuild. Check that '$(SIGN_ID)' exists:"; \
		echo "    security find-identity -v -p codesigning"; \
		exit 1; \
	fi
	@echo "signed with $(SIGN_ID); the requirement names the certificate, not the build"

dist:
	@mkdir -p $(DIST)
	@for t in $(TARGETS); do \
		os=$${t%%/*}; rest=$${t#*/}; arch=$${rest%%/*}; arm=$${rest#*/}; \
		out="$(DIST)/$(BIN)-$$os-$$arch$${arm:+v$$arm}"; \
		[ "$$os" = windows ] && out="$$out.exe"; \
		cgo=0; note=""; plist=""; cc="-O2 -g"; ld=""; \
		if [ "$$os" = darwin ] && [ "$(HOSTOS)" = darwin ]; then \
			cgo=1; note="  (CoreAudio, com.mekk.sterna)"; plist='$(PLISTFLAGS)'; \
			cc="$$cc -mmacosx-version-min=$(MACOS_MIN)"; ld="-mmacosx-version-min=$(MACOS_MIN)"; \
		fi; \
		GOOS=$$os GOARCH=$$arch GOARM=$$arm CGO_ENABLED=$$cgo CGO_CFLAGS="$$cc" CGO_LDFLAGS="$$ld" \
			go build -trimpath -ldflags "$(LDFLAGS) $$plist" -o "$$out" $(PKG) || exit 1; \
		echo "  $$out$$note"; \
	done
	@cd $(DIST) && shasum -a 256 $(BIN)-* > SHA256SUMS 2>/dev/null || sha256sum $(BIN)-* > SHA256SUMS
	@echo "$(DIST)/SHA256SUMS written; version $(VERSION)"

# The same checks the pre-push hook runs, for when you want them on demand.
#
# gofmt over the tracked files, not over ".": gofmt walks into dot-directories,
# which go vet and go test skip, and .claude/worktrees/ holds other sessions'
# checkouts and scratch files. A file there that is no part of this repository
# failed the check, and refused a push (2026-09-28).
#
# gofmt's own failure fails the check too, as it does in the hook: a tracked
# file deleted here and not yet committed is still listed by git ls-files, and
# a pipeline would have hidden gofmt's status behind its last command's.
check:
	@out=$$(git ls-files -z -- '*.go' | xargs -0 gofmt -l) || { echo "gofmt failed on a tracked .go file, named above (deleted but not committed, or it does not parse)" >&2; exit 1; }; [ -z "$$out" ] || { echo "$$out" >&2; exit 1; }
	go vet ./...
	go test ./...

clean:
	rm -rf $(DIST)
