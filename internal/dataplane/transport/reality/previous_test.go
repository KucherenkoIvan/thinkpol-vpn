package reality

import (
	"errors"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// A listener with a previous key links dialers of both maps, each proven with
// the key it dialed, on its own and behind the router. Once the previous short
// id's time is over its dialers meet the real site, and so does the previous
// key with any short id that isn't listed.
func TestAListenerServesItsPreviousKey(t *testing.T) {
	now, before := newKeys(t), newKeys(t)
	settings := mustMarshal(t, &transportv1.RealityListenSettings{
		PrivateKey: now.private, PreviousPrivateKey: before.private, Target: theTarget(t).addr(), ServerNames: []string{serverName},
	})
	space := randomSpace()
	id, _ := shortIDs()
	oldID, _ := shortIDs()
	current, previous := peerLink(id), peerLink(oldID)
	current.Peer.Space = space
	previous.Peer = current.Peer

	for _, shared := range []bool{false, true} {
		name := map[bool]string{false: "own listener", true: "behind the router"}[shared]
		t.Run(name, func(t *testing.T) {
			tr := newTransport(Options{})
			previous := previous
			previous.Until = time.Now().Add(time.Hour)
			table := transport.NewPeerTable(current, previous)
			var l transport.Listener
			var address string
			if shared {
				ln, err := tr.ListenStream(t.Context(), transport.ListenConfig{Address: "127.0.0.1:0", Settings: settings}, tr.StreamRouter(table))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ln.Close() })
				n := newSharedNode(tr, ln, table)
				n.serve(t, map[transport.SpaceID][]transport.PeerLink{space: {current, previous}})
				l, address = n.workers[space], n.addr()
			} else {
				var err error
				if l, err = tr.Listen(t.Context(), transport.ListenConfig{Address: "127.0.0.1:0", Settings: settings}, transport.Admission{Peers: table}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = l.Close() })
				address = l.Addr().String()
			}
			acceptsNext(t, l, tr, address, now, id)
			acceptsNext(t, l, tr, address, before, oldID)

			previous.Until = time.Now()
			table.Set([]transport.PeerLink{current, previous})
			for what, k := range map[string]keys{"the previous key": before, "the current key": now} {
				if _, err := dial(t, tr, address, k, oldID); !errors.Is(err, ErrNotAuthenticated) {
					t.Fatalf("the previous short id past its end, with %s: %v, want %v", what, err, ErrNotAuthenticated)
				}
			}
			acceptsNext(t, l, tr, address, now, id)
		})
	}
}

// Deciding a hello takes as many keys with a previous one as without.
func TestEveryListenerTriesTwoKeys(t *testing.T) {
	now, before := newKeys(t), newKeys(t)
	for _, previous := range [][]byte{nil, before.private} {
		s, err := parseListen(mustMarshal(t, &transportv1.RealityListenSettings{
			PrivateKey: now.private, PreviousPrivateKey: previous, Target: "192.0.2.80:443", ServerNames: []string{serverName},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if s.keys[0] == nil || s.keys[1] == nil || s.keys[0].Equal(s.keys[1]) {
			t.Error("not two keys")
		}
	}
	if _, err := parseListen(mustMarshal(t, &transportv1.RealityListenSettings{
		PrivateKey: now.private, PreviousPrivateKey: []byte("short"), Target: "192.0.2.80:443", ServerNames: []string{serverName},
	})); err == nil {
		t.Error("a short previous key was taken")
	}
}
