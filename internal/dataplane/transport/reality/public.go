package reality

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// This file is the gate's side of reality behind a shared listener.

var _ transport.StreamRoutable = (*Transport)(nil)

func (t *Transport) Target(settings []byte) (netip.AddrPort, error) {
	ls, err := parseListen(settings)
	return ls.target, err
}

// ListenStream checks the target as Listen does and keeps what REALITY learned
// of its records for the workers: a worker's sandbox can neither verify the target
// nor, in a guest space, reach it.
func (t *Transport) ListenStream(ctx context.Context, settings []byte, listen func() (net.Listener, error), sr transport.StreamRouter) (transport.StreamListener, error) {
	r, ok := sr.(*router)
	if !ok || r.t != t {
		return nil, fmt.Errorf("reality: a public listener routes with this transport's own router, not a %T", sr)
	}
	ls, err := parseListen(settings)
	if err != nil {
		return nil, err
	}
	if err := t.checkTarget(ctx, ls); err != nil {
		return nil, err
	}
	records, err := learnedRecords(upstreamRecords{}, ls.target.String(), ls.names)
	if err != nil {
		return nil, err
	}
	// The gate and the workers are one binary, so plain JSON does.
	learned, err := json.Marshal(records)
	if err != nil {
		return nil, fmt.Errorf("reality: the target's records: %w", err)
	}
	ln, err := listen()
	if err != nil {
		return nil, fmt.Errorf("reality: %w", err)
	}
	return &publicListener{Listener: ln, r: r, settings: ls, learned: learned, doorway: newDoorway(t, ls.target)}, nil
}

// learnedRecords may be called only once detect succeeded.
func learnedRecords(store recordsStore, dest string, names map[string]bool) (map[string][]int, error) {
	out := map[string][]int{}
	for name := range names {
		for alpn := range detectedALPNs {
			key := recordsKey(dest, name, alpn)
			v, _ := store.load(key)
			lens, ok := v.([]int)
			if !ok || !validRecords(lens) {
				return nil, fmt.Errorf("reality: target %s: the records learned under %q: %v", dest, key, v)
			}
			out[key] = lens
		}
	}
	return out, nil
}

type publicListener struct {
	net.Listener
	r        *router
	settings listenSettings
	learned  []byte // learnedRecords
	doorway  *doorway
}

var _ transport.StreamListener = (*publicListener)(nil)

func (pl *publicListener) Camouflage() transport.Camouflage { return targetSplice{pl.doorway} }

func (pl *publicListener) Close() error {
	err := pl.Listener.Close()
	pl.doorway.close()
	return err
}

// RouteStream decides a connection as a standalone listener does, then hands over
// what authenticates with the target connection dialled at accept. A read deadline
// on conn (the gate's bound) passing before the hello was whole leaves the
// connection spliced to the target, which can then end it as the site would.
func (pl *publicListener) RouteStream(conn net.Conn, serves func(transport.Identity) bool, waiting func()) (transport.StreamHandoff, transport.StreamVerdict) {
	var (
		peer    transport.Identity
		verdict = transport.StreamUnknown
	)
	p, d := pl.doorway.decide(conn, func(record []byte) bool {
		_, peer, verdict = pl.r.check.check(pl.settings, record, pl.r.lookup, serves)
		return verdict == transport.StreamRouted
	}, waiting)
	switch d {
	case boundClosed:
		return transport.StreamHandoff{}, transport.StreamBoundClosed
	case turnedAway:
		if verdict == transport.StreamRouted {
			verdict = transport.StreamUnknown // bytes past its hello: not a dialer
		}
		return transport.StreamHandoff{Peer: peer}, verdict
	}
	pl.doorway.live.untrack(conn, p.target)
	return transport.StreamHandoff{Peer: peer, Conn: conn, Consumed: p.record, Target: p.target, TargetRead: p.held, Learned: pl.learned}, transport.StreamRouted
}

type targetSplice struct{ g *doorway }

func (targetSplice) Datagram([]byte, net.Addr) {}

func (c targetSplice) Stream(conn net.Conn, consumed []byte) { c.g.turnAway(conn, consumed) }
