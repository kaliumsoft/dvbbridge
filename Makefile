GO ?= go
GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILD_FLAGS = -buildvcs=false -trimpath -ldflags='-s -w -X main.gitCommit=$(GIT_COMMIT) -X main.buildDate=$(BUILD_DATE)'
BIN ?= dvbbridge
DESTDIR ?=
MPEGTS_SHA256 = fc0632083671b7a5ee03fd80e479bdf9f20f41015b957969aaf86703fb1c7bc0

.PHONY: all build rpi1 test viewer-assets clean install tarball

all: build rpi1

build: viewer-assets
	CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge .

rpi1: viewer-assets
	GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge-rpi1 .

test:
	$(GO) test -race ./...
	node --test tests/*.test.cjs
	python3 tests/test_install.py

install:
	BIN="$(BIN)" DESTDIR="$(DESTDIR)" ./install.sh

tarball: export GOOS = linux
tarball: export GOARCH = amd64
tarball: build rpi1
	mkdir -p dist
	tar -czf dist/dvbbridge-linux-amd64.tar.gz dvbbridge install.sh dvbbridge.service README.md LICENSE examples/dvbbridge.cfg web/mpegts.LICENSE
	tar -czf dist/dvbbridge-linux-armv6.tar.gz --transform='s,^dvbbridge-rpi1$$,dvbbridge,' dvbbridge-rpi1 install.sh dvbbridge.service README.md LICENSE examples/dvbbridge.cfg web/mpegts.LICENSE

clean:
	rm -f dvbbridge dvbbridge-rpi1 web/mpegts.js web/mpegts.LICENSE

viewer-assets: web/mpegts.js web/mpegts.LICENSE

web/mpegts.js web/mpegts.LICENSE &: scripts/patch-viewer.py
	@set -eu; dir=$$(mktemp -d); trap 'rm -rf "$$dir"' EXIT; \
		curl -fsSL https://registry.npmjs.org/mpegts.js/-/mpegts.js-1.8.2.tgz -o "$$dir/mpegts.tgz"; \
		echo "$(MPEGTS_SHA256)  $$dir/mpegts.tgz" | sha256sum -c - >&2; \
		tar -xzf "$$dir/mpegts.tgz" -C "$$dir" package/dist/mpegts.js package/LICENSE; \
		python3 scripts/patch-viewer.py "$$dir/package/dist/mpegts.js"; \
		cp "$$dir/package/LICENSE" web/mpegts.LICENSE; \
		cp "$$dir/package/dist/mpegts.js" web/mpegts.js
