package blobs

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// mapSpace signs maps of one node: the service never opens a section.
type mapSpace struct {
	signing     ed25519.PrivateKey
	recovery    ed25519.PublicKey
	recoveryKey ed25519.PrivateKey
	record      []byte // the signing key's, nil for the first
	id          netmap.SpaceID
	key         netmap.NodePrivateKey
}

func newMapSpace(t *testing.T) *mapSpace {
	t.Helper()
	_, signing, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	recovery, recoveryKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &mapSpace{signing: signing, recovery: recovery, recoveryKey: recoveryKey, id: netmap.NewSpaceID(), key: netmap.GenerateNodeKey()}
}

// recover has the recovery key name a new signing key.
func (s *mapSpace) recover(t *testing.T, epoch uint64) {
	t.Helper()
	public, signing, err := ed25519.GenerateKey(nil)
	if err == nil {
		s.signing = signing
		s.record, err = netmap.SignRecovery(s.recoveryKey, netmap.Recovery{SpaceID: s.id, KeyEpoch: epoch, SigningKey: public})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (s *mapSpace) build(t *testing.T, version uint64) *netmap.Map {
	t.Helper()
	env, err := netmap.Build(s.signing, netmap.Contents{SpaceID: s.id, Version: version, RecoveryKey: s.recovery, Recovery: s.record,
		Recipients: []netmap.Recipient{{Key: s.key.Public(), Section: netmap.Section{Node: netmap.NodeSettings{
			ID: netmap.NodeID{1}, IPv4: overlay(1), IPv4Network: netip.MustParsePrefix("100.64.0.0/10"),
			IPv6: netip.MustParseAddr("fd00:1:2::1"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}}}}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := netmap.Verify(env, netmap.Trust{SpaceID: s.id, SigningKey: s.signing.Public().(ed25519.PublicKey), RecoveryKey: s.recovery})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// mapNode is a service that trades maps. It runs a map it took a moment later, as
// a node whose watcher finds it, unless broken: its file can't be written.
type mapNode struct {
	node
	plan   Plan
	broken bool

	mu    sync.Mutex
	taken []uint64
	// told are the neighbors told of each map the node runs, as its probes do.
	told []*mapNode
}

func (n *mapNode) id() netmap.NodeID { return netmap.NodeID{n.addr.As4()[3]} }

func (n *mapNode) takes() []uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.taken)
}

func (n *mapNode) runs(m *netmap.Map) {
	n.plan.Map = m
	n.Update(n.plan)
	for _, other := range n.told {
		other.MapVersionHeard(n.id(), m.Header().Order())
	}
}

// startMapNode's peers are overlay addresses.
func startMapNode(t *testing.T, tn *blobstest.Net, n byte, serves bool, m *netmap.Map, peers ...byte) *mapNode {
	t.Helper()
	var o Options
	if serves {
		o.Answers = serverAnswers
	}
	return startMapNodeWith(t, tn, n, o, m, peers...)
}

// homeNode is a member's machine that others are let in on.
var homeNode = Options{Answers: []Answer{AnswerMaps}}

func startMapNodeWith(t *testing.T, tn *blobstest.Net, n byte, o Options, m *netmap.Map, peers ...byte) *mapNode {
	t.Helper()
	mn := &mapNode{}
	mn.node = node{addr: overlay(n), log: &logBuffer{}}
	o.Limits, o.Log = fast, slog.New(slog.NewTextHandler(mn.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.TakeMap = func(envelope []byte) error {
		next, err := mn.plan.Map.Next(envelope)
		if err != nil {
			t.Errorf("node %d was handed a map that doesn't check: %v", n, err)
			return err
		}
		mn.mu.Lock()
		mn.taken = append(mn.taken, next.Header().Version)
		mn.mu.Unlock()
		if mn.broken {
			return errors.New("the disk is full")
		}
		time.AfterFunc(time.Second, func() { mn.runs(next) })
		return nil
	}
	mn.Service = NewOnNet(o, Net{Listen: tn.Listen, Dial: tn.Dial})
	mn.plan = Plan{Map: m, Local: []netip.Addr{mn.addr}}
	if len(o.Answers) > 0 {
		mn.plan.Listen = mn.plan.Local
	}
	for _, p := range peers {
		mn.plan.Peers = append(mn.plan.Peers, Peer{ID: netmap.NodeID{p}, Addrs: []netip.Addr{overlay(p)}})
	}
	mn.Update(mn.plan)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); mn.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if t.Failed() {
			t.Logf("log of %v:\n%s", mn.addr, mn.log)
		}
	})
	synctest.Wait()
	return mn
}

// Servers 1 and 2 aren't peers. Device 3, linked to server 1 alone, gets the new
// map; devices 4 and 5 are linked to server 2 alone.
func TestANewMapOnOneDeviceReachesEveryNodeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		v1, v2 := s.build(t, 1), s.build(t, 2)
		s1 := startMapNode(t, tn, 1, true, v1, 3, 4, 5)
		s2 := startMapNode(t, tn, 2, true, v1, 3, 4, 5)
		d3 := startMapNode(t, tn, 3, false, v1, 1, 2, 4, 5)
		d4 := startMapNode(t, tn, 4, false, v1, 1, 2, 3, 5)
		d5 := startMapNode(t, tn, 5, false, v1, 1, 2, 3, 4)
		s1.told, s2.told = []*mapNode{d3}, []*mapNode{d4, d5}
		bubble.Pass(time.Hour)
		for _, n := range []*mapNode{s1, s2, d3, d4, d5} {
			if got := n.takes(); got != nil {
				t.Errorf("%v took %v though nothing was new", n.addr, got)
			}
		}

		d3.runs(v2)
		bubble.Pass(time.Minute)
		for _, n := range []*mapNode{s1, s2, d4, d5} {
			if got := n.takes(); !slices.Equal(got, []uint64{2}) {
				t.Errorf("%v took %v, want version 2 once", n.addr, got)
			}
		}
		if got := d3.takes(); got != nil {
			t.Errorf("the first device took %v", got)
		}
	})
}

