package main

// MPEG-TS packet handling and the PSI/SI tables dvbbridge needs:
// PAT, PMT, SDT, NIT (logical channel numbers) and EIT (guide).

import (
	"encoding/binary"
	"fmt"
	"time"
)

const (
	tsPacketSize = 188
	pidPAT       = 0x00
	pidNIT       = 0x10
	pidSDT       = 0x11
	pidEIT       = 0x12
)

func tsPID(p []byte) uint16 { return uint16(p[1]&0x1f)<<8 | uint16(p[2]) }
func tsPUSI(p []byte) bool  { return p[1]&0x40 != 0 }

func tsPayload(p []byte) []byte {
	if p[1]&0x80 != 0 { // transport error
		return nil
	}
	switch (p[3] >> 4) & 3 {
	case 1:
		return p[4:]
	case 3:
		off := 5 + int(p[4])
		if off >= tsPacketSize {
			return nil
		}
		return p[off:]
	}
	return nil
}

var crcTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return
}()

// crc32MPEG is the CRC used by PSI/SI sections.
func crc32MPEG(b []byte) uint32 {
	c := ^uint32(0)
	for _, x := range b {
		c = c<<8 ^ crcTable[byte(c>>24)^x]
	}
	return c
}

// sectionAssembler rebuilds long-form sections from one PID's packets and
// emits only those whose CRC is valid.
type sectionAssembler struct {
	buf     []byte
	started bool
	cc      int
}

func newSectionAssembler() *sectionAssembler { return &sectionAssembler{cc: -1} }

func (a *sectionAssembler) Push(p []byte, emit func([]byte)) {
	pl := tsPayload(p)
	if pl == nil {
		return
	}
	cc := int(p[3] & 0x0f)
	if a.cc >= 0 && cc != (a.cc+1)&0x0f && cc != a.cc {
		a.started, a.buf = false, a.buf[:0]
	}
	a.cc = cc
	if tsPUSI(p) {
		ptr := int(pl[0])
		if 1+ptr > len(pl) {
			a.started, a.buf = false, a.buf[:0]
			return
		}
		if a.started {
			a.buf = append(a.buf, pl[1:1+ptr]...)
			a.flush(emit)
		}
		a.buf = append(a.buf[:0], pl[1+ptr:]...)
		a.started = true
	} else if a.started {
		a.buf = append(a.buf, pl...)
	}
	a.flush(emit)
}

func (a *sectionAssembler) flush(emit func([]byte)) {
	for a.started && len(a.buf) >= 3 {
		if a.buf[0] == 0xff { // stuffing until the next unit start
			a.started, a.buf = false, a.buf[:0]
			return
		}
		n := 3 + int(binary.BigEndian.Uint16(a.buf[1:])&0x0fff)
		if len(a.buf) < n {
			return
		}
		if a.buf[1]&0x80 != 0 && n >= 12 && crc32MPEG(a.buf[:n]) == 0 {
			emit(append([]byte(nil), a.buf[:n]...))
		}
		a.buf = append(a.buf[:0], a.buf[n:]...)
	}
}

// sectionHeader fields common to long-form sections.
type sectionHeader struct {
	Table, Version, Number, Last uint8
	Ext                          uint16 // tsid / program / service id
}

func parseHeader(s []byte) sectionHeader {
	return sectionHeader{Table: s[0], Ext: binary.BigEndian.Uint16(s[3:]), Version: (s[5] >> 1) & 0x1f, Number: s[6], Last: s[7]}
}

// sectionSet tracks which section numbers of a table version have arrived.
type sectionSet struct {
	version int
	seen    map[uint8]bool
	last    uint8
}

func (s *sectionSet) Add(h sectionHeader) (isNew bool) {
	if s.seen == nil || s.version != int(h.Version) {
		s.version, s.seen = int(h.Version), map[uint8]bool{}
	}
	s.last = h.Last
	if s.seen[h.Number] {
		return false
	}
	s.seen[h.Number] = true
	return true
}

