package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

type kept struct {
	telemetry.Record
	at time.Time
}

// told is a report whose records a test reads as the app would.
type told struct {
	report
	app     netmap.NodePrivateKey
	records []kept
}

func newTold(t *testing.T) *told {
	t.Helper()
	r := &told{app: netmap.GenerateNodeKey()}
	r.conn = domain.ConnectionRunning
	r.section = netmap.Section{Node: netmap.NodeSettings{ID: netmap.NodeID{1}}, TelemetryKey: r.app.Public()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.keepTelemetry(ctx, func(sealed []byte) {
			opened, err := telemetry.Open(r.app, netmap.NodeID{1}, sealed)
			if err != nil {
				t.Error(err)
			}
			r.records = append(r.records, kept{opened, time.Now()})
		}, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func (r *told) problem(codes ...string) {
	r.set(func(p *report) { p.machineProblems = codes })
}

// quiet has the records so far forgotten.
func (r *told) quiet(t *testing.T) {
	t.Helper()
	bubble.Pass(time.Minute)
	r.records = nil
	bubble.Pass(time.Hour)
	if len(r.records) != 0 {
		t.Fatalf("%d records in an hour without a change", len(r.records))
	}
}

func TestAChangeIsToldFiveToThirtySecondsLater(t *testing.T) {
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			r := newTold(t)
			r.quiet(t)
			start := time.Now()
			r.problem("a")
			bubble.Pass(4 * time.Second)
			r.problem("a", "b") // with the first
			bubble.Pass(time.Minute)
			if len(r.records) != 1 {
				t.Fatalf("%d records", len(r.records))
			}
			got := r.records[0]
			if after := got.at.Sub(start); after < 5*time.Second || after > 30*time.Second || !slices.Equal(got.Problems, []string{"a", "b"}) {
				t.Errorf("told %v after %v", got.Problems, after)
			}
			r.problem()
			bubble.Pass(time.Minute)
			if len(r.records) != 2 || len(r.records[1].Problems) != 0 {
				t.Errorf("the end wasn't told: %v", r.records)
			}
		})
	}
}

func TestWhatComesAndGoesAllTheTimeIsToldOncePerWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTold(t)
		r.quiet(t)
		for i := range 3000 { // ten minutes
			if i%2 == 0 {
				r.problem("a")
			} else {
				r.problem()
			}
			bubble.Pass(200 * time.Millisecond)
		}
		if n := len(r.records); n < 10 || n > 120 {
			t.Errorf("%d records in ten minutes", n)
		}
		for i := 1; i < len(r.records); i++ {
			if gap := r.records[i].at.Sub(r.records[i-1].at); gap < 5*time.Second {
				t.Errorf("two records %v apart", gap)
			}
		}
	})
}

func TestAChangeThatUndoesItselfDoesNoHarm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTold(t)
		r.quiet(t)
		r.problem("a")
		bubble.Pass(time.Second)
		r.problem()
		bubble.Pass(time.Hour)
		if len(r.records) != 1 || len(r.records[0].Problems) != 0 {
			t.Fatalf("records %v, want one without a problem", r.records)
		}
		r.problem("a")
		bubble.Pass(time.Minute)
		if len(r.records) != 2 || len(r.records[1].Problems) != 1 {
			t.Errorf("the next change: %v", r.records)
		}
	})
}

func TestWithoutAKeyNothingIsRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTold(t)
		r.quiet(t)
		key := r.section.TelemetryKey
		for name, off := range map[string]func(p *report){
			"the map has none": func(p *report) { p.section.TelemetryKey = netmap.NodePublicKey{} },
			"it was removed":   func(p *report) { p.removed = true },
		} {
			r.set(off)
			r.problem("a", name)
			bubble.Pass(time.Hour)
			if len(r.records) != 0 || r.telemetryNow() != nil {
				t.Errorf("%s: %d records", name, len(r.records))
			}
			r.set(func(p *report) { p.section.TelemetryKey, p.removed, p.machineProblems = key, false, nil })
			bubble.Pass(time.Minute)
			r.records = nil
		}
	})
}

