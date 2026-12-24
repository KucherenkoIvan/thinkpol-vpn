package transport_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A link is gone from its end on, and the table's users hear of it once.
func TestPeerTableDropsALinkAtItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		end := time.Now().Add(time.Hour)
		table := transport.NewPeerTable(transport.PeerLink{Verifier: []byte("current")}, transport.PeerLink{Verifier: []byte("previous"), Until: end},
			transport.PeerLink{Verifier: []byte("over"), Until: time.Now()})
		links, changed := table.Snapshot()
		if len(links) != 2 {
			t.Fatalf("%d links, want 2: one's time is over already", len(links))
		}
		bubble.Pass(time.Hour - time.Second)
		table.DropExpired()
		select {
		case <-changed:
			t.Fatal("changed before the end")
		default:
		}
		bubble.Pass(time.Second)
		table.DropExpired()
		select {
		case <-changed:
		default:
			t.Fatal("nobody hears of the end")
		}
		links, changed = table.Snapshot()
		if len(links) != 1 || string(links[0].Verifier) != "current" {
			t.Fatalf("left: %+v", links)
		}
		table.DropExpired()
		select {
		case <-changed:
			t.Error("changed again")
		default:
		}
	})
}
