GO ?= go
BUILD_FLAGS = -buildvcs=false -trimpath -ldflags='-s -w'
BIN ?= dvbbridge
DESTDIR ?=

.PHONY: all build rpi1 test viewer-assets clean install tarball

all: build rpi1

build: viewer-assets
	CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge .

rpi1: viewer-assets
	GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge-rpi1 .

test:
	$(GO) test ./...

install:
	BIN="$(BIN)" DESTDIR="$(DESTDIR)" ./install.sh

tarball: export GOOS = linux
tarball: export GOARCH = amd64
tarball: build rpi1
	mkdir -p dist
	tar -czf dist/dvbbridge-linux-amd64.tar.gz dvbbridge install.sh dvbbridge.service README.md examples/dvbbridge.cfg web/mpegts.LICENSE
	tar -czf dist/dvbbridge-linux-armv6.tar.gz --transform='s,^dvbbridge-rpi1$$,dvbbridge,' dvbbridge-rpi1 install.sh dvbbridge.service README.md examples/dvbbridge.cfg web/mpegts.LICENSE

clean:
	rm -f dvbbridge dvbbridge-rpi1 web/mpegts.js web/mpegts.LICENSE

viewer-assets: web/mpegts.js web/mpegts.LICENSE

web/mpegts.js web/mpegts.LICENSE &: scripts/patch-viewer.py
	@set -eu; dir=$$(mktemp -d); trap 'rm -rf "$$dir"' EXIT; \
		curl -fsSL https://registry.npmjs.org/mpegts.js/-/mpegts.js-1.8.2.tgz -o "$$dir/mpegts.tgz"; \
		tar -xzf "$$dir/mpegts.tgz" -C "$$dir" package/dist/mpegts.js package/LICENSE; \
		python3 scripts/patch-viewer.py "$$dir/package/dist/mpegts.js"; \
		cp "$$dir/package/LICENSE" web/mpegts.LICENSE; \
		cp "$$dir/package/dist/mpegts.js" web/mpegts.js
