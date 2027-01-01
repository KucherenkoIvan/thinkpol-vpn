package agent

import (
	"bytes"
	"context"
	"errors"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// newMapWatcher watches a file holding inFile for node b, which started with
// version 2.
func newMapWatcher(t *testing.T, s *testSpace, inFile []byte) *mapWatcher {
	t.Helper()
	path := filepath.Join(trusteddirtest.TempDir(t), "elsewhere.bin")
	writeFile(t, path, inFile, 0o600)
	return &mapWatcher{file: seenMap(t, path), interval: time.Second, log: slog.New(slog.NewTextHandler(logring.New(1<<16), nil)),
		keys: s.b, newest: s.verified(t, 2)}
}

// seenMap is the map file at path, read once as at a start.
func seenMap(t *testing.T, path string) mapFile {
	t.Helper()
	f := folder.Folder{Map: path}.MapFile()
	if _, err := f.Changed(false); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestOnlyANewerMapOfTheSpaceIsSaved(t *testing.T) {
	s := newTestSpace(t)
	other := newTestSpace(t)
	other.b = s.b
	forged := *s
	forged.signing = other.signing
	recovered := s.recovered(t, 1)
	v2, v3, v4 := s.build(t, 2), s.build(t, 3), s.build(t, 4)
	for name, tc := range map[string]struct {
		inFile, offered []byte
		saved           bool
	}{
		"newer":                                  {v2, v3, true},
		"newer, without this node":               {v2, s.buildWithout(t, 3, s.b), true},
		"newer than an older one in the file":    {s.build(t, 1), v3, true},
		"newer, over a broken file":              {[]byte("half a map"), v3, true},
		"the file's own":                         {v4, v4, true},
		"the same version":                       {v2, s.build(t, 2), false},
		"older":                                  {v2, s.build(t, 1), false},
		"older than the one started with alone":  {s.build(t, 1), s.build(t, 2), false},
		"older than the one just copied in":      {s.build(t, 4), v3, false},
		"another space's":                        {v2, other.build(t, 3), false},
		"another signer's":                       {v2, forged.build(t, 3), false},
		"from a release this one doesn't read":   {v2, s.buildNewerReader(t, 3, s.b), false},
		"an older one of a recovered space":      {v2, recovered.build(t, 1), true},
		"the old key's, after a recovery":        {recovered.build(t, 1), v4, false},
		"no map":                                 {v2, []byte("no map"), false},
		"empty":                                  {v2, nil, false},
		"a newer one with something added to it": {v2, append(bytes.Clone(v3), 0), false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newMapWatcher(t, s, tc.inFile)
			err := w.save(tc.offered)
			got, rerr := w.file.Read() // refuses a file others may read or write
			if rerr != nil {
				t.Fatal(rerr)
			}
			want := tc.inFile
			if tc.saved {
				want = tc.offered
			}
			if (err == nil) != tc.saved || !bytes.Equal(got, want) {
				t.Errorf("save: %v; the file changed: %v; want it saved: %v", err, !bytes.Equal(got, tc.inFile), tc.saved)
			}
			names, err := os.ReadDir(filepath.Dir(w.file.Path()))
			if err != nil || len(names) != 1 {
				t.Errorf("the directory holds %v, %v", names, err)
			}
		})
	}
}

func TestASavedMapIsFoundByTheWatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		w := newMapWatcher(t, s, s.build(t, 2))
		out := make(chan []byte, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- w.run(ctx, out) }()
		defer func() { cancel(); <-done }()
		v3 := s.build(t, 3)
		if err := w.save(v3); err != nil {
			t.Fatal(err)
		}
		expect(t, out, string(v3))
	})
}

// What a worker hands over ends it only if its space never signed it.
func TestTheSupervisorsNodeChecksAWorkersMap(t *testing.T) {
	s, other := newTestSpace(t), newTestSpace(t)
	v2 := s.build(t, 2)
	for name, tc := range map[string]struct {
		space    netmap.SpaceID
		envelope []byte
		saved    bool
		ends     bool
	}{
		"newer":                                 {s.id, s.build(t, 3), true, false},
		"not newer":                             {s.id, s.build(t, 2), false, false},
		"one this release doesn't read":         {s.id, s.buildNewerReader(t, 3, s.b), false, false},
		"rubbish":                               {s.id, []byte("rubbish"), false, true},
		"another space's worker":                {other.id, s.build(t, 3), false, true},
		"another space's worker, its own map":   {other.id, other.build(t, 3), false, true},
		"another space's map from this space's": {s.id, other.build(t, 3), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newMapWatcher(t, s, v2)
			n := &Node{state: State{Trust: s.trust()}, watcher: w, common: common{logs: Logs{Logger: w.log}}}
			if err := n.takeWorkersMap(tc.space, tc.envelope); (err != nil) != tc.ends {
				t.Errorf("%v, want an error: %v", err, tc.ends)
			}
			got, err := w.file.Read()
			if err != nil {
				t.Fatal(err)
			}
			if saved := !bytes.Equal(got, v2); saved != tc.saved {
				t.Errorf("saved: %v, want %v", saved, tc.saved)
			}
		})
	}
}

