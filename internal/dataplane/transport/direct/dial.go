package direct

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

// Dial does one whole attempt, or refuses at once while the last ones' failures
// are fresh.
func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := t.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	peer, err := decodeSettings(cfg.Settings)
	if err != nil {
		return nil, err
	}
	n := t.o.Network()
	if left := t.failures.wait(peer, n); left > 0 {
		return nil, fmt.Errorf("direct: no way opened the last time: not tried for another %v", left.Round(time.Second))
	}
	l, err := t.dial(ctx, peer, cfg)
	switch {
	case err == nil:
		t.failures.clear(peer)
	case errors.Is(err, ErrNoTunnel), errors.Is(ctx.Err(), context.Canceled):
	default:
		t.failures.add(peer, n)
	}
	return l, err
}

func (t *Transport) dial(ctx context.Context, peer netip.Addr, cfg transport.DialConfig) (_ transport.Link, err error) {
	s, err := t.newSocket(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = s.Close()
		}
	}()
	r := Request{}
	_, _ = rand.Read(r.Secret[:])
	d := &dialing{s: s, asker: t.udp.NewAsker(r.Secret[:]), observing: t.newObserving(), works: make(chan netip.AddrPort, 1)}
	go d.read()
	r.Addrs = t.gather(ctx, s, d.observing)
	far, err := t.o.Ask(ctx, peer, r)
	if err != nil {
		return nil, fmt.Errorf("direct: asking the far end: %w", err)
	}
	addrs := offered(far.Addrs)
	if ok, err := s.admit(ctx, addrs); err != nil && !ok {
		return nil, fmt.Errorf("direct: the far end's addresses: %w", err)
	}
	d.add(addrs...)
	for {
		d.ask()
		select {
		case to := <-d.works:
			t.o.Log.Debug("a direct way opened", "to", to)
			return t.udp.DialOn(s, net.UDPAddrFromAddrPort(to), transport.DialConfig{Credential: r.Secret[:], Shaping: cfg.Shaping}), nil
		case <-ctx.Done():
			return nil, fmt.Errorf("direct: no way opened, %d of our addresses to %d: %w", len(r.Addrs), len(addrs), ctx.Err())
		case <-time.After(often()):
		}
	}
}

// dialing is an attempt until a way works: one that a question went and its answer
// came back by.
type dialing struct {
	s         *socket
	asker     *udp.Asker
	observing *observing
	works     chan netip.AddrPort

	mu sync.Mutex
	to []netip.AddrPort
}

func (d *dialing) add(addrs ...netip.AddrPort) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range addrs {
		if len(d.to) < maxAllowed && !slices.Contains(d.to, a) {
			d.to = append(d.to, a)
		}
	}
}

func (d *dialing) ask() {
	d.mu.Lock()
	to := slices.Clone(d.to)
	d.mu.Unlock()
	for _, a := range to {
		d.askOne(a)
	}
}

func (d *dialing) askOne(a netip.AddrPort) {
	_ = d.s.WriteBatch([][]byte{d.asker.Question(a)}, net.UDPAddrFromAddrPort(a))
}

// read is the socket's reader until a way works; the link reads it from then on.
func (d *dialing) read() {
	pause := time.Millisecond
	for {
		ds, err := d.s.ReadBatch()
		if err != nil {
			var netErr net.Error
			if errors.Is(err, net.ErrClosed) || !errors.As(err, &netErr) {
				return
			}
			// e.g. an ICMP error surfacing on the socket
			select {
			case <-d.s.ctx.Done():
				return
			case <-time.After(pause):
			}
			pause = min(2*pause, 100*time.Millisecond)
			continue
		}
		for _, dg := range ds {
			to, _, ok := d.asker.Answer(dg.B)
			switch from := addrPort(dg.From); {
			case to.IsValid():
				d.works <- to
				return
			case ok:
				// The far end, from an address it may not know of.
				d.add(from)
				d.askOne(from)
			default:
				d.observing.Datagram(dg.B, dg.From)
			}
		}
	}
}

const (
	firstWait = time.Minute
	maxWait   = 30 * time.Minute
)

// failures space the attempts at a peer out, until the network changes.
type failures struct {
	mu sync.Mutex
	of map[netip.Addr]failure
}

type failure struct {
	n     Network
	wait  time.Duration
	until time.Time
}

func (f *failures) wait(peer netip.Addr, n Network) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if last, ok := f.of[peer]; ok && last.n == n {
		return time.Until(last.until)
	}
	return 0
}

func (f *failures) add(peer netip.Addr, n Network) {
	f.mu.Lock()
	defer f.mu.Unlock()
	wait := firstWait
	if last, ok := f.of[peer]; ok && last.n == n {
		wait = min(2*last.wait, maxWait)
	}
	if f.of == nil {
		f.of = map[netip.Addr]failure{}
	}
	f.of[peer] = failure{n, wait, time.Now().Add(wait)}
}

func (f *failures) clear(peer netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.of, peer)
}
