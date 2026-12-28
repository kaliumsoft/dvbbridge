package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- helpers building synthetic transport streams ---

func makeSection(table uint8, ext uint16, extra []byte, body []byte) []byte {
	// header after ext: version 1, current, section 0 of 0, then 'extra' fields
	s := []byte{table, 0, 0, byte(ext >> 8), byte(ext), 0xC1 | 1<<1, 0, 0}
	s = append(s, extra...)
	s = append(s, body...)
	l := len(s) - 3 + 4
	s[1], s[2] = 0xB0|byte(l>>8), byte(l)
	return binary.BigEndian.AppendUint32(s, crc32MPEG(s))
}

func packetize(pid uint16, sec []byte, cc *uint8) []byte {
	var out []byte
	data := append([]byte{0}, sec...) // pointer_field
	first := true
	for len(data) > 0 {
		p := bytes.Repeat([]byte{0xff}, tsPacketSize)
		p[0], p[1], p[2], p[3] = 0x47, byte(pid>>8)&0x1f, byte(pid), 0x10|*cc&0x0f
		if first {
			p[1] |= 0x40
		}
		*cc++
		n := copy(p[4:], data)
		data = data[n:]
		first = false
		out = append(out, p...)
	}
	return out
}

func esPacket(pid uint16) []byte {
	p := bytes.Repeat([]byte{0xAA}, tsPacketSize)
	p[0], p[1], p[2], p[3] = 0x47, byte(pid>>8), byte(pid), 0x10
	return p
}

func patSection(tsid uint16, progs ...[2]uint16) []byte {
	var body []byte
	for _, p := range progs {
		body = append(body, byte(p[0]>>8), byte(p[0]), 0xE0|byte(p[1]>>8), byte(p[1]))
	}
	return makeSection(0x00, tsid, nil, body)
}

func pmtSection(sid, pcr uint16, es ...uint16) []byte {
	body := []byte{0xE0 | byte(pcr>>8), byte(pcr), 0xF0, 0}
	for _, e := range es {
		body = append(body, 0x1B, 0xE0|byte(e>>8), byte(e), 0xF0, 0)
	}
	return makeSection(0x02, sid, nil, body)
}

func sdtSection(tsid, onid uint16, svcs ...sdtService) []byte {
	var body []byte
	for _, s := range svcs {
		d := []byte{0x48, 0, s.Type, byte(len(s.Provider))}
		d = append(d, s.Provider...)
		d = append(d, byte(len(s.Name)))
		d = append(d, s.Name...)
		d[1] = byte(len(d) - 2)
		flags := byte(0x80)
		if s.Encrypted {
			flags |= 0x10
		}
		body = append(body, byte(s.SID>>8), byte(s.SID), 0xFC, flags|byte(len(d)>>8), byte(len(d)))
		body = append(body, d...)
	}
	return makeSection(0x42, tsid, []byte{byte(onid >> 8), byte(onid), 0xFF}, body)
}

// --- TS / PSI ---

func TestCRCAndPAT(t *testing.T) {
	pkt := buildPAT(0x0401, 3, 0x0102, 0x0200)
	if pkt[0] != 0x47 || tsPID(pkt) != 0 || !tsPUSI(pkt) {
		t.Fatal("bad PAT packet header")
	}
	sec := pkt[5 : 5+16]
	if crc32MPEG(sec) != 0 {
		t.Fatal("PAT CRC does not verify")
	}
	if got := parsePAT(sec); len(got) != 1 || got[0x0102] != 0x0200 {
		t.Fatalf("parsePAT = %v", got)
	}
}

