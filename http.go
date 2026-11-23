package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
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
		defer a.mu.RUnlock()
		rows := []map[string]any{}
		for _, c := range a.state.Channels {
			if c.Enabled && c.Mux.Frequency != 0 {
				row := map[string]any{"GuideNumber": c.Number, "GuideName": channelDisplayName(c), "URL": a.base + "/stream/" + url.PathEscape(c.ID)}
				if isHD(c.ServiceType) {
					row["HD"] = 1
				}
				rows = append(rows, row)
			}
		}
		writeJSON(w, 200, rows)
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
			if c.Enabled {
				enabled++
			}
		}
		st := map[string]any{"devices": a.devices, "tuners": a.pool.Status(), "scan": a.scan,
			"channels": len(a.state.Channels), "enabled": enabled, "guideEvents": a.epg.Count(),
			"baseURL": a.base, "xmltv": a.base + "/xmltv.xml", "lastStream": a.lastStream}
		a.mu.RUnlock()
		writeJSON(w, 200, st)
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
		a.mu.RLock()
		defer a.mu.RUnlock()
		type channelRow struct {
			Channel
			DisplayName string `json:"displayName"`
			Radio       bool   `json:"radio"`
		}
		rows := make([]channelRow, 0, len(a.state.Channels))
		for _, c := range a.state.Channels {
			rows = append(rows, channelRow{Channel: c, DisplayName: channelDisplayName(c), Radio: isRadio(c.ServiceType)})
		}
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
		defer a.mu.Unlock()
		for i := range a.state.Channels {
			c := &a.state.Channels[i]
			if c.ID != r.PathValue("id") {
				continue
			}
			if body.Enabled != nil {
				c.Enabled = *body.Enabled
			}
			if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
				c.Name = strings.TrimSpace(*body.Name)
			}
			if err := a.saveStateLocked(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, 200, c)
			return
		}
		http.NotFound(w, r)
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
	if a.authUser == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/api/") {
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
	sub, err := a.pool.Acquire(r.Context(), c.Mux, false, 5*time.Second)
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
	out := make([]byte, 0, tsPacketSize*400)
	for {
		select {
		case <-r.Context().Done():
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
			if len(out) == 0 {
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
		if !c.Enabled {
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
:root{--bg:#fff;--fg:#1d1d1f;--mut:#6e6e73;--line:#e5e5ea;--acc:#0a66c2}
@media (prefers-color-scheme:dark){:root{--bg:#151517;--fg:#f2f2f7;--mut:#98989d;--line:#2c2c2e;--acc:#4ea1ff}}
body{background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,sans-serif;max-width:900px;margin:2rem auto;padding:0 16px}
h1{margin:0}h2{margin-top:2rem;font-size:1.1rem}.mut{color:var(--mut)}a{color:var(--acc)}
table{width:100%;border-collapse:collapse}td,th{text-align:left;padding:.4rem;border-bottom:1px solid var(--line)}
button{font:inherit;padding:.4rem .9rem;border-radius:6px;border:1px solid var(--line);background:var(--acc);color:#fff;cursor:pointer}
button:disabled{opacity:.5}
.channel-logo{width:48px;height:32px;object-fit:contain;vertical-align:middle;margin-right:8px}
#viewer video{width:100%;max-height:55vh;background:#000}
#viewer audio{width:100%}
</style>
<h1>DVB Bridge</h1><p class="mut">DVB-T/T2 tuner for Plex · <a href="/xmltv.xml">XMLTV guide</a> · <a href="/lineup.json">lineup</a></p>
<h2>Tuners</h2><table id="tuners"></table>
<p class="mut">Signal readings update every two seconds while tuned. Relative percentages are driver-specific. Error counters are cumulative, not error rates; unavailable readings are unsupported or not ready.</p>
<h2>Last stream result</h2><p id="stream-result" class="mut">No stream attempts yet.</p>
<h2>Channels <button id="scan">Scan</button> <span id="scanst" class="mut"></span></h2>
<p class="mut" id="summary"></p>
<section id="viewer" hidden aria-label="Live player">
 <h3></h3><video controls playsinline hidden></video><audio controls hidden></audio>
 <p role="status"></p>
 <p id="viewer-audio" class="mut" aria-live="polite"></p>
 <button type="button" id="viewer-play" disabled>Play</button>
 <button type="button" id="viewer-stop" disabled>Stop</button>
 <button type="button" id="viewer-copy">Copy stream URL</button>
 <a target="_blank" rel="noopener">Raw stream</a>
</section>
<p class="mut">Upload channel logos as PNG, JPEG or GIF (up to 512 KiB). Logos are included in the XMLTV guide.</p>
<p><label>Logo country <input id="logo-country" value="{{country}}" maxlength="2" size="2" aria-label="Two-letter country code for logo matching"></label> <button id="find-logos" type="button">Find missing logos</button></p>
<p id="logo-status" role="status"></p><ul id="logo-results"></ul>
<table id="chans"></table>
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
 $('#tuners').innerHTML='<tr><th>Device</th><th>Name</th><th>State</th><th>Signal</th><th>Avg input</th><th>Queue / peak</th><th>Queue disconnects</th></tr>'+(s.devices.length?s.devices.map(d=>{
  const t=s.tuners.find(t=>t.adapter==d.adapter&&t.frontend==d.frontend);
  const st=d.error?'⚠ '+d.error:t&&t.busy?t.mux.system+' '+(t.mux.frequency/1e6)+' MHz · '+t.viewers+' viewer(s)':'idle';
  const input=t&&t.busy?t.inputMbps.toFixed(2)+' Mbps':'—';
  const queue=t&&t.busy?t.queueChunks+' / '+t.peakQueueChunks+' of '+t.queueCapacity:'—';
  const disconnects=t?t.queueDisconnects:'—';
  return '<tr><td>adapter'+d.adapter+'/frontend'+d.frontend+'</td><td>'+esc(d.name||'')+'</td><td>'+esc(st)+'</td><td>'+esc(signalText(t))+'</td><td>'+input+'</td><td>'+queue+'</td><td>'+disconnects+'</td></tr>'}).join(''):'<tr><td colspan=7>No tuner found. Attach the device and restart.</td></tr>');
 $('#scan').disabled=s.scan.running||!s.tuners.length;
 $('#scanst').textContent=s.scan.running?'scanning… '+s.scan.progress+'% · '+s.scan.found+' found':(s.scan.error||'');
 $('#summary').textContent=s.enabled+' of '+s.channels+' channels sent to Plex · '+s.guideEvents+' guide events';
 return s.scan.running}
async function chans(){
 const c=await (await fetch('/api/channels')).json();
 c.sort((a,b)=>Number(a.radio)-Number(b.radio));
 $('#chans').innerHTML='<tr><th>#</th><th>Name</th><th>Multiplex</th><th>Plex</th><th></th></tr>'+c.map(c=>
  '<tr><td>'+esc(c.number)+'</td><td>'+(c.logo?'<img class="channel-logo" alt="" src="'+esc(c.logo)+'">':'')+esc(c.displayName)+(c.encrypted?' 🔒':'')+'</td><td class="mut">'+esc(c.mux.system)+' '+c.mux.frequency/1e6+'</td>'+
  '<td><input type="checkbox" data-id="'+esc(c.id)+'"'+(c.enabled?' checked':'')+'></td><td>'+
  (!c.encrypted&&c.mux.frequency?'<button type="button" data-play="/stream/'+encodeURIComponent(c.id)+'" data-name="'+esc(c.displayName)+'" data-radio="'+Boolean(c.radio)+'">Play</button> ':'')+
  '<label>Logo <input type="file" accept="image/png,image/jpeg,image/gif" data-logo="'+esc(c.id)+'" aria-label="Upload logo for '+esc(c.displayName)+'"></label> '+
  (c.logo?'<button type="button" data-remove-logo="'+esc(c.id)+'">Remove logo</button> ':'')+
  '<button type="button" data-copy="/stream/'+encodeURIComponent(c.id)+'">Copy stream URL</button></td></tr>').join('')}
$('#chans').addEventListener('change',e=>{const id=e.target.dataset.id;if(id)fetch('/api/channels/'+encodeURIComponent(id),{method:'PATCH',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:e.target.checked})}).then(status)});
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
$('#chans').addEventListener('click',e=>{if(e.target.dataset.removeLogo)updateLogo(e.target.dataset.removeLogo)});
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
$('#scan').onclick=async()=>{await fetch('/api/scan',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'});poll()};
let was=false;async function poll(){const r=await status().catch(()=>false);if(was&&!r)chans();was=r;setTimeout(poll,r?1000:2000)}
chans();poll();
</script>
<!-- viewer library -->
<script src="/web/viewer.js"></script>
</html>`
