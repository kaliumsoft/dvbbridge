package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestScanYieldsToPlayback(t *testing.T) {
	started := make(chan Device, 4)
	p := NewPool([]Device{{Adapter: 0}, {Adapter: 1}}, func(_ context.Context, d Device, _ Mux, _ time.Duration) (io.ReadCloser, error) {
		r, _ := io.Pipe()
		started <- d
		return r, nil
	})
	p.linger = 0
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	viewer, err := p.Acquire(ctx, Mux{Frequency: 1}, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release(viewer)
	<-started
	a := &App{pool: p}
	scanCtx, stopScan := context.WithCancel(ctx)
	defer stopScan()
	result := make(chan error, 1)
	go func() {
		_, _, err := a.scanMuxes(scanCtx, []Mux{{Frequency: 2}})
		result <- err
	}()
	select {
	case d := <-started:
		if d.Adapter != 1 {
			t.Fatalf("scan used occupied adapter: %+v", d)
		}
	case <-ctx.Done():
		t.Fatal("scan did not use spare adapter")
	}
	other, err := p.Acquire(ctx, Mux{Frequency: 3}, "stream", time.Second)
	if err != nil {
		t.Fatalf("playback could not preempt scan: %v", err)
	}
	defer p.Release(other)
	select {
	case <-viewer.C:
		t.Fatal("scan disconnected existing playback")
	default:
	}
	select {
	case err := <-result:
		t.Fatalf("interrupted scan finished instead of waiting: %v", err)
	case <-time.After(1100 * time.Millisecond):
	}
	stopScan()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("scan cancellation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("scan did not abort while waiting for a spare adapter")
	}
}

func TestEmptyInitialScanKernelHint(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, tuneErr := range []error{errNoLock, errors.New("frontend initialization failed")} {
			a := testApp(t)
			if existing {
				a.state.Channels = []Channel{{ID: "1.2.3"}}
			}
			a.pool = NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
				return nil, tuneErr
			})
			a.runScan(context.Background())
			if got := strings.Contains(a.scan.Error, "sudo journalctl -k -b"); got == existing {
				t.Fatalf("existing=%v error=%v: unexpected scan message %q", existing, tuneErr, a.scan.Error)
			}
			if tuneErr != errNoLock && !strings.Contains(a.scan.Error, tuneErr.Error()) {
				t.Fatalf("lost initialization error: %q", a.scan.Error)
			}
		}
	}
}