func TestSectionAssemblerMultiPacket(t *testing.T) {
	long := strings.Repeat("Canal largo ", 20) // 3 services of 240 bytes force >1 packet
	sec := sdtSection(1, 0x22D4, sdtService{SID: 1, Type: 1, Name: long, Provider: "RTVE"},
		sdtService{SID: 2, Type: 1, Name: long}, sdtService{SID: 3, Type: 2, Name: "Radio"})
	var cc uint8
	stream := packetize(pidSDT, sec, &cc)
	if len(stream) < 2*tsPacketSize {
		t.Fatal("test section should span packets")
	}
	a := newSectionAssembler()
	var got [][]byte
	for i := 0; i < len(stream); i += tsPacketSize {
		a.Push(stream[i:i+tsPacketSize], func(s []byte) { got = append(got, s) })
	}
	if len(got) != 1 || !bytes.Equal(got[0], sec) {
		t.Fatalf("assembled %d sections", len(got))
	}
	_, onid, svcs := parseSDT(got[0])
	if onid != 0x22D4 || len(svcs) != 3 || svcs[2].Name != "Radio" || svcs[0].Name != strings.TrimSpace(long) || svcs[0].Provider != "RTVE" {
		t.Fatalf("parseSDT = %x %+v", onid, svcs)
	}
}

func TestServiceFilter(t *testing.T) {
	var ccPAT, ccPMT, ccOther uint8
	var mux []byte
	for range 3 {
		mux = append(mux, packetize(0, patSection(7, [2]uint16{0, 0x10}, [2]uint16{1, 0x100}, [2]uint16{2, 0x200}), &ccPAT)...)
		mux = append(mux, packetize(0x100, pmtSection(1, 0x101, 0x101, 0x102), &ccPMT)...)
		mux = append(mux, packetize(0x200, pmtSection(2, 0x201, 0x201), &ccOther)...)
		mux = append(mux, esPacket(0x101)...)
		mux = append(mux, esPacket(0x102)...)
		mux = append(mux, esPacket(0x201)...)
		mux = append(mux, esPacket(pidEIT)...)
	}
	out := newServiceFilter(1).Filter(mux, nil)
	counts := map[uint16]int{}
	for i := 0; i < len(out); i += tsPacketSize {
		counts[tsPID(out[i:])]++
	}
	if counts[0x200] != 0 || counts[0x201] != 0 || counts[pidEIT] != 0 {
		t.Fatalf("other service leaked: %v", counts)
	}
	if counts[0] != 3 || counts[0x100] != 3 || counts[0x101] != 3 || counts[0x102] != 3 {
		t.Fatalf("missing packets: %v", counts)
	}
	if tsPID(out) != 0 {
		t.Fatal("stream must start with the PAT")
	}
	if got := parsePAT(out[5 : 5+16]); len(got) != 1 || got[1] != 0x100 {
		t.Fatalf("rewritten PAT = %v", got)
	}
}

func TestEIT(t *testing.T) {
	// MJD 0xC079 12:45:00 is 1993-10-13 (EN 300 468 annex C example).
	title, text := "Telediario", "Noticias de Espa\xC4na"
	d := []byte{0x4D, 0, 's', 'p', 'a', byte(len(title))}
	d = append(d, title...)
	d = append(d, byte(len(text)))
	d = append(d, text...)
	d[1] = byte(len(d) - 2)
	d = append(d, 0x54, 2, 0x20, 0x00) // content: news
	ev := []byte{0x00, 0x01, 0xC0, 0x79, 0x12, 0x45, 0x00, 0x01, 0x30, 0x00, 0x80 | byte(len(d)>>8), byte(len(d))}
	ev = append(ev, d...)
	extra := []byte{0x04, 0x01, 0x22, 0xD4, 0, 0x4E}
	sec := makeSection(0x4E, 0x0102, extra, ev)
	key, evs := parseEIT(sec)
	if key != channelKey(0x22D4, 0x0401, 0x0102) || len(evs) != 1 {
		t.Fatalf("key %s, %d events", key, len(evs))
	}
	e := evs[0]
	want := time.Date(1993, 10, 13, 12, 45, 0, 0, time.UTC)
	if !e.Start.Equal(want) || e.Stop.Sub(e.Start) != 90*time.Minute {
		t.Fatalf("time %v-%v", e.Start, e.Stop)
	}
	if e.Title != title || e.Desc != "Noticias de España" || e.Lang != "spa" || len(e.Categories) != 1 || e.Categories[0] != "News" {
		t.Fatalf("%+v", e)
	}
	g := NewEPG()
	g.AddSection(sec)
	g.AddSection(sec) // repeat is ignored
	if g.Count() != 1 {
		t.Fatal("expected one stored event")
	}
}

