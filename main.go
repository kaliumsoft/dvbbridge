// dvbbridge turns a local DVB-T/T2 tuner into an HDHomeRun-compatible
// network tuner for Plex: channel scan, live streaming and an XMLTV guide
// collected from the broadcast, in one static binary.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

var diagnosticLevel = new(slog.LevelVar)
var diagnostics = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: diagnosticLevel}))

type State struct {
	DeviceID string    `json:"deviceId"`
	Channels []Channel `json:"channels"`
}

type App struct {
	mu              sync.RWMutex
	state           State
	base            string
	dataDir         string
	devices         []Device
	pool            *Pool
	epg             *EPG
	scan            ScanStatus
	scanCancel      context.CancelFunc
	lastStream      *streamResult
	uhfFrom         int
	uhfTo           int
	configuredMuxes []Mux
}

func writeFileAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// saveStateLocked must be called with a.mu held.
func (a *App) saveStateLocked() error {
	return writeFileAtomic(filepath.Join(a.dataDir, "state.json"), a.state)
}

func (a *App) saveEPG() {
	snap, dirty := a.epg.Snapshot()
	if !dirty {
		return
	}
	if err := writeFileAtomic(filepath.Join(a.dataDir, "epg.json"), snap); err != nil {
		log.Printf("save guide: %v", err)
	}
}

// muxes lists the distinct multiplexes carrying enabled channels.
func (a *App) muxes() []Mux {
	a.mu.RLock()
	defer a.mu.RUnlock()
	seen := map[string]bool{}
	var out []Mux
	for _, c := range a.state.Channels {
		if c.Enabled && c.Mux.Frequency != 0 && !seen[c.Mux.Key()] {
			seen[c.Mux.Key()] = true
			out = append(out, c.Mux)
		}
	}
	return out
}

// lanURL guesses the base URL from the first private IPv4 address.
func lanURL(port string) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			return "http://" + net.JoinHostPort(n.IP.String(), port)
		}
	}
	return "http://" + net.JoinHostPort("127.0.0.1", port)
}

func parseRange(s string) (from, to int, err error) {
	if _, err = fmt.Sscanf(s, "%d-%d", &from, &to); err != nil || from < 21 || to > 69 || from > to {
		return 0, 0, fmt.Errorf("invalid UHF range %q (want e.g. 21-48)", s)
	}
	return from, to, nil
}

func main() {
	listen := flag.String("listen", ":5004", "HTTP listen address")
	base := flag.String("base-url", "", "URL Plex uses to reach this host (default: first LAN address)")
	data := flag.String("data", "./data", "directory for state.json and epg.json")
	uhf := flag.String("uhf", "21-48", "UHF channel range to scan (Spain: 21-48)")
	muxFile := flag.String("muxes", "", "JSON file of DVB-T and DVB-T2 multiplexes to scan")
	exportMuxes := flag.Bool("export-muxes", false, "write multiplexes from the saved channel scan to stdout and exit")
	epgEvery := flag.Duration("epg-interval", 4*time.Hour, "how often idle tuners sweep every multiplex for guide data (0 disables)")
	ssdp := flag.Bool("ssdp", true, "announce on the LAN with SSDP")
	verbose := flag.Bool("verbose", true, "log scan attempts and tuner lock outcomes")
	scanOnStart := flag.Bool("scan-on-start", true, "scan for channels on startup")
	debug := flag.Bool("debug", false, "include verbose logs and driver diagnostics")
	flag.Parse()
	if *exportMuxes {
		if err := exportSavedMuxes(filepath.Join(*data, "state.json"), os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	switch {
	case *debug:
		diagnosticLevel.Set(slog.LevelDebug)
	case *verbose:
		diagnosticLevel.Set(slog.LevelInfo)
	default:
		diagnosticLevel.Set(slog.LevelWarn)
	}

	_, port, err := net.SplitHostPort(*listen)
	if err != nil {
		log.Fatalf("invalid -listen: %v", err)
	}
	if *base == "" {
		*base = lanURL(port)
	}
	if u, err := url.Parse(*base); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		log.Fatal("invalid -base-url")
	}
	a := &App{base: strings.TrimRight(*base, "/"), dataDir: *data, epg: NewEPG()}
	if *muxFile != "" {
		a.configuredMuxes, err = loadMuxes(*muxFile)
	} else {
		a.uhfFrom, a.uhfTo, err = parseRange(*uhf)
	}
	if err != nil {
		log.Fatal(err)
	}
	if err := readJSON(filepath.Join(*data, "state.json"), &a.state); err != nil {
		log.Fatalf("state.json: %v", err)
	}
	stateChanged := renumberChannels(a.state.Channels)
	if a.state.DeviceID == "" {
		b := make([]byte, 4)
		rand.Read(b)
		a.state.DeviceID = strings.ToUpper(hex.EncodeToString(b))
		stateChanged = true
	}
	if stateChanged {
		if err := a.saveStateLocked(); err != nil {
			log.Fatal(err)
		}
	}
	var guide map[string][]Event
	if err := readJSON(filepath.Join(*data, "epg.json"), &guide); err != nil {
		log.Printf("epg.json ignored: %v", err)
	}
	a.epg.Load(guide)
	a.epg.Prune(time.Now())

	a.devices = detectDevices()
	for _, d := range a.devices {
		if d.Error != "" {
			log.Printf("adapter%d/frontend%d: %s", d.Adapter, d.Frontend, d.Error)
		} else {
			log.Printf("adapter%d/frontend%d: %s", d.Adapter, d.Frontend, d.Name)
		}
	}
	a.pool = NewPool(a.devices, tuneDevice)
	a.pool.onSection = a.epg.AddSection

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *ssdp {
		go a.runSSDP(ctx)
	}
	if *epgEvery > 0 {
		go a.epgLoop(ctx, *epgEvery)
	}
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.saveEPG()
			}
		}
	}()

	srv := &http.Server{Addr: *listen, Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Printf("dvbbridge %d tuner(s), %d channels, listening on %s (Plex URL %s)", a.pool.Size(), len(a.state.Channels), *listen, a.base)
	if *scanOnStart {
		log.Print("starting automatic channel scan")
		a.startScan(ctx)
	}
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	a.saveEPG()
}
