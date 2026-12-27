package blobs

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestDirectWaysAreAskedForAndAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		server, device, stranger := startNode(t, tn, 1, newMemStore(), fast), startNode(t, tn, 2, newMemStore(), fast), startNode(t, tn, 20, newMemStore(), fast)
		server.Update(server.plan(nil))
		device.Update(device.plan(nil, server))
		stranger.Update(stranger.plan(nil, server))
		soon(t, "the server listening", func() bool { return tn.Listener(netip.AddrPortFrom(server.addr, Port)) != nil })

		r := direct.Request{Secret: [32]byte{1, 2, 31: 3}, Addrs: []netip.AddrPort{
			netip.MustParseAddrPort("192.0.2.1:40000"), netip.MustParseAddrPort("[2001:db8::1]:40000"), netip.MustParseAddrPort("10.0.0.7:40001")}}
		if _, err := device.AskDirect(t.Context(), server.addr, r); !errors.Is(err, errDirectRefused) {
			t.Errorf("a server that opens none: %v", err)
		}
		want := direct.Answer{Addrs: []netip.AddrPort{netip.MustParseAddrPort("198.51.100.4:1025")}}
		var asks []netmap.NodeID
		var refuse error
		server.answerDirect = func(_ context.Context, from netmap.NodeID, got direct.Request) (direct.Answer, error) {
			asks = append(asks, from)
			if got.Secret != r.Secret || !slices.Equal(got.Addrs, []netip.AddrPort{r.Addrs[0], r.Addrs[2]}) {
				t.Errorf("asked %v", got.Addrs)
			}
			return want, refuse
		}
		if a, err := device.AskDirect(t.Context(), server.addr, r); err != nil || !slices.Equal(a.Addrs, want.Addrs) {
			t.Errorf("answered %v, %v", a, err)
		}
		if !slices.Equal(asks, []netmap.NodeID{{2}}) {
			t.Errorf("asked by %v", asks)
		}
		refuse = errors.New("no link")
		if _, err := device.AskDirect(t.Context(), server.addr, r); !errors.Is(err, errDirectRefused) {
			t.Errorf("refused: %v", err)
		}
		asks, refuse = nil, nil
		if _, err := stranger.AskDirect(t.Context(), server.addr, r); err == nil || len(asks) > 0 {
			t.Errorf("a stranger asked: %v, %v", asks, err)
		}
		if _, err := device.AskDirect(t.Context(), netip.MustParseAddr("192.0.2.9"), r); !errors.Is(err, errNoSource) {
			t.Errorf("one that is no peer: %v", err)
		}
	})
}
