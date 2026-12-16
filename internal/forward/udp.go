package forward

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultUDPIdle closes a UDP flow without datagrams for this long.
const DefaultUDPIdle = 60 * time.Second

const (
	udpQueue       = 64               // datagrams that wait while a flow dials
	udpDialTimeout = 30 * time.Second // as the TCP dial of a forward
)

// UDPRelay relays the datagrams of a local packet socket to a den port.
// Each source address is one flow with its own DatagramConn: replies go
// back to that source. The hub forwards and the CLI fallback use it.
type UDPRelay struct {
	PC   net.PacketConn
	Dial func(ctx context.Context) (DatagramConn, error)
	// Idle closes a flow without datagrams in either direction (0: DefaultUDPIdle).
	Idle    time.Duration
	In, Out *atomic.Int64      // optional byte counters: from and to the den
	OnFlow  func()             // optional: called for each new flow
	OnDrop  func(src net.Addr) // optional: called when a flow ends
	// Accept is optional: false drops the datagrams of a new source (no flow).
	Accept func(src net.Addr) bool
	Log    *slog.Logger // optional

	dropped atomic.Int64
	mu      sync.Mutex
	flows   map[string]*udpFlow
	wg      sync.WaitGroup
}

type udpFlow struct {
	key    string
	src    net.Addr
	queue  chan []byte
	last   atomic.Int64 // unix nanoseconds of the last datagram
	ctx    context.Context
	cancel context.CancelFunc
}

// Flows is the number of open flows.
func (r *UDPRelay) Flows() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.flows)
}

// Dropped counts the datagrams that did not fit the queue of a dialing flow.
func (r *UDPRelay) Dropped() int64 { return r.dropped.Load() }

// Serve relays until PC closes or ctx ends, then closes every flow.
func (r *UDPRelay) Serve(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if r.Log == nil {
		r.Log = slog.Default()
	}
	r.mu.Lock()
	r.flows = map[string]*udpFlow{}
	r.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { _ = r.PC.Close() })
	defer stop()
	r.wg.Add(1)
	go r.watchIdle(ctx)

	buf := make([]byte, MaxDatagram+1)
	for {
		n, src, err := r.PC.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				break
			}
			// For example ICMP errors on some systems: read again.
			r.Log.Debug("udp read", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Millisecond):
			}
			continue
		}
		if n > MaxDatagram {
			r.dropped.Add(1)
			continue
		}
		fl := r.flow(ctx, src)
		if fl == nil {
			r.dropped.Add(1)
			continue
		}
		fl.last.Store(time.Now().UnixNano())
		select {
		case fl.queue <- append([]byte(nil), buf[:n]...):
		default:
			r.dropped.Add(1)
		}
	}
	cancel()
	r.mu.Lock()
	for _, fl := range r.flows {
		fl.cancel()
	}
	r.mu.Unlock()
	r.wg.Wait()
}

// flow returns the flow of src, and starts a new one when it has none. It
// returns nil when Accept refuses a new source.
func (r *UDPRelay) flow(ctx context.Context, src net.Addr) *udpFlow {
	key := src.String()
	r.mu.Lock()
	defer r.mu.Unlock()
	if fl := r.flows[key]; fl != nil {
		return fl
	}
	if r.Accept != nil && !r.Accept(src) {
		return nil
	}
	fl := &udpFlow{key: key, src: src, queue: make(chan []byte, udpQueue)}
	fl.ctx, fl.cancel = context.WithCancel(ctx)
	fl.last.Store(time.Now().UnixNano())
	r.flows[key] = fl
	if r.OnFlow != nil {
		r.OnFlow()
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.run(fl)
	}()
	return fl
}

func (r *UDPRelay) drop(fl *udpFlow) {
	fl.cancel()
	r.mu.Lock()
	current := r.flows[fl.key] == fl
	if current {
		delete(r.flows, fl.key)
	}
	r.mu.Unlock()
	if current && r.OnDrop != nil {
		r.OnDrop(fl.src)
	}
}

// run dials the flow, then copies datagrams both ways until the flow ends.
func (r *UDPRelay) run(fl *udpFlow) {
	defer r.drop(fl)
	dctx, cancel := context.WithTimeout(fl.ctx, udpDialTimeout)
	conn, err := r.Dial(dctx)
	cancel()
	if err != nil {
		r.Log.Debug("dial a UDP flow", "src", fl.key, "err", err)
		return
	}
	stop := context.AfterFunc(fl.ctx, func() { _ = conn.Close() })
	defer stop()
	defer conn.Close()

	replies := make(chan struct{})
	go func() {
		defer close(replies)
		defer fl.cancel()
		buf := make([]byte, MaxDatagram)
		for {
			n, err := conn.ReadDatagram(buf)
			if err != nil {
				return
			}
			fl.last.Store(time.Now().UnixNano())
			if _, err := r.PC.WriteTo(buf[:n], fl.src); err != nil && errors.Is(err, net.ErrClosed) {
				return
			}
			if r.In != nil {
				r.In.Add(int64(n))
			}
		}
	}()
	defer func() { _ = conn.Close(); <-replies }()
	for {
		select {
		case <-fl.ctx.Done():
			return
		case d := <-fl.queue:
			if err := conn.WriteDatagram(d); err != nil {
				return
			}
			if r.Out != nil {
				r.Out.Add(int64(len(d)))
			}
		}
	}
}

// watchIdle closes flows without datagrams for Idle; it ticks every Idle/4.
func (r *UDPRelay) watchIdle(ctx context.Context) {
	defer r.wg.Done()
	idle := r.Idle
	if idle <= 0 {
		idle = DefaultUDPIdle
	}
	t := time.NewTicker(max(idle/4, 10*time.Millisecond))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			cut := now.Add(-idle).UnixNano()
			r.mu.Lock()
			for _, fl := range r.flows {
				if fl.last.Load() < cut {
					fl.cancel()
				}
			}
			r.mu.Unlock()
		}
	}
}