// startWorkerNode runs server a as its worker does; what it is handed goes to handed.
// idle zero is fastPaths'.
func startWorkerNode(t *testing.T, s *testSpace, reg *transport.Registry, tn *blobstest.Net, version uint64, idle path.Range, handed chan []byte) *runningNode {
	t.Helper()
	config, err := servers.DecodeWorkerConfig(s.workerConfig(t, s.a, version))
	if err != nil {
		t.Fatal(err)
	}
	a := newRunningNode()
	base := a.dataPlane(t, reg, NodeKeys{}, nil)
	base.tuning.blobOptions = blobs.Options{Limits: fastBlobs}
	if idle != (path.Range{}) {
		base.tuning.path.Idle = idle
	}
	base.On.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
	dp := workerDataPlane(base, config, base.Log, worker.NewSeeds(), func(b []byte) error { handed <- b; return nil }, testWays())
	dp.Member = membershipOf(t, s.verified(t, version), config.Keys, true, config.Allowed)
	dp.Maps, dp.Inbound = a.maps, engine.DirectInbound(reg)
	a.run(t, dp)
	return a
}

// Server a runs as in its worker, device b as a node does, over a real path layer:
// whichever has the newer map, the other takes it, from the version in the probes.
func TestAServerAndADeviceBringEachOtherTheNewerMap(t *testing.T) {
	for name, deviceHasIt := range map[string]bool{"from the device's file": true, "from the server's file": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				tn := blobstest.New()

				handed := make(chan []byte, 8)
				a := startWorkerNode(t, s, reg, tn, 1, path.Range{}, handed)

				b := newRunningNode()
				dp := b.dataPlane(t, reg, s.b, s.verified(t, 1))
				taken := make(chan []byte, 8)
				dp.Blobs = blobs.NewOnNet(blobs.Options{Log: dp.Log, Limits: fastBlobs, TakeMap: func(b []byte) error { taken <- b; return nil }},
					blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
				b.run(t, dp)
				b.applied(t, 1)
				bubble.Pass(time.Minute)
				if len(handed)+len(taken) != 0 {
					t.Fatal("a map moved though both ran the same")
				}

				v2, got := s.build(t, 2), taken
				if deviceHasIt {
					got = handed
					b.maps <- v2
				} else {
					a.maps <- v2
				}
				bubble.Pass(time.Minute)
				if len(handed)+len(taken) != 1 || len(got) != 1 {
					t.Fatalf("the worker was handed %d maps, the device %d", len(handed), len(taken))
				}
				if !bytes.Equal(<-got, v2) {
					t.Error("not the new map's bytes")
				}
			})
		})
	}
}

// Server a takes a map without device b, which has it before its link ends. A device that
// takes no maps delays a's by the bound alone.
func TestADeviceLeftOutOfAMapIsHandedIt(t *testing.T) {
	for name, takes := range map[string]bool{"it takes maps": true, "it takes none": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				tn := blobstest.New()
				a := startWorkerNode(t, s, reg, tn, 1, path.Range{}, nil)
				b := newRunningNode()
				dp := b.dataPlane(t, reg, s.b, s.verified(t, 1))
				taken := make(chan []byte, 8)
				if takes {
					dp.Blobs = blobs.NewOnNet(blobs.Options{Log: dp.Log, Limits: fastBlobs, TakeMap: func(b []byte) error { taken <- b; return nil }},
						blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
				}
				b.run(t, dp)
				b.applied(t, 1)
				a4, _ := overlay(1)
				b4, _ := overlay(2)
				b.ping(t, b4, a4)

				without := s.buildWithout(t, 2, s.b)
				a.maps <- without
				bubble.Pass(blobs.HandWithin + 100*time.Millisecond)
				a.applied(t, 2)
				if a.status().DataPlane == nil || len(a.status().DataPlane.Neighbors) != 0 {
					t.Error("a still has b for a neighbor")
				}
				if !takes {
					return
				}
				if len(taken) != 1 || !bytes.Equal(<-taken, without) {
					t.Error("b wasn't handed the map that leaves it out")
				}
			})
		})
	}
}

// linkedFirst is an interface that takes until the node's first link is up to
// configure.
type linkedFirst struct {
	netcfg.Configurator
	slog.Handler
	up   chan struct{}
	once sync.Once
}

func (l *linkedFirst) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "link up" {
		l.once.Do(func() { close(l.up) })
	}
	return l.Handler.Handle(ctx, r)
}
func (l *linkedFirst) Apply(context.Context, netcfg.Config) error {
	<-l.up
	return nil
}
func (l *linkedFirst) Watch(context.Context) (<-chan struct{}, error) {
	return nil, errors.ErrUnsupported
}
func (l *linkedFirst) Close() error { return nil }

// A device that was away while the map spread, and is busy from its first moment,
// still learns that its server runs a newer one.
func TestADeviceBusyFromItsStartTakesTheNewerMap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		idle := path.Range{Min: 20 * time.Second, Max: 30 * time.Second}
		startWorkerNode(t, s, reg, tn, 2, idle, nil)
		bubble.Pass(time.Second) // it listens: a second dial needs the clock, which Apply's lock stops

		b := newRunningNode()
		dp := b.dataPlane(t, reg, s.b, s.verified(t, 1))
		dp.tuning.path.Idle = idle
		taken := make(chan []byte, 8)
		dp.Blobs = blobs.NewOnNet(blobs.Options{Log: dp.Log, Limits: fastBlobs, TakeMap: func(b []byte) error { taken <- b; return nil }},
			blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
		l := &linkedFirst{Handler: dp.Log.Handler(), up: make(chan struct{})}
		dp.On.NewConfigurator = func(netcfg.Owner) (netcfg.Configurator, error) { return l, nil }
		dp.Log = slog.New(l)
		b.run(t, dp)
		a4, _ := overlay(1)
		b4, _ := overlay(2)
		for range 600 {
			b.ping(t, b4, a4)
			bubble.Pass(100 * time.Millisecond)
		}
		if len(taken) != 1 {
			t.Errorf("the device took %d maps in a busy minute, want the server's", len(taken))
		}
	})
}
