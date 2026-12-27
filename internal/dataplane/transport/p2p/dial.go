package p2p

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
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// Dial does one whole attempt, or refuses at once while the last ones' failures
// are fresh.
func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := t.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	peer, _ := linksettings.ParseP2PDial(endpoint, cfg.Credential, cfg.Settings) // checked
	n := t.o.Network()
	if left := t.failures.wait(peer, n); left > 0 {
		return nil, fmt.Errorf("p2p: no way opened the last time: not tried for another %v", left.Round(time.Second))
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
	d := &dialing{s: s, asker: t.udp.NewAsker(r.Secret[:]), observing: t.newObserving(), works: make(chan netip.AddrPort, 1), heard: make(chan netip.AddrPort, maxAllowed)}
	go d.read()
	r.Addrs = t.gather(ctx, s, d.observing)
	far, err := t.o.Ask(ctx, peer, r)
	if err != nil {
		return nil, fmt.Errorf("p2p: asking the far end: %w", err)
	}
	addrs := offered(far.Addrs)
	if ok, err := s.admit(ctx, addrs); err != nil && !ok {
		return nil, fmt.Errorf("p2p: the far end's addresses: %w", err)
	}
	ask := time.After(0)
	for {
		select {
		case to := <-d.works:
			t.o.Log.Debug("a p2p link opened", "to", to)
			return t.udp.DialOn(s, net.UDPAddrFromAddrPort(to), transport.DialConfig{Credential: r.Secret[:], Shaping: cfg.Shaping}), nil
		case <-ctx.Done():
			return nil, fmt.Errorf("p2p: no way opened, %d of our addresses to %d: %w", len(r.Addrs), len(addrs), ctx.Err())
		case from := <-d.heard:
			// The far end, from an address it may not know of.
			if len(addrs) < maxAllowed && !slices.Contains(addrs, from) {
				addrs = append(addrs, from)
				d.ask(from)
			}
		case <-ask:
			for _, a := range addrs {
				d.ask(a)
			}
			ask = time.After(often())
		}
	}
}

// dialing is an attempt until a way works: one that a question went and its answer
// came back by, from the same address if there is such a one.
type dialing struct {
	s         *socket
	asker     *udp.Asker
	observing *observing
	works     chan netip.AddrPort
	heard     chan netip.AddrPort // where packets that prove the secret came from
	oneWay    time.Time           // the first answer from elsewhere than its question went; read's
}

// betterWay is how long a way whose answers come from another address waits for one
// to that address. Nothing the far end sends keeps its NAT's port open for the first:
// an operator's that turns packets around to its own customers forgets it in seconds.
// A Mac lays a route to that address first.
const betterWay = 2 * time.Second

func (d *dialing) ask(a netip.AddrPort) {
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
			from := addrPort(dg.From)
			switch {
			case to.IsValid() && (to == from || !d.oneWay.IsZero() && time.Since(d.oneWay) > betterWay):
				d.works <- to
				return
			case ok:
				if to.IsValid() && d.oneWay.IsZero() {
					d.oneWay = time.Now()
				}
				select {
				case d.heard <- from:
				default: // it goes on sending
				}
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