// A space without a server: device 3 is linked to home node 1, that one to home node 2, and
// device 4 to that. The newest map gets through whichever end has it first.
func TestAMapSpreadsThroughNodesAtHome(t *testing.T) {
	for first := range 4 {
		synctest.Test(t, func(t *testing.T) {
			s, tn := newMapSpace(t), blobstest.New()
			v1, v2 := s.build(t, 1), s.build(t, 2)
			h1 := startMapNodeWith(t, tn, 1, homeNode, v1, 2, 3)
			h2 := startMapNodeWith(t, tn, 2, homeNode, v1, 1, 4)
			d3 := startMapNode(t, tn, 3, false, v1, 1)
			d4 := startMapNode(t, tn, 4, false, v1, 2)
			h1.told, h2.told = []*mapNode{h2, d3}, []*mapNode{h1, d4}
			d3.told, d4.told = []*mapNode{h1}, []*mapNode{h2}
			all := []*mapNode{h1, h2, d3, d4}
			all[first].runs(v2)
			bubble.Pass(time.Minute)
			for i, n := range all {
				if got := n.takes(); i != first && !slices.Equal(got, []uint64{2}) || i == first && got != nil {
					t.Errorf("begun at %v: %v took %v", all[first].addr, n.addr, got)
				}
			}
		})
	}
}

// The old key's holder has everybody on the highest version there is, and one
// server was off when the space went over to another key.
func TestAMapOfANewKeySpreadsOverAnyVersionOfTheOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		s1 := startMapNode(t, tn, 1, true, s.build(t, netmap.MaxVersion), 3, 4)
		d3 := startMapNode(t, tn, 3, false, s.build(t, netmap.MaxVersion), 1, 2)
		d4 := startMapNode(t, tn, 4, false, s.build(t, netmap.MaxVersion), 1)
		s1.told, d3.told = []*mapNode{d3, d4}, []*mapNode{s1}
		old := s.build(t, 1)
		s.recover(t, 1)
		d3.runs(s.build(t, 2))
		bubble.Pass(time.Minute)
		s2 := startMapNode(t, tn, 2, true, old, 3)
		d3.MapVersionHeard(s2.id(), old.Header().Order())
		bubble.Pass(time.Minute)
		for _, n := range []*mapNode{s1, s2, d4} {
			if got := n.takes(); !slices.Equal(got, []uint64{2}) {
				t.Errorf("%v took %v, want version 2 of the new key", n.addr, got)
			}
		}
	})
}

