package main

// Guide store fed by EIT sections from every tuner session, plus a
// background grabber that visits each multiplex while tuners are idle.

import (
	"context"
	"encoding/binary"
	"log"
	"sort"
	"sync"
	"time"
)

type EPG struct {
	mu     sync.Mutex
	events map[string]map[int64]Event // channel key -> start unix -> event
	seen   map[eitSectionID]uint32    // last CRC per section, to skip repeats
	dirty  bool
}

type eitSectionID struct {
	table, number   uint8
	sid, tsid, onid uint16
}

func NewEPG() *EPG {
	return &EPG{events: map[string]map[int64]Event{}, seen: map[eitSectionID]uint32{}}
}

// AddSection is safe to call from many sessions at once.
func (e *EPG) AddSection(s []byte) {
	if len(s) < 18 || s[0] < 0x4E || s[0] > 0x6F {
		return
	}
	id := eitSectionID{table: s[0], number: s[6], sid: binary.BigEndian.Uint16(s[3:]),
		tsid: binary.BigEndian.Uint16(s[8:]), onid: binary.BigEndian.Uint16(s[10:])}
	crc := binary.BigEndian.Uint32(s[len(s)-4:])
	e.mu.Lock()
	if e.seen[id] == crc {
		e.mu.Unlock()
		return
	}
	e.seen[id] = crc
	e.mu.Unlock()
	key, evs := parseEIT(s)
	e.Add(key, evs)
}

func (e *EPG) Add(key string, evs []Event) {
	if len(evs) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.events[key]
	if m == nil {
		m = map[int64]Event{}
		e.events[key] = m
	}
	for _, ev := range evs {
		for start, old := range m { // a reschedule replaces overlapping entries
			if start != ev.Start.Unix() && old.Start.Before(ev.Stop) && ev.Start.Before(old.Stop) {
				delete(m, start)
			}
		}
		if old, ok := m[ev.Start.Unix()]; ok && old.Title == ev.Title && len(old.Desc) > len(ev.Desc) {
			ev.Desc = old.Desc // p/f tables may carry a shorter text than the schedule
		}
		m[ev.Start.Unix()] = ev
	}
	e.dirty = true
}

func (e *EPG) Events(key string) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Event, 0, len(e.events[key]))
	for _, ev := range e.events[key] {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

func (e *EPG) Count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, m := range e.events {
		n += len(m)
	}
	return n
}

func (e *EPG) Prune(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	kept := map[string]bool{}
	for key, m := range e.events {
		hasLive := false
		for start, ev := range m {
			if ev.Stop.Before(now.Add(-2 * time.Hour)) {
				delete(m, start)
				e.dirty = true
			} else {
				hasLive = true
			}
		}
		if hasLive {
			kept[key] = true
		}
		if len(m) == 0 {
			delete(e.events, key)
		}
	}
	for id := range e.seen {
		if !kept[channelKey(id.onid, id.tsid, id.sid)] {
			delete(e.seen, id)
		}
	}
}

// Snapshot returns a copy for saving and clears the dirty flag, or nil and
// false when nothing changed.
func (e *EPG) Snapshot() (map[string][]Event, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.dirty {
		return nil, false
	}
	out := map[string][]Event{}
	for key, m := range e.events {
		for _, ev := range m {
			out[key] = append(out[key], ev)
		}
	}
	e.dirty = false
	return out, true
}

// MarkDirty makes the next save retry after a failed write.
func (e *EPG) MarkDirty() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dirty = true
}

func (e *EPG) Load(data map[string][]Event) {
	for key, evs := range data {
		e.Add(key, evs)
	}
	e.mu.Lock()
	e.dirty = false
	e.mu.Unlock()
}

// epgLoop tunes each multiplex in turn on spare tuners. Viewers preempt it.
func (a *App) epgLoop(ctx context.Context, interval time.Duration) {
	wait := 20 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = interval
		muxes := a.muxes()
		if len(muxes) == 0 { // no channels yet; sweep soon after the first scan
			wait = min(interval, time.Minute)
		}
		for _, m := range muxes {
			if ctx.Err() != nil {
				return
			}
			sub, err := a.pool.Acquire(ctx, m, "epg", 4*time.Second)
			if err != nil {
				continue
			}
			before := a.epg.Count()
			timeout := time.After(90 * time.Second)
		drain:
			for {
				select {
				case _, ok := <-sub.C:
					if !ok {
						break drain
					}
				case <-timeout:
					break drain
				case <-ctx.Done():
					break drain
				}
			}
			a.pool.Release(sub)
			log.Printf("guide: %s, %d events (%+d)", m, a.epg.Count(), a.epg.Count()-before)
		}
	}
}