func TestDVBText(t *testing.T) {
	cases := map[string]string{
		"Espa\xC4na \xC2Angel":       "España Ángel",
		"\x15Cataluña\xee\x82\x8aTV": "Cataluña\nTV",
		"\x0b\xa4 Precio":            "€ Precio",
		"\x10\x00\x0fCa\xf1a":        "Caña",
		"\x11\x00A\x00\xf1":          "Añ",
		"\x8a":                       "",
	}
	for in, want := range cases {
		if got := dvbString([]byte(in)); got != want {
			t.Errorf("dvbString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMergeChannelsNumbering(t *testing.T) {
	m := Mux{Frequency: 570_000_000, System: "DVB-T"}
	found := []Channel{
		{ID: "1.2.3", Name: "La 1 Madrid", Mux: m, Enabled: true},
		{ID: "1.2.4", Name: "La 1 Cataluña", Mux: m, Enabled: true},
		{ID: "1.2.5", Name: "Sin LCN", Mux: m, Enabled: true},
		{ID: "1.2.6", Name: "Radio", ServiceType: 0x02, Mux: m},
		{ID: "1.2.3", Name: "duplicate from another transmitter", Mux: m},
	}
	lcns := map[[3]uint16]uint16{{1, 2, 3}: 1, {1, 2, 4}: 1}
	old := []Channel{{ID: "1.2.5", Enabled: false}}
	got := mergeChannels(old, found, lcns)
	if len(got) != 4 || got[0].Number != "1000" || got[1].Number != "1001" ||
		got[2].Number != "1002" || got[3].Number != "2000" {
		t.Fatalf("%+v", got)
	}
	if got[0].ID != "1.2.5" || got[0].Enabled { // the one the user disabled
		t.Fatal("user's disabled choice was not kept")
	}
}

func TestMergeChannelsKeepsMissing(t *testing.T) {
	m := Mux{Frequency: 570_000_000, System: "DVB-T"}
	old := []Channel{
		{ID: "1.2.3", Name: "Gone", Number: "1000", ServiceType: 0x01, Mux: m, Enabled: true},
		{ID: "1.2.4", Name: "Stays", Number: "1001", ServiceType: 0x01, Mux: m, Enabled: true},
	}
	found := []Channel{{ID: "1.2.4", Name: "Stays", ServiceType: 0x01, Mux: m, Enabled: true}}
	got := mergeChannels(old, found, nil)
	gone, ok := channelByID(got, "1.2.3")
	if len(got) != 2 || !ok || !gone.Missing || gone.Number != "1000" {
		t.Fatalf("missing channel not kept: %+v", got)
	}
	// A new channel takes the next free slot; existing numbers stay put.
	found = append(found, Channel{ID: "1.2.9", Name: "New", ServiceType: 0x01, Mux: m, Enabled: true})
	got = mergeChannels(got, found, nil)
	if nw, ok := channelByID(got, "1.2.9"); !ok || nw.Number != "1002" {
		t.Fatalf("new channel not slotted into a free number: %+v", got)
	}
}

func channelByID(channels []Channel, id string) (Channel, bool) {
	for _, c := range channels {
		if c.ID == id {
			return c, true
		}
	}
	return Channel{}, false
}

// --- tuner pool with a fake tuner ---

type fakeTuner struct {
	mu     sync.Mutex
	opened map[int]int // adapter -> currently open
	noLock map[uint32]bool
}

func (f *fakeTuner) tune(ctx context.Context, d Device, m Mux, _ time.Duration) (io.ReadCloser, error) {
	if f.noLock[m.Frequency] {
		return nil, errNoLock
	}
	f.mu.Lock()
	if f.opened[d.Adapter] > 0 {
		f.mu.Unlock()
		return nil, errors.New("device busy")
	}
	f.opened[d.Adapter]++
	f.mu.Unlock()
	r, w := io.Pipe()
	go func() {
		pkt := esPacket(0x100)
		for {
			if _, err := w.Write(pkt); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return closerFunc{r, func() {
		r.Close()
		f.mu.Lock()
		f.opened[d.Adapter]--
		f.mu.Unlock()
	}}, nil
}

type closerFunc struct {
	io.Reader
	fn func()
}

func (c closerFunc) Close() error { c.fn(); return nil }

func newFakePool() (*Pool, *fakeTuner) {
	f := &fakeTuner{opened: map[int]int{}, noLock: map[uint32]bool{}}
	p := NewPool([]Device{{Adapter: 0}, {Adapter: 1}, {Adapter: 2, Error: "broken"}}, f.tune)
	p.linger = 0
	return p, f
}

func TestPoolQueueStatistics(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	p := NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
		return reader, nil
	})
	p.linger = 0
	sub, err := p.Acquire(context.Background(), Mux{Frequency: 1}, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release(sub)
	pkt := esPacket(0x100)
	// Each pipe write waits for a read. The final read guarantees that the
	// preceding chunk has already overflowed the undrained subscriber queue.
	for range subscriberQueueCapacity + 2 {
		if _, err := writer.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	st := p.Status()[0]
	if st.QueueDisconnects != 1 || st.PeakQueueChunks != st.QueueCapacity || st.QueueChunks != 0 ||
		st.InputBytes < uint64(len(pkt)*(subscriberQueueCapacity+1)) || st.InputMbps <= 0 {
		t.Fatalf("unexpected tuner statistics: %+v", st)
	}
}

func TestPoolSharingAndPreemption(t *testing.T) {
	p, f := newFakePool()
	ctx := context.Background()
	if p.Size() != 2 {
		t.Fatal("broken device must not be pooled")
	}
	m1, m2, m3 := Mux{Frequency: 1}, Mux{Frequency: 2}, Mux{Frequency: 3}
	a, err := p.Acquire(ctx, m1, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Acquire(ctx, m1, "stream", time.Second) // same multiplex shares the tuner
	if err != nil || a.sess != b.sess {
		t.Fatal("same multiplex should share a session")
	}
	bg, err := p.Acquire(ctx, m2, "epg", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire(ctx, m3, "epg", time.Second); !errors.Is(err, ErrNoTuner) {
		t.Fatalf("background must not preempt anything, got %v", err)
	}
	c, err := p.Acquire(ctx, m3, "stream", time.Second) // viewer preempts the guide grabber
	if err != nil {
		t.Fatal(err)
	}
	for range bg.C { // preempted subscriber's channel is closed
	}
	if _, err := p.Acquire(ctx, Mux{Frequency: 4}, "stream", time.Second); !errors.Is(err, ErrNoTuner) {
		t.Fatalf("want ErrNoTuner, got %v", err)
	}
	if got := <-c.C; len(got) == 0 || len(got)%tsPacketSize != 0 {
		t.Fatal("expected whole packets")
	}
	p.Release(a)
	p.Release(b)
	p.Release(c)
	p.Release(bg)
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		open := f.opened[0] + f.opened[1]
		f.mu.Unlock()
		st := p.Status()
		if open == 0 && !st[0].Busy && !st[1].Busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tuners were not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPoolNoLock(t *testing.T) {
	p, f := newFakePool()
	f.noLock[9] = true
	if _, err := p.Acquire(context.Background(), Mux{Frequency: 9}, "stream", time.Second); !errors.Is(err, errNoLock) {
		t.Fatalf("got %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if st := p.Status(); st[0].Busy || st[1].Busy {
		t.Fatal("failed tune must free the tuner")
	}
}

func TestConfiguredMuxScan(t *testing.T) {
	a := testApp(t)
	path := filepath.Join(t.TempDir(), "muxes.json")
	config := `[
		{"frequency":642000000,"system":"DVB-T"},
		{"frequency":642000000,"system":"DVB-T2","plp":0},
		{"frequency":642000000,"system":"DVB-T2","plp":1}
	]`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	a.configuredMuxes, err = loadMuxes(path)
	if err != nil {
		t.Fatal(err)
	}
	var attempted []Mux
	a.pool = NewPool([]Device{{}}, func(_ context.Context, _ Device, mux Mux, _ time.Duration) (io.ReadCloser, error) {
		attempted = append(attempted, mux)
		return nil, errNoLock
	})
	a.runScan(context.Background())
	if !strings.Contains(a.scan.Error, "sudo journalctl -k -b") || a.scan.Progress != 100 || len(attempted) != 3 {
		t.Fatalf("scan status %+v, attempted %v", a.scan, attempted)
	}
	keys := map[string]bool{}
	for i, mux := range attempted {
		if mux.Key() != a.configuredMuxes[i].Key() || keys[mux.Key()] || mux.Bandwidth != 8_000_000 {
			t.Fatalf("unexpected scan target %v", mux)
		}
		keys[mux.Key()] = true
	}
	if attempted[1].streamID() != 0 || attempted[2].streamID() != 1 {
		t.Fatalf("incorrect PLP selection: %v", attempted)
	}
}

func TestScanFailurePreservesLineup(t *testing.T) {
	a := testApp(t)
	a.pool = NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
		return nil, errors.New("frontend busy")
	})
	a.state.Channels = []Channel{{ID: "1.2.3", Number: "1", Enabled: true}}
	if err := a.saveStateLocked(); err != nil {
		t.Fatal(err)
	}

	a.runScan(context.Background())

	if a.scan.Running || !strings.Contains(a.scan.Error, "frontend busy") {
		t.Fatalf("unexpected scan status: %+v", a.scan)
	}
	var saved State
	if err := readJSON(filepath.Join(a.dataDir, "state.json"), &saved); err != nil {
		t.Fatal(err)
	}
	for _, lineup := range [][]Channel{a.state.Channels, saved.Channels} {
		if len(lineup) != 1 || lineup[0].ID != "1.2.3" || !lineup[0].Enabled {
			t.Fatalf("scan changed the lineup: %+v", lineup)
		}
	}
}

// --- HTTP ---

func testApp(t *testing.T) *App {
	p, _ := newFakePool()
	return &App{base: "http://bridge:5004", dataDir: t.TempDir(), pool: p, epg: NewEPG(), uhfFrom: 21, uhfTo: 21,
		state: State{DeviceID: "ABCD1234"}}
}

func TestDefaultEncoder(t *testing.T) {
	// Pi gets the hardware encoder; everything else software x264.
	want := "libx264"
	if runtime.GOARCH == "arm" || runtime.GOARCH == "arm64" {
		want = "h264_v4l2m2m"
	}
	if got := defaultEncoder(); got != want {
		t.Fatalf("defaultEncoder() = %q, want %q", got, want)
	}
}

func TestTranscodeWithoutFFmpeg(t *testing.T) {
	a := testApp(t) // ffmpegPath left empty
	a.state.Channels = []Channel{{ID: "1.2.3", Number: "1", Name: "La 1", Enabled: true, Mux: Mux{Frequency: 1}}}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/stream/1.2.3?transcode=1", nil))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("transcode without ffmpeg: got %d, want 501", w.Code)
	}
}

func TestDiscoverAndLineup(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{
		{ID: "1.2.3", Number: "1", Name: "La 1", Enabled: true, ServiceType: 0x19, Mux: Mux{Frequency: 1}},
		{ID: "1.2.4", Number: "2", Name: "Off", Enabled: false, Mux: Mux{Frequency: 1}},
		{ID: "1.2.5", Number: "600", Name: "Radio: Station", Enabled: true, ServiceType: 0x02, Mux: Mux{Frequency: 1}},
	}
	h := a.handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/discover.json", nil))
	var d map[string]any
	json.Unmarshal(w.Body.Bytes(), &d)
	if d["TunerCount"] != float64(2) || d["DeviceID"] != "ABCD1234" || d["LineupURL"] != "http://bridge:5004/lineup.json" {
		t.Fatal(d)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/lineup.json", nil))
	var l []map[string]any
	json.Unmarshal(w.Body.Bytes(), &l)
	if len(l) != 2 || l[0]["URL"] != "http://bridge:5004/stream/1.2.3" || l[0]["HD"] != float64(1) ||
		l[1]["GuideName"] != "R: Station" {
		t.Fatal(l)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/playlist.m3u", nil))
	want := "#EXTM3U url-tvg=\"http://bridge:5004/xmltv.xml\"\n" +
		"#EXTINF:-1 tvg-id=\"1.2.3\" tvg-chno=\"1\" tvg-name=\"La 1\",La 1\nhttp://bridge:5004/stream/1.2.3\n" +
		"#EXTINF:-1 tvg-id=\"1.2.5\" tvg-chno=\"600\" tvg-name=\"R: Station\",R: Station\nhttp://bridge:5004/stream/1.2.5\n"
	if w.Body.String() != want {
		t.Fatalf("playlist:\n%s", w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/lineup.post?scan=abort", nil))
	if w.Code != 200 {
		t.Fatal("lineup.post", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/scan", strings.NewReader("{}")))
	if w.Code != 415 {
		t.Fatal("scan without JSON content type must be refused", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/device.xml", nil))
	if !strings.Contains(w.Body.String(), "<UDN>uuid:ABCD1234</UDN>") || !strings.Contains(w.Body.String(), "<URLBase>http://bridge:5004</URLBase>") {
		t.Fatal(w.Body.String())
	}
}

func TestBasicAuth(t *testing.T) {
	a := testApp(t)
	a.authUser, a.authPass = "admin", "secret"
	h := a.handler()

	// Protected: web UI and /api require correct credentials.
	for _, path := range []string{"/", "/api/status"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s without credentials = %d, want 401", path, w.Code)
		}
		w = httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("admin", "wrong")
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s with wrong password = %d, want 401", path, w.Code)
		}
		w = httptest.NewRecorder()
		r = httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("admin", "secret")
		h.ServeHTTP(w, r)
		if w.Code == http.StatusUnauthorized {
			t.Fatalf("%s with correct credentials = 401, want pass", path)
		}
	}

	// Open: Plex/HDHomeRun endpoints must not require credentials.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/discover.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("/discover.json = %d, want 200 (Plex must stay open)", w.Code)
	}
}

func TestChannelPatch(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1.2.3", Number: "1", Name: "La 1", Enabled: true}}
	r := httptest.NewRequest("PATCH", "/api/channels/1.2.3", strings.NewReader(`{"enabled":false}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if w.Code != 200 || a.state.Channels[0].Enabled {
		t.Fatal(w.Code, w.Body.String())
	}
	var saved State
	if err := readJSON(a.dataDir+"/state.json", &saved); err != nil || len(saved.Channels) != 1 || saved.Channels[0].Enabled {
		t.Fatal("change not persisted", err)
	}
}

func TestGuideEscapingAndFiltering(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1", Number: "1", Name: "Español & TV", Enabled: true}, {ID: "2", Number: "2", Name: "Disabled"}}
	start := time.Date(2026, 11, 22, 21, 0, 0, 0, time.UTC)
	a.epg.Add("1", []Event{{Start: start, Stop: start.Add(time.Hour), Title: "Título & noticia", Lang: "spa", Categories: []string{"News"}}})
	a.epg.Add("2", []Event{{Start: start, Stop: start.Add(time.Hour), Title: "Hidden"}})
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/xmltv.xml", nil))
	var g struct {
		Channels []struct {
			ID    string   `xml:"id,attr"`
			Names []string `xml:"display-name"`
		} `xml:"channel"`
		Programmes []struct {
			Start string `xml:"start,attr"`
			Title string `xml:"title"`
		} `xml:"programme"`
	}
	if err := xml.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Channels) != 1 || g.Channels[0].Names[0] != "Español & TV" || len(g.Programmes) != 1 ||
		g.Programmes[0].Title != "Título & noticia" || g.Programmes[0].Start != "20261122210000 +0000" {
		t.Fatalf("%+v\n%s", g, w.Body.String())
	}
}

func TestStreamFiltersService(t *testing.T) {
	a := testApp(t)
	var cc1, cc2 uint8
	payload := append(packetize(0, patSection(7, [2]uint16{1, 0x100}, [2]uint16{2, 0x200}), &cc1),
		packetize(0x100, pmtSection(1, 0x101, 0x101), &cc2)...)
	payload = append(payload, esPacket(0x101)...)
	payload = append(payload, esPacket(0x201)...)
	a.pool = NewPool([]Device{{}}, func(ctx context.Context, d Device, m Mux, _ time.Duration) (io.ReadCloser, error) {
		r, w := io.Pipe()
		go func() {
			for {
				if _, err := w.Write(payload); err != nil {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		return r, nil
	})
	a.state.Channels = []Channel{{ID: "x", Number: "1", Name: "One", Enabled: true, SID: 1, Mux: Mux{Frequency: 1}}}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/auto/v1", nil).WithContext(ctx))
	body := w.Body.Bytes()
	if w.Header().Get("Content-Type") != "video/mp2t" || len(body) == 0 || len(body)%tsPacketSize != 0 {
		t.Fatalf("status %d, %d bytes", w.Code, len(body))
	}
	status := httptest.NewRecorder()
	a.handler().ServeHTTP(status, httptest.NewRequest("GET", "/api/status", nil))
	var stats struct {
		LastStream *streamResult `json:"lastStream"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if last := stats.LastStream; last == nil || last.Channel != "One" || last.Reason != "request_cancelled" ||
		last.OutputBytes != uint64(len(body)) || last.FirstOutputMS == nil || !last.PAT || !last.PMT {
		t.Fatalf("unexpected latest stream result: %+v", last)
	}
	for i := 0; i < len(body); i += tsPacketSize {
		if pid := tsPID(body[i:]); pid == 0x201 || pid == 0x200 {
			t.Fatal("other service leaked into stream")
		}
	}
}

// Finding 22: EPG Prune must drop `seen` entries for channels no longer present.
func TestEPGPruneClearsSeenForGoneChannels(t *testing.T) {
	e := NewEPG()
	gone := eitSectionID{table: 0x4E, number: 1, sid: 10, tsid: 20, onid: 30}
	stay := eitSectionID{table: 0x4E, number: 1, sid: 20, tsid: 20, onid: 30}
	e.seen[gone] = 1
	e.seen[stay] = 2
	old := time.Now().Add(-3 * time.Hour)
	e.Add(channelKey(30, 20, 10), []Event{{Start: old, Stop: old.Add(time.Hour), Title: "gone"}})
	e.Add(channelKey(30, 20, 20), []Event{{Start: time.Now(), Stop: time.Now().Add(time.Hour), Title: "stay"}})
	e.Prune(time.Now())
	if _, ok := e.seen[gone]; ok {
		t.Fatal("seen entry for pruned channel not removed")
	}
	if _, ok := e.seen[stay]; !ok {
		t.Fatal("seen entry for kept channel removed")
	}
}

// Finding 23: ssdpTypes must read DeviceID under the state lock.
func TestSSDPTypesReadsDeviceID(t *testing.T) {
	a := testApp(t)
	a.state.DeviceID = "DEADBEEF"
	got := a.ssdpTypes()
	if len(got) != 3 || got[2] != "uuid:DEADBEEF" {
		t.Fatalf("ssdpTypes: %v", got)
	}
}

// Finding 24: admin UI and API responses carry basic security headers.
func TestAdminSecurityHeaders(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "a", Enabled: true, Mux: Mux{Frequency: 1}}}
	for _, path := range []string{"/", "/api/channels", "/api/status"} {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s missing nosniff: %v", path, w.Header())
		}
		if w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s missing DENY: %v", path, w.Header())
		}
	}
}