// Device 3 got the map while it was down: it learns that the space is behind from
// server 1, and offers the map to server 2 as well, which it has no link to.
func TestAMapTakenWhileDownIsOfferedToEveryServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		s1 := startMapNode(t, tn, 1, true, s.build(t, 1), 3)
		s2 := startMapNode(t, tn, 2, true, s.build(t, 1), 3)
		d3 := startMapNode(t, tn, 3, false, s.build(t, 2), 1, 2)
		d3.MapVersionHeard(s1.id(), 1)
		bubble.Pass(time.Minute)
		if a, b := s1.takes(), s2.takes(); !slices.Equal(a, []uint64{2}) || !slices.Equal(b, []uint64{2}) {
			t.Errorf("the servers took %v and %v, want version 2 each", a, b)
		}
	})
}

// Neighbor 9 is a server on the way to server 1, and no peer.
func TestAPassedServersVersionMakesTheDeviceAskThoseBehindIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		s1 := startMapNode(t, tn, 1, true, s.build(t, 2), 3, 4)
		d3 := startMapNode(t, tn, 3, false, s.build(t, 1), 1)
		d4 := startMapNode(t, tn, 4, false, s.build(t, 3), 1)
		d3.MapVersionHeard(netmap.NodeID{9}, 2)
		bubble.Pass(time.Minute)
		if got := d3.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the device behind took %v, want version 2", got)
		}
		d4.MapVersionHeard(netmap.NodeID{9}, 2)
		bubble.Pass(time.Minute)
		if got := s1.takes(); !slices.Equal(got, []uint64{3}) {
			t.Errorf("the server took %v, want version 3", got)
		}
	})
}

// A server that was away while the map came gets it no later after its return than
// it was away.
func TestAServerThatWasAwayIsOfferedTheMap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		d3 := startMapNode(t, tn, 3, false, s.build(t, 1), 1)
		d3.runs(s.build(t, 2))
		bubble.Pass(3 * time.Hour)
		s1 := startMapNode(t, tn, 1, true, s.build(t, 1), 3)
		bubble.Pass(3*time.Hour + time.Minute)
		if got := s1.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the server took %v, want version 2", got)
		}
	})
}

// One the device has a link to says that it is back, and needn't wait that long.
func TestANeighborThatWasAwayIsOfferedTheMapAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		d3 := startMapNode(t, tn, 3, false, s.build(t, 1), 1)
		d3.MapVersionHeard(netmap.NodeID{1}, 1)
		d3.runs(s.build(t, 2))
		bubble.Pass(8 * time.Hour)
		s1 := startMapNode(t, tn, 1, true, s.build(t, 1), 3)
		d3.MapVersionHeard(s1.id(), 1)
		bubble.Pass(time.Minute)
		if got := s1.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the server took %v, want version 2", got)
		}
	})
}

// bad are the envelopes that no node running version 2 of s takes.
func bad(t *testing.T, s *mapSpace) map[string][]byte {
	t.Helper()
	other := newMapSpace(t)
	forged := *s
	forged.signing = other.signing
	broken := s.build(t, 3).Bytes()
	broken[len(broken)/2] ^= 1
	return map[string][]byte{
		"the same version": s.build(t, 2).Bytes(),
		"an older map":     s.build(t, 1).Bytes(),
		"another space's":  other.build(t, 3).Bytes(),
		"another signer's": forged.build(t, 3).Bytes(),
		"a changed byte":   broken,
		"rubbish":          bytes.Repeat([]byte("map"), 100_000),
		"nothing":          nil,
	}
}

func TestAMapThatDoesntCheckIsNeverTaken(t *testing.T) {
	s := newMapSpace(t)
	for name, envelope := range bad(t, s) {
		t.Run("offered: "+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tn := blobstest.New()
				server := startMapNode(t, tn, 1, true, s.build(t, 2), 3)
				if got := offer(t, tn, overlay(3), server.addr, 9, envelope); got != statusBadRequest {
					t.Errorf("the server answered %d, want %d", got, statusBadRequest)
				}
				if got := server.takes(); got != nil {
					t.Errorf("the server took %v", got)
				}
			})
		})
		t.Run("served: "+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tn := blobstest.New()
				device := startMapNode(t, tn, 3, false, s.build(t, 2), 1)
				var asked atomic.Int32
				serveMaps(t, tn, 1, &asked, func() []byte { return envelope })
				device.MapVersionHeard(netmap.NodeID{1}, 9)
				bubble.Pass(time.Minute)
				if got := device.takes(); got != nil || asked.Load() == 0 {
					t.Errorf("the device took %v, asked %d times", got, asked.Load())
				}
			})
		})
	}
}

