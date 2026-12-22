package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFailedChannelSave(t *testing.T) {
	a := testApp(t)
	want := []Channel{{ID: "a", Enabled: true, Missing: true}, {ID: "b"}}
	a.state.Channels = slices.Clone(want)
	if err := os.Mkdir(a.dataDir+"/state.json.tmp", 0700); err != nil {
		t.Fatal(err)
	}
	for _, op := range []struct{ method, path string }{{"PATCH", "/api/channels/a"}, {"DELETE", "/api/channels/a"}, {"DELETE", "/api/channels"}} {
		r := httptest.NewRequest(op.method, op.path, strings.NewReader(`{"enabled":false,"name":"changed"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		if w.Code != 500 || !slices.Equal(a.state.Channels, want) {
			t.Fatalf("%v: %d %+v", op, w.Code, a.state.Channels)
		}
	}
}

func TestMissingChannelPublication(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "gone", Name: "gone", Enabled: true, Missing: true, Mux: Mux{Frequency: 1}}}
	for _, path := range []string{"/lineup.json", "/playlist.m3u", "/xmltv.xml", "/api/channels"} {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "gone") != (path == "/api/channels") {
			t.Fatal(path, w.Body.String())
		}
	}
}

func TestScanPreemptedDuringTune(t *testing.T) {
	started := make(chan struct{})
	a := testApp(t)
	attempts := 0
	a.pool = NewPool([]Device{{}}, func(ctx context.Context, _ Device, m Mux, _ time.Duration) (io.ReadCloser, error) {
		if m.Frequency == 2 {
			r, _ := io.Pipe()
			return r, nil
		}
		attempts++
		if attempts > 1 {
			return nil, errNoLock
		}
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	a.pool.linger = 0
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, _, err := a.scanMuxes(ctx, []Mux{{Frequency: 1}}); result <- err }()
	<-started
	sub, err := a.pool.Acquire(ctx, Mux{Frequency: 2}, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a.pool.Release(sub)
	if err := <-result; err != nil || attempts != 2 {
		t.Fatal(err, attempts)
	}
}

func TestScanReadFailure(t *testing.T) {
	a := testApp(t)
	a.pool = NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("")), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := a.scanMuxes(ctx, []Mux{{Frequency: 1}})
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestServiceRemovedAfterCompletePAT(t *testing.T) {
	var cc, pm uint8
	f := newServiceFilter(1)
	f.Filter(append(packetize(0, patSection(7, [2]uint16{1, 256}), &cc), packetize(256, pmtSection(1, 257, 257), &pm)...), nil)
	for _, section := range []byte{0, 1} {
		next := patSection(7, [2]uint16{uint16(section) + 2, 512 + uint16(section)})
		next[5], next[6], next[7] = 0xc5, section, 1
		binary.BigEndian.PutUint32(next[len(next)-4:], crc32MPEG(next[:len(next)-4]))
		out := f.Filter(append(packetize(0, next, &cc), esPacket(257)...), nil)
		if (len(out) > 0) != (section == 0) || f.media != (section == 0) {
			t.Fatal(section, len(out), f.media)
		}
	}
}

func TestHeadDoesNotTune(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "a", Number: "1000", Mux: Mux{Frequency: 1}}, {ID: "untuned", Number: "1001"}}
	tuned := false
	a.pool = NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
		tuned = true
		return nil, errNoLock
	})
	for path, want := range map[string]int{"/stream/a": 200, "/auto/v1000": 200, "/stream/untuned": 404, "/stream/a?transcode=1": 501} {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, httptest.NewRequest("HEAD", path, nil))
		if w.Code != want || tuned || a.lastStream != nil {
			t.Fatal(path, w.Code, tuned, a.lastStream)
		}
		if want == 200 && w.Header().Get("Content-Type") != "video/mp2t" {
			t.Fatal(path, w.Header())
		}
	}
}

func TestFailedTunerYieldsToHealthyOne(t *testing.T) {
	p := NewPool([]Device{{Adapter: 0}, {Adapter: 1}}, func(_ context.Context, d Device, _ Mux, _ time.Duration) (io.ReadCloser, error) {
		if d.Adapter == 0 {
			return nil, errors.New("no such device")
		}
		r, _ := io.Pipe()
		return r, nil
	})
	if _, err := p.Acquire(context.Background(), Mux{Frequency: 1}, "stream", time.Second); err == nil {
		t.Fatal("first tuner should fail")
	}
	guide, err := p.Acquire(context.Background(), Mux{Frequency: 1}, "epg", time.Second)
	if err != nil {
		t.Fatalf("healthy tuner not used: %v", err)
	}
	defer p.Release(guide)
	// A viewer takes the healthy tuner from background work before trying the failed one.
	viewer, err := p.Acquire(context.Background(), Mux{Frequency: 2}, "stream", time.Second)
	if err != nil {
		t.Fatalf("viewer sent to failed tuner: %v", err)
	}
	p.Release(viewer)
}

func TestTranscodeFailureIsReported(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "a", SID: 1, Mux: Mux{Frequency: 1}}}
	a.pool = NewPool([]Device{{}}, func(ctx context.Context, _ Device, _ Mux, _ time.Duration) (io.ReadCloser, error) {
		r, w := io.Pipe()
		go func() {
			var pat, pmt uint8
			for ctx.Err() == nil {
				w.Write(append(packetize(0, patSection(7, [2]uint16{1, 256}), &pat), packetize(256, pmtSection(1, 257, 257), &pmt)...))
				time.Sleep(time.Millisecond)
			}
		}()
		return r, nil
	})
	a.ffmpegPath = t.TempDir() + "/ffmpeg"
	script := "#!/bin/sh\nhead -c 20000 /dev/zero | tr '\\0' x >&2\necho 'Unknown encoder' >&2\nexit 1\n"
	if err := os.WriteFile(a.ffmpegPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/stream/a?transcode=1", nil))
	if w.Code != 503 || a.lastStream.Reason != "transcode_output" || !strings.HasSuffix(a.lastStream.Error, "Unknown encoder") || len(a.lastStream.Error) > 5000 {
		t.Fatalf("%d %s %d bytes", w.Code, a.lastStream.Reason, len(a.lastStream.Error))
	}
}

func TestScanSkipsUnsupportedT2(t *testing.T) {
	a := testApp(t)
	tunes := 0
	a.pool = NewPool([]Device{{}}, func(_ context.Context, _ Device, m Mux, _ time.Duration) (io.ReadCloser, error) {
		tunes++
		if m.System == "DVB-T2" {
			return nil, fmt.Errorf("tune %s: %w", m, syscall.EINVAL)
		}
		return nil, errNoLock
	})
	if _, _, err := a.scanMuxes(context.Background(), a.scanPlan()[0]); err != nil || tunes != 2 {
		t.Fatal(err, tunes)
	}
	if _, _, err := a.scanMuxes(context.Background(), []Mux{{Frequency: 1, System: "DVB-T2"}, {Frequency: 2}}); err != nil || tunes != 4 {
		t.Fatal(err, tunes)
	}
}

func TestGuideSaveRetriesAfterFailure(t *testing.T) {
	a := testApp(t)
	a.epg.Add("a", []Event{{Start: time.Now(), Stop: time.Now().Add(time.Hour), Title: "x"}})
	blocker := a.dataDir + "/epg.json.tmp"
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	a.saveEPG()
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	a.saveEPG()
	if _, err := os.Stat(a.dataDir + "/epg.json"); err != nil {
		t.Fatal(err)
	}
	if _, dirty := a.epg.Snapshot(); dirty {
		t.Fatal("saved guide still marked dirty")
	}
}

// lockCheckWriter fails if a response is written while the state lock is held.
type lockCheckWriter struct {
	*httptest.ResponseRecorder
	a *App
	t *testing.T
}

func (w lockCheckWriter) Write(b []byte) (int, error) {
	if !w.a.mu.TryLock() {
		w.t.Error("response written while holding the state lock")
	} else {
		w.a.mu.Unlock()
	}
	return w.ResponseRecorder.Write(b)
}

func TestResponsesReleaseStateLock(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "a", Enabled: true, Mux: Mux{Frequency: 1}}}
	for _, op := range [][2]string{{"GET", "/lineup.json"}, {"GET", "/api/channels"}, {"GET", "/api/status"}, {"PATCH", "/api/channels/a"},
		{"DELETE", "/api/channels/a/logo"}, {"DELETE", "/api/channels"}} {
		r := httptest.NewRequest(op[0], op[1], strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		w := lockCheckWriter{httptest.NewRecorder(), a, t}
		a.handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(op, w.Code)
		}
	}
}

func TestNullPacketsAreNotForwarded(t *testing.T) {
	var pat, pmt uint8
	f := newServiceFilter(1)
	f.Filter(append(packetize(0, patSection(7, [2]uint16{1, 256}), &pat), packetize(256, pmtSection(1, 0x1fff, 257), &pmt)...), nil)
	if out := f.Filter(append(esPacket(0x1fff), esPacket(257)...), nil); len(out) != tsPacketSize {
		t.Fatalf("forwarded %d packets", len(out)/tsPacketSize)
	}
}
