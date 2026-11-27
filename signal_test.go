package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unsafe"
)

type signalTestStream struct{ *io.PipeReader }

func (s signalTestStream) Signal() SignalStatus {
	locked := false
	return SignalStatus{SampledAt: time.Now(), Locked: &locked}
}

func TestPoolSamplesSignalWithoutTransportData(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	p := NewPool([]Device{{}}, func(context.Context, Device, Mux, time.Duration) (io.ReadCloser, error) {
		return signalTestStream{r}, nil
	})
	p.linger = 0
	sub, err := p.Acquire(context.Background(), Mux{Frequency: 490000000}, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release(sub)
	deadline := time.Now().Add(4 * time.Second)
	var first time.Time
	for {
		st := p.Status()[0]
		if st.Signal != nil {
			if st.InputBytes != 0 || st.Signal.Locked == nil || *st.Signal.Locked {
				t.Fatalf("unexpected signal status: %+v", st)
			}
			if first.IsZero() {
				first = st.Signal.SampledAt
			} else if st.Signal.SampledAt.After(first) {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("signal did not refresh while transport read was blocked")
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.Release(sub)
	select {
	case <-sub.sess.done:
	case <-time.After(time.Second):
		t.Fatal("signal sampler prevented tuner release")
	}
	if st := p.Status()[0]; st.Signal != nil || st.Busy {
		t.Fatalf("idle tuner retained signal readings: %+v", st)
	}
}

func TestSignalReadings(t *testing.T) {
	s := readSignal(func(req uintptr, arg unsafe.Pointer) error {
		if req == feReadStatus {
			*(*uint32)(arg) = feHasLock
			return nil
		}
		ps := (*dtvProperties)(arg)
		buf := unsafe.Slice((*byte)(ps.props), int(dtvPropertySize))
		cmd := binary.NativeEndian.Uint32(buf)
		buf[16] = 1
		var value uint64
		switch cmd {
		case 62:
			buf[17] = 1
			signed := int64(-57375)
			value = uint64(signed)
		case 63:
			buf[17], value = 2, 65535
		case 64:
			return errors.New("unsupported property")
		case 65:
			buf[17], value = 3, 123456789
		case 66:
			buf[17] = 0 // temporarily unavailable
		case 67:
			buf[16] = 0
		case 68:
			buf[17], value = 3, 0 // zero is a valid measurement
		case 69:
			buf[17], value = 3, 321
		}
		binary.NativeEndian.PutUint64(buf[18:26], value)
		return nil
	})
	if s.Locked == nil || !*s.Locked || s.SampledAt.IsZero() {
		t.Fatalf("missing lock/time: %+v", s)
	}
	if s.Strength == nil || s.Strength.Value != -57.375 || s.Strength.Unit != "dBm" {
		t.Fatalf("strength: %+v", s.Strength)
	}
	if s.CNR == nil || s.CNR.Value != 100 || s.CNR.Unit != "%" {
		t.Fatalf("CNR: %+v", s.CNR)
	}
	if s.PreErrorBits != nil || s.PostErrorBits != nil || s.PostTotalBits != nil ||
		s.PreTotalBits == nil || *s.PreTotalBits != 123456789 ||
		s.ErrorBlocks == nil || *s.ErrorBlocks != 0 || s.TotalBlocks == nil || *s.TotalBlocks != 321 {
		t.Fatalf("counters: %+v", s)
	}
}

func TestSignalUnavailableAndNoLock(t *testing.T) {
	s := readSignal(func(uintptr, unsafe.Pointer) error { return errors.New("unsupported") })
	b, err := json.Marshal(s)
	if err != nil || !strings.Contains(string(b), `"locked":null`) || !strings.Contains(string(b), `"strength":null`) {
		t.Fatalf("unsupported readings must be null: %s, %v", b, err)
	}
	s = readSignal(func(req uintptr, arg unsafe.Pointer) error {
		if req == feReadStatus {
			*(*uint32)(arg) = 0
			return nil
		}
		return errors.New("unsupported")
	})
	if s.Locked == nil || *s.Locked {
		t.Fatalf("no lock must differ from unsupported: %+v", s)
	}
}
