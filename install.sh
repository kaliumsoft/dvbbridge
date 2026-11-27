#!/bin/sh
set -eu

cd -- "$(dirname -- "$0")"
binary=${BIN:-dvbbridge}
destination=${DESTDIR:-}

if [ ! -f "$binary" ] || [ ! -f dvbbridge.service ]; then
    echo "Missing binary or service file. Extract the complete tarball or run make build first." >&2
    exit 1
fi
if [ -z "$destination" ]; then
    if [ "$(id -u)" -ne 0 ]; then
        echo "Run with sudo: sudo ./install.sh" >&2
        exit 1
    fi
    command -v systemctl >/dev/null
fi

install -Dm755 "$binary" "$destination/usr/local/bin/dvbbridge"
install -Dm644 dvbbridge.service "$destination/etc/systemd/system/dvbbridge.service"
install -d -m755 "$destination/etc/dvbbridge"

if [ -z "$destination" ]; then
    systemctl daemon-reload
    systemctl enable dvbbridge.service
    systemctl restart dvbbridge.service
    echo "Installed and started dvbbridge. Logs: journalctl -u dvbbridge -f"
fi
