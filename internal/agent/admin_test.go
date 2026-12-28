package agent

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// What the admin app does on its device: it hands in a map and hears from the
// server, through the data plane, once that one runs it.
func TestAnAdminsDevice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		handed := make(chan []byte, 8)
		server := startWorkerNode(t, s, reg, tn, 1, path.Range{}, handed)
		var asked atomic.Int32
		b := startDevice(t, s, reg, false, deviceOpt{prepare: func(_ *Config, plat *Platform) {
			plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: func(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
				asked.Add(1)
				return tn.Dial(ctx, local, remote)
			}}
		}})
		go func() { _ = b.node.watcher.run(b.ctx, b.maps) }()

		var heard []uint64
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() {
			ended <- b.node.WatchServers(ctx, []netmap.NodeID{s.a.ID, s.a.ID}, false, func(id netmap.NodeID, news blobs.ServerNews) error {
				if id != s.a.ID {
					t.Errorf("news from %v", id)
				}
				heard = append(heard, news.MapVersion)
				return nil
			})
		}()
		hears := func(what string, want ...uint64) {
			t.Helper()
			bubble.Pass(time.Minute)
			if len(heard) != len(want) || len(want) > 0 && heard[0] != want[0] {
				t.Fatalf("%s: heard of versions %v, want %v", what, heard, want)
			}
			heard = nil
		}
		hears("disconnected")
		if err := b.node.Connect(b.ctx); err != nil {
			t.Fatal(err)
		}
		hears("connected", 1)

		v2 := s.build(t, 2)
		for range 2 {
			if v, err := b.node.HandInMap(v2); err != nil || v != 2 {
				t.Fatalf("handing in version 2: %d, %v", v, err)
			}
		}
		if _, err := b.node.HandInMap(s.build(t, 2)); !errors.Is(err, domain.ErrMapNotNewer) {
			t.Errorf("another map of version 2: %v", err)
		}
		for name, env := range map[string][]byte{"another space's": newTestSpace(t).build(t, 3), "rubbish": []byte("rubbish"),
			"one this release doesn't read": s.buildNewerReader(t, 3, s.b)} {
			if _, err := b.node.HandInMap(env); !errors.Is(err, domain.ErrMapRefused) {
				t.Errorf("%s: %v", name, err)
			}
		}
		bubble.Pass(time.Minute)
		if len(handed) != 1 {
			t.Fatalf("the server was handed %d maps", len(handed))
		}
		server.maps <- <-handed
		hears("a map handed in", 2)

		// Back after a while, it is asked at once.
		server.stop()
		bubble.Pass(5 * time.Minute)
		startWorkerNode(t, s, reg, tn, 2, path.Range{}, handed)
		before := asked.Load()
		bubble.Pass(3 * time.Second)
		if asked.Load() == before {
			t.Error("a server that came back wasn't asked")
		}

		var own []uint64
		self, stop := context.WithCancel(context.Background())
		watched := make(chan error, 1)
		go func() {
			watched <- b.node.WatchServers(self, []netmap.NodeID{s.b.ID}, false, func(_ netmap.NodeID, news blobs.ServerNews) error {
				own = append(own, news.MapVersion)
				return nil
			})
		}()
		bubble.Pass(time.Minute)
		if len(own) != 1 || own[0] != 2 {
			t.Errorf("of itself it hears versions %v, want 2 once", own)
		}
		if _, err := b.node.HandInMap(s.build(t, 3)); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Minute)
		if len(own) != 2 || own[1] != 3 {
			t.Errorf("of itself it hears versions %v, want 3 once it runs that", own)
		}
		stop()
		<-watched

		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the watch ended with %v", err)
		}
		if err := b.node.WatchServers(b.ctx, []netmap.NodeID{s.a.ID, {9}}, false, nil); !errors.Is(err, domain.ErrUnknownNode) {
			t.Errorf("a node that isn't in the map: %v", err)
		}
		gone := errors.New("the caller is gone")
		if err := b.node.WatchServers(b.ctx, []netmap.NodeID{s.a.ID}, false, func(netmap.NodeID, blobs.ServerNews) error { return gone }); !errors.Is(err, gone) {
			t.Errorf("a caller that is gone: %v", err)
		}
	})
}