func (s *sectionSet) Complete() bool {
	if s.seen == nil {
		return false
	}
	for i := 0; i <= int(s.last); i++ {
		if !s.seen[uint8(i)] {
			return false
		}
	}
	return true
}

// parsePAT returns service id -> PMT pid (program 0, the NIT, is skipped).
func parsePAT(s []byte) map[uint16]uint16 {
	m := map[uint16]uint16{}
	for i := 8; i+4 <= len(s)-4; i += 4 {
		prog := binary.BigEndian.Uint16(s[i:])
		if prog != 0 {
			m[prog] = binary.BigEndian.Uint16(s[i+2:]) & 0x1fff
		}
	}
	return m
}

// parsePMT returns the PCR pid and every elementary stream pid.
func parsePMT(s []byte) (pcr uint16, es []uint16) {
	if len(s) < 16 {
		return 0, nil
	}
	pcr = binary.BigEndian.Uint16(s[8:]) & 0x1fff
	i := 12 + int(binary.BigEndian.Uint16(s[10:])&0x0fff)
	for i+5 <= len(s)-4 {
		es = append(es, binary.BigEndian.Uint16(s[i+1:])&0x1fff)
		i += 5 + int(binary.BigEndian.Uint16(s[i+3:])&0x0fff)
	}
	return pcr, es
}

type sdtService struct {
	SID       uint16
	Type      uint8
	Name      string
	Provider  string
	Encrypted bool
}

// parseSDT reads an SDT-actual section (table 0x42).
func parseSDT(s []byte) (tsid, onid uint16, out []sdtService) {
	if len(s) < 15 {
		return
	}
	tsid, onid = binary.BigEndian.Uint16(s[3:]), binary.BigEndian.Uint16(s[8:])
	for i := 11; i+5 <= len(s)-4; {
		svc := sdtService{SID: binary.BigEndian.Uint16(s[i:]), Encrypted: s[i+3]&0x10 != 0}
		dl := int(binary.BigEndian.Uint16(s[i+3:]) & 0x0fff)
		end := min(i+5+dl, len(s)-4)
		forDescriptors(s[i+5:end], func(tag byte, d []byte) {
			if tag != 0x48 || len(d) < 3 {
				return
			}
			svc.Type = d[0]
			pl := int(d[1])
			if 2+pl >= len(d) {
				return
			}
			svc.Provider = dvbString(d[2 : 2+pl])
			nl := int(d[2+pl])
			if 3+pl+nl <= len(d) {
				svc.Name = dvbString(d[3+pl : 3+pl+nl])
			}
		})
		out = append(out, svc)
		i = end
	}
	return
}

// parseNITLCN extracts logical channel numbers (EACEM descriptor 0x83, used
// in Spain) keyed by {onid, tsid, sid}.
func parseNITLCN(s []byte) map[[3]uint16]uint16 {
	out := map[[3]uint16]uint16{}
	if len(s) < 16 {
		return out
	}
	i := 10 + int(binary.BigEndian.Uint16(s[8:])&0x0fff)
	if i+2 > len(s)-4 {
		return out
	}
	i += 2 // transport_stream_loop_length
	for i+6 <= len(s)-4 {
		tsid, onid := binary.BigEndian.Uint16(s[i:]), binary.BigEndian.Uint16(s[i+2:])
		dl := int(binary.BigEndian.Uint16(s[i+4:]) & 0x0fff)
		end := min(i+6+dl, len(s)-4)
		forDescriptors(s[i+6:end], func(tag byte, d []byte) {
			if tag != 0x83 {
				return
			}
			for j := 0; j+4 <= len(d); j += 4 {
				sid := binary.BigEndian.Uint16(d[j:])
				lcn := binary.BigEndian.Uint16(d[j+2:]) & 0x03ff
				if lcn != 0 {
					out[[3]uint16{onid, tsid, sid}] = lcn
				}
			}
		})
		i = end
	}
	return out
}