func TestWhatIsAChangeOfALink(t *testing.T) {
	links := func(states ...telemetry.State) (r telemetry.Record) {
		for i, s := range states {
			if s != 0 {
				r.Links = append(r.Links, telemetry.Link{Neighbor: netmap.NodeID{byte(i + 1)}, State: s})
			}
		}
		return r
	}
	const up, down, suspended = telemetry.Up, telemetry.Down, telemetry.Suspended
	for _, tc := range []struct {
		was, is telemetry.Record
		want    bool
	}{
		{links(up, down), links(up, down), false},
		{links(up), links(down), true},
		{links(down), links(up), true},
		{links(up), links(suspended), false},
		{links(suspended), links(up), false},
		{links(suspended), links(down), true},
		{links(down), links(suspended), true},
		{links(up), links(up, up), true},
		{links(up), links(up, down), true},
		{links(up), links(up, suspended), false},
		{links(up, down), links(up), true},
		{links(up, up), links(up), false},
	} {
		if got := differ(tc.was, tc.is); got != tc.want {
			t.Errorf("%v to %v: %v", tc.was.Links, tc.is.Links, got)
		}
	}
}

func TestHowTheStatesOfALinkAreTold(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		n    path.NeighborStatus
		want telemetry.Link // zero: none
	}{
		{path.NeighborStatus{State: path.NeverUsed}, telemetry.Link{}},
		{path.NeighborStatus{State: path.Suspended, LastFailure: path.FailureClosed}, telemetry.Link{State: telemetry.Suspended, LastFailure: "closed"}},
		{path.NeighborStatus{State: path.Connecting}, telemetry.Link{State: telemetry.Suspended}},
		{path.NeighborStatus{DownSince: now, LastFailure: path.FailureNoAnswer}, telemetry.Link{State: telemetry.Down, Since: now, LastFailure: "no_answer"}},
		{path.NeighborStatus{State: path.Up, UpSince: now, Links: []path.LinkStatus{{Transport: "a"}, {Transport: "udp", Active: true}}}, telemetry.Link{State: telemetry.Up, Since: now, Transport: "udp"}},
	} {
		var want []telemetry.Link
		if tc.want != (telemetry.Link{}) {
			want = append(want, tc.want)
		}
		if got := linksTelemetry([]path.NeighborStatus{tc.n}, false); !slices.Equal(got, want) {
			t.Errorf("%+v is told as %+v", tc.n, got)
		}
	}
}

// Of the machine's spaces, the owner's hears of its own worker alone.
func TestTheServersProblemsNameNoOtherSpace(t *testing.T) {
	own, other := netmap.SpaceID{1}, netmap.SpaceID{2}
	problems := func(key netmap.NodePublicKey, ready ...bool) ([]Problem, bool) {
		sup := stubWorkers{has: []ports.WorkerStatus{{Space: own, Ready: ready[0]}, {Space: other, Ready: ready[1]}}}
		r := &report{isolation: supervisor.IsolationSupervisor, space: own, conn: domain.ConnectionServing, workers: sup, section: netmap.Section{TelemetryKey: key}}
		return r.serverHealth(own)
	}
	key := netmap.GenerateNodeKey().Public()
	if got, wanted := problems(key, true, false); !wanted || len(got) != 0 {
		t.Errorf("another space's worker is down: %v, %v", got, wanted)
	}
	if got, _ := problems(key, false, true); len(got) != 0 {
		t.Errorf("a worker would say of itself, once it runs: %v", got)
	}
	if _, wanted := problems(netmap.NodePublicKey{}, true, true); wanted {
		t.Error("told though the map has nobody to tell")
	}
}

func TestAWorkerTellsOfTheServersProblems(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		app := netmap.GenerateNodeKey()
		s.telemetryKey = app.Public()
		sess := newFakeSession(s.id)
		sess.config <- s.workerConfig(t, s.a, 1)
		said := make(chan []byte)
		sess.Problems = said
		n := newRunningNode()
		_, reg := memoryRegistry(t)
		base := n.dataPlane(t, reg, NodeKeys{}, nil)
		tn := blobstest.New()
		base.On.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
		go func() { n.done <- serveSpace(base.Log, base)(n.ctx, sess.Session) }()
		t.Cleanup(func() { n.stop(); <-n.done })
		n.applied(t, 1)
		has := func() []string {
			r, err := telemetry.Open(app, s.a.ID, n.report.telemetryNow())
			if err != nil {
				t.Fatal(err)
			}
			return r.Problems
		}
		said <- []byte("rubbish")
		for _, want := range [][]string{{"egress_interface_down"}, {}} {
			b, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			said <- b
			bubble.Pass(time.Second)
			if got := has(); !slices.Equal(got, want) {
				t.Errorf("told %v, want %v", got, want)
			}
		}
	})
}

