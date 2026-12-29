package p2p

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

const (
	// noTunnelFor is how long there must have been no tunnel that answers before the others
	// are asked: most often it is back by then.
	noTunnelFor = 15 * time.Second
	// nearly over, a dial waits for it to end: the path layer's next may be 6 s away.
	nearly    = noTunnelFor / 2
	tunnelFor = 8 * time.Second // both ends may wait 3 s for observers that don't answer
	againFor  = 5 * time.Second // betterWay, and a Mac's route to each of two addresses
	dialFor   = 30 * time.Second
	// findFor leaves the far end's punchFor time to spare: the answer took a while.
	findFor = punchFor - 2*time.Second
)

// DialTimeout is for every way in turn: a courier other than the tunnel takes its time.
func (t *Transport) DialTimeout() time.Duration {
	if len(t.o.Others) == 0 {
		return tunnelFor + againFor
	}
	return dialFor
}

// Dial tries what there is now to find the far end by, but for what failed lately.
func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := t.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	peer, _ := linksettings.ParseP2PDial(endpoint, cfg.Credential, cfg.Settings) // checked
	n := t.o.Network()
	err := ErrNoTunnel
	for _, w := range t.ways(peer, n) {
		at := attempt{peer, w.name}
		if left := t.failures.wait(at, n); left > 0 {
			err = fmt.Errorf("p2p: no way opened by %s the last time: not tried for another %v", w.name, left.Round(time.Second))
			continue
		}
		var l transport.Link
		if l, err = w.open(ctx, peer, cfg); err == nil {
			t.failures.clear(peer)
			return l, nil
		}
		err = fmt.Errorf("p2p: by %s: %w", w.name, err)
		if errors.Is(ctx.Err(), context.Canceled) {
			break
		}
		switch {
		case errors.Is(err, ErrNoTunnel):
		case w.name == byTunnel && errors.Is(err, errAsking):
			unanswered := errors.Is(err, errUnanswered)
			t.failures.add(at, n, maxUnansweredWait, unanswered)
			if unanswered {
				t.failures.tunnel(peer, n, false) // the others' time counts from here
			}
		default:
			t.failures.add(at, n, maxWait, false)
			t.o.Log.Info("no p2p link opened", "to", peer, "err", redact.Error(err))
		}
	}
	return nil, err
}

const byTunnel = "the tunnel"

type way struct {
	name string
	open func(ctx context.Context, peer netip.Addr, cfg transport.DialConfig) (transport.Link, error)
}

