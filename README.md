# DVB Bridge

Turns a local DVB-T/T2 USB tuner (built for the Hauppauge WinTV-dualHD) into an
HDHomeRun-compatible network tuner for Plex, targeting Spanish DTT. It replaces
the Antennas + Tvheadend pair with one static binary and no runtime dependencies.

| Feature | How |
|---|---|
| Tuning | Linux DVB API v5 via raw ioctls (no cgo, no libdvbv5) |
| Channel scan | UHF 21–48, DVB-T then DVB-T2 per frequency, all tuners in parallel; TV numbered from 1000 and radio from 2000, kept sticky so new channels fill free slots and a channel that drops off air is flagged Missing (not deleted) for you to remove in the UI |
| Streaming | One tuner per multiplex, shared by every channel on it; each client gets a single-program TS with a rewritten PAT |
| Guide | EIT p/f + schedule collected from every tuned multiplex, plus a background sweep on idle tuners (viewers preempt it); served as XMLTV |
| Plex | `discover.json`, `lineup.json`, `lineup_status.json`, `lineup.post` (scan from Plex), `device.xml`, `/auto/vN`, SSDP |
| Channel logos | Upload PNG, JPEG or GIF in the channel list; served locally and included as XMLTV channel icons |
| Text | ISO 6937, ISO 8859-15, UTF-8 and UTF-16 DVB strings |

## Build

Requires Go 1.24+ and Make for the targets below.

```
make test
make build
```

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

Use **Search** above the channel table to filter by name or number, and **Show**
to switch between TV, radio, or both. Filters combine and stay applied after
rescans and logo updates; filtering leaves current playback running.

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

For background operation without systemd:

```sh
./dvbbridge -daemon
```

This detaches from the terminal, prints the child PID, and appends stdout and
stderr to `DATA/dvbbridge.log`. Stop it with `kill PID`. Check that log for
startup errors; the parent reports process creation, not server readiness.
Logs are not rotated automatically. Under systemd, omit `-daemon` so systemd
can supervise the process directly.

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

Click **Play** beside an unencrypted channel on the main screen. While connecting
or playing, the channel button becomes **Stop**; click it to disconnect, then
**Play** to retry. **Copy stream URL** copies the URL directly to the clipboard.
TV and radio
playback depend on browser codec support. Use **Copy stream URL** to open the
raw stream in VLC if browser playback is unavailable.

### Transcoding

Browsers can only decode H.264 video with AAC audio, but Spanish DTT carries
MPEG-2 (SD) and some HEVC (UHD) video and AC-3/E-AC-3 audio, which fail in the
browser with a `MediaMSEError`. When [ffmpeg](https://ffmpeg.org/) is on the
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

The user running it needs access to `/dev/dvb` (`sudo usermod -aG video $USER`,
then log in again) and the dualHD firmware (`dvb-demod-si2168-*.fw`, shipped in
`linux-firmware`).

```
./dvbbridge                      # base URL defaults to the first LAN address, port 5004
./dvbbridge -base-url http://192.168.1.10:5004 -data /var/lib/dvbbridge
```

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

Flags: `-country ES`, `-listen`, `-base-url`, `-data`, `-uhf 21-48`, `-epg-interval 4h` (0 disables
the idle sweep), and `-ssdp=false`. Use `-scan-on-start=true` to enable the startup
scan. Scan attempts, lock outcomes and progress are logged by default. Use
`-verbose=false` for quieter logs or `-debug` for frontend status changes and
device opens.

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

| Method | Path | |
|---|---|---|
| GET | `/api/status` | devices, tuner use, scan progress, counts |
| POST/DELETE | `/api/scan` | start / abort a scan (POST needs `Content-Type: application/json`) |
| GET | `/api/channels` | all scanned services |
| PATCH | `/api/channels/{id}` | `{"enabled":bool,"name":string}` |
| GET | `/stream/{id}` | live single-program TS (`id` is `onid.tsid.sid`) |

State lives in `DATA/state.json` (device ID, channels) and `DATA/epg.json`.
The admin UI and `/api` can be protected with HTTP Basic Auth (see Run); the
Plex/HDHomeRun and stream endpoints are always open, so run on a trusted LAN.

Plex protocol behaviour is informed by the adjacent Antennas project; no
Antennas or Tvheadend source code is copied.
