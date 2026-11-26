package main

// Linux DVB API v5 access through raw ioctls, so the binary needs neither
// cgo nor libdvbv5. Layouts verified against <linux/dvb/frontend.h> and
// <linux/dvb/dmx.h>; the ioctl encoding below is the generic one used by
// amd64, arm and arm64.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	iocWrite = 1
	iocRead  = 2

	sysDVBT  = 3
	sysDVBT2 = 16

	dtvTune             = 1
	dtvClear            = 2
	dtvFrequency        = 3
	dtvModulation       = 4
	dtvBandwidthHz      = 5
	dtvInversion        = 6
	dtvInnerFEC         = 9
	dtvDeliverySystem   = 17
	dtvCodeRateHP       = 36
	dtvCodeRateLP       = 37
	dtvGuardInterval    = 38
	dtvTransmissionMode = 39
	dtvHierarchy        = 40
	dtvStreamID         = 42

	qamAuto              = 6
	fecAuto              = 9
	guardIntervalAuto    = 4
	transmissionModeAuto = 2
	hierarchyAuto        = 4
	inversionAuto        = 2
	noStreamIDFilter     = ^uint32(0)

	feHasLock = 0x10

	dmxOutTSTap       = 2
	dmxPESOther       = 20
	dmxImmediateStart = 4
	pidFullTS         = 0x2000
)

// struct dtv_property is packed: cmd(4) reserved(12) union(48+ptr) result(4).
const dtvPropertySize = 68 + unsafe.Sizeof(uintptr(0))

type dtvProperties struct {
	num   uint32
	props unsafe.Pointer
}

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | 'o'<<8 | nr }

