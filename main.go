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
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

var diagnosticLevel = new(slog.LevelVar)
var diagnostics = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: diagnosticLevel}))

var gitCommit = "unknown"
var buildDate = "unknown"

type State struct {
	DeviceID string    `json:"deviceId"`
	Channels []Channel `json:"channels"`
}

type App struct {
	logoDiscovery   sync.Mutex
	epgSave         sync.Mutex // serializes guide saves, which share a temporary file
	mu              sync.RWMutex
	state           State
	base            string
	dataDir         string
	country         string
	devices         []Device
	pool            *Pool
	epg             *EPG
	scan            ScanStatus
	scanCancel      context.CancelFunc
	lastStream      *streamResult
	uhfFrom         int
	uhfTo           int
	configuredMuxes []Mux
	authUser        string
	authPass        string
	ffmpegPath      string // "" when ffmpeg is not installed; disables transcode
	encoder         string // ffmpeg video encoder for ?transcode=1
}

// defaultEncoder picks the Raspberry Pi hardware H.264 encoder on ARM and
// software x264 elsewhere; override with -transcode-encoder.
func defaultEncoder() string {
	if runtime.GOARCH == "arm" || runtime.GOARCH == "arm64" {
		return "h264_v4l2m2m"
	}
	return "libx264"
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
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync() // a power cut must not leave an empty file after the rename
	}
	if err := errors.Join(err, f.Close()); err != nil {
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
	a.epgSave.Lock()
	defer a.epgSave.Unlock()
	snap, dirty := a.epg.Snapshot()
	if !dirty {
		return
	}
	if err := writeFileAtomic(filepath.Join(a.dataDir, "epg.json"), snap); err != nil {
		a.epg.MarkDirty()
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
		if c.Enabled && !c.Missing && c.Mux.Frequency != 0 && !seen[c.Mux.Key()] {
			seen[c.Mux.Key()] = true
			out = append(out, c.Mux)
		}
	}
	return out
}

// lanURL guesses the base URL from the first private IPv4 address.
func lanURL(scheme, port string) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			return scheme + "://" + net.JoinHostPort(n.IP.String(), port)
		}
	}
	return scheme + "://" + net.JoinHostPort("127.0.0.1", port)
}

func parseRange(s string) (from, to int, err error) {
	if _, err = fmt.Sscanf(s, "%d-%d", &from, &to); err != nil || from < 21 || to > 69 || from > to {
		return 0, 0, fmt.Errorf("invalid UHF range %q (want e.g. 21-48)", s)
	}
	return from, to, nil
}

// normalizeCountry provides one default for startup and per-request overrides.
func normalizeCountry(value string) (string, error) {
	country := strings.ToUpper(strings.TrimSpace(value))
	if country == "" {
		country = "ES"
	}
	if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
		return "", fmt.Errorf("country must be a two-letter code")
	}
	return country, nil
}

func (a *App) defaultCountry() string {
	if a.country == "" {
		return "ES"
	}
	return a.country
}

