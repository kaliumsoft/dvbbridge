package main

// Tuner pool. A session owns one tuner locked to one multiplex and fans the
// full transport stream out to subscribers, so any number of channels on the
// same multiplex share a tuner. Background subscribers (the EPG grabber) are
// preempted when a viewer needs the tuner.

import (
	"context"
	"errors"
	"io"
	"log"
	"sync"
	"time"
)

var ErrNoTuner = errors.New("all tuners in use")

const subscriberQueueCapacity = 256

// tuneFunc tunes a device and returns the multiplex's transport stream.
type tuneFunc func(ctx context.Context, d Device, m Mux, lockTimeout time.Duration) (io.ReadCloser, error)

type Pool struct {
	mu        sync.Mutex
	slots     []*slot
	tune      tuneFunc
	linger    time.Duration
	onSection func([]byte) // EIT sections seen on any session
}

type slot struct {
	dev              Device
	sess             *session
	queueDisconnects uint64
	failed           bool // the last open or tune hit a device error
}

type session struct {
	pool        *Pool
	slot        *slot
	mux         Mux
	lockTimeout time.Duration
	ctx         context.Context
	cancel      context.CancelFunc
	subs        map[*Sub]bool
	ready, done chan struct{}
	err         error
	linger      *time.Timer
	started     time.Time
	inputBytes  uint64
	peakQueue   int
	signal      *SignalStatus
}

// Sub receives whole TS packets in chunks; C is closed when the session ends
// or the subscriber falls too far behind.
type Sub struct {
	C          chan []byte
	sess       *session
	background bool
	purpose    string
	readErr    error
	queueFull  bool // read after C closes
}

func NewPool(devs []Device, tune tuneFunc) *Pool {
	p := &Pool{tune: tune, linger: 3 * time.Second}
	for _, d := range devs {
		if d.Error == "" {
			p.slots = append(p.slots, &slot{dev: d})
		}
	}
	return p
}

func (p *Pool) Size() int { return len(p.slots) }

func (p *Pool) Acquire(ctx context.Context, m Mux, purpose string, lockTimeout time.Duration) (*Sub, error) {
	p.mu.Lock()
	background := purpose != "stream"
	s := p.sessionFor(m, background, lockTimeout)
	if s == nil {
		p.mu.Unlock()
		return nil, ErrNoTuner
	}
	sub := &Sub{C: make(chan []byte, subscriberQueueCapacity), sess: s, background: background, purpose: purpose}
	s.subs[sub] = true
	if s.linger != nil {
		s.linger.Stop()
		s.linger = nil
	}
	p.mu.Unlock()
	select {
	case <-s.ready:
		if s.err != nil {
			p.Release(sub)
			return nil, s.err
		}
		return sub, nil
	case <-ctx.Done():
		p.Release(sub)
		return nil, ctx.Err()
	}
}

// sessionFor must be called with p.mu held.
func (p *Pool) sessionFor(m Mux, background bool, lockTimeout time.Duration) *session {
	for _, sl := range p.slots {
		if s := sl.sess; s != nil && s.mux.Key() == m.Key() && s.ctx.Err() == nil {
			return s
		}
	}
	var target *slot
	// Try tuners whose last open failed only when no other tuner can serve.
	for _, failed := range []bool{false, true} {
		pick := func(ok func(*session) bool) {
			for _, sl := range p.slots {
				if target == nil && sl.failed == failed && ok(sl.sess) {
					target = sl
				}
			}
		}
		pick(func(s *session) bool { return s == nil || s.ctx.Err() != nil })
		pick(func(s *session) bool { return len(s.subs) == 0 }) // lingering
		if !background {
			pick(func(s *session) bool {
				for sub := range s.subs {
					if !sub.background {
						return false
					}
				}
				return true
			})
		}
	}
	if target == nil {
		return nil
	}
	prev := target.sess
	if prev != nil {
		prev.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{pool: p, slot: target, mux: m, lockTimeout: lockTimeout, ctx: ctx, cancel: cancel,
		subs: map[*Sub]bool{}, ready: make(chan struct{}), done: make(chan struct{})}
	target.sess = s
	go s.run(prev)
	return s
}

func (p *Pool) Release(sub *Sub) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := sub.sess
	delete(s.subs, sub)
	if len(s.subs) > 0 || s.ctx.Err() != nil {
		return
	}
	if sub.background || p.linger == 0 {
		s.cancel()
		return
	}
	// Keep the tuner briefly so a client that reconnects (Plex does) reuses it.
	s.linger = time.AfterFunc(p.linger, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(s.subs) == 0 {
			s.cancel()
		}
	})
}

