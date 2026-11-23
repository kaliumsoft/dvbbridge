package main

// Channel scan over the Spanish UHF band (channels 21-48 since the second
// digital dividend). Each frequency is tried as DVB-T, then DVB-T2.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"
)

type Channel struct {
	LogoSource  string `json:"logoSource,omitempty"`
	Logo        string `json:"logo,omitempty"` // locally served uploaded image
	ID          string `json:"id"`             // onid.tsid.sid
	Number      string `json:"number"`
	Name        string `json:"name"`
	Provider    string `json:"provider,omitempty"`
	ServiceType uint8  `json:"serviceType"`
	Encrypted   bool   `json:"encrypted,omitempty"`
	Enabled     bool   `json:"enabled"`
	SID         uint16 `json:"sid"`
	LCN         uint16 `json:"lcn,omitempty"`
	Mux         Mux    `json:"mux"`
}

func isTV(t uint8) bool    { return t == 0x01 || t == 0x11 || t == 0x16 || t == 0x19 || t == 0x1F }
func isHD(t uint8) bool    { return t == 0x11 || t == 0x19 || t == 0x1F }
func isRadio(t uint8) bool { return t == 0x02 || t == 0x0A }

func uhfFrequency(ch int) uint32 { return uint32(306+8*ch) * 1_000_000 }

func loadMuxes(path string) ([]Mux, error) {
	muxes, err := readMuxes(path)
	if err != nil {
		return nil, fmt.Errorf("mux configuration %s: %w", path, err)
	}
	return muxes, nil
}

func readMuxes(path string) ([]Mux, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var muxes []Mux
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&muxes); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("expected a single JSON array")
	}
	return normalizeMuxes(muxes)
}

func normalizeMuxes(muxes []Mux) ([]Mux, error) {
	if len(muxes) == 0 {
		return nil, errors.New("at least one multiplex is required")
	}
	seen := make(map[string]bool, len(muxes))
	for i, m := range muxes {
		if m.Frequency < 1_000_000 {
			return nil, fmt.Errorf("entry %d: frequency must be specified in Hz", i+1)
		}
		if m.System != "DVB-T" && m.System != "DVB-T2" {
			return nil, fmt.Errorf("entry %d: system must be DVB-T or DVB-T2", i+1)
		}
		if m.System == "DVB-T" && m.PLP != nil {
			return nil, fmt.Errorf("entry %d: PLP requires DVB-T2", i+1)
		}
		switch m.bandwidth() {
		case 5_000_000, 6_000_000, 7_000_000, 8_000_000:
		case 1_712_000, 10_000_000:
			if m.System == "DVB-T2" {
				break
			}
			fallthrough
		default:
			return nil, fmt.Errorf("entry %d: invalid bandwidth in Hz for %s", i+1, m.System)
		}
		if key := m.Key(); seen[key] {
			return nil, fmt.Errorf("entry %d: duplicate multiplex %s", i+1, m)
		} else {
			seen[key] = true
		}
		muxes[i].Bandwidth = m.bandwidth()
	}
	return muxes, nil
}

func exportSavedMuxes(statePath string, out io.Writer) error {
	var state State
	if err := readJSON(statePath, &state); err != nil {
		return fmt.Errorf("read saved channel lineup: %w", err)
	}
	seen := make(map[string]bool)
	var muxes []Mux
	for _, c := range state.Channels {
		m := c.Mux
		if m.Frequency == 0 || seen[m.Key()] {
			continue
		}
		seen[m.Key()] = true
		muxes = append(muxes, m)
	}
	if len(muxes) == 0 {
		return fmt.Errorf("no multiplexes in %s; run a channel scan first", statePath)
	}
	muxes, err := normalizeMuxes(muxes)
	if err != nil {
		return fmt.Errorf("export saved multiplexes: %w", err)
	}
	slices.SortFunc(muxes, func(a, b Mux) int {
		return cmp.Or(cmp.Compare(a.Frequency, b.Frequency), cmp.Compare(a.System, b.System),
			cmp.Compare(a.Bandwidth, b.Bandwidth), cmp.Compare(a.streamID(), b.streamID()))
	})
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(muxes)
}