// startDaemon keeps the working directory and redirects output before detaching.
func startDaemon(executable string, args []string, dataDir string) (*exec.Cmd, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	output, err := os.OpenFile(filepath.Join(dataDir, "dvbbridge.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer output.Close()
	cmd := exec.Command(executable, args...)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	daemon := flag.Bool("daemon", false, "run in the background; append logs to DATA/dvbbridge.log")
	flag.String("root-dir", ".", "base directory for relative data, mux, auth and TLS paths")
	flag.String("config", "dvbbridge.cfg", "configuration file (loaded automatically if present; empty disables)")
	country := flag.String("country", "ES", "two-letter country code for channel logo matching")
	listen := flag.String("listen", ":5004", "HTTP listen address")
	base := flag.String("base-url", "", "URL Plex uses to reach this host (default: first LAN address)")
	data := flag.String("data", "./data", "directory for state.json and epg.json")
	uhf := flag.String("uhf", "21-48", "UHF channel range to scan (Spain: 21-48)")
	muxFile := flag.String("muxes", "", "JSON file of DVB-T and DVB-T2 multiplexes to scan")
	exportMuxes := flag.Bool("export-muxes", false, "write multiplexes from the saved channel scan to stdout and exit")
	epgEvery := flag.Duration("epg-interval", 4*time.Hour, "how often idle tuners sweep every multiplex for guide data (0 disables)")
	ssdp := flag.Bool("ssdp", true, "announce on the LAN with SSDP")
	verbose := flag.Bool("verbose", true, "log scan attempts and tuner lock outcomes")
	scanOnStart := flag.Bool("scan-on-start", false, "scan for channels on startup")
	debug := flag.Bool("debug", false, "include verbose logs and driver diagnostics")
	auth := flag.String("auth", "", "protect the web UI and /api with HTTP Basic Auth, as user:password (or set DVBBRIDGE_AUTH, or -auth-file)")
	authFile := flag.String("auth-file", "", "file holding the HTTP Basic Auth user:password (keeps it out of the process list)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate file (serves HTTPS; requires -tls-key)")
	tlsKey := flag.String("tls-key", "", "TLS private key file (requires -tls-cert)")
	encoder := flag.String("transcode-encoder", defaultEncoder(), "ffmpeg video encoder for ?transcode=1 (e.g. libx264, h264_v4l2m2m)")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}
	if err := loadStartupConfig(flag.CommandLine); err != nil {
		log.Fatal(err)
	}
	if err := resolveStartupPaths(flag.CommandLine); err != nil {
		log.Fatal(err)
	}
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

	if (*tlsCert == "") != (*tlsKey == "") {
		log.Fatal("-tls-cert and -tls-key must be set together")
	}
	_, port, err := net.SplitHostPort(*listen)
	if err != nil {
		log.Fatalf("invalid -listen: %v", err)
	}
	scheme := "http"
	if *tlsCert != "" {
		scheme = "https"
	}
	if *base == "" {
		*base = lanURL(scheme, port)
	}
	if u, err := url.Parse(*base); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		log.Fatal("invalid -base-url")
	}
	countryCode, err := normalizeCountry(*country)
	if err != nil {
		log.Fatalf("-country: %v", err)
	}
	a := &App{country: countryCode, base: strings.TrimRight(*base, "/"), dataDir: *data, epg: NewEPG(), encoder: *encoder}
	if path, err := exec.LookPath("ffmpeg"); err == nil {
		a.ffmpegPath = path
	} else {
		log.Printf("ffmpeg not found; ?transcode=1 will return 501")
	}
	authPair := *auth
	switch {
	case authPair != "": // auth from CLI or config wins
	case os.Getenv("DVBBRIDGE_AUTH") != "":
		authPair = os.Getenv("DVBBRIDGE_AUTH")
	case *authFile != "":
		b, err := os.ReadFile(*authFile)
		if err != nil {
			log.Fatalf("-auth-file: %v", err)
		}
		authPair = strings.TrimSpace(string(b))
		if authPair == "" {
			log.Fatal("-auth-file: empty credential")
		}
	}
	if authPair != "" {
		u, p, ok := strings.Cut(authPair, ":")
		if !ok || u == "" || p == "" {
			log.Fatal("invalid auth credential, want user:password")
		}
		a.authUser, a.authPass = u, p
	}
	if *muxFile != "" {
		a.configuredMuxes, err = loadMuxes(*muxFile)
	} else {
		a.uhfFrom, a.uhfTo, err = parseRange(*uhf)
	}
	if err != nil {
		log.Fatal(err)
	}
	if *daemon {
		executable, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		var args []string
		flag.Visit(func(f *flag.Flag) {
			if f.Name != "daemon" {
				args = append(args, "-"+f.Name+"="+f.Value.String())
			}
		})
		cmd, err := startDaemon(executable, append(args, "-daemon=false"), *data)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("daemon started with PID %d; logs: %s", cmd.Process.Pid, filepath.Join(*data, "dvbbridge.log"))
		cmd.Process.Release()
		return
	}
	if err := readJSON(filepath.Join(*data, "state.json"), &a.state); err != nil {
		log.Fatalf("state.json: %v", err)
	}
	stateChanged := assignNumbers(a.state.Channels)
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
			case now := <-t.C:
				a.epg.Prune(now)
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
	serve := srv.ListenAndServe
	if *tlsCert != "" {
		serve = func() error { return srv.ListenAndServeTLS(*tlsCert, *tlsKey) }
	}
	if err := serve(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	a.saveEPG()
}
