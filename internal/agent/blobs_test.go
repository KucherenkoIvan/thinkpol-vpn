package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var fastBlobs = blobs.Limits{RetryMin: 20 * time.Millisecond, RetryMax: 100 * time.Millisecond, ListenRetry: 20 * time.Millisecond,
	DialTimeout: time.Second, IdleTimeout: 2 * time.Second}

// serverAnswers are what a server answers besides p2p links.
var serverAnswers = []blobs.Answer{blobs.AnswerBlobs, blobs.AnswerMaps, blobs.AnswerNews(func() []byte { return nil })}

func blobService(tn *blobstest.Net, store blobs.Store, log *slog.Logger, answers ...blobs.Answer) *blobs.Service {
	return blobs.NewOnNet(blobs.Options{Store: store, Log: log, Limits: fastBlobs, Answers: answers}, blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
}

// Server a holds the list from its seed; device b, whose section names it,
// fetches it through the data plane's peers and keeps it in its state
// directory. The device serves nothing. When b is removed from the space
// it drops the list, on disk too.
func TestTheDataPlaneFetchesAndKeepsBlobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		data, ref := s.withList(t, "ru", "192.0.2.0/24", "2001:db8::/32")
		for _, text := range []string{"geoip:ru -> direct", "default -> block"} {
			r, err := netmap.ParseRule(text)
			if err != nil {
				t.Fatal(err)
			}
			s.deviceRules = append(s.deviceRules, r)
		}
		_, reg := memoryRegistry(t)
		tn := blobstest.New()

		seeds := worker.NewSeeds()
		seeds.Add(data)
		a := newRunningNode()
		dpA := a.dataPlane(t, reg, s.a, s.verified(t, 1))
		dpA.Blobs, dpA.Worker = blobService(tn, seedStore{seeds}, dpA.Log, serverAnswers...), true
		a.run(t, dpA)

		cacheB := located(s.nodeDir(t, s.b, 1)).blobDir()
		b := newRunningNode()
		dpB := b.dataPlane(t, reg, s.b, s.verified(t, 1))
		dpB.Blobs = blobService(tn, folder.Cache{Dir: cacheB, Log: dpB.Log}, dpB.Log)
		b.run(t, dpB)

		soon(t, func() bool { _, ok := dpB.Blobs.Get(ref.SHA256); return ok })
		// The rules take the list as it arrives.
		soon(t, func() bool {
			dp := b.status().DataPlane
			return dp != nil && dp.Rules.Direct4 == 1 && dp.Rules.Direct6 == 1
		})
		if r, got, ok := dpB.Blobs.Latest(netmap.BlobGeoIP, "ru"); !ok || r != ref || !bytes.Equal(got, data) {
			t.Errorf("device: Latest(geoip, ru) = %v, %v", r, ok)
		}
		if st := dpB.Blobs.Status(); st.Fetched != 1 || st.Wanted != 1 {
			t.Errorf("device: %+v", st)
		}
		if st := dpA.Blobs.Status(); st.Loaded != 1 || st.Served != 1 {
			t.Errorf("server: %+v", st)
		}
		soon(t, func() bool {
			_, err := os.Stat(filepath.Join(cacheB, hex.EncodeToString(ref.SHA256[:])))
			return err == nil
		})
		b4, b6 := overlay(2)
		for _, at := range tn.Listening() {
			if at.Addr() == b4 || at.Addr() == b6 {
				t.Errorf("the device listens on %v", at)
			}
		}

		without := s.buildWithout(t, 2, s.b)
		b.maps <- without
		soon(t, func() bool { return b.status().Removed })
		soon(t, func() bool { st := dpB.Blobs.Status(); return st.Wanted == 0 && st.Held == 0 })
		soon(t, func() bool { return len(names(t, cacheB)) == 0 })
	})
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// A server's supervisor reads the seeds of the map's blobs from its seeds
// directory only when it sends them; the worker serves them from memory.
func TestServerSeedsItsWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		ru, ref := s.withList(t, "ru", "192.0.2.0/24")
		at := located(s.nodeDir(t, s.a, 1)).folder()
		dir := at.Seeds()
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, hex.EncodeToString(ref.SHA256[:])), ru, 0o600)

		sup := &fakeSupervisor{}
		runServerSpacesIn(t, s, sup, func(ss *servers.Spaces) { ss.Seeds = at.ReadSeeds })
		soon(t, func() bool { _, _, n := sup.last(); return n >= 1 })
		sp, _, _ := sup.last()
		if sp[0].Seeds == nil {
			t.Fatal("no seeds for the worker")
		}
		got := sp[0].Seeds()
		if len(got) != 1 || !bytes.Equal(got[0], ru) {
			t.Fatalf("the worker's seeds: %d", len(got))
		}
		if bytes.Contains(sp[0].Config, ru) || bytes.Contains(sp[0].Config, []byte(base64.StdEncoding.EncodeToString(ru))) {
			t.Error("the seed rides in the worker's config")
		}

		// The worker serves the seed: device b, without the list, gets it.
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		w := newRunningNode()
		base := w.dataPlane(t, reg, NodeKeys{}, nil)
		base.tuning.blobOptions = blobs.Options{Limits: fastBlobs}
		base.On.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
		sess := newFakeSession(s.id)
		sess.Seeds = worker.NewSeeds()
		sess.Seeds.Add(ru)
		sess.config <- sp[0].Config
		served := make(chan error, 1)
		go func() { served <- serveSpace(base.Log, base)(w.ctx, sess.Session) }()
		t.Cleanup(func() {
			w.stop()
			<-served
			if t.Failed() {
				t.Logf("worker log:\n%s", w.log)
			}
		})
		synctest.Wait() // the worker listens

		synctest.Wait() // the worker listens: device b, which has no link here, asks only once
		b := newRunningNode()
		dpB := b.dataPlane(t, reg, s.b, s.verified(t, 1))
		dpB.Blobs = blobService(tn, nil, dpB.Log)
		b.run(t, dpB)
		// The worker, the device's one peer, had it from its seed alone.
		soon(t, func() bool { _, ok := dpB.Blobs.Get(ref.SHA256); return ok })
	})
}

