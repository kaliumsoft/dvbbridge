GO ?= go
BUILD_FLAGS = -buildvcs=false -trimpath -ldflags='-s -w'

.PHONY: build rpi1 test viewer-assets

build:
	CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge .

rpi1:
	GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o dvbbridge-rpi1 .

test:
	$(GO) test ./...

viewer-assets:
	@set -eu; dir=$$(mktemp -d); trap 'rm -rf "$$dir"' EXIT; \
		curl -fsSL https://registry.npmjs.org/mpegts.js/-/mpegts.js-1.8.2.tgz -o "$$dir/mpegts.tgz"; \
		tar -xzf "$$dir/mpegts.tgz" -C "$$dir" package/dist/mpegts.js package/LICENSE; \
		cp "$$dir/package/LICENSE" web/mpegts.LICENSE; \
		cp "$$dir/package/dist/mpegts.js" web/mpegts.js
