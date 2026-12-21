package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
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