func (a *App) scanPlan() [][]Mux {
	if len(a.configuredMuxes) > 0 {
		plan := make([][]Mux, 0, len(a.configuredMuxes))
		for _, m := range a.configuredMuxes {
			plan = append(plan, []Mux{m})
		}
		return plan
	}
	var plan [][]Mux
	for ch := a.uhfFrom; ch <= a.uhfTo; ch++ {
		freq := uhfFrequency(ch)
		plan = append(plan, []Mux{
			{Frequency: freq, System: "DVB-T", Bandwidth: 8_000_000},
			{Frequency: freq, System: "DVB-T2", Bandwidth: 8_000_000},
		})
	}
	return plan
}

type ScanStatus struct {
	Running  bool   `json:"running"`
	Progress int    `json:"progress"` // percent
	Found    int    `json:"found"`
	Error    string `json:"error,omitempty"`
}

// StartScan runs a scan in the background; false if one is already running.
func (a *App) StartScan() bool {
	return a.startScan(context.Background())
}

func (a *App) startScan(parent context.Context) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scan.Running {
		return false
	}
	ctx, cancel := context.WithCancel(parent)
	a.scan, a.scanCancel = ScanStatus{Running: true}, cancel
	go func() {
		defer cancel()
		a.runScan(ctx)
	}()
	return true
}

func (a *App) AbortScan() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scanCancel != nil {
		a.scanCancel()
	}
}

