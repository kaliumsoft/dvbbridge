# DVB Bridge

[![CI](https://github.com/kaliumsoft/dvbbridge/actions/workflows/ci.yml/badge.svg)](https://github.com/kaliumsoft/dvbbridge/actions/workflows/ci.yml)
[Website](https://kaliumsoft.dev/dvbbridge/)

Turns a local DVB-T/T2 USB tuner (built for the Hauppauge WinTV-dualHD) into an
HDHomeRun-compatible network tuner for Plex, targeting Spanish DTT. It replaces
the Antennas + Tvheadend pair with one static binary. Raw streaming needs no
external application; optional transcoding uses ffmpeg.

| Feature | How |
|---|---|
| Tuning | Linux DVB API v5 via raw ioctls (no cgo, no libdvbv5) |
| Channel scan | UHF 21–48, DVB-T then DVB-T2 per frequency, all tuners in parallel; TV numbered from 1000 and radio from 2000, kept sticky so new channels fill free slots and a channel that drops off air is flagged Missing (not deleted) for you to remove in the UI |
| Streaming | One tuner per multiplex, shared by every channel on it; each client gets a single-program TS with a rewritten PAT |
| Guide | EIT p/f + schedule collected from every tuned multiplex, plus a background sweep on idle tuners (viewers preempt it); served as XMLTV |
| Plex | `discover.json`, `lineup.json`, `lineup_status.json`, `lineup.post` (scan from Plex), `device.xml`, `/auto/vN`, SSDP |
| Channel logos | Upload PNG, JPEG or GIF in the channel list; served locally and included as XMLTV channel icons |
| Text | ISO 6937, ISO 8859-15, UTF-8 and UTF-16 DVB strings |

## Quick start

Use a Linux host with a supported DVB-T/T2 tuner, an antenna connected to the
correct input, and the kernel driver and firmware required by that tuner.
The process needs read/write access to its DVB devices.

From a source checkout:

```sh
git clone https://github.com/kaliumsoft/dvbbridge.git
cd dvbbridge
make build
./dvbbridge -base-url http://192.168.1.10:5004
```

Replace the address with the tuner's LAN address. Open that URL, click **Scan**,
wait for it to finish, then select the channels to publish. Scanning is manual
by default. The default UHF range is 21–48; use a local
[multiplex plan](#configure-multiplexes) when needed.

| Client | Address |
|---|---|
| Web interface | `http://HOST:5004/` |
| Plex DVR tuner | `HOST:5004` |
| Plex XMLTV guide | `http://HOST:5004/xmltv.xml` |
| IPTV playlist | `http://HOST:5004/playlist.m3u` |

For an unattended installation, follow [Run](#run). For an empty first scan,
see [Troubleshooting](#troubleshooting).

## Build

Requires Go 1.24+ and Make. Bundling browser playback assets also uses curl,
tar and Python 3; the first asset download needs Internet access.

```
make test
make build
```

Make builds show the Git commit ID and UTC build date beside the DVB Bridge
title. The commit identifies the checkout's HEAD; it does not describe uncommitted
changes. Direct builds without these linker values show `unknown`.

| Target | Output or action |
|---|---|
| `make build` | Native `dvbbridge` binary, with CGO disabled |
| `make rpi1` | Linux ARMv6 `dvbbridge-rpi1` binary |
| `make all` | Both binaries |
| `make test` | Go test suite |
| `make tarball` | Linux amd64 and ARMv6 packages in `dist/` |
| `make viewer-assets` | Download and patch the bundled browser player |
| `make install` | Install a previously built binary and start the service |

The `make build` and `make rpi1` targets bundle mpegts.js 1.8.2 and its license
automatically, downloading missing assets with curl and tar and applying a
small DVB Dolby audio compatibility patch with Python 3. When building with
`go build` directly, run `make viewer-assets` first. A binary built
with those assets serves them locally and needs no internet connection for
playback. DVB AC-3/E-AC-3 tracks are recognized, but sound still requires browser
and operating system support for the codec; the player reports unsupported audio.
Without the bundle, the viewer uses the browser's native MPEG-TS
support when available.

### Raspberry Pi 1

Run `make rpi1` on your build machine to produce `dvbbridge-rpi1`, a
statically linked Linux ARMv6 binary for 32-bit Raspberry Pi OS. Copy it
to the Pi and run `./dvbbridge-rpi1` with your usual flags. The Pi needs
the DVB tuner driver and firmware described below.

## Run

For foreground operation:

```sh
./dvbbridge
./dvbbridge -base-url http://192.168.1.10:5004 -data ./data
```

The server listens on `:5004` by default. Set `-base-url` to an address that
clients can reach, especially on a host with multiple network interfaces.

### Install as a systemd service

Prebuilt tarballs include the installer and need no Go or Make on the tuner host.
Choose `linux-amd64` for an x86-64 Linux machine or `linux-armv6` for a 32-bit
Raspberry Pi 1. Extract into an empty directory and run:

```sh
tar -xzf dvbbridge-linux-armv6.tar.gz
sudo ./install.sh
```

Use the amd64 filename instead on x86-64. Build both tarballs from source with
`make tarball`; output goes in `dist/`. Packages contain the example configuration,
but the installer preserves existing settings and does not copy the example
automatically. To use it, copy `examples/dvbbridge.cfg` to
`/etc/dvbbridge/dvbbridge.cfg` and restart the service.

On the Linux tuner host:

```sh
make build
sudo make install
```

This installs `/usr/local/bin/dvbbridge`, installs and enables
`dvbbridge.service`, and starts (or restarts) it. To install a cross-built Pi 1
binary on the Pi, use `sudo make install BIN=dvbbridge-rpi1` instead.
The service runs as a systemd dynamic user with access to the `video` group,
and stores state and logos in `/var/lib/dvbbridge`. Existing data elsewhere
is not migrated automatically. Optional settings go in
`/etc/dvbbridge/dvbbridge.cfg`; relative paths use `/etc/dvbbridge`.
The service fixes its data directory at `/var/lib/dvbbridge`.
After changing configuration, run `sudo systemctl restart dvbbridge`.
View logs with `journalctl -u dvbbridge -f`.
Reinstalling preserves configuration and state, but restarts active streams.
For packaging, `make install DESTDIR=/path/to/staging` installs files without
running systemctl. Build the binary before installing.

### Background operation without systemd

For background operation without systemd:

```sh
./dvbbridge -daemon
```

This detaches from the terminal, prints the child PID, and appends stdout and
stderr to `DATA/dvbbridge.log`. Stop it with `kill PID`. Check that log for
startup errors; the parent reports process creation, not server readiness.
Logs are not rotated automatically. Under systemd, omit `-daemon` so systemd
can supervise the process directly.

## Web interface

Use **Search** above the channel table to filter by name or number, and **Show**
to switch between TV, radio, or both. Filters combine and stay applied after
rescans and logo updates; filtering leaves current playback running.
Enable or disable channels to control the published lineup. Channels missing
after a scan are retained and marked Missing until removed.

### Tuner activity

The tuner table shows the tuned multiplex, viewers, signal measurements,
input bitrate and queue statistics. **Used for** explains why a tuner is open:

| Label | Meaning |
|---|---|
| Live playback | One or more stream clients are using this multiplex |
| EPG collection | A background subscriber is collecting broadcast guide data |
| Channel scan | A scan is reading broadcast service information |
| Waiting for reconnect | The last viewer disconnected; the tuner is retained briefly for reconnection |

A tuner can have several uses at once. Zero viewers does not mean it is unused:
EPG collection and channel scanning do not count as viewers. After the last
viewer disconnects, the normal reconnect wait is three seconds.

**Release tuner** appears for an active tuner with zero viewers. It stops that
session and closes its devices; the server refuses the request if a viewer has
connected in the meantime. It does not disable the tuner: EPG collection may
move to another multiplex, scans may retry, and future playback can reopen it.

Guide data is collected from every active multiplex. With the background sweep
enabled, the first sweep starts after about 20 seconds and spends up to 90
seconds per enabled-channel multiplex. The default wait between completed
sweeps is four hours. `epg-interval = 0` disables the background sweep; guide
collection during other tuner activity continues.

### Channel logos

Use the **Logo** file picker beside a channel to upload or replace its logo (up to
512 KiB, maximum 4096 × 4096 pixels). **Remove logo** clears it. Logos are stored
in the data directory and survive rescans and restarts. Back up the `logos/`
directory alongside `state.json`. The XMLTV guide includes absolute logo URLs;
client support and refresh timing determine when they appear. Replaced image files
are retained on disk.

Click **Find missing logos** to discover logos using [iptv-org](https://github.com/iptv-org/api)
first, then [picons](https://github.com/picons/picons) as a fallback. The country
code defaults to the server’s `-country` setting (`ES` when omitted), and can be
overridden for each discovery run in the web interface. For example, start with
`./dvbbridge -country GB` to default to British channels. The country setting
controls logo matching; use `-uhf` or `-muxes` to configure local tuning frequencies. Matching uses channel names and iptv-org aliases, ignores
punctuation/case and separated HD/SD suffixes, and skips ambiguous iptv-org matches.
Picons uses its global name index; check the results for stations with common names.
Existing logos are never replaced. Remove a logo first to discover a replacement.
Downloads require Internet access; discovery runs only when requested and is limited
to two minutes per run. The page reports saved, unmatched, skipped and failed channels,
plus source errors. Downloaded PNG/JPEG/GIF and picons SVG logos are stored locally,
so viewing them afterwards requires no Internet connection. Unsupported formats and
oversized images are skipped. GitHub API rate limits may temporarily prevent the
picons fallback. Logo provenance is saved as `logoSource` in channel state.

iptv-org publishes its API under the Unlicense; picons uses GPL-3.0. These repository
licenses do not imply ownership of broadcaster logos and trademarks. Sources:
[iptv-org license](https://github.com/iptv-org/api/blob/master/LICENSE),
[picons license](https://github.com/picons/picons/blob/master/LICENSE).

### Playback

Click **Play** beside an unencrypted channel on the main screen. While connecting
or playing, the channel button becomes **Stop**; click it to disconnect, then
**Play** to retry. **Copy stream URL** copies the URL directly to the clipboard.
TV and radio
playback depend on browser codec support. Use **Copy stream URL** to open the
raw stream in VLC if browser playback is unavailable.

### Transcoding

Browser codec support varies. MPEG-2 and HEVC video or AC-3/E-AC-3 audio
may fail to decode, sometimes with a `MediaMSEError`. When [ffmpeg](https://ffmpeg.org/) is on the
`PATH`, append `?transcode=1` to any stream URL to re-encode it to H.264/AAC
inside the same MPEG-TS:

```
http://192.168.1.10:5004/stream/<channel-id>?transcode=1
```

The viewer does this automatically: when a channel fails to decode natively it
retries once through the transcoder. The raw stream stays the default for every
other client (Plex transcodes on its own); without ffmpeg, `?transcode=1`
returns `501`.

The video encoder defaults to `h264_v4l2m2m` (the Pi hardware encoder) on ARM
and `libx264` elsewhere; override it with `-transcode-encoder` (or
`transcode-encoder` in the config file). Software HD encoding on a Raspberry Pi
is too slow, so the Pi relies on its hardware encoder.

## Configuration

The app automatically loads `dvbbridge.cfg` from its working directory when the
file exists. Copy [examples/dvbbridge.cfg](examples/dvbbridge.cfg) to get started:

```sh
cp examples/dvbbridge.cfg dvbbridge.cfg
./dvbbridge
```

Use the same parameter names as the flags, without a leading dash:

```ini
root-dir = .
country = ES
listen = :5004
data = ./data
uhf = 21-48
epg-interval = 4h
ssdp = true
scan-on-start = false
```

All startup parameters can be set in the file. Unspecified settings retain their
built-in defaults, including country `ES`. Explicit command-line options override
the corresponding file settings. Select another file with
`./dvbbridge -config /etc/dvbbridge/dvbbridge.cfg`, or disable file loading with
`-config=`. An explicitly selected file must exist.

The format is `key = value`, one setting per line, with optional double-quoted
values. Blank lines and lines beginning with `#` or `;` are ignored; comments must
be on their own lines. Booleans use `true` or `false`, durations use values such as
`4h` or `30m`. Unknown settings,
duplicates, malformed entries and invalid parameter types stop startup with a
file and line number. Config files cannot include another `config` setting.
Set `root-dir` to the base directory for all relative `data`, `muxes`, `auth-file`,
`tls-cert` and `tls-key` paths, including paths supplied on the command line.
Absolute paths are used as written. State, guide data and logos remain under
`data`. The root defaults to `.`; a relative root is resolved against the process
working directory. For example:

```ini
root-dir = /srv/dvbbridge
data = data
muxes = muxes.json
auth-file = secrets/auth
tls-cert = tls/cert.pem
tls-key = tls/key.pem
```

Here, `data` resolves to `/srv/dvbbridge/data`, and `muxes` to
`/srv/dvbbridge/muxes.json`. The config file is located before its contents are
read: `./dvbbridge -root-dir /srv/dvbbridge` automatically looks for
`/srv/dvbbridge/dvbbridge.cfg`. A relative `-config` path uses that CLI root;
an absolute `-config` path is used as written. Setting `root-dir` inside a config
file changes runtime paths without relocating the config file itself.

The local `dvbbridge.cfg` is ignored by Git. If it contains an `auth` password,
restrict its permissions with `chmod 600 dvbbridge.cfg`.

Scans use spare tuner capacity and wait when all tuners are occupied. Playback
has priority; if a viewer takes a scanning tuner, that scan step is retried.

The bridge skips channel scanning on startup by default. Open `http://HOST:5004/` to
start a scan, follow progress, or untick channels you don't want, then
in Plex add a DVR with the address `HOST:5004` and the guide URL
`http://HOST:5004/xmltv.xml` (XMLTV option).

For IPTV players (VLC, Kodi PVR IPTV Simple, TiviMate), use the playlist
`http://HOST:5004/playlist.m3u`. It lists enabled channels with `tvg-id`
matching the XMLTV guide, channel numbers and logos.

### Startup settings

Use `./dvbbridge -help` for the binary's flag reference. Settings use the same
names in the configuration file.

| Setting | Default | Purpose |
|---|---|---|
| `config` | `dvbbridge.cfg` | Startup config path; CLI only, empty disables loading |
| `root-dir` | `.` | Base for relative runtime paths |
| `country` | `ES` | Two-letter country for logo matching |
| `listen` | `:5004` | HTTP/HTTPS listen address |
| `base-url` | Guessed LAN URL | Advertised client URL |
| `data` | `./data` | State, guide and logo directory |
| `uhf` | `21-48` | Inclusive UHF scan range |
| `muxes` | Empty | JSON multiplex plan; takes precedence over `uhf` |
| `export-muxes` | `false` | Export saved multiplexes to stdout, then exit |
| `scan-on-start` | `false` | Start a scan during startup |
| `epg-interval` | `4h` | Background sweep interval; `0` disables it |
| `ssdp` | `true` | LAN discovery using SSDP |
| `verbose` | `true` | Scan attempts and lock outcome logs |
| `debug` | `false` | Driver diagnostics and frontend status changes |
| `daemon` | `false` | Detach and append logs to the data directory |
| `auth` | Empty | Admin Basic Auth credential, `user:password` |
| `auth-file` | Empty | Credential file |
| `tls-cert`, `tls-key` | Empty | HTTPS certificate and private key; set together |
| `transcode-encoder` | `h264_v4l2m2m` on ARM/ARM64, otherwise `libx264` | ffmpeg video encoder |

The systemd unit explicitly sets `root-dir` and `data`, overriding those values
in the configuration file.

### Authentication and HTTPS

Serve HTTPS with `-tls-cert` and `-tls-key` (both required together); the default
base URL then uses `https`. Protect the web UI and `/api` with HTTP Basic Auth
using `-auth user:password`. To keep the credential out of the process list,
set `DVBBRIDGE_AUTH=user:password` or use `-auth-file FILE` instead (`auth`
from the command line or configuration wins, then the environment variable, then
the credential file). The Plex/HDHomeRun
endpoints (`discover.json`, `lineup.json`, `playlist.m3u`, `/stream`, `/auto`, `device.xml`,
`xmltv.xml`) stay open, because that protocol cannot send credentials.

## Configure multiplexes

Use `-muxes` to scan a specific transmitter plan. The bundled
`examples/muxes-blanes.json` contains the enabled Mas Mora / Blanes entries from the
local TVHeadend setup.

```sh
./dvbbridge -muxes examples/muxes-blanes.json
```

The file is a JSON array. Each entry takes a `frequency` in Hz, a `system`
of `DVB-T` (TDT) or `DVB-T2` (TDT2), and an optional `bandwidth` in Hz
(defaults to 8000000). A DVB-T2 entry may specify a `plp` from 0 to 255.
Omit it to let the tuner select the pipe. Each entry is scanned independently,
including multiple PLPs at the same frequency.

Optional `modulation` values are `AUTO`, `QPSK`, `16QAM`, `64QAM`, and
`256QAM` (DVB-T2 only). Optional `fec` values are `AUTO`, `1/2`, `2/3`,
`3/4`, `5/6`, `7/8` (DVB-T only), `3/5`, and `4/5` (last two DVB-T2 only).
Omitting either field enables automatic detection for that setting. For example:

```json
{"frequency": 634000000, "system": "DVB-T2", "bandwidth": 8000000, "modulation": "256QAM", "fec": "2/3"}
```

With `-muxes` set, both the web UI and Plex scan the configured list. Without
it, the `-uhf` range scan tries DVB-T followed by DVB-T2 on each frequency.

To create a local mux file, run a channel scan without `-muxes`, then export
the multiplexes in the saved lineup to a new file.

```sh
./dvbbridge -export-muxes > muxes-local.json
./dvbbridge -muxes muxes-local.json
```

Pass the same `-data` directory you use for the bridge if it differs from
`./data`. The export works while the bridge is running and includes multiplexes
that carry disabled channels. Each frequency, system, bandwidth and PLP
combination appears once. A mux with no saved services has no entry.

## API

The tuner table and status API show average multiplex input bitrate, current
and peak subscriber queue usage for the active session, and queue-full
disconnects per tuner since the bridge started.

While a tuner is active, signal measurements are sampled every two seconds and
shown in the tuner table. Each active tuner's `signal` object in `/api/status`
contains `sampledAt`, `locked`, `strength`, `cnr`, `preErrorBits`, `preTotalBits`,
`postErrorBits`, `postTotalBits`, `errorBlocks`, and `totalBlocks`. Unsupported or
not-yet-ready measurements are `null`; idle tuners omit `signal`. Strength and
CNR have a `value` and `unit`: dBm for absolute strength, dB for absolute CNR,
or % for driver-relative readings. Relative percentages are driver-specific,
not a universal quality score. Error counters are cumulative driver readings,
not rates, and may reset when retuning. Watch whether errors increase during
playback, especially when comparing reception on different multiplexes.

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/status` | devices, tuner use, scan progress, counts |
| POST/DELETE | `/api/scan` | start / abort a scan (POST needs `Content-Type: application/json`) |
| GET | `/api/channels` | all scanned services |
| PATCH | `/api/channels/{id}` | `{"enabled":true,"name":"Channel name"}` |
| POST | `/api/tuners/{adapter}/{frontend}/stop` | Release a session with no viewers; JSON header required |
| DELETE | `/api/channels/{id}` | Remove a channel from the saved lineup |
| DELETE | `/api/channels` | Remove only channels marked Missing |
| PUT | `/api/channels/{id}/logo` | Upload raw PNG/JPEG/GIF bytes with the matching image Content-Type |
| DELETE | `/api/channels/{id}/logo` | Clear a channel logo; JSON header required |
| POST | `/api/logos/discover` | Discover missing logos; JSON body such as `{"country":"ES"}` |
| GET | `/stream/{id}` | Live single-program TS (`id` is `onid.tsid.sid`); optional `?transcode=1` |
| GET | `/auto/v{number}` | Stream by published channel number |
| GET | `/xmltv.xml` | XMLTV guide |
| GET | `/playlist.m3u` | Enabled-channel IPTV playlist |
| GET | `/logos/{hash}` | Locally stored channel logo |
| GET | `/discover.json`, `/device.xml`, `/lineup.json`, `/lineup_status.json` | HDHomeRun discovery and lineup |
| POST | `/lineup.post` | Plex scan control |

PATCH requests also require `Content-Type: application/json`; either channel field
can be omitted. Admin routes use the configured Basic Auth credentials.

Each tuner in `/api/status` includes `busy`, `viewers`, and a `uses` array:
`stream`, `epg`, `scan`, or `reconnect`. Multiple uses can be present together.
`lastStream` describes the most recently completed stream attempt, including its
reason for ending, duration, bytes, PAT/PMT detection and first-output timing.

For example, release adapter 0/frontend 0:

```sh
curl -X POST -H 'Content-Type: application/json' -d '{}' \
  http://HOST:5004/api/tuners/0/0/stop
```

A release returns `204` on success (also if already idle), `409` for active
viewers or an unknown tuner, and `400` for invalid adapter/frontend values.
A missing or incorrect JSON Content-Type returns `415`.

State lives in `DATA/state.json` (device ID, channels) and `DATA/epg.json`.
The admin UI and `/api` can be protected with HTTP Basic Auth (see Run); the
Plex/HDHomeRun and stream endpoints are always open, so run on a trusted LAN.

## Troubleshooting

### First scan finds no channels

If the scan finds no services and there is no saved lineup, the UI and logs
suggest checking the antenna, scan frequencies and kernel messages. Device
initialization errors are retained alongside that hint.

```sh
sudo journalctl -k -b
# Alternative:
sudo dmesg
```

Look for tuner driver, firmware loading, USB or I/O errors. A detected tuner
name does not establish that firmware initialization succeeded. An empty scan
alone cannot identify the cause; check the antenna connection, transmitter plan,
DVB-T/T2 settings and bandwidth too. The app does not read kernel messages
automatically or claim that missing firmware caused a failed scan.

### No usable tuner or permission denied

Check that the device nodes exist:

```sh
ls -l /dev/dvb/adapter*
```

Install the driver and firmware appropriate to the tuner and Linux distribution.
For foreground use, the account normally needs membership in the `video` group:

```sh
sudo usermod -aG video "$USER"
```

Log out and back in after changing group membership. The provided systemd unit
already includes the `video` group. Stop other tuner software if it holds the
devices open. Restart DVB Bridge after resolving device detection problems.

### Plex cannot connect

Check that `http://HOST:5004/discover.json` and `/lineup.json` are reachable from
the Plex host. Set `base-url` explicitly if the guessed address belongs to the
wrong network interface. Allow the configured TCP listen port; SSDP discovery
uses UDP port 1900 and multicast `239.255.255.250`. If multicast does not cross
your network, add the tuner address manually in Plex.

### Guide is empty or a tuner has zero viewers

Guide data arrives from broadcasts, so tune a channel or allow a background
sweep to run. Check that channels are enabled and `epg-interval` is not `0`.
The tuner table's **Used for** column distinguishes EPG collection, channel
scanning and the reconnect wait from live playback.

### Playback stalls or the browser cannot decode

Try the copied raw stream URL in VLC. Check signal lock, whether error counters
increase, and the subscriber queue statistics. Queue-full disconnects indicate
a client that is not keeping up. A tuner can serve several channels on the same
multiplex, but simultaneous different multiplexes need separate tuners.

For browser codec failures, check ffmpeg availability and the selected encoder.
`?transcode=1` returns `501` if ffmpeg was not found at startup. Restart after
installing it. Encoder availability depends on the host's ffmpeg build and hardware.

### Logs and build identification

For the systemd installation:

```sh
systemctl status dvbbridge
journalctl -u dvbbridge -b
journalctl -u dvbbridge -f
```

Foreground logs go to stderr; daemon logs go to `DATA/dvbbridge.log`.
Messages use structured text with timestamps including milliseconds and the
local timezone offset:

```text
time=2026-11-27T18:27:43.108+01:00 level=INFO msg="signal locked" device=/dev/dvb/adapter0/frontend0
```

Journald adds its own outer timestamp. Set `verbose = false` to suppress routine
scan/lock diagnostics, or `debug = true` for frontend state changes and device
opens. Ordinary application messages remain enabled.

Include the commit ID and UTC build date shown beside the page title when
reporting a problem, along with the relevant application and kernel messages.
Restart with the rebuilt binary to update the displayed build information.

## Data, backups and upgrades

| Location | Contents |
|---|---|
| `DATA/state.json` | Device identity and channel settings, including logo references |
| `DATA/epg.json` | Saved guide events |
| `DATA/logos/` | Locally stored channel images |
| `DATA/dvbbridge.log` | Daemon-mode logs, when enabled |
| `/etc/dvbbridge/dvbbridge.cfg` | Optional configuration for the packaged service |

For the packaged service, `DATA` is `/var/lib/dvbbridge`. Stop the service
before copying the data directory for a consistent backup, then start it again.
Back up configuration and any externally referenced mux, credential and TLS
files separately. Keep credentials and private keys protected.

Upgrade by building or extracting the new package and rerunning the installer.
It preserves configuration and state but restarts active streams. Retain a
backup of the old binary and data if you need to roll back. Restore state while
the service is stopped. The guide can be collected again; preserve `state.json`
to keep device identity and channel settings.

## Development

The project is one Go package with no external Go module dependencies.

| Files | Responsibility |
|---|---|
| `main.go`, `config.go` | Startup, configuration, persistence and process lifecycle |
| `dvb.go`, `signal.go` | Linux DVB device access, tuning and signal measurements |
| `pool.go` | Multiplex sessions, subscribers and tuner allocation |
| `scan.go` | Scan plans, service discovery and lineup merging |
| `ts.go`, `text.go` | Transport stream parsing and broadcast text decoding |
| `epg.go` | Guide storage and background collection |
| `http.go`, `web/viewer.js` | HTTP API, embedded admin page and browser player |
| `logos.go`, `logo_discovery.go` | Local images and external logo discovery |
| `ssdp.go` | LAN discovery |

Run `go test ./...` or `go test -race ./...` for automated checks. Tests use
synthetic transport streams and fake tuners; they do not replace testing drivers,
firmware, reception and playback on real hardware.

Plex protocol behaviour is informed by the adjacent Antennas project; no
Antennas or Tvheadend source code is copied.

## License

DVB Bridge is licensed under the [GNU AGPL v3.0](LICENSE). The bundled
mpegts.js player keeps its own license, included in the release packages.