// ways are those to find peer by now, in order.
func (t *Transport) ways(peer netip.Addr, n Network) []way {
	var out []way
	tunnel := t.hasTunnel(peer)
	if tunnel {
		out = append(out, way{byTunnel, func(ctx context.Context, peer netip.Addr, cfg transport.DialConfig) (transport.Link, error) {
			ctx, cancel := context.WithTimeout(ctx, tunnelFor)
			defer cancel()
			l, err := t.askBy(ctx, t.o.Tunnel, peer, cfg)
			if errors.Is(err, errAsking) && ctx.Err() != nil {
				err = fmt.Errorf("%w: %w", errUnanswered, err)
			}
			return l, err
		}})
	}
	if _, ok := t.memory.dialed(peer); ok {
		out = append(out, way{"the last way", t.again})
	}
	if tunnel && !t.failures.unanswered(peer, n) {
		t.failures.tunnel(peer, n, true)
		return out
	}
	left := func() time.Duration {
		if !t.o.TunnelMayCome(peer) {
			return 0
		}
		return noTunnelFor - t.failures.tunnel(peer, n, false)
	}
	if left() > nearly {
		return out
	}
	for i, c := range t.o.Others {
		if c.Ready(peer) {
			out = append(out, way{fmt.Sprint("courier ", i+1), func(ctx context.Context, peer netip.Addr, cfg transport.DialConfig) (transport.Link, error) {
				select {
				case <-time.After(left()):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if t.hasTunnel(peer) && !t.failures.unanswered(peer, n) {
					return nil, fmt.Errorf("%w a moment ago, and now there is", ErrNoTunnel)
				}
				return t.askBy(ctx, c, peer, cfg)
			}})
		}
	}
	return out
}

func (t *Transport) hasTunnel(peer netip.Addr) bool {
	return t.o.Tunnel != nil && t.o.Tunnel.Ready(peer)
}

var (
	// errAsking: the far end refused or didn't answer.
	errAsking = errors.New("asking the far end")
	// errUnanswered: the tunnel's first link is up, but a relay behind it may have lost
	// the far end.
	errUnanswered = errors.New("the tunnel brought no answer")
)

// askBy has the far end asked by c for a new way.
func (t *Transport) askBy(ctx context.Context, c Courier, peer netip.Addr, cfg transport.DialConfig) (transport.Link, error) {
	r := Request{}
	_, _ = rand.Read(r.Secret[:])
	d, err := t.startDialing(ctx, r.Secret[:], 0)
	if err != nil {
		return nil, err
	}
	r.Addrs = t.gather(ctx, d.s, d.observing)
	far, err := c.Ask(ctx, peer, r)
	if err != nil {
		_ = d.s.Close()
		return nil, fmt.Errorf("%w: %w", errAsking, err)
	}
	ctx, cancel := context.WithTimeout(ctx, findFor)
	defer cancel()
	return t.find(ctx, d, peer, offered(far.Addrs), cfg)
}

// again asks at the last way's far end, from the same port, as long as that end keeps
// it open.
func (t *Transport) again(ctx context.Context, peer netip.Addr, cfg transport.DialConfig) (transport.Link, error) {
	r, _ := t.memory.dialed(peer)
	ctx, cancel := context.WithTimeout(ctx, againFor)
	defer cancel()
	d, err := t.startDialing(ctx, r.Secret, r.Port)
	if err != nil {
		return nil, err
	}
	return t.find(ctx, d, peer, []netip.AddrPort{r.Far}, cfg)
}

// HandOver has the last way to peer go on under secret, which the far end knows as that of
// this machine's link: it asked there as nobody yet, and was let in since.
func (t *Transport) HandOver(peer netip.Addr, secret []byte) {
	if r, ok := t.memory.dialed(peer); ok {
		r.Secret = secret
		t.memory.setDialed(peer, r)
	}
}

func (t *Transport) startDialing(ctx context.Context, secret []byte, port uint16) (*dialing, error) {
	s, err := t.newSocket(ctx, port)
	if err != nil {
		return nil, err
	}
	d := &dialing{s: s, secret: secret, asker: t.udp.NewAsker(secret), observing: t.newObserving(), works: make(chan netip.AddrPort, 1), heard: make(chan netip.AddrPort, maxAllowed)}
	go d.read()
	return d, nil
}

// find asks at addrs until one of them answers. Without an error the link has d's
// socket, else it is closed.
func (t *Transport) find(ctx context.Context, d *dialing, peer netip.Addr, addrs []netip.AddrPort, cfg transport.DialConfig) (_ transport.Link, err error) {
	defer func() {
		if err != nil {
			_ = d.s.Close()
		}
	}()
	if ok, err := d.s.admit(ctx, addrs); err != nil && !ok {
		return nil, fmt.Errorf("the far end's addresses: %w", err)
	}
	ask := time.After(0)
	for {
		select {
		case to := <-d.works:
			t.o.Log.Debug("a p2p link opened", "to", to)
			t.memory.setDialed(peer, remembered{Secret: d.secret, Port: d.s.port(), Far: to})
			return t.udp.DialOn(d.s, net.UDPAddrFromAddrPort(to), transport.DialConfig{Credential: d.secret, Shaping: cfg.Shaping}), nil
		case <-ctx.Done():
			return nil, fmt.Errorf("no way opened to %d addresses: %w", len(addrs), ctx.Err())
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
	secret    []byte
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
	firstWait = 10 * time.Second // the note may only have got lost
	maxWait   = 30 * time.Minute
	// maxUnansweredWait is short, since the far end may be ready any moment, but keeps
	// clear of its maxRequests and spares this end's router.
	maxUnansweredWait = 2 * time.Minute
)

// failures space the attempts at a peer out, until the network changes.
type failures struct {
	mu       sync.Mutex
	of       map[attempt]failure
	noTunnel map[netip.Addr]noTunnel
}

type noTunnel struct {
	n     Network
	since time.Time
}

// attempt is at a peer by one of the ways: another may work where this one fails.
type attempt struct {
	peer netip.Addr
	way  string
}

type failure struct {
	n          Network
	wait       time.Duration
	until      time.Time
	unanswered bool
}

func (f *failures) wait(at attempt, n Network) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if last, ok := f.of[at]; ok && last.n == n {
		return time.Until(last.until)
	}
	return 0
}

// unanswered is whether the latest question by the tunnel was.
func (f *failures) unanswered(peer netip.Addr, n Network) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.of[attempt{peer, byTunnel}]
	return last.unanswered && last.n == n
}

func (f *failures) add(at attempt, n Network, longest time.Duration, unanswered bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	wait := firstWait
	if last, ok := f.of[at]; ok && last.n == n {
		wait = min(2*last.wait, longest)
	}
	if f.of == nil {
		f.of = map[attempt]failure{}
	}
	f.of[at] = failure{n, wait, time.Now().Add(wait), unanswered}
}

func (f *failures) clear(peer netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.DeleteFunc(f.of, func(at attempt, _ failure) bool { return at.peer == peer })
	delete(f.noTunnel, peer)
}

// tunnel notes whether there is one that answers, and returns for how long there has been
// none on this network.
func (f *failures) tunnel(peer netip.Addr, n Network, ready bool) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ready {
		delete(f.noTunnel, peer)
		return 0
	}
	last, ok := f.noTunnel[peer]
	if !ok || last.n != n {
		if f.noTunnel == nil {
			f.noTunnel = map[netip.Addr]noTunnel{}
		}
		last = noTunnel{n, time.Now()}
		f.noTunnel[peer] = last
	}
	return time.Since(last.since)
}