type TunerStatus struct {
	Device
	Signal           *SignalStatus `json:"signal,omitempty"`
	Mux              *Mux          `json:"mux,omitempty"`
	Uses             []string      `json:"uses"`
	Viewers          int           `json:"viewers"`
	Busy             bool          `json:"busy"`
	InputBytes       uint64        `json:"inputBytes"`
	InputMbps        float64       `json:"inputMbps"`
	QueueChunks      int           `json:"queueChunks"`
	PeakQueueChunks  int           `json:"peakQueueChunks"`
	QueueCapacity    int           `json:"queueCapacity"`
	QueueDisconnects uint64        `json:"queueDisconnects"`
}

func (p *Pool) Status() []TunerStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []TunerStatus{}
	for _, sl := range p.slots {
		st := TunerStatus{Device: sl.dev, Uses: []string{}, QueueCapacity: subscriberQueueCapacity, QueueDisconnects: sl.queueDisconnects}
		if s := sl.sess; s != nil && s.ctx.Err() == nil {
			m := s.mux
			st.Mux, st.Busy = &m, true
			st.Signal = s.signal
			st.InputBytes, st.PeakQueueChunks = s.inputBytes, s.peakQueue
			if elapsed := time.Since(s.started).Seconds(); s.inputBytes > 0 && elapsed > 0 {
				st.InputMbps = float64(s.inputBytes) * 8 / elapsed / 1e6
			}
			uses := map[string]bool{}
			for sub := range s.subs {
				uses[sub.purpose] = true
				st.QueueChunks = max(st.QueueChunks, len(sub.C))
				if !sub.background {
					st.Viewers++
				}
			}
			for _, use := range []string{"stream", "epg", "scan"} {
				if uses[use] {
					st.Uses = append(st.Uses, use)
				}
			}
			if len(s.subs) == 0 {
				st.Uses = append(st.Uses, "reconnect")
			}
		}
		out = append(out, st)
	}
	return out
}

// StopIdle checks viewers under the same lock used to attach them.
func (p *Pool) StopIdle(adapter, frontend int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, sl := range p.slots {
		if sl.dev.Adapter != adapter || sl.dev.Frontend != frontend {
			continue
		}
		if s := sl.sess; s != nil && s.ctx.Err() == nil {
			for sub := range s.subs {
				if !sub.background {
					return errors.New("tuner has active viewers")
				}
			}
			s.cancel()
		}
		return nil
	}
	return errors.New("tuner not found")
}