func forDescriptors(b []byte, fn func(tag byte, d []byte)) {
	for i := 0; i+2 <= len(b); {
		l := int(b[i+1])
		if i+2+l > len(b) {
			return
		}
		fn(b[i], b[i+2:i+2+l])
		i += 2 + l
	}
}

// Event is one guide entry.
type Event struct {
	Start      time.Time `json:"start"`
	Stop       time.Time `json:"stop"`
	Title      string    `json:"title"`
	Desc       string    `json:"desc,omitempty"`
	Lang       string    `json:"lang,omitempty"`
	Categories []string  `json:"categories,omitempty"`
}

var contentGenres = [16]string{1: "Movie", 2: "News", 3: "Game show", 4: "Sports", 5: "Children", 6: "Music", 7: "Arts", 8: "Social", 9: "Education", 10: "Leisure"}

// parseEIT reads any EIT table (0x4E..0x6F). Channel key is onid.tsid.sid.
func parseEIT(s []byte) (key string, events []Event) {
	if len(s) < 18 {
		return "", nil
	}
	sid, tsid, onid := binary.BigEndian.Uint16(s[3:]), binary.BigEndian.Uint16(s[8:]), binary.BigEndian.Uint16(s[10:])
	key = channelKey(onid, tsid, sid)
	for i := 14; i+12 <= len(s)-4; {
		start, ok := mjdTime(s[i+2 : i+7])
		dur := bcdDuration(s[i+7 : i+10])
		dl := int(binary.BigEndian.Uint16(s[i+10:]) & 0x0fff)
		end := min(i+12+dl, len(s)-4)
		ev := Event{Start: start, Stop: start.Add(dur)}
		var ext []byte
		forDescriptors(s[i+12:end], func(tag byte, d []byte) {
			switch tag {
			case 0x4D: // short event
				if len(d) < 5 {
					return
				}
				ev.Lang = string(d[:3])
				nl := int(d[3])
				if 4+nl > len(d) {
					return
				}
				ev.Title = dvbString(d[4 : 4+nl])
				if 5+nl <= len(d) {
					tl := int(d[4+nl])
					if 5+nl+tl <= len(d) {
						ev.Desc = dvbString(d[5+nl : 5+nl+tl])
					}
				}
			case 0x4E: // extended event; text fragments are concatenated raw
				if len(d) < 6 {
					return
				}
				il := int(d[4])
				if 6+il > len(d) {
					return
				}
				tl := int(d[5+il])
				if 6+il+tl <= len(d) {
					t := d[6+il : 6+il+tl]
					// Each fragment may repeat the charset prefix; keep only the first.
					if len(ext) > 0 && len(t) > 0 && t[0] < 0x20 {
						skip := 1
						if t[0] == 0x10 {
							skip = 3
						}
						t = t[min(skip, len(t)):]
					}
					ext = append(ext, t...)
				}
			case 0x54: // content
				for j := 0; j+2 <= len(d); j += 2 {
					if g := contentGenres[d[j]>>4]; g != "" {
						ev.Categories = append(ev.Categories, g)
					}
				}
			}
		})
		if len(ext) > 0 {
			if long := dvbString(ext); len(long) > len(ev.Desc) {
				ev.Desc = long
			}
		}
		if ok && dur > 0 && ev.Title != "" {
			events = append(events, ev)
		}
		i = end
	}
	return key, events
}

func channelKey(onid, tsid, sid uint16) string { return fmt.Sprintf("%d.%d.%d", onid, tsid, sid) }

func bcd(b byte) int { return int(b>>4)*10 + int(b&0x0f) }