// The app's node goes away and comes back: it gets what the server recorded meanwhile, in
// records that no other key opens, and with figures while somebody looks.
func TestTheAppHearsOfAServersLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		app := netmap.GenerateNodeKey()
		s.telemetryKey = app.Public()
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		server := startWorkerNode(t, s, reg, tn, 1, path.Range{}, make(chan []byte, 8))
		server.applied(t, 1)
		open := func(sealed []byte) (telemetry.Record, telemetry.Link) {
			t.Helper()
			if _, err := telemetry.Open(netmap.GenerateNodeKey(), s.a.ID, sealed); err == nil {
				t.Error("another member's key opens a record")
			}
			r, err := telemetry.Open(app, s.a.ID, sealed)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Links, func(l telemetry.Link) bool { return l.Neighbor == s.b.ID })
			if i < 0 {
				return r, telemetry.Link{}
			}
			return r, r.Links[i]
		}
		start := func() *deviceNode {
			b := startDevice(t, s, reg, true, deviceOpt{prepare: func(_ *Config, plat *Platform) {
				plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
			}})
			b.applied(t, 1)
			return b
		}
		watch := func(b *deviceNode, looks bool) (news []blobs.ServerNews) {
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				_ = b.node.WatchServers(ctx, []netmap.NodeID{s.a.ID}, looks, func(_ netmap.NodeID, n blobs.ServerNews) error {
					news = append(news, n)
					return nil
				})
			}()
			bubble.Pass(time.Minute)
			cancel()
			<-ended
			return news
		}

		b := start()
		news := watch(b, false)
		last := news[len(news)-1]
		if _, l := open(last.Records[len(last.Records)-1]); l.State != telemetry.Up || l.Transport == "" || l.Figures != nil || last.Now != nil {
			t.Errorf("up: %+v, now %d bytes", l, len(last.Now))
		}
		news = watch(b, true)
		if _, l := open(news[len(news)-1].Now); len(news) < 6 || l.State != telemetry.Up || l.Figures == nil || l.Figures.BytesIn == 0 {
			t.Errorf("now: %+v, told %d times", l, len(news))
		}

		b.stop()
		bubble.Pass(10 * time.Second)
		seen := server.report.status().DataPlane.Neighbors
		if len(seen) != 1 || seen[0].State == path.Up || seen[0].DownSince.IsZero() {
			t.Fatalf("the server says of the device that left: %+v", seen)
		}
		down := seen[0].DownSince
		bubble.Pass(3 * time.Minute)
		var states []telemetry.State
		for _, n := range watch(start(), false) {
			for _, sealed := range n.Records {
				r, l := open(sealed)
				states = append(states, l.State)
				if l.State == telemetry.Down && (r.At.Sub(down) > 30*time.Second || l.Since.After(down) || l.LastFailure == "") {
					t.Errorf("down since %v, recorded at %v: %+v", down, r.At, l)
				}
			}
		}
		if i := slices.Index(states, telemetry.Down); i < 0 || !slices.Contains(states[:i], telemetry.Up) || states[len(states)-1] != telemetry.Up {
			t.Errorf("the app hears of %v, want up, down and up", states)
		}
	})
}

// A device that lets nobody in keeps the map to itself, but tells the app how it is.
func TestADeviceWithoutIngressTellsTheApp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		app := netmap.GenerateNodeKey()
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(_ *Config, plat *Platform) {
			plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
		}})
		b.applied(t, 1)
		b.maps <- s.buildEditing(t, 2, s.b, func(sec *netmap.Section) {
			sec.Node.Relay, sec.TelemetryKey = true, app.Public()
		})
		b.applied(t, 2)

		inA, inB := s.sections()
		asker := blobs.NewOnNet(blobs.Options{}, blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
		asker.Update(blobs.Plan{Local: []netip.Addr{inA.Node.IPv4}, Peers: []blobs.Peer{{ID: s.b.ID, Addrs: []netip.Addr{inB.Node.IPv4}}}})
		var records int
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			asker.WatchServer(ctx, s.b.ID, false, func(n blobs.ServerNews) {
				for _, sealed := range n.Records {
					if _, err := telemetry.Open(app, s.b.ID, sealed); err != nil {
						t.Error(err)
					}
					records++
				}
			})
		}()
		bubble.Pass(5 * time.Minute)
		cancel()
		<-ended
		if records == 0 {
			t.Error("the app hears nothing of it")
		}
	})
}