// Map v1 named ru = A, which the device stored; v2 names ru = B. Restarted
// without peers, the device uses A until B is verified.
func TestAStoredListOutlivesARestartUntilItsSuccessorArrives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		a, refA := s.withList(t, "ru", "192.0.2.0/24")
		_, refB := s.withList(t, "ru-next", "198.51.100.0/24")
		refB.Name = "ru"
		d := folder.Cache{Dir: located(s.nodeDir(t, s.b, 1)).blobDir(), Log: slog.New(slog.DiscardHandler)}
		if err := d.Save(refA, a); err != nil {
			t.Fatal(err)
		}
		if got := d.Index(); len(got) != 1 || got[0] != refA {
			t.Fatalf("index %+v", got)
		}

		tn := blobstest.New()
		svc := blobService(tn, d, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); svc.Run(ctx) }()
		defer func() { cancel(); <-done }()
		svc.Update(blobs.Plan{Want: []netmap.BlobRef{refB}})
		soon(t, func() bool { r, _, ok := svc.Latest(netmap.BlobGeoIP, "ru"); return ok && r == refA })
		bubble.Pass(time.Second)
		if got := d.Load(refA); !bytes.Equal(got, a) {
			t.Fatal("A pruned before B arrived")
		}
	})
}

// Disconnecting keeps a device's lists, on disk too; only removal from the
// space drops them.
func TestADisconnectedDeviceKeepsItsLists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		data, ref := s.withList(t, "ru", "192.0.2.0/24")
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) {
			if err := (folder.Cache{Dir: c.blobDir(), Log: slog.New(slog.DiscardHandler)}).Save(ref, data); err != nil {
				t.Fatal(err)
			}
		}})
		stored := filepath.Join(b.node.cfg.blobDir(), hex.EncodeToString(ref.SHA256[:]))
		b.tunnel(t, domain.ConnectionRunning)
		soon(t, func() bool { return b.node.Status().DataPlane != nil })
		if err := b.node.Disconnect(context.Background()); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Second) // rounds of the blob service
		if _, err := os.Stat(stored); err != nil {
			t.Fatalf("the list went with the disconnect: %v", err)
		}
	})
}
