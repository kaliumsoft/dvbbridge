# DVB Bridge

Turns a local DVB-T/T2 USB tuner (built for the Hauppauge WinTV-dualHD) into an
HDHomeRun-compatible network tuner for Plex, targeting Spanish DTT. It replaces
the Antennas + Tvheadend pair with one static binary and no runtime dependencies.

| Feature | How |
|---|---|
| Tuning | Linux DVB API v5 via raw ioctls (no cgo, no libdvbv5) |
| Channel scan | UHF 21–48, DVB-T then DVB-T2 per frequency, all tuners in parallel; ordered by broadcast LCN, with TV numbered from 500 and radio from 600 |
| Streaming | One tuner per multiplex, shared by every channel on it; each client gets a single-program TS with a rewritten PAT |
| Guide | EIT p/f + schedule collected from every tuned multiplex, plus a background sweep on idle tuners (viewers preempt it); served as XMLTV |
| Plex | `discover.json`, `lineup.json`, `lineup_status.json`, `lineup.post` (scan from Plex), `device.xml`, `/auto/vN`, SSDP |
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

Click **Play** beside an unencrypted channel on the main screen. While connecting
or playing, the channel button becomes **Stop**; click it to disconnect, then
**Play** to retry. **Copy stream URL** copies the URL directly to the clipboard.
TV and radio
playback depend on browser codec support. Use **Copy stream URL** to open the
raw stream in VLC if browser playback is unavailable.

The user running it needs access to `/dev/dvb` (`sudo usermod -aG video $USER`,
then log in again) and the dualHD firmware (`dvb-demod-si2168-*.fw`, shipped in
`linux-firmware`).

```
./dvbbridge                      # base URL defaults to the first LAN address, port 5004
./dvbbridge -base-url http://192.168.1.10:5004 -data /var/lib/dvbbridge
```

The bridge skips channel scanning on startup by default. Open `http://HOST:5004/` to
start a scan, follow progress, or untick channels you don't want, then
in Plex add a DVR with the address `HOST:5004` and the guide URL
`http://HOST:5004/xmltv.xml` (XMLTV option).

Flags: `-listen`, `-base-url`, `-data`, `-uhf 21-48`, `-epg-interval 4h` (0 disables
the idle sweep), and `-ssdp=false`. Use `-scan-on-start=true` to enable the startup
scan. Scan attempts, lock outcomes and progress are logged by default. Use
`-verbose=false` for quieter logs or `-debug` for frontend status changes and
device opens.

Serve HTTPS with `-tls-cert` and `-tls-key` (both required together); the default
base URL then uses `https`. Protect the web UI and `/api` with HTTP Basic Auth
using `-auth user:password`. To keep the credential out of the process list,
set `DVBBRIDGE_AUTH=user:password` or use `-auth-file FILE` instead (`-auth`
wins, then the environment variable, then the file). The Plex/HDHomeRun
endpoints (`discover.json`, `lineup.json`, `/stream`, `/auto`, `device.xml`,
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