// offer hands envelope over from a raw client, and returns the server's last
// answer (0xff: it closed without one).
func offer(t *testing.T, tn *blobstest.Net, from, to netip.Addr, version uint64, envelope []byte) status {
	t.Helper()
	c, err := tn.Dial(context.Background(), from, netip.AddrPortFrom(to, Port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	req := mapRequest{have: version, version: version, size: uint64(len(envelope))}.encode()
	if _, err := c.Write(req[:]); err != nil {
		t.Fatal(err)
	}
	st, err := readStatus(c)
	if err == nil && st == statusSend {
		if _, err := c.Write(envelope); err != nil {
			t.Fatal(err)
		}
		st, err = readStatus(c)
	}
	if err != nil {
		return 0xff
	}
	return st
}

// serveMaps is a raw server that answers any question with envelope's (nil: it has
// nothing to give; empty: it hangs up).
func serveMaps(t *testing.T, tn *blobstest.Net, n byte, asked *atomic.Int32, envelope func() []byte) {
	tn.Fake(t, netip.AddrPortFrom(overlay(n), Port), func(c net.Conn) {
		var req [requestSize]byte
		if _, err := io.ReadFull(c, req[:]); err != nil {
			return
		}
		asked.Add(1)
		b := envelope()
		if b == nil {
			_, _ = c.Write([]byte{byte(statusSame)})
			return
		}
		if len(b) == 0 {
			return
		}
		head := [responseHeaderSize]byte{byte(statusOK)}
		binary.BigEndian.PutUint64(head[1:], uint64(len(b)))
		_, _ = c.Write(append(head[:], b...))
	})
}

// Device 3 is in the map; 4 isn't (never was, or is removed by the next one).
func TestOnlyAPeerGetsAMapOrHandsOneIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		server := startMapNode(t, tn, 1, true, s.build(t, 2), 3)
		v3 := s.build(t, 3).Bytes()
		for name, from := range map[string]netip.Addr{"a node outside the map": overlay(4), "a process on the host": {}} {
			if got := offer(t, tn, from, server.addr, 3, v3); got != 0xff {
				t.Errorf("%s was answered %d as it offered a map", name, got)
			}
			if got := offer(t, tn, from, server.addr, 0, nil); got != 0xff {
				t.Errorf("%s was answered %d as it asked for the map", name, got)
			}
		}
		if got := server.takes(); got != nil {
			t.Fatalf("the server took %v", got)
		}
		if got := offer(t, tn, overlay(3), server.addr, 0, nil); got != statusOK {
			t.Errorf("the peer was answered %d as it asked for the map", got)
		}

		// Removed while it hands a map over.
		c, err := tn.Dial(context.Background(), overlay(3), netip.AddrPortFrom(server.addr, Port))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		req := mapRequest{have: 3, version: 3, size: uint64(len(v3))}.encode()
		_, _ = c.Write(req[:])
		if st, err := readStatus(c); err != nil || st != statusSend {
			t.Fatalf("answered %d, %v", st, err)
		}
		server.plan.Peers = nil
		server.Update(server.plan)
		_, _ = c.Write(v3)
		if st, err := readStatus(c); err == nil {
			t.Errorf("the removed peer was answered %d", st)
		}
		if got := server.takes(); got != nil {
			t.Errorf("the server took %v from a peer removed meanwhile", got)
		}
	})
}

// A neighbor that tells a new, higher version in every message and has nothing, or
// rubbish, to give, or hangs up, costs ever fewer questions, and keeps no map from another one.
func TestAFalseVersionCostsFewQuestions(t *testing.T) {
	for name, gives := range map[string][]byte{"nothing": nil, "no answer": {}, "rubbish": bytes.Repeat([]byte{7}, 1000)} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, tn := newMapSpace(t), blobstest.New()
				device := startMapNode(t, tn, 3, false, s.build(t, 1), 1, 2)
				var asked atomic.Int32
				serveMaps(t, tn, 1, &asked, func() []byte { return gives })
				for i := range uint64(24 * 60 * 6) {
					device.MapVersionHeard(netmap.NodeID{1}, 1000+i)
					bubble.Pass(10 * time.Second)
				}
				// 13, and a few for each time its first two waits fit between
				// two messages: it seems gone then.
				if n := asked.Load(); n < 1 || n > 30 {
					t.Errorf("%d questions in a day, want at least one and few", n)
				}
				startMapNode(t, tn, 2, true, s.build(t, 2), 3)
				device.MapVersionHeard(netmap.NodeID{2}, 2)
				bubble.Pass(time.Minute)
				if got := device.takes(); !slices.Equal(got, []uint64{2}) {
					t.Errorf("the device took %v from the honest server, want version 2", got)
				}
			})
		})
	}
}

