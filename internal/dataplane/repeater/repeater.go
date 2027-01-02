package repeater

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

const (
	keep   = time.Second
	queued = 32
)

// Way is the adapter of the local network and the machine's addresses on it; one that isn't
// valid leaves its family out.
type Way struct {
	Interface ifbind.Interface
	IPv4      netip.Addr
	// LinkLocal is the IPv6 one.
	LinkLocal netip.Addr
}

type Options struct {
	Way func() (Way, error)
	// Control, if set, has a socket go around the tunnel, besides its binding to the adapter.
	Control func(network, address string, c syscall.RawConn) error
	Log     *slog.Logger
}

// Repeater sends from a goroutine of its own.
type Repeater struct {
	o       Options
	packets chan broadcast
	closing chan struct{}
	closed  sync.WaitGroup
	once    sync.Once
}

type broadcast struct {
	packet   []byte
	networks []netip.Prefix
}

func New(o Options) *Repeater {
	r := &Repeater{o: o, packets: make(chan broadcast, queued), closing: make(chan struct{})}
	r.closed.Go(r.run)
	return r
}

// Repeat never waits, and keeps nothing of p, a whole IP packet. It goes out only where this
// machine's address is in one of networks.
func (r *Repeater) Repeat(p []byte, networks []netip.Prefix) {
	select {
	case r.packets <- broadcast{slices.Clone(p), networks}:
	default:
	}
}

func (r *Repeater) Close() error {
	r.once.Do(func() { close(r.closing) })
	r.closed.Wait()
	return nil
}

func (r *Repeater) run() {
	var s sockets
	var until time.Time
	for {
		select {
		case <-r.closing:
			s.close()
			return
		case b := <-r.packets:
			if now := time.Now(); now.After(until) {
				s.close()
				var err error
				if s, err = r.open(); err != nil {
					r.o.Log.Debug("broadcasts aren't repeated to the local network", "err", err)
				}
				until = now.Add(keep)
			}
			if err := s.send(b); err != nil {
				r.o.Log.Debug("repeating a broadcast to the local network failed", "err", err)
			}
		}
	}
}

// sockets are one for each family that the local network has.
type sockets struct {
	way      Way
	ip4, ip6 net.PacketConn
}

// open may fail for one family alone.
func (r *Repeater) open() (s sockets, err error) {
	if s.way, err = r.o.Way(); err != nil {
		return sockets{}, err
	}
	var err4, err6 error
	if s.way.IPv4.IsValid() {
		s.ip4, err4 = r.listen("ip4", s.way.IPv4.String(), s.way.Interface)
	}
	if s.way.LinkLocal.IsValid() {
		s.ip6, err6 = r.listen("ip6", s.zoned(s.way.LinkLocal).String(), s.way.Interface)
	}
	return s, errors.Join(err4, err6)
}

func (s *sockets) zoned(a netip.Addr) *net.IPAddr {
	return &net.IPAddr{IP: a.AsSlice(), Zone: s.way.Interface.Name}
}

// listen opens a socket that takes whole packets, of protocol 255, which nobody sends here.
func (r *Repeater) listen(family, address string, ifc ifbind.Interface) (net.PacketConn, error) {
	bind := ifbind.Control(func(netip.Addr) (ifbind.Interface, error) { return ifc, nil })
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		if r.o.Control != nil {
			if err := r.o.Control(network, address, c); err != nil {
				return err
			}
		}
		if err := bind(network, address, c); err != nil {
			return err
		}
		var serr error
		if err := c.Control(func(fd uintptr) { serr = setOptions(fd, network == "ip6", ifc.Index) }); err != nil {
			return err
		}
		return serr
	}}
	return lc.ListenPacket(context.Background(), family+":255", address)
}

func (s *sockets) send(b broadcast) error {
	p := b.packet
	_, dst, ok := packet.Addresses(p)
	if !ok || !slices.ContainsFunc(b.networks, func(n netip.Prefix) bool { return n.Contains(s.way.IPv4) }) {
		return nil
	}
	if dst.IsMulticast() && !dst.IsLinkLocalMulticast() {
		p[ttlAt(p)] = 1 // a router would pass it on, which the kill switch refuses
	}
	switch {
	case dst.Is4() && s.ip4 != nil:
		checksum.SetSource(p, s.way.IPv4)
		_, err := s.ip4.WriteTo(p, &net.IPAddr{IP: dst.AsSlice()})
		return err
	case dst.Is6() && s.ip6 != nil:
		checksum.SetSource(p, s.way.LinkLocal)
		to := &net.IPAddr{IP: dst.AsSlice()}
		if dst.IsLinkLocalMulticast() { // Windows refuses a zone for a wider group
			to = s.zoned(dst)
		}
		_, err := s.ip6.WriteTo(p, to)
		return err
	}
	return nil
}

func ttlAt(p []byte) int {
	if p[0]>>4 == 6 {
		return 7
	}
	return 8
}

func (s *sockets) close() {
	for _, c := range []net.PacketConn{s.ip4, s.ip6} {
		if c != nil {
			_ = c.Close()
		}
	}
	*s = sockets{}
}
