package main

import (
	"encoding/binary"
	"runtime"
	"time"
	"unsafe"
)

// SignalLevel preserves the driver's scale; relative readings are not dB.
type SignalLevel struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

type SignalStatus struct {
	SampledAt     time.Time    `json:"sampledAt"`
	Locked        *bool        `json:"locked"`
	Strength      *SignalLevel `json:"strength"`
	CNR           *SignalLevel `json:"cnr"`
	PreErrorBits  *uint64      `json:"preErrorBits"`
	PreTotalBits  *uint64      `json:"preTotalBits"`
	PostErrorBits *uint64      `json:"postErrorBits"`
	PostTotalBits *uint64      `json:"postTotalBits"`
	ErrorBlocks   *uint64      `json:"errorBlocks"`
	TotalBlocks   *uint64      `json:"totalBlocks"`
}

func (t *tunedStream) Signal() SignalStatus {
	return readSignal(func(req uintptr, arg unsafe.Pointer) error {
		return ioctl(t.fe.f, req, arg, 0)
	})
}

// Read properties separately so one unsupported statistic cannot hide others.
// Packed dtv_stats values are unaligned, including on ARMv6: decode as bytes.
func readSignal(read func(uintptr, unsafe.Pointer) error) SignalStatus {
	s := SignalStatus{SampledAt: time.Now()}
	var status uint32
	if read(feReadStatus, unsafe.Pointer(&status)) == nil {
		locked := status&feHasLock != 0
		s.Locked = &locked
	}
	for cmd := uint32(62); cmd <= 69; cmd++ { // DTV_STAT_SIGNAL_STRENGTH .. TOTAL_BLOCK_COUNT
		buf := make([]byte, int(dtvPropertySize))
		binary.NativeEndian.PutUint32(buf, cmd)
		ps := dtvProperties{num: 1, props: unsafe.Pointer(&buf[0])}
		err := read(ioc(iocRead, 83, unsafe.Sizeof(ps)), unsafe.Pointer(&ps))
		runtime.KeepAlive(buf)
		if err != nil || binary.NativeEndian.Uint32(buf[len(buf)-4:]) != 0 || buf[16] == 0 || buf[16] > 4 {
			continue
		}
		scale, value := buf[17], binary.NativeEndian.Uint64(buf[18:26])
		if cmd <= 63 {
			var level *SignalLevel
			switch scale {
			case 1: // FE_SCALE_DECIBEL, signed milli-dB
				unit := "dB"
				if cmd == 62 {
					unit = "dBm"
				}
				level = &SignalLevel{float64(int64(value)) / 1000, unit}
			case 2: // FE_SCALE_RELATIVE, 0 .. 65535
				if value <= 65535 {
					level = &SignalLevel{float64(value) * 100 / 65535, "%"}
				}
			}
			if cmd == 62 {
				s.Strength = level
			} else {
				s.CNR = level
			}
		} else if scale == 3 { // FE_SCALE_COUNTER
			fields := []**uint64{&s.PreErrorBits, &s.PreTotalBits, &s.PostErrorBits, &s.PostTotalBits, &s.ErrorBlocks, &s.TotalBlocks}
			*fields[cmd-64] = &value
		}
	}
	return s
}