var (
	feGetInfo        = ioc(iocRead, 61, 168)
	feReadStatus     = ioc(iocRead, 69, 4)
	feSetProperty    = ioc(iocWrite, 82, unsafe.Sizeof(dtvProperties{}))
	dmxSetPESFilter  = ioc(iocWrite, 44, 20)
	dmxSetBufferSize = ioc(0, 45, 0)
)

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer, val uintptr) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	cerr := rc.Control(func(fd uintptr) {
		for {
			a := val
			if arg != nil {
				a = uintptr(arg)
			}
			_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, a)
			if errno != syscall.EINTR {
				return
			}
		}
	})
	if cerr != nil {
		return cerr
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// Mux identifies one terrestrial multiplex (a tunable frequency).
type Mux struct {
	Modulation string `json:"modulation,omitempty"` // AUTO, QPSK, 16QAM, 64QAM, 256QAM
	FEC        string `json:"fec,omitempty"`        // AUTO or code rate, e.g. 2/3
	Frequency  uint32 `json:"frequency"`            // Hz
	System     string `json:"system"`               // "DVB-T" or "DVB-T2"
	Bandwidth  uint32 `json:"bandwidth"`            // Hz
	PLP        *uint8 `json:"plp,omitempty"`        // DVB-T2 physical layer pipe
}

// Values from linux/dvb/frontend.h. Empty fields retain automatic detection.
var muxModulations = map[string]uint32{"": qamAuto, "AUTO": qamAuto, "QPSK": 0, "16QAM": 1, "64QAM": 3, "256QAM": 5}
var muxFECs = map[string]uint32{"": fecAuto, "AUTO": fecAuto, "1/2": 1, "2/3": 2, "3/4": 3, "4/5": 4, "5/6": 5, "7/8": 7, "3/5": 10}

func (m Mux) tuningCodes() (uint32, uint32, error) {
	modulation, ok := muxModulations[m.Modulation]
	if !ok {
		return 0, 0, fmt.Errorf("invalid modulation %q", m.Modulation)
	}
	if m.System == "DVB-T" && m.Modulation == "256QAM" {
		return 0, 0, fmt.Errorf("256QAM requires DVB-T2")
	}
	fec, ok := muxFECs[m.FEC]
	if !ok {
		return 0, 0, fmt.Errorf("invalid FEC %q", m.FEC)
	}
	if m.System == "DVB-T" && (m.FEC == "3/5" || m.FEC == "4/5") {
		return 0, 0, fmt.Errorf("FEC %s requires DVB-T2", m.FEC)
	}
	if m.System == "DVB-T2" && m.FEC == "7/8" {
		return 0, 0, fmt.Errorf("FEC 7/8 requires DVB-T")
	}
	return modulation, fec, nil
}

func (m Mux) bandwidth() uint32 {
	if m.Bandwidth == 0 {
		return 8_000_000
	}
	return m.Bandwidth
}

func (m Mux) streamID() uint32 {
	if m.System == "DVB-T2" && m.PLP != nil {
		return uint32(*m.PLP)
	}
	return noStreamIDFilter
}

func (m Mux) Key() string {
	return fmt.Sprintf("%s/%d/%d/%d", m.System, m.Frequency, m.bandwidth(), m.streamID())
}

func (m Mux) String() string {
	label := fmt.Sprintf("%s %.3f MHz", m.System, float64(m.Frequency)/1e6)
	if m.PLP != nil {
		label += fmt.Sprintf(" PLP %d", *m.PLP)
	}
	return label
}

// Device is one DVB frontend found under /dev/dvb.
type Device struct {
	Adapter  int    `json:"adapter"`
	Frontend int    `json:"frontend"`
	Name     string `json:"name"`
	Error    string `json:"error,omitempty"`
}

func (d Device) path(node string) string {
	return fmt.Sprintf("/dev/dvb/adapter%d/%s%d", d.Adapter, node, d.Frontend)
}

func devError(err error) string {
	if errors.Is(err, os.ErrPermission) {
		return "permission denied: add this user to the 'video' group"
	}
	return err.Error()
}

// detectDevices opens each frontend read-only, which is allowed even while
// another process (or our own pool) holds it for tuning.
func detectDevices() []Device {
	paths, _ := filepath.Glob("/dev/dvb/adapter*/frontend*")
	out := []Device{}
	for _, p := range paths {
		var d Device
		if _, err := fmt.Sscanf(p, "/dev/dvb/adapter%d/frontend%d", &d.Adapter, &d.Frontend); err != nil {
			continue
		}
		f, err := os.OpenFile(p, os.O_RDONLY, 0)
		if err != nil {
			d.Error = devError(err)
			out = append(out, d)
			continue
		}
		var info [168]byte
		if err := ioctl(f, feGetInfo, unsafe.Pointer(&info), 0); err != nil {
			d.Error = "FE_GET_INFO: " + err.Error()
		} else {
			d.Name = strings.TrimRight(string(info[:128]), "\x00")
		}
		f.Close()
		out = append(out, d)
	}
	return out
}

type frontend struct{ f *os.File }

func openFrontend(d Device) (*frontend, error) {
	f, err := os.OpenFile(d.path("frontend"), os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open frontend: %s", devError(err))
	}
	return &frontend{f}, nil
}

func (fe *frontend) Close() error { return fe.f.Close() }

func (fe *frontend) setProps(kv ...[2]uint32) error {
	buf := make([]byte, int(dtvPropertySize)*len(kv))
	for i, p := range kv {
		o := i * int(dtvPropertySize)
		binary.NativeEndian.PutUint32(buf[o:], p[0])
		binary.NativeEndian.PutUint32(buf[o+16:], p[1])
	}
	ps := dtvProperties{num: uint32(len(kv)), props: unsafe.Pointer(&buf[0])}
	err := ioctl(fe.f, feSetProperty, unsafe.Pointer(&ps), 0)
	runtime.KeepAlive(buf)
	return err
}

func (fe *frontend) Tune(m Mux) error {
	props, err := m.tuneProperties()
	if err != nil {
		return err
	}
	if err := fe.setProps([2]uint32{dtvClear, 0}); err != nil {
		return fmt.Errorf("DTV_CLEAR: %w", err)
	}
	if err := fe.setProps(props...); err != nil {
		return fmt.Errorf("tune %s: %w", m, err)
	}
	return nil
}

func (m Mux) tuneProperties() ([][2]uint32, error) {
	modulation, fec, err := m.tuningCodes()
	if err != nil {
		return nil, err
	}

	sys := uint32(sysDVBT)
	if m.System == "DVB-T2" {
		sys = sysDVBT2
	}
	props := [][2]uint32{
		{dtvDeliverySystem, sys},
		{dtvFrequency, m.Frequency},
		{dtvBandwidthHz, m.bandwidth()},
		{dtvInversion, inversionAuto},
		{dtvModulation, modulation},
		{dtvCodeRateHP, fec},
		{dtvCodeRateLP, fecAuto},
		{dtvTransmissionMode, transmissionModeAuto},
		{dtvGuardInterval, guardIntervalAuto},
		{dtvHierarchy, hierarchyAuto},
	}
	if sys == sysDVBT2 {
		props = append(props, [2]uint32{dtvInnerFEC, fec}, [2]uint32{dtvStreamID, m.streamID()})
	}
	props = append(props, [2]uint32{dtvTune, 0})
	return props, nil
}

func (fe *frontend) Status() (uint32, error) {
	var st uint32
	err := ioctl(fe.f, feReadStatus, unsafe.Pointer(&st), 0)
	return st, err
}

func (fe *frontend) WaitLock(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var previous uint32
	first := true
	for {
		st, err := fe.Status()
		if err != nil {
			return fmt.Errorf("FE_READ_STATUS: %w", err)
		}
		if first || st != previous {
			diagnostics.Debug("frontend status changed", "device", fe.f.Name(), "status", fmt.Sprintf("0x%02x", st))
			previous, first = st, false
		}
		if st&feHasLock != 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errNoLock
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

var errNoLock = errors.New("no signal lock")

// tsSource delivers the whole multiplex from the DVR device.
type tsSource struct{ demux, dvr *os.File }

func openTS(d Device) (*tsSource, error) {
	dvr, err := os.OpenFile(d.path("dvr"), os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open dvr: %s", devError(err))
	}
	// Room for ~1s of a full 32 Mbit/s multiplex; avoids overflows on GC pauses.
	_ = ioctl(dvr, dmxSetBufferSize, nil, 4<<20)
	demux, err := os.OpenFile(d.path("demux"), os.O_RDWR, 0)
	if err != nil {
		dvr.Close()
		return nil, fmt.Errorf("open demux: %s", devError(err))
	}
	var p [20]byte
	binary.NativeEndian.PutUint16(p[0:], pidFullTS)
	binary.NativeEndian.PutUint32(p[8:], dmxOutTSTap)
	binary.NativeEndian.PutUint32(p[12:], dmxPESOther)
	binary.NativeEndian.PutUint32(p[16:], dmxImmediateStart)
	if err := ioctl(demux, dmxSetPESFilter, unsafe.Pointer(&p), 0); err != nil {
		demux.Close()
		dvr.Close()
		return nil, fmt.Errorf("DMX_SET_PES_FILTER: %w", err)
	}
	return &tsSource{demux, dvr}, nil
}

// Read returns whole 188-byte packets. Buffer overflows are reported by the
// kernel as EOVERFLOW once and are skipped.
func (s *tsSource) Read(b []byte) (int, error) {
	for {
		n, err := s.dvr.Read(b)
		if err != nil && errors.Is(err, syscall.EOVERFLOW) {
			continue
		}
		return n, err
	}
}

func (s *tsSource) Close() error {
	s.demux.Close()
	return s.dvr.Close()
}