// A node that can't write its file takes each version once, and the next one again.
func TestAMapThatCouldNotBeSavedIsNotFetchedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		device := startMapNode(t, tn, 3, false, s.build(t, 1), 1, 2)
		device.broken = true
		served := s.build(t, 2)
		var asked atomic.Int32
		for _, n := range []byte{1, 2} {
			serveMaps(t, tn, n, &asked, func() []byte { return served.Bytes() })
			device.MapVersionHeard(netmap.NodeID{n}, 2)
		}
		bubble.Pass(24 * time.Hour)
		if got := device.takes(); !slices.Equal(got, []uint64{2}) || asked.Load() != 1 {
			t.Errorf("the device took %v in %d questions, want version 2 in one", got, asked.Load())
		}
		served = s.build(t, 3)
		device.MapVersionHeard(netmap.NodeID{1}, 3)
		bubble.Pass(time.Minute)
		if got := device.takes(); !slices.Equal(got, []uint64{2, 3}) {
			t.Errorf("the device took %v, want version 3 too", got)
		}
	})
}

// Peers that stall while they hand over the largest map there is hold no more than
// two places, one each, and only until they are given up.
func TestPeersOfferingRubbishAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		server := startMapNode(t, tn, 1, true, s.build(t, 1), 3, 4, 5)
		v2 := s.build(t, 2).Bytes()
		stall := func(from byte, size uint64) status {
			c, err := tn.Dial(context.Background(), overlay(from), netip.AddrPortFrom(server.addr, Port))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			req := mapRequest{have: 9, version: 9, size: size}.encode()
			_, _ = c.Write(req[:])
			st, _ := readStatus(c)
			return st
		}
		if got := stall(3, netmap.MaxEnvelopeSize+1); got != statusBadRequest {
			t.Errorf("a map over the limit was answered %d", got)
		}
		if a, b := stall(3, netmap.MaxEnvelopeSize), stall(3, netmap.MaxEnvelopeSize); a != statusSend || b != statusBusy {
			t.Errorf("one peer's two offers were answered %d and %d", a, b)
		}
		if got := stall(4, netmap.MaxEnvelopeSize); got != statusSend {
			t.Errorf("a second peer's offer was answered %d", got)
		}
		if got := offer(t, tn, overlay(5), server.addr, 2, v2); got != statusBusy {
			t.Errorf("a third peer's offer was answered %d", got)
		}
		bubble.Pass(fast.IdleTimeout + time.Second)
		if got := offer(t, tn, overlay(5), server.addr, 2, v2); got != statusSame {
			t.Errorf("the honest offer was answered %d after the others stalled", got)
		}
		if got := server.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the server took %v, want version 2", got)
		}
	})
}

// The map that comes while a server is still being asked about the last one is
// offered to that server too.
func TestAMapThatComesDuringAQuestionIsOffered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		device := startMapNode(t, tn, 3, false, s.build(t, 1), 1)
		offered, answer := make(chan uint64, 8), make(chan struct{})
		tn.Fake(t, netip.AddrPortFrom(overlay(1), Port), func(c net.Conn) {
			var b [requestSize]byte
			if _, err := io.ReadFull(c, b[:]); err != nil {
				return
			}
			q := decodeMapRequest(b)
			offered <- q.version
			<-answer
			_, _ = c.Write([]byte{byte(statusSame)})
		})
		device.runs(s.build(t, 2))
		if got := <-offered; got != 2 {
			t.Fatalf("version %d offered first", got)
		}
		device.runs(s.build(t, 3))
		close(answer)
		select {
		case got := <-offered:
			if got != 3 {
				t.Errorf("version %d offered next, want 3", got)
			}
		case <-time.After(time.Hour):
			t.Error("version 3 was never offered")
		}
	})
}