func (s *session) run(prev *session) {
	defer close(s.done)
	if prev != nil {
		<-prev.done // the device must be released before reopening it
	}
	src, err := s.pool.tune(s.ctx, s.slot.dev, s.mux, s.lockTimeout)
	if s.ctx.Err() == nil {
		s.pool.mu.Lock()
		s.slot.failed = err != nil && !errors.Is(err, errNoLock)
		s.pool.mu.Unlock()
	}
	if err != nil {
		s.err = err
		s.cancel()
		close(s.ready)
		s.finish()
		return
	}
	s.pool.mu.Lock()
	s.started = time.Now()
	s.pool.mu.Unlock()
	close(s.ready)
	// Closing unblocks Read. OnceFunc makes every caller wait for the close,
	// so the device is free before s.done lets the next session open it.
	closeSrc := sync.OnceFunc(func() { src.Close() })
	context.AfterFunc(s.ctx, closeSrc)
	// Sample independently of transport reads, which may stall after lock loss.
	// Never hold the pool mutex while issuing device ioctls.
	if reader, ok := src.(interface{ Signal() SignalStatus }); ok {
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				if s.ctx.Err() != nil {
					return
				}
				sample := reader.Signal()
				s.pool.mu.Lock()
				s.signal = &sample
				s.pool.mu.Unlock()
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
		defer func() { <-done }()
	}
	eit := newSectionAssembler()
	var carry []byte
	buf := make([]byte, tsPacketSize*348)
	for {
		copy(buf, carry)
		n, err := src.Read(buf[len(carry):])
		if err != nil {
			if s.ctx.Err() == nil {
				s.pool.mu.Lock()
				for sub := range s.subs {
					sub.readErr = err
				}
				s.pool.mu.Unlock()
				log.Printf("%s on adapter%d: read: %v", s.mux, s.slot.dev.Adapter, err)
			}
			break
		}
		chunk := alignTS(buf[:len(carry)+n])
		whole := len(chunk) - len(chunk)%tsPacketSize
		carry = append(carry[:0], chunk[whole:]...)
		chunk = chunk[:whole]
		if len(chunk) == 0 {
			continue
		}
		if s.pool.onSection != nil {
			for i := 0; i < len(chunk); i += tsPacketSize {
				if p := chunk[i : i+tsPacketSize]; tsPID(p) == pidEIT {
					eit.Push(p, s.pool.onSection)
				}
			}
		}
		s.pool.mu.Lock()
		s.inputBytes += uint64(len(chunk))
		for sub := range s.subs {
			select {
			case sub.C <- append([]byte(nil), chunk...):
				s.peakQueue = max(s.peakQueue, len(sub.C))
			default: // the client cannot keep up; disconnect it
				s.peakQueue = cap(sub.C)
				s.slot.queueDisconnects++
				delete(s.subs, sub)
				sub.queueFull = true
				close(sub.C)
			}
		}
		s.pool.mu.Unlock()
	}
	s.cancel()
	closeSrc()
	s.finish()
}

func (s *session) finish() {
	s.pool.mu.Lock()
	defer s.pool.mu.Unlock()
	for sub := range s.subs {
		close(sub.C)
	}
	s.subs = map[*Sub]bool{}
	if s.slot.sess == s {
		s.slot.sess = nil
	}
}

// alignTS drops bytes before the first sync byte that starts a packet run.
func alignTS(b []byte) []byte {
	for i := 0; i < len(b); i++ {
		if b[i] == 0x47 && (i+tsPacketSize >= len(b) || b[i+tsPacketSize] == 0x47) {
			return b[i:]
		}
	}
	return nil
}

type tunedStream struct {
	fe   *frontend
	ts   *tsSource
	once sync.Once
}

func (t *tunedStream) Read(b []byte) (int, error) { return t.ts.Read(b) }
func (t *tunedStream) Close() error {
	t.once.Do(func() { t.ts.Close(); t.fe.Close() })
	return nil
}

func tuneDevice(ctx context.Context, d Device, m Mux, lockTimeout time.Duration) (io.ReadCloser, error) {
	start := time.Now()
	diagnostics.Debug("opening frontend", "device", d.path("frontend"), "mux", m.String(), "lock_timeout", lockTimeout)
	fe, err := openFrontend(d)
	if err != nil {
		return nil, err
	}
	if err := fe.Tune(m); err != nil {
		fe.Close()
		return nil, err
	}
	if err := fe.WaitLock(ctx, lockTimeout); err != nil {
		fe.Close()
		return nil, err
	}
	diagnostics.Info("signal locked", "device", d.path("frontend"), "mux", m.String(), "elapsed", time.Since(start))
	diagnostics.Debug("opening transport stream", "device", d.path("dvr"))
	ts, err := openTS(d)
	if err != nil {
		fe.Close()
		return nil, err
	}
	return &tunedStream{fe: fe, ts: ts}, nil
}
