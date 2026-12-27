package blobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A node that answers for direct ways alone, as a device does.
func TestDirectWaysAreAskedForAndAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		r := DirectRequest{Secret: [32]byte{1, 2, 31: 3}, Addrs: []netip.AddrPort{
			netip.MustParseAddrPort("192.0.2.1:40000"), netip.MustParseAddrPort("[2001:db8::1]:40000"), netip.MustParseAddrPort("10.0.0.7:40001")}}
		want := []netip.AddrPort{netip.MustParseAddrPort("198.51.100.4:1025")}
		var asks []netmap.NodeID
		var refuse error
		data, ref := geoip(t, "ru", "192.0.2.0/24")
		answering := node{addr: overlay(1)}
		answering.Service = NewOnNet(Options{Store: newMemStore(data), Limits: fast, Log: slog.New(slog.DiscardHandler),
			Answers: []Answer{AnswerDirect(func(_ context.Context, from netmap.NodeID, got DirectRequest) ([]netip.AddrPort, error) {
				asks = append(asks, from)
				if got.Secret != r.Secret || !slices.Equal(got.Addrs, []netip.AddrPort{r.Addrs[0], r.Addrs[2]}) {
					t.Errorf("asked %v", got.Addrs)
				}
				return want, refuse
			})}}, Net{Listen: tn.Listen, Dial: tn.Dial})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); answering.Run(ctx) }()
		defer func() { cancel(); <-done }()
		asking, stranger := startNode(t, tn, 2, newMemStore(), fast), startNode(t, tn, 20, newMemStore(), fast)
		p := answering.plan([]netmap.BlobRef{ref})
		p.Map = newMapSpace(t).build(t, 7)
		answering.Update(p)
		asking.Update(asking.plan(nil, answering))
		stranger.Update(stranger.plan(nil, answering))
		waitServing(t, tn, answering, ref)

		if a, err := asking.AskDirect(t.Context(), answering.addr, r); err != nil || !slices.Equal(a, want) {
			t.Errorf("answered %v, %v", a, err)
		}
		if !slices.Equal(asks, []netmap.NodeID{{2}}) {
			t.Errorf("asked by %v", asks)
		}
		refuse = errors.New("no link")
		if _, err := asking.AskDirect(t.Context(), answering.addr, r); !errors.Is(err, errDirectRefused) {
			t.Errorf("refused: %v", err)
		}
		asks, refuse = nil, nil
		if _, err := stranger.AskDirect(t.Context(), answering.addr, r); err == nil || len(asks) > 0 {
			t.Errorf("a stranger asked: %v, %v", asks, err)
		}
		if _, err := asking.AskDirect(t.Context(), netip.MustParseAddr("192.0.2.9"), r); !errors.Is(err, errNoSource) {
			t.Errorf("one that is no peer: %v", err)
		}

		// It holds a list and runs a map, and hands out neither.
		for kind, q := range map[string][requestSize]byte{
			"a list": request{sha256: ref.SHA256}.encode(), "the map": mapRequest{}.encode(), "news": watchRequest{}.encode(),
		} {
			conn, err := tn.Dial(t.Context(), asking.addr, netip.AddrPortFrom(answering.addr, Port))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(q[:]); err != nil {
				t.Fatal(err)
			}
			if got, _ := io.ReadAll(conn); !slices.Equal(got, []byte{byte(statusBadRequest)}) {
				t.Errorf("asked for %s, a device sent %d bytes", kind, len(got))
			}
			_ = conn.Close()
		}
	})
}

// Nothing goes to another device for a list or about maps: a phone would wake for it.
func TestDevicesAreAskedForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		s := newMapSpace(t)
		device := startMapNode(t, tn, 1, false, s.build(t, 1))
		asked := 0
		tn.Fake(t, netip.AddrPortFrom(overlay(2), Port), func(net.Conn) { asked++ })
		server := startMapNode(t, tn, 3, true, s.build(t, 2), 1)
		_, ref := geoip(t, "ru", "192.0.2.0/24")
		device.plan.Want = []netmap.BlobRef{ref}
		device.plan.Peers = []Peer{{ID: netmap.NodeID{2}, Addrs: []netip.Addr{overlay(2)}, Device: true}, {ID: netmap.NodeID{3}, Addrs: []netip.Addr{server.addr}}}
		device.Update(device.plan)
		device.MapVersionHeard(netmap.NodeID{2}, 2) // the other device has a newer map
		bubble.Pass(time.Hour)
		if asked != 0 {
			t.Errorf("the other device was asked %d times", asked)
		}
		if !slices.Equal(device.takes(), []uint64{2}) {
			t.Errorf("took the maps %v, want the server's", device.takes())
		}
	})
}