func (a *App) runScan(ctx context.Context) {
	if a.pool.Size() == 0 {
		log.Print("channel scan skipped: no usable tuner")
		a.mu.Lock()
		a.scan = ScanStatus{Error: "no usable tuner"}
		a.mu.Unlock()
		return
	}
	var (
		mu      sync.Mutex
		found   []Channel
		lcns    = map[[3]uint16]uint16{}
		scanErr error
		done    int
		wg      sync.WaitGroup
	)
	jobs := make(chan []Mux)
	plan := a.scanPlan()
	diagnostics.Info("scan started", "targets", len(plan), "tuners", a.pool.Size())
	for range a.pool.Size() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for muxes := range jobs {
				chans, l, err := a.scanMuxes(ctx, muxes)
				if err != nil && ctx.Err() == nil {
					log.Printf("scan: %v", err)
				}
				mu.Lock()
				if err != nil && scanErr == nil {
					scanErr = err
				}
				found = append(found, chans...)
				for k, v := range l {
					lcns[k] = v
				}
				done++
				a.mu.Lock()
				a.scan.Progress, a.scan.Found = done*100/len(plan), len(found)
				a.mu.Unlock()
				diagnostics.Info("scan progress", "completed", done, "targets", len(plan), "services_found", len(found))
				mu.Unlock()
			}
		}()
	}
	for _, muxes := range plan {
		if ctx.Err() != nil {
			break
		}
		select {
		case jobs <- muxes:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()

	a.mu.Lock()
	defer a.mu.Unlock()
	a.scan.Running = false
	if ctx.Err() != nil {
		a.scan.Error = "aborted"
		log.Print("channel scan aborted")
		return
	}
	if scanErr != nil {
		a.scan.Error = scanErr.Error()
		return
	}
	if len(found) == 0 {
		log.Print("channel scan finished: no services found")
		return
	}
	previous := a.state.Channels
	a.state.Channels = mergeChannels(previous, found, lcns)
	if err := a.saveStateLocked(); err != nil {
		a.state.Channels = previous
		a.scan.Error = err.Error()
		log.Printf("saving channel scan results: %v", err)
		return
	}
	a.scan.Found = len(a.state.Channels)
	log.Printf("scan finished: %d services", len(a.state.Channels))
}

func (a *App) scanMuxes(ctx context.Context, muxes []Mux) ([]Channel, map[[3]uint16]uint16, error) {
	for _, m := range muxes {
		diagnostics.Info("scanning multiplex", "mux", m.String(), "bandwidth_hz", m.bandwidth())
		var sub *Sub
		var err error
		for {
			sub, err = a.pool.Acquire(ctx, m, false, 2500*time.Millisecond)
			if !errors.Is(err, ErrNoTuner) {
				break
			}
			select { // every tuner is in use by viewers; wait for one
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if errors.Is(err, errNoLock) {
			diagnostics.Info("no signal lock", "mux", m.String())
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", m, err)
		}
		chans, lcns := collectServices(ctx, sub.C, m, 10*time.Second)
		a.pool.Release(sub)
		log.Printf("scan %s: %d services", m, len(chans))
		return chans, lcns, nil
	}
	return nil, nil, nil
}

// collectServices reads PAT, SDT and NIT from a locked multiplex.
func collectServices(ctx context.Context, c <-chan []byte, m Mux, timeout time.Duration) ([]Channel, map[[3]uint16]uint16) {
	patA, sdtA, nitA := newSectionAssembler(), newSectionAssembler(), newSectionAssembler()
	var patSet, sdtSet, nitSet sectionSet
	pat := map[uint16]uint16{}
	svcs := map[uint16]sdtService{}
	lcns := map[[3]uint16]uint16{}
	var tsid, onid uint16
	start, deadline := time.Now(), time.After(timeout)
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-deadline:
			break loop
		case chunk, ok := <-c:
			if !ok {
				break loop
			}
			for i := 0; i+tsPacketSize <= len(chunk); i += tsPacketSize {
				p := chunk[i : i+tsPacketSize]
				switch tsPID(p) {
				case pidPAT:
					patA.Push(p, func(s []byte) {
						if s[0] == 0x00 && patSet.Add(parseHeader(s)) {
							for k, v := range parsePAT(s) {
								pat[k] = v
							}
						}
					})
				case pidSDT:
					sdtA.Push(p, func(s []byte) {
						if s[0] == 0x42 && sdtSet.Add(parseHeader(s)) {
							var list []sdtService
							tsid, onid, list = parseSDT(s)
							for _, sv := range list {
								svcs[sv.SID] = sv
							}
						}
					})
				case pidNIT:
					nitA.Push(p, func(s []byte) {
						if s[0] == 0x40 && nitSet.Add(parseHeader(s)) {
							for k, v := range parseNITLCN(s) {
								lcns[k] = v
							}
						}
					})
				}
			}
			if patSet.Complete() && sdtSet.Complete() && (nitSet.Complete() || time.Since(start) > 6*time.Second) {
				break loop
			}
		}
	}
	var out []Channel
	for sid, sv := range svcs {
		if _, ok := pat[sid]; !ok && len(pat) > 0 {
			continue // listed in the SDT but not currently broadcast
		}
		if !isTV(sv.Type) && !isRadio(sv.Type) {
			continue
		}
		name := sv.Name
		if name == "" {
			name = fmt.Sprintf("Service %d", sid)
		}
		out = append(out, Channel{ID: channelKey(onid, tsid, sid), Name: name, Provider: sv.Provider,
			ServiceType: sv.Type, Encrypted: sv.Encrypted, SID: sid, Mux: m,
			Enabled: !sv.Encrypted})
	}
	return out, lcns
}

// mergeChannels orders the scan result by LCN and keeps each existing
// channel's enabled choice.
func mergeChannels(old, found []Channel, lcns map[[3]uint16]uint16) []Channel {
	prev := map[string]Channel{}
	for _, c := range old {
		prev[c.ID] = c
	}
	seen := map[string]bool{}
	var out []Channel
	for _, c := range found {
		if seen[c.ID] { // same service received from two transmitters
			continue
		}
		seen[c.ID] = true
		var onid, tsid, sid uint16
		fmt.Sscanf(c.ID, "%d.%d.%d", &onid, &tsid, &sid)
		c.LCN = lcns[[3]uint16{onid, tsid, sid}]
		if p, ok := prev[c.ID]; ok {
			c.Enabled = p.Enabled
			c.Logo = p.Logo
			c.LogoSource = p.LogoSource
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.LCN == 0) != (b.LCN == 0) {
			return a.LCN != 0
		}
		if a.LCN != b.LCN {
			return a.LCN < b.LCN
		}
		return a.Name < b.Name
	})
	renumberChannels(out)
	return out
}

func renumberChannels(channels []Channel) bool {
	tv, radio := 500, 600
	changed := false
	for i := range channels {
		c := &channels[i]
		var number string
		switch {
		case isRadio(c.ServiceType):
			number = strconv.Itoa(radio)
			radio++
		default:
			if tv < 600 {
				number = strconv.Itoa(tv)
			} else {
				// Keep TV overflow below the radio range.
				number = "599." + strconv.Itoa(tv-599)
			}
			tv++
		}
		if c.Number != number {
			c.Number = number
			changed = true
		}
	}
	return changed
}