// Two devices that offer the same map at the same moment are both served, and the
// node gets it once.
func TestAMapHandedOverTwiceIsTakenOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		server := startMapNode(t, tn, 1, true, s.build(t, 1), 3, 4)
		v2 := s.build(t, 2).Bytes()
		var conns []net.Conn
		for _, from := range []byte{3, 4} {
			c, err := tn.Dial(context.Background(), overlay(from), netip.AddrPortFrom(server.addr, Port))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			req := mapRequest{have: 2, version: 2, size: uint64(len(v2))}.encode()
			_, _ = c.Write(req[:])
			if st, err := readStatus(c); err != nil || st != statusSend {
				t.Fatalf("answered %d, %v", st, err)
			}
			conns = append(conns, c)
		}
		for _, c := range conns {
			_, _ = c.Write(v2)
			if st, err := readStatus(c); err != nil || st != statusSame {
				t.Errorf("answered %d, %v once the map was over", st, err)
			}
		}
		if got := server.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the server took %v, want version 2 once", got)
		}
	})
}

// hands is how long n's HandToLeftOut of m took, with each of to told as by a probe.
func (n *mapNode) hands(m *netmap.Map, to ...*mapNode) time.Duration {
	var ids []netmap.NodeID
	for _, peer := range n.plan.Peers {
		ids = append(ids, peer.ID)
	}
	began := time.Now()
	n.HandToLeftOut(context.Background(), m, ids, func(id netmap.NodeID) {
		for _, other := range to {
			if other.id() == id {
				other.MapVersionHeard(n.id(), m.Header().Order())
			}
		}
	})
	return time.Since(began)
}

// A peer that a map leaves out has it before HandToLeftOut returns, whichever of the two listens.
func TestThoseAMapLeavesOutAreHandedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		v1, v2 := s.build(t, 1), s.build(t, 2)
		server := startMapNode(t, tn, 1, true, v1, 2, 3, 4)
		other := startMapNode(t, tn, 2, true, v1, 1)
		home := startMapNodeWith(t, tn, 3, homeNode, v1, 1)
		device := startMapNode(t, tn, 4, false, v1, 1)
		if took := server.hands(v2, other, home, device); took > mapWait {
			t.Errorf("it took %v", took)
		}
		synctest.Wait()
		for _, n := range []*mapNode{other, home, device} {
			if got := n.takes(); !slices.Equal(got, []uint64{2}) {
				t.Errorf("node %v took %v before the map was applied, want version 2", n.addr, got)
			}
		}
		if took := server.hands(v2, other, home, device); took != 0 {
			t.Errorf("the same map again took %v", took)
		}
	})
}

// One that got the map elsewhere says so with its question, and the end of an older map's
// exchange says nothing.
func TestOneThatHasTheMapAlreadyIsNotWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		v1, v2, v3 := s.build(t, 1), s.build(t, 2), s.build(t, 3)
		server := startMapNode(t, tn, 1, true, v2, 4)
		device := startMapNode(t, tn, 4, false, v1, 1)
		go func() {
			bubble.Sleep(time.Second)
			server.hasMap(device.id().String(), v2.Bytes())
			bubble.Sleep(time.Second)
			if st := offer(t, tn, device.addr, server.addr, 3, v3.Bytes()); st != statusSame {
				t.Errorf("the server answered %v", st)
			}
		}()
		if took := server.hands(v3); took != 2*time.Second {
			t.Errorf("it took %v, want the 2s until the device said that it has the map", took)
		}
	})
}

// A peer that caught up before it was asked is asked about the next version as soon as any.
func TestAnUnaskedQuestionDoesntDelayTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		device := startMapNode(t, tn, 3, false, s.build(t, 2), 1)
		startMapNode(t, tn, 1, true, s.build(t, 3), 3)
		for _, told := range []uint64{1, 2, 3} {
			device.MapVersionHeard(netmap.NodeID{1}, told)
		}
		bubble.Pass(mapWait)
		if got := device.takes(); !slices.Equal(got, []uint64{3}) {
			t.Errorf("the device took %v within the first wait, want version 3", got)
		}
	})
}