func mjdTime(b []byte) (time.Time, bool) {
	if b[0] == 0xff && b[1] == 0xff {
		return time.Time{}, false
	}
	mjd := int64(binary.BigEndian.Uint16(b))
	secs := (mjd-40587)*86400 + int64(bcd(b[2])*3600+bcd(b[3])*60+bcd(b[4]))
	return time.Unix(secs, 0).UTC(), true
}

func bcdDuration(b []byte) time.Duration {
	return time.Duration(bcd(b[0])*3600+bcd(b[1])*60+bcd(b[2])) * time.Second
}

// serviceFilter turns a full multiplex into a single-program stream: only
// the service's PMT, PCR and elementary streams pass, and the PAT is
// replaced with one that lists just this service.
type serviceFilter struct {
	sid      uint16
	pmtPID   uint16
	pass     map[uint16]bool
	pat, pmt *sectionAssembler
	patPkt   []byte
	patCC    uint8
	tables   sectionSet
	found    bool
	media    bool
}

func newServiceFilter(sid uint16) *serviceFilter {
	return &serviceFilter{sid: sid, pmtPID: 0xffff, pass: map[uint16]bool{}, pat: newSectionAssembler(), pmt: newSectionAssembler()}
}

func (f *serviceFilter) Filter(in, out []byte) []byte {
	f.media = false
	for i := 0; i+tsPacketSize <= len(in); i += tsPacketSize {
		p := in[i : i+tsPacketSize]
		if p[0] != 0x47 {
			continue
		}
		switch pid := tsPID(p); {
		case pid == pidPAT:
			f.pat.Push(p, func(s []byte) {
				if s[0] != 0 || s[5]&1 == 0 {
					return
				}
				h := parseHeader(s)
				if f.tables.version != int(h.Version) {
					f.found = false
				}
				f.tables.Add(h)
				if pmt, ok := parsePAT(s)[f.sid]; ok {
					f.found = true
					if pmt != f.pmtPID {
						f.pmtPID, f.pass = pmt, map[uint16]bool{}
						f.pmt = newSectionAssembler()
					}
					f.patPkt = buildPAT(h.Ext, h.Version, f.sid, pmt)
				} else if !f.found && f.tables.Complete() {
					f.patPkt = nil
					f.pmtPID = 0xffff
					f.pass = nil
				}
			})
			if tsPUSI(p) && f.patPkt != nil {
				f.patPkt[3] = 0x10 | f.patCC&0x0f
				f.patCC++
				out = append(out, f.patPkt...)
			}
		case pid == f.pmtPID:
			f.pmt.Push(p, func(s []byte) {
				if s[0] != 2 || s[5]&1 == 0 || parseHeader(s).Ext != f.sid {
					return
				}
				pcr, es := parsePMT(s)
				f.pass = map[uint16]bool{pcr: false} // Clock-only packets do not indicate media progress.
				for _, e := range es {
					f.pass[e] = true
				}
				delete(f.pass, 0x1fff) // null packets; as a PCR PID it means "no PCR"
			})
			out = append(out, p...)
		default:
			media, ok := f.pass[pid]
			if !ok {
				continue
			}
			if media && tsPayload(p) != nil {
				f.media = true
			}
			out = append(out, p...)
		}
	}
	return out
}

func buildPAT(tsid uint16, version uint8, sid, pmt uint16) []byte {
	sec := []byte{0x00, 0xB0, 13, byte(tsid >> 8), byte(tsid), 0xC1 | version<<1, 0, 0,
		byte(sid >> 8), byte(sid), 0xE0 | byte(pmt>>8), byte(pmt)}
	sec = binary.BigEndian.AppendUint32(sec, crc32MPEG(sec))
	pkt := make([]byte, tsPacketSize)
	for i := range pkt {
		pkt[i] = 0xff
	}
	pkt[0], pkt[1], pkt[2], pkt[3], pkt[4] = 0x47, 0x40, 0x00, 0x10, 0x00
	copy(pkt[5:], sec)
	return pkt
}
