package agent

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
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
		b := startDevice(t, s, reg, false, deviceOpt{prepare: func(_ *Config, plat *Platform) {
			plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
		}})
		go func() { _ = b.node.watcher.run(b.ctx, b.maps) }()

		var heard []uint64
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() {
			ended <- b.node.WatchServers(ctx, []netmap.NodeID{s.a.ID, s.a.ID}, func(id netmap.NodeID, news blobs.ServerNews) error {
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
		if _, err := b.node.HandInMap(s.build(t, 2)); !errors.Is(err, netmap.ErrNotNewer) {
			t.Errorf("another map of version 2: %v", err)
		}
		for name, env := range map[string][]byte{"another space's": newTestSpace(t).build(t, 3), "rubbish": []byte("rubbish"),
			"one this release doesn't read": s.buildReaderOne(t, 3, s.b)} {
			if _, err := b.node.HandInMap(env); !errors.Is(err, ErrMapRefused) {
				t.Errorf("%s: %v", name, err)
			}
		}
		bubble.Pass(time.Minute)
		if len(handed) != 1 {
			t.Fatalf("the server was handed %d maps", len(handed))
		}
		server.maps <- <-handed
		hears("a map handed in", 2)

		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the watch ended with %v", err)
		}
		if err := b.node.WatchServers(b.ctx, []netmap.NodeID{s.a.ID, {9}}, nil); !errors.Is(err, ErrUnknownNode) {
			t.Errorf("a node that isn't in the map: %v", err)
		}
		gone := errors.New("the caller is gone")
		if err := b.node.WatchServers(b.ctx, []netmap.NodeID{s.a.ID}, func(netmap.NodeID, blobs.ServerNews) error { return gone }); !errors.Is(err, gone) {
			t.Errorf("a caller that is gone: %v", err)
		}
	})
}