// Peers that don't answer, or hold the connection, cost the bound once, all together. One that
// stays can have the map meanwhile.
func TestThoseThatDontTakeTheMapDontHoldItUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		v1, v2 := s.build(t, 1), s.build(t, 2)
		for n, slow := range map[byte]func(net.Conn){
			10: func(c net.Conn) { _, _ = io.Copy(io.Discard, c) },
			11: func(c net.Conn) { // asks for it and doesn't read on
				_, _ = io.ReadFull(c, make([]byte, requestSize))
				_, _ = c.Write([]byte{byte(statusSend)})
				<-t.Context().Done()
			},
			12: func(c net.Conn) { // offers one of its own, a byte at a time
				_, _ = io.ReadFull(c, make([]byte, requestSize))
				_, _ = c.Write(append([]byte{byte(statusOK)}, binary.BigEndian.AppendUint64(nil, 1<<20)...))
				for {
					if _, err := c.Write([]byte{0}); err != nil {
						return
					}
					bubble.Sleep(100 * time.Millisecond)
				}
			},
			13: func(c net.Conn) { // refuses
				_, _ = io.ReadFull(c, make([]byte, requestSize))
				_, _ = c.Write([]byte{byte(statusBadRequest)})
			},
		} {
			tn.Fake(t, netip.AddrPortFrom(overlay(n), Port), slow)
		}
		server := startMapNode(t, tn, 1, true, v1, 10, 11, 12, 13, 14)
		server.plan.Peers = append(server.plan.Peers, Peer{ID: netmap.NodeID{2}, Addrs: []netip.Addr{overlay(2)}})
		server.Update(server.plan)
		stays := startMapNode(t, tn, 2, false, v1, 1)
		stays.MapVersionHeard(server.id(), 2)
		if took := server.hands(v2); took != HandWithin {
			t.Errorf("it took %v, want %v", took, HandWithin)
		}
		if got := stays.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the one that stays took %v meanwhile, want version 2", got)
		}
		bubble.Pass(time.Second)
	})
}

// Devices that hear of a new map at once don't ask at once.
func TestDevicesAskAtDifferentMoments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		start := time.Now()
		var mu sync.Mutex
		var at []time.Duration
		tn.Fake(t, netip.AddrPortFrom(overlay(1), Port), func(net.Conn) {
			mu.Lock()
			defer mu.Unlock()
			at = append(at, time.Since(start))
		})
		var devices []*mapNode
		for n := range byte(20) {
			devices = append(devices, startMapNode(t, tn, 10+n, false, s.build(t, 1), 1))
		}
		for _, d := range devices {
			d.MapVersionHeard(netmap.NodeID{1}, 2)
		}
		bubble.Pass(10 * time.Second)
		mu.Lock()
		defer mu.Unlock()
		if len(at) < 20 || at[0] == 0 || at[19]-at[0] < mapWait/3 {
			t.Errorf("the devices asked at %v", at)
		}
	})
}

// A machine with no map yet, whose service never ran, gets one from the server it
// may ask, whichever of its addresses answers, and nothing from what isn't a map.
func TestAFirstMapIsAskedForWithoutAPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tn := newMapSpace(t), blobstest.New()
		m := s.build(t, 2)
		startMapNode(t, tn, 1, true, m, 3)
		var asked atomic.Int32
		serveMaps(t, tn, 5, &asked, func() []byte { return nil })
		serveMaps(t, tn, 6, &asked, func() []byte { return make([]byte, netmap.MaxEnvelopeSize+1) })
		newcomer := NewOnNet(Options{Limits: fast, Log: slog.New(slog.DiscardHandler)}, Net{Listen: tn.Listen, Dial: tn.Dial})
		for _, tc := range []struct {
			name  string
			local netip.Addr
			addrs []netip.Addr
			want  []byte
		}{
			{"a server", overlay(3), []netip.Addr{overlay(1)}, m.Bytes()},
			{"its second address", overlay(3), []netip.Addr{overlay(9), overlay(1)}, m.Bytes()},
			{"a server that doesn't know it", overlay(4), []netip.Addr{overlay(1)}, nil},
			{"a server without a map to give", overlay(3), []netip.Addr{overlay(5)}, nil},
			{"more than a map can be", overlay(3), []netip.Addr{overlay(6)}, nil},
			{"nobody", overlay(3), nil, nil},
		} {
			got, err := newcomer.FirstMap(context.Background(), "", []netip.Addr{tc.local}, Peer{ID: netmap.NodeID{1}, Addrs: tc.addrs})
			if !bytes.Equal(got, tc.want) || (err == nil) != (tc.want != nil) {
				t.Errorf("%s: %d bytes, %v; want %d bytes", tc.name, len(got), err, len(tc.want))
			}
		}
	})
}
