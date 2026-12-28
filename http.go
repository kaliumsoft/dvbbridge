package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/*
var viewerAssets embed.FS

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Print(err)
	}
}

// requireJSON blocks cross-site form posts against the admin API: browsers
// cannot send application/json cross-origin without a CORS preflight.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	a.logoRoutes(mux)
	assets := http.FileServerFS(viewerAssets)
	mux.Handle("GET /web/viewer.js", assets)
	page := strings.Replace(indexHTML, "{{country}}", a.defaultCountry(), 1)
	page = strings.Replace(page, "{{build}}", html.EscapeString(gitCommit+" · built "+buildDate), 1)
	if file, err := viewerAssets.Open("web/mpegts.js"); err == nil {
		file.Close()
		page = strings.Replace(page, "<!-- viewer library -->", `<script src="/web/mpegts.js"></script>`, 1)
		mux.Handle("GET /web/mpegts.js", assets)
		mux.Handle("GET /web/mpegts.LICENSE", assets)
	}

	// HDHomeRun emulation consumed by Plex.
	mux.HandleFunc("GET /discover.json", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		id := a.state.DeviceID
		a.mu.RUnlock()
		writeJSON(w, 200, map[string]any{
			"FriendlyName": "DVB Bridge", "Manufacturer": "Silicondust", "ModelNumber": "HDHR5-4DT",
			"FirmwareName": "hdhomerun5_dvbt", "FirmwareVersion": "20250101", "DeviceID": id,
			"DeviceAuth": "dvbbridge", "BaseURL": a.base, "LineupURL": a.base + "/lineup.json",
			"TunerCount": a.pool.Size(),
		})
	})
	mux.HandleFunc("GET /lineup.json", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		rows := []map[string]any{}
		for _, c := range a.state.Channels {
			if c.Enabled && !c.Missing && c.Mux.Frequency != 0 {
				row := map[string]any{"GuideNumber": c.Number, "GuideName": channelDisplayName(c), "URL": a.base + "/stream/" + url.PathEscape(c.ID)}
				if isHD(c.ServiceType) {
					row["HD"] = 1
				}
				rows = append(rows, row)
			}
		}
		a.mu.RUnlock()
		writeJSON(w, 200, rows)
	})
	// M3U playlist for IPTV players (VLC, Kodi, TiviMate); tvg-id matches the XMLTV channel id.
	mux.HandleFunc("GET /playlist.m3u", func(w http.ResponseWriter, r *http.Request) {
		attr := strings.NewReplacer(`"`, "'", "\n", " ", "\r", " ").Replace
		var b strings.Builder
		fmt.Fprintf(&b, "#EXTM3U url-tvg=\"%s/xmltv.xml\"\n", a.base)
		a.mu.RLock()
		for _, c := range a.state.Channels {
			if !c.Enabled || c.Missing || c.Mux.Frequency == 0 {
				continue
			}
			name := attr(channelDisplayName(c))
			fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"%s\" tvg-chno=\"%s\" tvg-name=\"%s\"", attr(c.ID), attr(c.Number), name)
			if c.Logo != "" {
				fmt.Fprintf(&b, " tvg-logo=\"%s\"", attr(a.base+c.Logo))
			}
			fmt.Fprintf(&b, ",%s\n%s/stream/%s\n", name, a.base, url.PathEscape(c.ID))
		}
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		io.WriteString(w, b.String())
	})
	mux.HandleFunc("GET /lineup_status.json", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		s := a.scan
		a.mu.RUnlock()
		if s.Running {
			writeJSON(w, 200, map[string]any{"ScanInProgress": 1, "Progress": s.Progress, "Found": s.Found})
			return
		}
		writeJSON(w, 200, map[string]any{"ScanInProgress": 0, "ScanPossible": 1, "Source": "Antenna", "SourceList": []string{"Antenna"}})
	})
	mux.HandleFunc("POST /lineup.post", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("scan") {
		case "start":
			a.StartScan()
		case "abort":
			a.AbortScan()
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /device.xml", a.deviceXML)
	mux.HandleFunc("GET /stream/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.channel(func(c Channel) bool { return c.ID == r.PathValue("id") })
		if !ok {
			http.NotFound(w, r)
			return
		}
		a.serveStream(w, r, c)
	})
	mux.HandleFunc("GET /auto/{v}", func(w http.ResponseWriter, r *http.Request) {
		num := strings.TrimPrefix(r.PathValue("v"), "v")
		c, ok := a.channel(func(c Channel) bool { return c.Number == num })
		if !ok {
			http.NotFound(w, r)
			return
		}
		a.serveStream(w, r, c)
	})
	mux.HandleFunc("GET /xmltv.xml", a.xmltv)

	// Admin API and UI.
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		enabled := 0
		for _, c := range a.state.Channels {
			if c.Enabled && !c.Missing && c.Mux.Frequency != 0 {
				enabled++
			}
		}
		st := map[string]any{"devices": a.devices, "tuners": a.pool.Status(), "scan": a.scan,
			"channels": len(a.state.Channels), "enabled": enabled, "guideEvents": a.epg.Count(),
			"baseURL": a.base, "xmltv": a.base + "/xmltv.xml", "lastStream": a.lastStream}
		a.mu.RUnlock()
		writeJSON(w, 200, st)
	})
	mux.HandleFunc("POST /api/tuners/{adapter}/{frontend}/stop", func(w http.ResponseWriter, r *http.Request) {
		if !requireJSON(w, r) {
			return
		}
		adapter, errA := strconv.Atoi(r.PathValue("adapter"))
		frontend, errF := strconv.Atoi(r.PathValue("frontend"))
		if errA != nil || errF != nil || adapter < 0 || frontend < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tuner"})
			return
		}
		if err := a.pool.StopIdle(adapter, frontend); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) {
		if !requireJSON(w, r) {
			return
		}
		if a.pool.Size() == 0 {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "no usable tuner"})
			return
		}
		if !a.StartScan() {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "scan already running"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
	})
	mux.HandleFunc("DELETE /api/scan", func(w http.ResponseWriter, r *http.Request) {
		a.AbortScan()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/channels", func(w http.ResponseWriter, r *http.Request) {
		type channelRow struct {
			Channel
			DisplayName string `json:"displayName"`
			Radio       bool   `json:"radio"`
		}
		a.mu.RLock()
		rows := make([]channelRow, 0, len(a.state.Channels))
		for _, c := range a.state.Channels {
			rows = append(rows, channelRow{Channel: c, DisplayName: channelDisplayName(c), Radio: isRadio(c.ServiceType)})
		}
		a.mu.RUnlock()
		writeJSON(w, 200, rows)
	})
	mux.HandleFunc("PATCH /api/channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireJSON(w, r) {
			return
		}
		var body struct {
			Enabled *bool   `json:"enabled"`
			Name    *string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		unlock := sync.OnceFunc(a.mu.Unlock)
		defer unlock()
		for i := range a.state.Channels {
			c := &a.state.Channels[i]
			if c.ID != r.PathValue("id") {
				continue
			}
			previous := *c
			if body.Enabled != nil {
				c.Enabled = *body.Enabled
			}
			if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
				c.Name = strings.TrimSpace(*body.Name)
			}
			if err := a.saveStateLocked(); err != nil {
				*c = previous
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			saved := *c
			unlock()
			writeJSON(w, 200, saved)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("DELETE /api/channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		for i := range a.state.Channels {
			if a.state.Channels[i].ID != r.PathValue("id") {
				continue
			}
			previous := a.state.Channels
			a.state.Channels = slices.Delete(slices.Clone(previous), i, i+1)
			if err := a.saveStateLocked(); err != nil {
				a.state.Channels = previous
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("DELETE /api/channels", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		unlock := sync.OnceFunc(a.mu.Unlock)
		defer unlock()
		previous := a.state.Channels
		kept := make([]Channel, 0, len(previous))
		removed := 0
		for _, c := range a.state.Channels {
			if c.Missing {
				removed++
				continue
			}
			kept = append(kept, c)
		}
		a.state.Channels = kept
		if err := a.saveStateLocked(); err != nil {
			a.state.Channels = previous
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		unlock()
		writeJSON(w, 200, map[string]int{"removed": removed})
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	return a.withAuth(mux)
}

// withAuth gates the web UI ("/") and admin API ("/api/*") behind HTTP Basic
// Auth when a credential is configured. Plex/HDHomeRun endpoints stay open
// because that protocol cannot send credentials.
func (a *App) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			if a.authUser == "" {
				next.ServeHTTP(w, r)
				return
			}
			u, p, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(a.authUser)) != 1 ||
				subtle.ConstantTimeCompare([]byte(p), []byte(a.authPass)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="DVB Bridge"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) channel(match func(Channel) bool) (Channel, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, c := range a.state.Channels {
		if match(c) {
			return c, true
		}
	}
	return Channel{}, false
}

func channelDisplayName(c Channel) string {
	if !isRadio(c.ServiceType) {
		return c.Name
	}
	name := c.Name
	switch lower := strings.ToLower(name); {
	case strings.HasPrefix(lower, "radio:"):
		name = name[len("radio:"):]
	case strings.HasPrefix(lower, "r:"):
		name = name[len("r:"):]
	}
	return "R: " + strings.TrimSpace(name)
}

type streamResult struct {
	Channel       string    `json:"channel"`
	EndedAt       time.Time `json:"endedAt"`
	Reason        string    `json:"reason"`
	Error         string    `json:"error,omitempty"`
	DurationMS    int64     `json:"durationMs"`
	InputBytes    uint64    `json:"inputBytes"`
	OutputBytes   uint64    `json:"outputBytes"`
	FirstOutputMS *int64    `json:"firstOutputMs"`
	PAT           bool      `json:"pat"`
	PMT           bool      `json:"pmt"`
}

func (a *App) serveStream(w http.ResponseWriter, r *http.Request, c Channel) {
	start := time.Now()
	result := streamResult{Channel: channelDisplayName(c)}
	defer func() {
		if r.Method == http.MethodHead {
			return
		}
		a.mu.Lock()
		result.EndedAt = time.Now()
		result.DurationMS = result.EndedAt.Sub(start).Milliseconds()
		a.lastStream = &result
		a.mu.Unlock()
	}()
	if c.Mux.Frequency == 0 {
		result.Reason = "missing_tuning_data"
		http.Error(w, "channel has no tuning data; rescan", http.StatusNotFound)
		return
	}
	transcode := r.URL.Query().Get("transcode") == "1"
	if transcode && a.ffmpegPath == "" {
		result.Reason = "transcode_unavailable"
		http.Error(w, "transcoding requested but ffmpeg is not installed", http.StatusNotImplemented)
		return
	}
	// GET routes also match HEAD, whose discarded body would hold a tuner indefinitely.
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Cache-Control", "no-cache")
		return
	}
	sub, err := a.pool.Acquire(r.Context(), c.Mux, "stream", 5*time.Second)
	if err != nil {
		result.Reason, result.Error = "tuning_failed", err.Error()
		switch {
		case errors.Is(err, ErrNoTuner):
			w.Header().Set("X-HDHomeRun-Error", "805 All Tuners In Use")
		case errors.Is(err, errNoLock):
			w.Header().Set("X-HDHomeRun-Error", "807 No Video Data")
		}
		log.Printf("stream %s (%s): %v", c.Name, c.Mux, err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer a.pool.Release(sub)
	log.Printf("stream %s started for %s", c.Name, r.RemoteAddr)
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)
	f := newServiceFilter(c.SID)
	var bytesIn, bytesOut uint64
	var firstOutput time.Duration
	var endErr error
	reason := "source_closed"
	defer func() {
		result.Reason = reason
		result.InputBytes, result.OutputBytes = bytesIn, bytesOut
		result.PAT, result.PMT = f.patPkt != nil, len(f.pass) > 0
		if bytesOut > 0 {
			ms := firstOutput.Milliseconds()
			result.FirstOutputMS = &ms
		}
		if endErr != nil {
			result.Error = endErr.Error()
		}
		log.Printf("stream %s stopped for %s: reason=%s duration=%s input_bytes=%d output_bytes=%d first_output=%s pat=%t pmt=%t error=%v",
			c.Name, r.RemoteAddr, reason, time.Since(start).Round(time.Millisecond), bytesIn, bytesOut,
			firstOutput.Round(time.Millisecond), f.patPkt != nil, len(f.pass) > 0, endErr)
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	watchdog := time.AfterFunc(15*time.Second, cancel)
	defer watchdog.Stop()
	dst := io.Writer(w) // passthrough writes straight to the client
	if transcode {
		stdin, stop, err := a.transcodeStream(ctx, w, rc, start, watchdog)
		if err != nil {
			reason, endErr = "transcode_start", err
			log.Printf("stream %s transcode start failed: %v", c.Name, err)
			http.Error(w, "transcoding failed to start", http.StatusServiceUnavailable)
			return
		}
		dst = stdin
		// Runs before the logging defer (LIFO): closes ffmpeg's stdin, waits for
		// the output pump, and records client-delivery stats and any error.
		defer func() {
			bo, fo, err := stop()
			bytesOut, firstOutput = bo, fo
			if bo == 0 && r.Context().Err() == nil {
				message := "transcoding failed"
				if ctx.Err() != nil {
					message = "no service data"
				}
				http.Error(w, message, http.StatusServiceUnavailable)
			}
			// A failed encoder breaks its input pipe; report the encoder's own error.
			if err != nil && (endErr == nil || reason == "transcode_input") {
				reason, endErr = "transcode_output", err
			}
		}()
	}
	out := make([]byte, 0, tsPacketSize*400)
	for {
		select {
		case <-ctx.Done():
			if r.Context().Err() == nil {
				reason = "signal_timeout"
				if !transcode && bytesOut == 0 {
					http.Error(w, "no service data", http.StatusServiceUnavailable)
				}
				return
			}
			reason, endErr = "request_cancelled", r.Context().Err()
			return
		case chunk, ok := <-sub.C:
			if !ok {
				if sub.queueFull {
					reason = "queue_full"
				}
				return
			}
			bytesIn += uint64(len(chunk))
			out = f.Filter(chunk, out[:0])
			if !transcode && f.media {
				watchdog.Reset(15 * time.Second)
			}
			if len(out) == 0 {
				continue
			}
			if transcode {
				if _, err := dst.Write(out); err != nil {
					reason, endErr = "transcode_input", err
					return
				}
				continue
			}
			rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
			n, err := w.Write(out)
			if bytesOut == 0 && n > 0 {
				firstOutput = time.Since(start)
			}
			bytesOut += uint64(n)
			if err != nil {
				reason, endErr = "write_failed", err
				return
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				reason, endErr = "flush_failed", err
				return
			}
		}
	}
}

// tailBuffer keeps the last 4 KiB written, so long streams cannot exhaust memory.
type tailBuffer []byte

func (b *tailBuffer) Write(p []byte) (int, error) {
	*b = append(*b, p...)
	*b = append((*b)[:0], (*b)[max(0, len(*b)-4096):]...)
	return len(p), nil
}

// transcodeStream launches ffmpeg reading the filtered single-program TS on stdin
// and re-encoding its video to H.264 and audio to AAC, still as MPEG-TS, so browser
// MSE (mpegts.js) can decode channels that are MPEG-2/HEVC or AC-3. It returns
// ffmpeg's stdin for the caller to write packets to, and stop() which closes stdin,
// drains the output pump, and reports bytes delivered to the client and any error.
func (a *App) transcodeStream(ctx context.Context, w http.ResponseWriter, rc *http.ResponseController, start time.Time, watchdog *time.Timer) (io.WriteCloser, func() (uint64, time.Duration, error), error) {
	cmd := exec.CommandContext(ctx, a.ffmpegPath,
		"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer",
		"-i", "pipe:0", "-c:v", a.encoder, "-c:a", "aac", "-f", "mpegts", "pipe:1")
	var errBuf tailBuffer
	cmd.Stderr = &errBuf
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	type pumpResult struct {
		bytesOut    uint64
		firstOutput time.Duration
		err         error
	}
	done := make(chan pumpResult, 1)
	go func() {
		var res pumpResult
		buf := make([]byte, tsPacketSize*400)
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
				wn, werr := w.Write(buf[:n])
				if res.bytesOut == 0 && wn > 0 {
					res.firstOutput = time.Since(start)
				}
				res.bytesOut += uint64(wn)
				if wn > 0 {
					watchdog.Reset(15 * time.Second)
				}
				if werr != nil {
					res.err = werr
					break
				}
				if ferr := rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
					res.err = ferr
					break
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					res.err = rerr
				}
				break
			}
		}
		done <- res
	}()
	stop := func() (uint64, time.Duration, error) {
		stdin.Close() // let ffmpeg flush remaining output and exit
		res := <-done
		werr := cmd.Wait()
		if res.err == nil && werr != nil && ctx.Err() == nil { // ignore kills from client disconnect
			res.err = fmt.Errorf("ffmpeg (%s): %v: %s", a.encoder, werr, strings.TrimSpace(string(errBuf)))
		}
		return res.bytesOut, res.firstOutput, res.err
	}
	return stdin, stop, nil
}

func (a *App) deviceXML(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	id := a.state.DeviceID
	a.mu.RUnlock()
	type device struct {
		Type         string `xml:"deviceType"`
		Name         string `xml:"friendlyName"`
		Manufacturer string `xml:"manufacturer"`
		ModelName    string `xml:"modelName"`
		ModelNumber  string `xml:"modelNumber"`
		Serial       string `xml:"serialNumber"`
		UDN          string `xml:"UDN"`
	}
	root := struct {
		XMLName xml.Name `xml:"urn:schemas-upnp-org:device-1-0 root"`
		Major   int      `xml:"specVersion>major"`
		Minor   int      `xml:"specVersion>minor"`
		URLBase string   `xml:"URLBase"`
		Device  device   `xml:"device"`
	}{Major: 1, URLBase: a.base, Device: device{"urn:schemas-upnp-org:device:MediaServer:1", "DVB Bridge",
		"Silicondust", "HDHR5-4DT", "HDHR5-4DT", id, "uuid:" + id}}
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprint(w, xml.Header)
	xml.NewEncoder(w).Encode(root)
}

const xmltvTime = "20060102150405 -0700"

func (a *App) xmltv(w http.ResponseWriter, r *http.Request) {
	type text struct {
		Lang  string `xml:"lang,attr,omitempty"`
		Value string `xml:",chardata"`
	}
	type icon struct {
		Src string `xml:"src,attr"`
	}
	type channel struct {
		Icon  *icon    `xml:"icon,omitempty"`
		ID    string   `xml:"id,attr"`
		Names []string `xml:"display-name"`
		LCN   string   `xml:"lcn,omitempty"`
	}
	type programme struct {
		Start      string `xml:"start,attr"`
		Stop       string `xml:"stop,attr"`
		Channel    string `xml:"channel,attr"`
		Title      text   `xml:"title"`
		Desc       *text  `xml:"desc,omitempty"`
		Categories []text `xml:"category"`
	}
	g := struct {
		XMLName    xml.Name    `xml:"tv"`
		Generator  string      `xml:"generator-info-name,attr"`
		Channels   []channel   `xml:"channel"`
		Programmes []programme `xml:"programme"`
	}{Generator: "dvbbridge"}
	a.mu.RLock()
	chans := append([]Channel(nil), a.state.Channels...)
	a.mu.RUnlock()
	for _, c := range chans {
		if !c.Enabled || c.Missing {
			continue
		}
		row := channel{ID: c.ID, Names: []string{channelDisplayName(c), c.Number}, LCN: c.Number}
		if c.Logo != "" {
			row.Icon = &icon{Src: a.base + c.Logo}
		}
		g.Channels = append(g.Channels, row)
		for _, ev := range a.epg.Events(c.ID) {
			lang := iso639to1(ev.Lang)
			p := programme{Start: ev.Start.Format(xmltvTime), Stop: ev.Stop.Format(xmltvTime), Channel: c.ID, Title: text{lang, ev.Title}}
			if ev.Desc != "" {
				p.Desc = &text{lang, ev.Desc}
			}
			for _, cat := range ev.Categories {
				p.Categories = append(p.Categories, text{"en", cat})
			}
			g.Programmes = append(g.Programmes, p)
		}
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	fmt.Fprint(w, xml.Header)
	enc := xml.NewEncoder(w)
	enc.Indent("", " ")
	enc.Encode(g)
}

func iso639to1(l string) string {
	switch strings.ToLower(l) {
	case "spa", "esl":
		return "es"
	case "cat":
		return "ca"
	case "glg":
		return "gl"
	case "eus", "baq":
		return "eu"
	case "eng":
		return "en"
	}
	return ""
}

const indexHTML = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>DVB Bridge</title>
<style>
*{box-sizing:border-box}
:root{
--bg:#efe4fc;--surface:#fbf8ff;--surface-2:#e9ddf9;--fg:#17122b;--mut:#5a5075;--line:#d3c2ec;
--acc:#2233a6;--acc-fg:#fff;
--ok:#146c37;--ok-bg:#dcf3e4;--warn:#8f4300;--warn-bg:#fdeccf;--err:#b3172b;
--radius:14px;--radius-sm:10px;
--shadow:0 1px 2px rgba(23,18,43,.06),0 1px 3px rgba(23,18,43,.07)
}
@media (prefers-color-scheme:dark){:root{
--bg:#0e0a1d;--surface:#17122b;--surface-2:#2b2348;--fg:#efe4fc;--mut:#b8afd1;--line:#453b66;
--acc:#c9a4f4;--acc-fg:#17122b;
--ok:#4ade80;--ok-bg:#12301f;--warn:#fbbf24;--warn-bg:#352709;--err:#f87171;
--shadow:0 1px 2px rgba(0,0,0,.35),0 2px 10px rgba(0,0,0,.25)
}}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.6 system-ui,-apple-system,Segoe UI,Roboto,sans-serif}
a{color:var(--acc);text-decoration:none}a:hover{text-decoration:underline}
h1,h2,h3{margin:0;font-weight:650}
.mut{color:var(--mut)}
.wrap{max-width:1040px;margin:0 auto;padding:0 20px 72px}
.ico{width:1.05em;height:1.05em;flex:none;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round;vertical-align:-.15em}
.top{position:sticky;top:0;z-index:20;background:color-mix(in srgb,var(--bg) 85%,transparent);backdrop-filter:blur(10px);border-bottom:1px solid var(--line)}
.top .bar{max-width:1040px;margin:0 auto;padding:12px 20px;display:flex;align-items:center;gap:14px;flex-wrap:wrap}
.brand{display:flex;align-items:center;gap:11px;font-size:1.15rem;font-weight:700}
.brand .mark{width:36px;height:36px;display:grid;place-items:center;border-radius:10px;background:var(--acc);color:var(--acc-fg)}
.brand .mark .ico{width:20px;height:20px}
.build-info{font-size:.78rem;font-weight:400;color:var(--mut)}
.top nav{margin-left:auto;display:flex;gap:4px;flex-wrap:wrap}
.top nav a{display:inline-flex;align-items:center;gap:7px;padding:8px 12px;border-radius:9px;color:var(--fg);font-size:.9rem}
.top nav a:hover{background:var(--surface-2);text-decoration:none}
.tagline{margin:22px 0 20px}
.card{background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);box-shadow:var(--shadow);padding:20px 22px;margin:0 0 20px}
.card-head{display:flex;align-items:center;gap:12px;flex-wrap:wrap;margin-bottom:14px}
.card-head h2{font-size:1rem;margin-right:auto}
.note{color:var(--mut);font-size:.84rem;margin:12px 0 0}
.tablewrap{overflow-x:auto;border:1px solid var(--line);border-radius:var(--radius-sm)}
table{width:100%;border-collapse:collapse;font-size:.9rem}
th,td{text-align:left;padding:11px 13px;border-bottom:1px solid var(--line);vertical-align:middle}
th{font-size:.71rem;text-transform:uppercase;letter-spacing:.04em;font-weight:650;color:var(--mut);background:var(--surface-2)}
tr:last-child td{border-bottom:none}
table tr:hover td{background:var(--surface-2)}
#chans td{vertical-align:middle}
button{display:inline-flex;align-items:center;gap:7px;padding:8px 15px;min-height:38px;border-radius:10px;border:1px solid transparent;background:var(--acc);color:var(--acc-fg);font:inherit;font-weight:600;cursor:pointer;transition:filter .15s,background .15s,transform .05s,opacity .15s}
button:hover{filter:brightness(1.06)}
button:active{transform:translateY(1px)}
button:disabled{opacity:.45;cursor:not-allowed;filter:none}
.secondary,.logo-upload{background:var(--surface);color:var(--fg);border:1px solid var(--line);font-weight:550}
.secondary:hover,.logo-upload:hover{background:var(--surface-2);filter:none}
button:focus-visible,a:focus-visible,input:focus-visible,.logo-upload:focus-within{outline:2px solid var(--acc);outline-offset:2px}
input[type=checkbox]{width:18px;height:18px;accent-color:var(--acc);cursor:pointer}
#logo-country{padding:7px 10px;border:1px solid var(--line);border-radius:8px;background:var(--surface);color:var(--fg);font:inherit;width:3.2em;text-align:center}
.pill{display:inline-flex;align-items:center;gap:5px;padding:3px 10px;border-radius:999px;font-size:.76rem;font-weight:600}
.pill .ico{width:13px;height:13px}
.pill.live{color:var(--ok);background:var(--ok-bg)}
.pill.warn{color:var(--warn);background:var(--warn-bg)}
.pill.lock{color:var(--mut);background:var(--surface-2)}
.dot{width:7px;height:7px;border-radius:50%;background:currentColor;animation:pulse 1.8s ease-out infinite}
@keyframes pulse{0%{box-shadow:0 0 0 0 color-mix(in srgb,currentColor 55%,transparent)}70%,100%{box-shadow:0 0 0 6px transparent}}
.channel-logo{width:48px;height:32px;object-fit:contain;vertical-align:middle;margin-right:9px;border-radius:4px;background:var(--surface-2)}
.channel-filters{display:flex;align-items:center;gap:12px;flex-wrap:wrap;margin:16px 0}
.channel-filters input,.channel-filters select{max-width:100%;min-height:44px;padding:8px 12px;border:1px solid var(--line);border-radius:10px;background:var(--surface);color:var(--fg);font:inherit}
.channel-filters select:focus-visible{outline:2px solid var(--acc);outline-offset:2px}
.channel-actions{display:flex;flex-wrap:wrap;align-items:center;gap:8px}
.logo-upload{position:relative;display:inline-flex;align-items:center;gap:7px;overflow:hidden;padding:8px 15px;min-height:38px;border-radius:10px;cursor:pointer;white-space:nowrap}
.logo-upload input{position:absolute;inset:0;width:100%;height:100%;opacity:0;cursor:pointer}
.logo-tools{display:flex;align-items:center;gap:12px;flex-wrap:wrap;margin:16px 0 0}
.logo-tools label{display:inline-flex;align-items:center;gap:8px;color:var(--mut);font-size:.9rem}
#viewer{margin:16px 0;padding:16px 18px;border:1px solid var(--line);border-radius:var(--radius-sm);background:var(--surface-2)}
#viewer h3{font-size:1rem;margin-bottom:10px}
#viewer video{width:100%;max-height:55vh;background:#000;border-radius:8px}
#viewer audio{width:100%}
#viewer [role=status]{font-weight:600;margin:12px 0 2px}
.viewer-controls{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin-top:12px}
@media (prefers-reduced-motion:reduce){*{transition:none!important;animation:none!important}}
@media (max-width:560px){.wrap{padding:0 14px 56px}.card{padding:16px}}
</style>
<svg width="0" height="0" style="position:absolute" aria-hidden="true" focusable="false"><defs>
<symbol id="i-signal" viewBox="0 0 24 24"><path d="M4.9 16.1a8 8 0 0 1 0-8.2"/><path d="M19.1 7.9a8 8 0 0 1 0 8.2"/><path d="M2 19a12 12 0 0 1 0-14"/><path d="M22 5a12 12 0 0 1 0 14"/><circle cx="12" cy="12" r="1.6"/></symbol>
<symbol id="i-guide" viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="18" rx="2"/><path d="M3 9h18"/><path d="M8 2v4"/><path d="M16 2v4"/></symbol>
<symbol id="i-lineup" viewBox="0 0 24 24"><path d="M8 6h13"/><path d="M8 12h13"/><path d="M8 18h13"/><path d="M3 6h.01"/><path d="M3 12h.01"/><path d="M3 18h.01"/></symbol>
<symbol id="i-scan" viewBox="0 0 24 24"><path d="M3 7V5a2 2 0 0 1 2-2h2"/><path d="M17 3h2a2 2 0 0 1 2 2v2"/><path d="M21 17v2a2 2 0 0 1-2 2h-2"/><path d="M7 21H5a2 2 0 0 1-2-2v-2"/><path d="M7 12h10"/><path d="M12 7v10"/></symbol>
<symbol id="i-logo" viewBox="0 0 24 24"><rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.1-3.1a2 2 0 0 0-2.8 0L6 21"/></symbol>
<symbol id="i-play" viewBox="0 0 24 24"><polygon points="6 3 20 12 6 21 6 3"/></symbol>
<symbol id="i-stop" viewBox="0 0 24 24"><rect x="5" y="5" width="14" height="14" rx="2"/></symbol>
<symbol id="i-upload" viewBox="0 0 24 24"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="m17 8-5-5-5 5"/><path d="M12 3v12"/></symbol>
<symbol id="i-trash" viewBox="0 0 24 24"><path d="M3 6h18"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/><path d="m19 6-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/></symbol>
<symbol id="i-lock" viewBox="0 0 24 24"><rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></symbol>
<symbol id="i-warn" viewBox="0 0 24 24"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h16.9a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/><path d="M12 9v4"/><path d="M12 17h.01"/></symbol>
</defs></svg>
<header class="top"><div class="bar">
 <div class="brand"><span class="mark"><svg class="ico"><use href="#i-signal"/></svg></span>DVB&nbsp;Bridge</div>
 <span class="build-info">{{build}}</span>
 <nav>
  <a href="/xmltv.xml"><svg class="ico"><use href="#i-guide"/></svg>XMLTV guide</a>
  <a href="/lineup.json"><svg class="ico"><use href="#i-lineup"/></svg>Lineup</a>
  <a href="/playlist.m3u"><svg class="ico"><use href="#i-lineup"/></svg>M3U playlist</a>
 </nav>
</div></header>
<main class="wrap">
<p class="tagline mut">DVB-T/T2 tuner bridged to Plex as an HDHomeRun device.</p>
<section class="card">
 <div class="card-head"><h2>Tuners</h2></div>
 <div class="tablewrap"><table id="tuners"></table></div>
 <p id="tuner-result" class="note" role="status"></p>
 <p class="note">Release tuner stops its current session when no viewers are connected. EPG collection may move to another multiplex; channel scans may retry. Signal readings update every two seconds while tuned. Relative percentages are driver-specific. Error counters are cumulative, not error rates; unavailable readings are unsupported or not ready.</p>
</section>
<section class="card">
 <div class="card-head"><h2>Last stream result</h2></div>
 <p id="stream-result" class="mut">No stream attempts yet.</p>
</section>
<section class="card">
 <div class="card-head"><h2>Channels</h2><button id="scan"><svg class="ico"><use href="#i-scan"/></svg>Scan</button><span id="scanst" class="mut"></span></div>
 <p class="mut" id="summary"></p>
 <section id="viewer" hidden aria-label="Live player">
  <h3></h3><video controls playsinline hidden></video><audio controls hidden></audio>
  <p role="status"></p>
  <p id="viewer-audio" class="mut" aria-live="polite"></p>
  <div class="viewer-controls">
   <button type="button" id="viewer-play" disabled title="Choose a channel first"><svg class="ico"><use href="#i-play"/></svg>Play</button>
   <button type="button" id="viewer-stop" class="secondary" disabled title="Nothing is playing"><svg class="ico"><use href="#i-stop"/></svg>Stop</button>
   <button type="button" id="viewer-copy" class="secondary">Copy stream URL</button>
   <a target="_blank" rel="noopener">Raw stream</a>
  </div>
 </section>
 <div class="logo-tools">
  <label>Logo country <input id="logo-country" value="{{country}}" maxlength="2" size="2" aria-label="Two-letter country code for logo matching"></label>
  <button id="find-logos" type="button" class="secondary"><svg class="ico"><use href="#i-logo"/></svg>Find missing logos</button>
 </div>
 <p class="note">Upload channel logos as PNG, JPEG or GIF (up to 512 KiB). Logos are included in the XMLTV guide.</p>
 <p id="logo-status" role="status"></p><ul id="logo-results"></ul>
 <div class="logo-tools"><button id="del-missing" type="button" class="secondary"><svg class="ico"><use href="#i-trash"/></svg>Remove missing channels</button></div>
 <div class="channel-filters">
  <label for="channel-search">Search <input id="channel-search" type="search" placeholder="Channel name or number"></label>
  <label for="channel-type">Show <select id="channel-type"><option value="all">TV &amp; radio</option><option value="false">TV</option><option value="true">Radio</option></select></label>
 </div>
 <p id="channel-empty" class="mut" role="status" hidden>No matching channels.</p>
 <div class="tablewrap"><table id="chans"></table></div>
</section>
</main>
<script>
const $=s=>document.querySelector(s), esc=s=>String(s).replace(/[&<>"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]));
function signalText(t){
 if(!t||!t.busy)return '—';
 const s=t.signal;
 if(!s)return 'Waiting for readings…';
 const level=v=>v?v.value.toFixed(1)+' '+v.unit:'unavailable';
 const count=v=>v==null?'unavailable':v.toLocaleString();
 return [s.locked==null?'Lock unavailable':s.locked?'Locked':'No lock',
  'Strength '+level(s.strength), 'CNR '+level(s.cnr),
  'Pre-FEC error / total bits '+count(s.preErrorBits)+' / '+count(s.preTotalBits),
  'Post-FEC error / total bits '+count(s.postErrorBits)+' / '+count(s.postTotalBits),
  'Error / total blocks '+count(s.errorBlocks)+' / '+count(s.totalBlocks),
  'Sample '+new Date(s.sampledAt).toLocaleTimeString()].join(' · ');
}
async function status(){
 const s=await (await fetch('/api/status')).json();
 const last=s.lastStream;
 if(last){
  const first=last.firstOutputMs===null?'no output':last.firstOutputMs+' ms to first output';
  $('#stream-result').textContent=[
   last.channel, new Date(last.endedAt).toLocaleTimeString(), last.reason.replaceAll('_',' '),
   (last.durationMs/1000).toFixed(2)+' s', last.inputBytes.toLocaleString()+' bytes in',
   last.outputBytes.toLocaleString()+' bytes out', first, 'PAT '+(last.pat?'found':'missing'),
   'PMT '+(last.pmt?'found':'missing'), last.error
  ].filter(Boolean).join(' · ');
 }
 $('#tuners').innerHTML='<tr><th>Device</th><th>Name</th><th>State</th><th>Used for</th><th>Signal</th><th>Avg input</th><th>Queue / peak</th><th>Queue disconnects</th><th>Action</th></tr>'+(s.devices.length?s.devices.map(d=>{
  const t=s.tuners.find(t=>t.adapter==d.adapter&&t.frontend==d.frontend);
  const st=d.error?'<span class="pill warn"><svg class="ico"><use href="#i-warn"/></svg>'+esc(d.error)+'</span>':t&&t.busy?'<span class="pill live"><span class="dot"></span>'+esc(t.mux.system+' '+(t.mux.frequency/1e6)+' MHz · '+t.viewers+' viewer(s)')+'</span>':'<span class="mut">idle</span>';
  const uses=t&&t.busy?t.uses.map(use=>({stream:'Live playback',epg:'EPG collection',scan:'Channel scan',reconnect:'Waiting for reconnect'})[use]||use).join(' · '):'—';
  const action=t&&t.busy&&t.viewers===0?'<button data-adapter="'+d.adapter+'" data-frontend="'+d.frontend+'">Release tuner</button>':'';
  const input=t&&t.busy?t.inputMbps.toFixed(2)+' Mbps':'—';
  const queue=t&&t.busy?t.queueChunks+' / '+t.peakQueueChunks+' of '+t.queueCapacity:'—';
  const disconnects=t?t.queueDisconnects:'—';
  return '<tr><td>adapter'+d.adapter+'/frontend'+d.frontend+'</td><td>'+esc(d.name||'')+'</td><td>'+st+'</td><td>'+esc(uses)+'</td><td>'+esc(signalText(t))+'</td><td>'+input+'</td><td>'+queue+'</td><td>'+disconnects+'</td><td>'+action+'</td></tr>'}).join(''):'<tr><td colspan=9>No tuner found. Attach the device and restart.</td></tr>');
 $('#scan').disabled=s.scan.running||!s.tuners.length;
 $('#scan').title=s.scan.running?'A scan is already running':s.tuners.length?'':'No usable tuner found';
 $('#scanst').textContent=s.scan.running?'scanning… '+s.scan.progress+'% · '+s.scan.found+' found':(s.scan.error||(s.scan.total?'Last scan: '+s.scan.added+' new · '+s.scan.missing+' missing · '+s.scan.total+' channels':''));
 $('#summary').textContent=s.enabled+' of '+s.channels+' channels sent to Plex · '+s.guideEvents+' guide events';
 return s.scan.running}
function filterChannels(){
 const query=$('#channel-search').value.trim().toLocaleLowerCase(),type=$('#channel-type').value;
 let visible=0;
 for(const row of $('#chans').querySelectorAll('tr[data-search]')){
  row.hidden=!(row.dataset.search.includes(query)&&(type==='all'||row.dataset.radio===type));
  if(!row.hidden)visible++;
 }
 $('#channel-empty').hidden=visible>0;
}
$('#channel-search').addEventListener('input',filterChannels);
$('#channel-type').addEventListener('change',filterChannels);
async function chans(){
 const c=await (await fetch('/api/channels')).json();
 c.sort((a,b)=>Number(a.radio)-Number(b.radio));
 $('#chans').innerHTML='<tr><th>#</th><th>Name</th><th>Multiplex</th><th>Plex</th><th></th></tr>'+c.map(c=>
  '<tr data-search="'+esc((c.number+' '+c.displayName).toLocaleLowerCase())+'" data-radio="'+Boolean(c.radio)+'"><td>'+esc(c.number)+'</td><td>'+(c.logo?'<img class="channel-logo" alt="" src="'+esc(c.logo)+'">':'')+esc(c.displayName)+(c.encrypted?' <span class="pill lock"><svg class="ico"><use href="#i-lock"/></svg>Encrypted</span>':'')+(c.missing?' <span class="pill warn"><svg class="ico"><use href="#i-warn"/></svg>Missing</span>':'')+'</td><td class="mut">'+esc(c.mux.system)+' '+c.mux.frequency/1e6+'</td>'+
  '<td><input type="checkbox" data-id="'+esc(c.id)+'"'+(c.enabled?' checked':'')+'></td><td><div class="channel-actions">'+
  (!c.encrypted&&c.mux.frequency?'<button type="button" data-play="/stream/'+encodeURIComponent(c.id)+'" data-name="'+esc(c.displayName)+'" data-radio="'+Boolean(c.radio)+'">Play</button> ':'')+
  '<label class="logo-upload"><svg class="ico"><use href="#i-upload"/></svg>'+(c.logo?'Replace logo':'Upload logo')+'<input type="file" accept="image/png,image/jpeg,image/gif" data-logo="'+esc(c.id)+'" aria-label="Upload logo for '+esc(c.displayName)+'"></label>'+
  (c.logo?'<button type="button" class="secondary" data-remove-logo="'+esc(c.id)+'"><svg class="ico"><use href="#i-trash"/></svg>Remove logo</button>':'')+
  '<button type="button" class="secondary" data-copy="/stream/'+encodeURIComponent(c.id)+'">Copy stream URL</button>'+
  '<button type="button" class="secondary" data-del="'+esc(c.id)+'"><svg class="ico"><use href="#i-trash"/></svg>Delete</button></div></td></tr>').join('');
 filterChannels();
 $('#chans').dispatchEvent(new Event('refresh'))}
$('#chans').addEventListener('click',e=>{const b=e.target.closest('[data-del]');if(b&&confirm('Delete this channel? A rescan re-adds it if still broadcast.'))fetch('/api/channels/'+encodeURIComponent(b.dataset.del),{method:'DELETE'}).then(r=>r.ok?chans():r.text().then(t=>alert(t)))});
$('#del-missing').addEventListener('click',()=>{if(confirm('Remove all channels flagged Missing? A rescan re-adds any still broadcast.'))fetch('/api/channels',{method:'DELETE'}).then(r=>r.ok?chans():r.text().then(t=>alert(t)))});
$('#chans').addEventListener('change',async e=>{
 const box=e.target,id=box.dataset.id;if(!id)return;
 try{
  const response=await fetch('/api/channels/'+encodeURIComponent(id),{method:'PATCH',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:box.checked})});
  if(!response.ok)throw new Error(await response.text());
  status().catch(()=>{});
 }catch(error){box.checked=!box.checked;alert('Channel not updated: '+error.message)}
});
async function updateLogo(id,file){
 const status=$('#logo-status');status.textContent='Saving logo…';
 try{
  if(file&&file.size>524288)throw new Error('Logo must be at most 512 KiB.');
  const response=await fetch('/api/channels/'+encodeURIComponent(id)+'/logo',{method:file?'PUT':'DELETE',headers:{'Content-Type':file?file.type:'application/json'},body:file||'{}'});
  if(!response.ok)throw new Error(await response.text());
  await chans();status.textContent=file?'Logo saved.':'Logo removed.';
 }catch(error){status.textContent=error.message}
}
$('#chans').addEventListener('change',e=>{if(e.target.dataset.logo&&e.target.files[0])updateLogo(e.target.dataset.logo,e.target.files[0])});
$('#chans').addEventListener('click',e=>{const b=e.target.closest('[data-remove-logo]');if(b&&confirm('Remove this logo? To restore it, upload it again.'))updateLogo(b.dataset.removeLogo)});
$('#find-logos').onclick=async()=>{
 const button=$('#find-logos'),status=$('#logo-status');button.disabled=true;
 status.textContent='Finding logos using iptv-org, then picons… This can take up to two minutes.';
 $('#logo-results').replaceChildren();
 try{
  const response=await fetch('/api/logos/discover',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({country:$('#logo-country').value})});
  if(!response.ok)throw new Error(await response.text());
  const report=await response.json();
  await chans();
  const saved=report.results.filter(r=>r.status==='saved');
  status.textContent=saved.length+' logos saved ('+saved.filter(r=>r.source==='iptv-org').length+' iptv-org, '+saved.filter(r=>r.source==='picons').length+' picons). Existing logos were preserved.';
  for(const result of report.results){
   const li=document.createElement('li');li.textContent=result.name+': '+result.status+(result.source?' ('+result.source+')':'')+(result.detail?' — '+result.detail:'');$('#logo-results').append(li);
  }
  for(const warning of report.warnings){const li=document.createElement('li');li.textContent=warning;$('#logo-results').append(li)}
 }catch(error){status.textContent=error.message}finally{button.disabled=false}
};
$('#tuners').onclick=async event=>{
 const button=event.target.closest('button[data-adapter]');if(!button)return;
 button.disabled=true;$('#tuner-result').textContent='Releasing tuner…';
 try{
  const response=await fetch('/api/tuners/'+button.dataset.adapter+'/'+button.dataset.frontend+'/stop',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'});
  if(!response.ok)throw new Error((await response.json()).error);
  $('#tuner-result').textContent='Tuner session released.';await status();
 }catch(error){$('#tuner-result').textContent=error.message}finally{button.disabled=false}
};
$('#scan').onclick=async()=>{
 const button=$('#scan');button.disabled=true;let running=false;
 try{
  const response=await fetch('/api/status');
  if(!response.ok)throw new Error('Unable to check active viewers.');
  const s=await response.json();
  running=s.scan.running;if(running)return;
  const viewers=s.tuners.reduce((total,t)=>total+t.viewers,0);
  if(viewers>0&&!confirm(viewers+' active viewer(s). Scanning may wait for a free tuner while playback is active. Continue scanning?'))return;
  const started=await fetch('/api/scan',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'});
  if(!started.ok)throw new Error(await started.text());
  running=true;await status();
 }catch(error){$('#scanst').textContent=error.message}finally{button.disabled=running}
};
let was=false;async function poll(){const r=await status().catch(()=>false);if(was&&!r)chans();was=r;setTimeout(poll,r?1000:2000)}
chans();poll();
</script>
<!-- viewer library -->
<script src="/web/viewer.js"></script>
</html>`
