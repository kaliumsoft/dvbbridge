# DVB Bridge audit

**What this repo does:** DVB Bridge turns Linux USB TV tuners into network tuners for Plex, IPTV players and browsers. It scans channels, streams broadcasts, collects programme guides and manages logos.

**Assumed load:** One always-on Raspberry Pi or Linux server, two tuners, 50–100 channels, several simultaneous viewers and background guide collection.

**Scope:** Working tree at `5451396` on 2026-12-21, including the uncommitted change to `scripts/patch-viewer.py`. Line numbers refer to that snapshot. The audit made no source changes.

**Status (2026-12-22):** All findings fixed except 13, which is deferred: renaming exists only in the API. The original findings and verification results below describe the pre-fix snapshot.

## Must fix

### 1. Viewer build is broken — Fixed

**Resolution:** Restored the original path assignment. Forced asset regeneration and both Dolby playback tests passed.

[`scripts/patch-viewer.py:10–12`](scripts/patch-viewer.py#L10-L12) · [`Makefile:36–42`](Makefile#L36-L42)

- **What this is:** The build patches the bundled browser player.
- **Problem:** An uncommitted change removed the `path` assignment. Running the script produced `NameError: name 'path' is not defined`.
- **Fix:** Restore `path = Path(sys.argv[1])`. Remove the hardcoded checkout directory check. Make builds use a temporary directory.
- **If we skip it:** Fresh builds and viewer asset updates fail in this working tree.

### 2. Daemon mode can launch children indefinitely — Fixed

**Resolution:** Rebuilt child arguments from explicitly parsed flags and forced daemon mode off. Startup rejects positional arguments.

[`main.go:206`](main.go#L206) · [`main.go:282–293`](main.go#L282-L293)

- **What this is:** Background mode restarts the binary with `-daemon=false` appended to the arguments.
- **Problem:** Go stops parsing flags at `--` or the first positional argument. An isolated flag test confirmed the child can retain `-daemon=true`.
- **Fix:** Reject unexpected positional arguments. Reconstruct child arguments from the parsed flags, explicitly disabling daemon mode.
- **If we skip it:** A malformed invocation can repeatedly spawn processes and consume system resources.

### 3. Empty credential files silently disable authentication — Fixed

**Resolution:** Startup rejects blank credential files and empty passwords. Verified both with the compiled binary.

[`main.go:255–273`](main.go#L255-L273)

- **What this is:** The server reads administrator credentials from configuration, the environment or a file.
- **Problem:** An empty or whitespace-only credential file leaves authentication disabled. The compiled binary accepted an empty file and proceeded to server startup.
- **Fix:** Reject empty credential files and empty passwords when authentication is configured.
- **If we skip it:** A failed credential deployment can leave administration open.

### 4. Failed channel changes still affect the running server — Fixed

**Resolution:** Failed writes restore the previous channel state under the lock. Regression tests cover edits and both deletion routes.

[`http.go:222–278`](http.go#L222-L278)

- **What this is:** Channel edits, individual deletion and bulk deletion update saved state.
- **Problem:** All three change memory before saving. Forced write failures returned HTTP 500 while leaving memory changed.
- **Fix:** Build the updated channel list in a separate slice. Save it before replacing the active list.
- **If we skip it:** Failed changes affect playback immediately. A later successful save can make them permanent.

### 5. Missing channels can occupy tuners indefinitely — Fixed

**Resolution:** Missing services stay in the admin list but leave published lineups, XMLTV and guide sweeps. A 15-second watchdog stops stalled streams. A synthetic missing service returned HTTP 503 after 15 seconds.

[`http.go:72–104`](http.go#L72-L104) · [`http.go:426–465`](http.go#L426-L465)

- **What this is:** Plex receives enabled channels, including those marked Missing.
- **Problem:** A tuner can receive a valid frequency without finding the requested channel. A synthetic test processed 310,764 bytes over 17 seconds and delivered zero bytes.
- **Fix:** Add deadlines for first usable output and prolonged signal loss. Exclude missing channels from published lineups.
- **If we skip it:** A stalled recording can occupy a tuner until the client disconnects.

### 6. Playback can invalidate an entire scan — Fixed

**Resolution:** Interrupted tuning retries while the scan remains active. A fake viewer preempted the initial tune and the scan retried successfully.

[`scan.go:277–279`](scan.go#L277-L279) · [`scan.go:313–338`](scan.go#L313-L338) · [`pool.go:135–143`](pool.go#L135-L143)

- **What this is:** Viewers can take a tuner away from a background scan.
- **Problem:** Interruption during initial tuning returns `context canceled` as a scan error. A test reproduced this while the parent scan remained active.
- **Fix:** Retry interrupted tuning when the scan context remains active. Preserve genuine device errors.
- **If we skip it:** Starting playback at the wrong moment discards otherwise successful scan results.

### 7. Permanent tuner read failures cause endless scanning — Fixed

**Resolution:** Device read failures now end the scan step immediately with the original error. A regression test verifies EOF propagation.

[`scan.go:321–338`](scan.go#L321-L338) · [`pool.go:292–297`](pool.go#L292-L297) · [`pool.go:329–331`](pool.go#L329-L331)

- **What this is:** Interrupted scan steps retry after one second.
- **Problem:** The scanner treats device read failures like viewer interruptions. A fake tuner that immediately reached the end of its stream produced three attempts in 2.2 seconds.
- **Fix:** Preserve the session termination reason. Retry viewer interruptions and return persistent device errors after a limited number of retries.
- **If we skip it:** Scanning can run forever and repeatedly reopen a failing device.

### 8. Guide history grows indefinitely with background sweeps disabled — Fixed

**Resolution:** The five-minute maintenance loop now prunes expired events regardless of sweep settings. Verified by code inspection.

[`main.go:315`](main.go#L315) · [`main.go:333–347`](main.go#L333-L347) · [`epg.go:96–110`](epg.go#L96-L110) · [`epg.go:172`](epg.go#L172)

- **What this is:** The programme guide collects events during normal viewing, even with `epg-interval=0`.
- **Problem:** Expired events are removed at startup and after background sweeps. With sweeps disabled, old events accumulate until restart.
- **Fix:** Move periodic pruning into the existing five-minute guide maintenance loop.
- **If we skip it:** Memory use, guide files and XMLTV responses grow continuously.

### 9. Removed channels can continue emitting stale stream data — Fixed

**Resolution:** The filter clears stale packet identifiers after a complete current table omits the service. A two-section regression test covers partial and complete updates.

[`ts.go:395–427`](ts.go#L395-L427)

- **What this is:** The stream filter reads broadcast tables to select packets belonging to one channel.
- **Problem:** When an updated programme table removes the selected channel, the filter retains its previous packet identifiers. A synthetic broadcast change reproduced this.
- **Fix:** Track complete current table versions. Clear the selected channel's filter when a complete replacement omits it.
- **If we skip it:** Recordings can contain stale or unrelated packets after broadcast changes.

### 10. Release reruns delete unrelated attachments — Fixed

**Resolution:** The workflow parses JSON and selects matching filenames only. A local fixture selected SHA256SUMS and preserved manual.pdf. No release was published.

[`.gitea/workflows/release.yml:53–65`](.gitea/workflows/release.yml#L53-L65)

- **What this is:** The release job replaces previously uploaded binaries.
- **Problem:** Its text parser selects every attachment ID. A sample release selected both `SHA256SUMS` and an unrelated `manual.pdf`.
- **Fix:** Parse the response with Python's JSON library. Replace only files whose names match the current build outputs.
- **If we skip it:** Rerunning a release can permanently remove manually uploaded files.

## Should fix

### 11. Failed transcoding returns an empty success — Fixed

**Resolution:** Failed transcoding returns HTTP 503 and records FFmpeg's own error. Tested with a substitute process, not real encoding.

[`http.go:417–447`](http.go#L417-L447) · [`http.go:526–535`](http.go#L526-L535)

- **What this is:** FFmpeg converts unsupported broadcasts for browser playback.
- **Problem:** A substitute process that exited immediately produced HTTP `200 OK`, zero output bytes and a broken pipe.
- **Fix:** Return HTTP 503 when transcoding fails before sending output. Preserve the encoder error.
- **If we skip it:** Clients receive misleading success responses and poor playback diagnostics.

### 12. Guide saves can overlap and lose updates — Fixed

**Resolution:** Guide saves are serialized, and a failed save is retried. A regression test covers the retry.

[`main.go:72–84`](main.go#L72-L84) · [`main.go:103–111`](main.go#L103-L111) · [`main.go:344`](main.go#L344) · [`main.go:368`](main.go#L368) · [`epg.go:112–124`](epg.go#L112-L124) · [`epg.go:173`](epg.go#L173)

- **What this is:** Periodic maintenance, completed sweeps and shutdown all save the guide.
- **Problem:** They share `epg.json.tmp`. The guide also clears its pending-save flag before writing succeeds. A forced failure confirmed the next save skips the retry unless another event changes the guide.
- **Fix:** Serialize guide saves. Restore the pending-save flag after failure.
- **If we skip it:** Recent guide updates can disappear after write errors or overlapping saves.

### 13. Rescanning removes custom channel names

[`http.go:229–234`](http.go#L229-L234) · [`scan.go:449–455`](scan.go#L449-L455)

- **What this is:** Administrators can rename channels through the API.
- **Problem:** Rescanning preserves numbers, enabled state and logos. A merge test confirmed it overwrites custom names with broadcast names.
- **Fix:** Store custom names separately and prefer them in `channelDisplayName`.
- **If we skip it:** Administrators must repeat their customizations after every scan.

### 14. Slow clients can block channel administration — Fixed

**Resolution:** Channel responses are written after releasing the state lock. A regression test covers each route. Short error messages are still written under the lock; they fit in the server's buffer.

[`http.go:72–86`](http.go#L72-L86) · [`http.go:196–209`](http.go#L196-L209)

- **What this is:** Several HTTP handlers hold the shared state lock while sending responses.
- **Problem:** A blocked response prevents channel updates from acquiring the write lock. A deliberately stalled response writer reproduced this.
- **Fix:** Build response rows under the lock, release it, then call `writeJSON`.
- **If we skip it:** One slow client can delay unrelated administration requests.

### 15. FFmpeg error output has no memory limit — Fixed

**Resolution:** Only the last 4 KiB of FFmpeg diagnostics is kept.

[`http.go:477–478`](http.go#L477-L478) · [`http.go:531`](http.go#L531)

- **What this is:** The server captures FFmpeg diagnostics for the final stream report.
- **Problem:** A long-running stream with repeated decoding errors keeps every error in memory.
- **Fix:** Retain only the last few kilobytes of diagnostics.
- **If we skip it:** Poor reception can gradually exhaust memory on a Raspberry Pi.

### 16. Browser retry test fails, and CI misses it — Fixed

**Resolution:** Added the missing mock constant. GitHub Actions runs the JavaScript and Python suites. Finding 17 added the automatic transcoding retry test.

[`tests/viewer.test.cjs:38–40`](tests/viewer.test.cjs#L38-L40) · [`tests/viewer.test.cjs:83–99`](tests/viewer.test.cjs#L83-L99) · [`Makefile:18–19`](Makefile#L18-L19)

- **What this is:** Browser tests verify playback recovery.
- **Problem:** The mock lacks `ErrorDetails.MEDIA_MSE_ERROR`. One of nine JavaScript tests fails. Continuous integration runs only Go tests.
- **Fix:** Add the missing mock constant and test automatic transcoding retry. Run the JavaScript and Python suites in CI.
- **If we skip it:** Browser and installer regressions can reach releases unnoticed.

The corrected mock passed all six viewer tests in an isolated run.

### 17. Refreshing channels breaks the active Play/Stop button — Fixed

**Resolution:** Playback follows the channel to its new button after a table refresh. The browser test also covers automatic transcoding retry.

[`http.go:833–844`](http.go#L833-L844) · [`web/viewer.js:55–62`](web/viewer.js#L55-L62) · [`web/viewer.js:127–132`](web/viewer.js#L127-L132)

- **What this is:** Logo updates and completed scans rebuild the channel table.
- **Problem:** Playback tracks the original button object. A browser mock confirmed that clicking the replacement button restarts playback.
- **Fix:** Track playback by channel ID. Restore the active button state after table refresh.
- **If we skip it:** Users can accidentally restart a working stream.

## Nice to have

### 18. Skip copying an unchanged guide — Fixed

**Resolution:** An unchanged guide is no longer copied.

[`epg.go:113–124`](epg.go#L113-L124)

- **What this is:** Every scheduled save copies the guide before checking for changes.
- **Problem:** An unchanged synthetic guide containing 12,000 events required 459 allocations per snapshot.
- **Fix:** Check `dirty` immediately after acquiring the lock. Return early when unchanged.
- **If we skip it:** Idle servers perform unnecessary memory allocation every five minutes.

### 19. Remove duplicate logo hashing — Fixed

**Resolution:** Removed the redundant hash.

[`logos.go:86`](logos.go#L86) · [`logos.go:99`](logos.go#L99) · [`logos.go:122`](logos.go#L122)

- **What this is:** Uploaded images receive filenames derived from their contents.
- **Problem:** Uploads calculate the same hash twice. `storeLogo` immediately replaces the first result.
- **Fix:** Delete line 86.
- **If we skip it:** Every upload performs redundant work.

## Original audit verification

| Check | Result |
|---|---|
| Go tests with race detection | Pass |
| Go statement coverage | 60.3% |
| Go vet | Pass |
| JavaScript tests | 8 passed, 1 failed |
| Python installer tests | 2 passed |
| Direct Linux amd64 build | Pass |
| Direct Linux ARMv6 cross-build | Pass |
| Viewer patch execution | Failed |
| Temporary Go diagnostic tests | 12 passed, reproducing findings |

The direct builds used existing browser assets. They did not exercise the failing asset generation step. The temporary diagnostics ran outside the checkout and asserted the observed failure conditions.

**Follow-up verification:** Go race tests, Go vet, viewer asset regeneration and both Dolby tests passed. The full browser suite still has the separate mock issue in finding 16.

**Lean:** Production Go code already uses only the standard library.

**Not checked:** Physical DVB hardware, real reception, Plex integration, live logo providers, real FFmpeg encoding, systemd deployment and release publishing.

---

## Follow-up review (2026-12-28, HEAD `e54e270`)

`go vet ./...` and `go test -race -count=1 ./...` pass (`ok dvbbridge 5.527s`). Item 13 (custom channel names overwritten on rescan) remains open as deferred. New findings to keep in mind:

### Bugs & correctness

#### 20. Logo uploads skip `fsync` before rename — Open

[`logos.go:128–144`](logos.go#L128-L144)

- **Problem:** `writeFileAtomic` (`main.go:72–92`) calls `f.Sync()` before `os.Rename`, whereas `storeLogo` writes, closes, and renames without `tmp.Sync()`. On a power cut, `state.json` can reference a zero-byte logo file.
- **Fix:** Call `tmp.Sync()` before `tmp.Close()`.

#### 21. Logo upload `Content-Type` check uses exact string equality — Open

[`logos.go:64–67`](logos.go#L64-L67)

- **Problem:** Unlike `requireJSON` (`http.go:35–42`), `updateLogo` compares `r.Header.Get("Content-Type")` directly without `mime.ParseMediaType`. Valid headers with parameters (e.g. `image/png; charset=binary`) are rejected with `415`.
- **Fix:** Parse with `mime.ParseMediaType` before checking against `image/png`, `image/jpeg`, `image/gif`.

#### 22. EPG `seen` CRC map is never pruned — Open

[`epg.go:18`](epg.go#L18) · [`epg.go:96–110`](epg.go#L96-L110)

- **Problem:** `e.seen` tracks every `(table, number, sid, tsid, onid)` CRC seen during the process lifetime and is never cleared or bounded in `Prune`. Over long uptimes with channel/mux changes it grows monotonically.
- **Fix:** Clear or cap `e.seen` periodically (or drop entries whose `sid`/`tsid`/`onid` are no longer in `e.events`).

#### 23. `ssdp.go` reads `a.state.DeviceID` without `a.mu.RLock()` — Open (minor)

[`ssdp.go:19–23`](ssdp.go#L19-L23)

- **Problem:** Safe today because `DeviceID` is initialized before `runSSDP` starts, but locking matches `http.go:64` and `http.go:591`.
- **Fix:** Read `a.state.DeviceID` under `a.mu.RLock()`.

### Security & hardening

#### 24. Admin UI lacks basic security headers — Open

[`http.go:291–294`](http.go#L291-L294)

- **Problem:** `logos.go:25–26` sets `X-Content-Type-Options: nosniff` and a strict `Content-Security-Policy`, whereas the HTML page and API responses do not set `X-Content-Type-Options: nosniff` or `X-Frame-Options: DENY`.
- **Fix:** Set those headers in `withAuth` or a small wrapper middleware.

#### 25. Unauthenticated scan control on `/lineup.post` — Accepted tradeoff

[`http.go:118–127`](http.go#L118-L127)

- **Note:** Intentionally open for Plex compatibility (as documented in `README.md`), so anyone on the LAN can start or abort scans even when `-auth` is configured. Keep this in mind if exposing the service beyond a trusted LAN.

### Performance & maintenance

#### 26. Per-read 64 KiB allocation in the TS fan-out loop — Open

[`pool.go:303`](pool.go#L303)

- **Problem:** `buf := make([]byte, len(carry)+tsPacketSize*348)` allocates ~65 KiB on every `src.Read` iteration. On Raspberry Pi 1 (ARMv6), this creates steady GC pressure during live streaming.
- **Fix:** Use a reusable read buffer or a small pool of chunk buffers.

#### 27. Clean up untracked stale audit artifacts — Open

- **Problem:** The repo root contains untracked `REPORT.md`, `FINDINGS-DETAIL.md`, `deep-audit-report.md`, and `findings.json` with inaccurate claims (e.g. referencing `/scripts/install.sh`, which does not exist, and a path-traversal fix in `scripts/patch-viewer.py` that is not present).
- **Fix:** Delete or ignore those untracked files so they do not confuse future reviews.

#### 28. Align `make test` with CI — Open

[`Makefile:18–19`](Makefile#L18-L19) · [`.github/workflows/ci.yml:24–35`](.github/workflows/ci.yml#L24-L35)

- **Problem:** GitHub CI runs `go test -race ./...`, `node --test tests/*.test.cjs`, and `python3 tests/test_install.py`, while `make test` only runs `go test ./...`.
- **Fix:** Update the `test` target in `Makefile` to match CI (or add a `test-all` target).

---

## Follow-up review fixes (2026-12-28, branch fix/audit-followup)

All open findings from the 2026-12-28 follow-up review are resolved except 25, which remains an accepted tradeoff.

### Fixed

**20. Logo uploads skip `fsync` before rename** — Fixed [`logos.go:128–144`]
`storeLogo` now calls `tmp.Sync()` before `tmp.Close()`, matching `writeFileAtomic`, so a power cut can no longer leave `state.json` referencing a zero-byte logo.

**21. Logo upload `Content-Type` check uses exact string equality** — Fixed [`logos.go:64–67`]
`updateLogo` now parses the header with `mime.ParseMediaType` before comparing against `image/png`, `image/jpeg`, `image/gif`, so `image/png; charset=binary` is accepted.

**22. EPG `seen` CRC map is never pruned** — Fixed [`epg.go:96–110`]
`Prune` now drops `e.seen` entries whose `(onid, tsid, sid)` no longer has a live event, bounding the map over long uptimes.

**23. `ssdp.go` reads `a.state.DeviceID` without `a.mu.RLock()`** — Fixed [`ssdp.go:19–23`]
`ssdpTypes` now reads `DeviceID` under `a.mu.RLock()`.

**24. Admin UI lacks basic security headers** — Fixed [`http.go:299–325`]
`withAuth` now sets `X-Content-Type-Options: nosniff` and `X-Frame-Options: DENY` on `/` and `/api/*` responses (authenticated or not).

**26. Per-read 64 KiB allocation in the TS fan-out loop** — Fixed [`pool.go:303`]
The session read loop reuses a single read buffer across iterations and copies each aligned chunk before handing it to subscribers, eliminating the per-read ~65 KiB allocation without a data race.

**27. Clean up untracked stale audit artifacts** — Fixed
Deleted untracked `REPORT.md`, `FINDINGS-DETAIL.md`, `deep-audit-report.md` and `findings.json` (they were already gitignored but present on disk with inaccurate claims).

**28. Align `make test` with CI** — Fixed [`Makefile:18–22`]
The `test` target now runs `go test -race ./...`, `node --test tests/*.test.cjs` and `python3 tests/test_install.py`, matching CI.

### Still open (accepted tradeoff)

**25. Unauthenticated scan control on `/lineup.post`** — Intentionally open for Plex compatibility (documented in `README.md`).

### Verification

`go vet ./...`, `gofmt -l .`, `go test -race -count=1 ./...`, `node --test tests/*.test.cjs` and `python3 tests/test_install.py` all pass (`make test` is green).
