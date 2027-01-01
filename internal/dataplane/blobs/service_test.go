package blobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// memStore is a Store in memory that records what it was asked.
type memStore struct {
	mu     sync.Mutex
	blobs  map[[32]byte][]byte
	index  map[[32]byte]netmap.BlobRef
	saves  int
	prunes int
}

func newMemStore(blobs ...[]byte) *memStore {
	s := &memStore{blobs: map[[32]byte][]byte{}, index: map[[32]byte]netmap.BlobRef{}}
	for _, b := range blobs {
		s.blobs[sha256.Sum256(b)] = b
	}
	return s
}

func (s *memStore) Index() []netmap.BlobRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []netmap.BlobRef
	for sha, ref := range s.index {
		if _, ok := s.blobs[sha]; ok {
			out = append(out, ref)
		}
	}
	return out
}

func (s *memStore) Load(ref netmap.BlobRef) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blobs[ref.SHA256]
}

func (s *memStore) Save(ref netmap.BlobRef, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blobs[ref.SHA256] = data
	if s.index == nil {
		s.index = map[[32]byte]netmap.BlobRef{}
	}
	s.index[ref.SHA256] = ref
	s.saves++
	return nil
}

func (s *memStore) Prune(keep []netmap.BlobRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prunes++
	kept := map[[32]byte][]byte{}
	index := map[[32]byte]netmap.BlobRef{}
	for _, r := range keep {
		if b, ok := s.blobs[r.SHA256]; ok {
			kept[r.SHA256] = b
			index[r.SHA256] = r
		}
	}
	s.blobs, s.index = kept, index
	return nil
}

func (s *memStore) has(ref netmap.BlobRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.blobs[ref.SHA256]
	return ok
}

// geoip makes a list blob holding the given prefixes, and its reference.
func geoip(t *testing.T, name string, prefixes ...string) ([]byte, netmap.BlobRef) {
	t.Helper()
	var b lists.Builder
	for _, p := range prefixes {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	set, _ := b.Build()
	data := set.Blob()
	return data, refOf(netmap.BlobGeoIP, name, data)
}

func refOf(kind netmap.BlobKind, name string, data []byte) netmap.BlobRef {
	return netmap.BlobRef{Kind: kind, SHA256: sha256.Sum256(data), Size: uint64(len(data)), Name: name}
}

var fast = Limits{RetryMin: 20 * time.Millisecond, RetryMax: 100 * time.Millisecond, ListenRetry: 20 * time.Millisecond,
	DialTimeout: time.Second, IdleTimeout: 2 * time.Second}

// logBuffer collects a service's log lines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type node struct {
	*Service
	addr netip.Addr
	log  *logBuffer
	stop func()
}

func overlay(n byte) netip.Addr { return netip.AddrFrom4([4]byte{100, 64, 0, n}) }

var serverAnswers = []Answer{AnswerBlobs, AnswerMaps, AnswerNews(func() []byte { return []byte("now") })}

func startNode(t *testing.T, tn *blobstest.Net, n byte, store Store, limits Limits, wrap ...func(slog.Handler) slog.Handler) node {
	t.Helper()
	logs := &logBuffer{}
	var h slog.Handler = slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})
	for _, w := range wrap {
		h = w(h)
	}
	s := NewOnNet(Options{Store: store, Limits: limits, Log: slog.New(h), Answers: serverAnswers}, Net{Listen: tn.Listen, Dial: tn.Dial})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("log of %v:\n%s", overlay(n), logs)
		}
	})
	return node{Service: s, addr: overlay(n), log: logs, stop: stop}
}

// plan is a server's plan: it listens, and fetches from peers in order.
// Every other test address (100.64.0.1-9) is a peer too, after them: the
// nodes that fetch from it.
func (n node) plan(want []netmap.BlobRef, peers ...node) Plan {
	p := Plan{Want: want, Local: []netip.Addr{n.addr}, Listen: []netip.Addr{n.addr}}
	listed := map[netip.Addr]bool{n.addr: true}
	for _, peer := range peers {
		p.Peers = append(p.Peers, Peer{ID: netmap.NodeID{peer.addr.As4()[3]}, Addrs: []netip.Addr{peer.addr}})
		listed[peer.addr] = true
	}
	for i := byte(1); i <= 9; i++ {
		if a := overlay(i); !listed[a] {
			p.Peers = append(p.Peers, Peer{ID: netmap.NodeID{i}, Addrs: []netip.Addr{a}})
		}
	}
	return p
}

func waitServing(t *testing.T, tn *blobstest.Net, server node, ref netmap.BlobRef) {
	t.Helper()
	soon(t, "the server holding the blob", func() bool { _, ok := server.Get(ref.SHA256); return ok })
	soon(t, "the server listening", func() bool { return tn.Listener(netip.AddrPortFrom(server.addr, Port)) != nil })
}

// soon gives the services a second, many rounds of their retries.
func soon(t *testing.T, what string, cond func() bool) {
	t.Helper()
	bubble.Pass(time.Second)
	if !cond() {
		t.Fatalf("not after a second: %s", what)
	}
}

func TestADeviceFetchesItsListFromAServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24", "2001:db8::/32")
		header := ref
		header.Name = ""
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), fast)
		server.Update(server.plan([]netmap.BlobRef{header}))
		store := newMemStore()
		device := startNode(t, tn, 2, store, fast)
		device.Update(device.plan([]netmap.BlobRef{ref}, server))

		soon(t, "the device holding the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		got, _ := device.Get(ref.SHA256)
		if !bytes.Equal(got, data) {
			t.Fatal("the device holds other bytes")
		}
		if r, b, ok := device.Latest(netmap.BlobGeoIP, "dm"); !ok || r != ref || !bytes.Equal(b, data) {
			t.Fatalf("Latest(geoip, dm) = %v, %v", r, ok)
		}
		soon(t, "the list stored", func() bool { return store.has(ref) })
		if st := device.Status(); st.Fetched != 1 || st.Held != 1 || st.Wanted != 1 || st.Rejected != 0 {
			t.Errorf("device status %+v", st)
		}
		soon(t, "the server counting it", func() bool { return server.Status().Served == 1 })
		if st := server.Status(); st.Loaded != 1 || st.ServedBytes != ref.Size {
			t.Errorf("server status %+v", st)
		}
		if !strings.Contains(device.log.String(), `msg="blob fetched"`) {
			t.Errorf("no fetch in the log:\n%s", device.log)
		}
	})
}

// Without a link nothing is asked for again: a question would wait in vain, or wake a machine
// that rests. Once a link is up, both go at once.
func TestWhatIsMissingWaitsForALink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		s, tn := newMapSpace(t), blobstest.New()
		var up atomic.Bool
		var asked atomic.Int32
		device := startNode(t, tn, 3, newMemStore(), Limits{})                            // the usual waits
		tn.Fake(t, netip.AddrPortFrom(overlay(5), Port), func(net.Conn) { asked.Add(1) }) // has nothing
		server := startNode(t, tn, 1, newMemStore(data), fast)
		plan := device.plan([]netmap.BlobRef{ref}, server)
		plan.Linked = up.Load
		device.Update(plan)
		soon(t, "a first round", func() bool { return asked.Load() > 0 })
		mapDevice := startMapNode(t, tn, 4, false, s.build(t, 2), 2)
		mapDevice.plan.Linked = up.Load
		mapDevice.Update(mapDevice.plan)
		bubble.Pass(time.Minute)

		before := asked.Load()
		bubble.Pass(6 * time.Hour)
		if n := asked.Load() - before; n != 0 {
			t.Errorf("asked %d times without a link", n)
		}
		server.Update(server.plan([]netmap.BlobRef{{Kind: ref.Kind, Size: ref.Size, SHA256: ref.SHA256}}))
		mapServer := startMapNode(t, tn, 2, true, s.build(t, 1), 4)
		mapDevice.MapVersionHeard(mapServer.id(), 1)
		bubble.Pass(6 * time.Hour)
		if got := mapServer.takes(); len(got) != 0 {
			t.Errorf("without a link the server took maps %v", got)
		}
		up.Store(true)
		device.AskAgain()
		mapDevice.AskAgain()
		soon(t, "the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		if got := mapServer.takes(); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the server took maps %v, want version 2", got)
		}
	})
}

// onRecord calls on with each record before the wrapped handler handles it.
type onRecord struct {
	slog.Handler
	on func(slog.Record)
}

func (h onRecord) Handle(ctx context.Context, r slog.Record) error {
	h.on(r)
	return h.Handler.Handle(ctx, r)
}

func (h onRecord) WithAttrs(attrs []slog.Attr) slog.Handler {
	return onRecord{Handler: h.Handler.WithAttrs(attrs), on: h.on}
}

func (h onRecord) WithGroup(name string) slog.Handler {
	return onRecord{Handler: h.Handler.WithGroup(name), on: h.on}
}

// A reader of "blob fetched" (the lab) looks for the blob in the device's
// store right away.
func TestAFetchedBlobIsInTheStoreWhenItsFetchIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		header := ref
		header.Name = ""
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), fast)
		server.Update(server.plan([]netmap.BlobRef{header}))

		store := newMemStore()
		logged := make(chan bool, 1)
		device := startNode(t, tn, 2, store, fast, func(h slog.Handler) slog.Handler {
			return onRecord{Handler: h, on: func(r slog.Record) {
				if r.Message == "blob fetched" {
					select {
					case logged <- store.has(ref):
					default:
					}
				}
			}}
		})
		device.Update(device.plan([]netmap.BlobRef{ref}, server))

		select {
		case stored := <-logged:
			if !stored {
				t.Fatal("the device logged the blob fetched before its store had it")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the blob fetched")
		}
	})
}

// tamperingPeer answers every request with a blob of the right size and
// the wrong bytes.
func tamperingPeer(t *testing.T, tn *blobstest.Net, at netip.Addr, size int, served *atomic.Int32) {
	tn.Fake(t, netip.AddrPortFrom(at, Port), func(c net.Conn) {
		var req [requestSize]byte
		if _, err := io.ReadFull(c, req[:]); err != nil {
			return
		}
		head := [responseHeaderSize]byte{byte(statusOK)}
		binary.BigEndian.PutUint64(head[1:], uint64(size))
		_, _ = c.Write(head[:])
		_, _ = c.Write(bytes.Repeat([]byte{0x5a}, size))
		if served != nil {
			served.Add(1)
		}
	})
}

func TestATamperedBlobIsRejectedAndFetchedFromAnotherPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		tn := blobstest.New()
		// The tampering peer comes first, and again in every round until the
		// good one listens.
		var tampered atomic.Int32
		tamperingPeer(t, tn, overlay(3), len(data), &tampered)
		good := startNode(t, tn, 1, newMemStore(data), fast)
		good.Update(good.plan([]netmap.BlobRef{ref}))
		store := newMemStore()
		device := startNode(t, tn, 2, store, fast)
		bad := node{addr: overlay(3)}
		device.Update(device.plan([]netmap.BlobRef{ref}, bad, good)) // the tampering peer first

		soon(t, "the device holding the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		soon(t, "the tampered copy served", func() bool { return tampered.Load() > 0 })
		got, _ := device.Get(ref.SHA256)
		if !bytes.Equal(got, data) {
			t.Fatal("the device holds the tampered bytes")
		}
		if st := device.Status(); st.Rejected == 0 || st.Fetched != 1 {
			t.Errorf("status %+v", st)
		}
		if b := store.Load(ref); !bytes.Equal(b, data) {
			t.Error("the store has other bytes")
		}
		if !strings.Contains(device.log.String(), `msg="blob rejected: the peer sent something else; trying another peer"`) {
			t.Errorf("no rejection in the log:\n%s", device.log)
		}
	})
}

func TestATamperedStoredBlobIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		tampered := bytes.Clone(data)
		tampered[len(tampered)-1] ^= 1
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), fast)
		server.Update(server.plan([]netmap.BlobRef{ref}))
		store := &memStore{blobs: map[[32]byte][]byte{ref.SHA256: tampered}}
		device := startNode(t, tn, 2, store, fast)
		device.Update(device.plan([]netmap.BlobRef{ref}, server))

		soon(t, "the device holding the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		if st := device.Status(); st.StoreRejected != 1 || st.Fetched != 1 || st.Loaded != 0 {
			t.Errorf("status %+v", st)
		}
		soon(t, "the store repaired", func() bool { return bytes.Equal(store.Load(ref), data) })
	})
}

func TestABlobInTheStoreNeedsNoPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		tn := blobstest.New()
		device := startNode(t, tn, 2, newMemStore(data), fast)
		device.Update(device.plan([]netmap.BlobRef{ref}))
		soon(t, "the device holding the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		if st := device.Status(); st.Loaded != 1 || st.Fetched != 0 {
			t.Errorf("status %+v", st)
		}
	})
}

func TestStoredListsAreThereForTheFirstRules(t *testing.T) {
	data, ref := geoip(t, "dm", "192.0.2.0/24")
	former, formerRef := geoip(t, "de", "198.51.100.0/24")
	_, newRef := geoip(t, "de", "203.0.113.0/24")
	store := newMemStore(data)
	if err := store.Save(formerRef, former); err != nil {
		t.Fatal(err)
	}
	device := New(Options{Store: store})
	device.Update(Plan{Want: []netmap.BlobRef{ref, newRef}})
	device.LoadStored()
	if _, ok := device.Get(ref.SHA256); !ok {
		t.Error("the stored list isn't held")
	}
	if got, _, ok := device.Latest(netmap.BlobGeoIP, "de"); !ok || got != formerRef {
		t.Errorf("Latest = %v, %v; want the former list while the new one is missing", got, ok)
	}
}

func TestTheFormerListServesUntilItsSuccessorIsVerified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, ref1 := geoip(t, "dm", "192.0.2.0/24")
		v2, ref2 := geoip(t, "dm", "198.51.100.0/24")
		tn := blobstest.New()
		store := newMemStore(v1)
		device := startNode(t, tn, 2, store, fast)
		device.Update(device.plan([]netmap.BlobRef{ref1}))
		soon(t, "v1 held", func() bool { _, ok := device.Get(ref1.SHA256); return ok })

		// A new map moves to v2, which no peer has yet.
		serverStore := newMemStore()
		server := startNode(t, tn, 1, serverStore, fast)
		server.Update(server.plan(nil))
		device.Update(device.plan([]netmap.BlobRef{ref2}, server))
		bubble.Pass(time.Second) // a few failed rounds
		if r, b, ok := device.Latest(netmap.BlobGeoIP, "dm"); !ok || r != ref1 || !bytes.Equal(b, v1) {
			t.Fatalf("while v2 is missing, Latest(geoip, dm) = %v, %v; want v1", r, ok)
		}
		if !store.has(ref1) {
			t.Fatal("v1 was pruned from the store before v2 arrived")
		}
		// A peer that answers v1 requests still gets it: the device holds it.
		if _, ok := device.Get(ref1.SHA256); !ok {
			t.Fatal("v1 not held")
		}

		// The server gets v2, and a later round of the device's finds it.
		if err := serverStore.Save(ref2, v2); err != nil {
			t.Fatal(err)
		}
		server.Update(server.plan([]netmap.BlobRef{ref2}))
		soon(t, "v2 held", func() bool { _, ok := device.Get(ref2.SHA256); return ok })
		if r, _, ok := device.Latest(netmap.BlobGeoIP, "dm"); !ok || r != ref2 {
			t.Fatalf("Latest(geoip, dm) = %v, %v; want v2", r, ok)
		}
		soon(t, "v1 dropped", func() bool { _, ok := device.Get(ref1.SHA256); return !ok && !store.has(ref1) })
		if !store.has(ref2) {
			t.Error("v2 not stored")
		}
	})
}

func TestAServerHoldsTheWholeAvailabilitySetAndPassesItOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dm, dmRef := geoip(t, "", "192.0.2.0/24")
		de, deRef := geoip(t, "", "198.51.100.0/24")
		other := []byte("a blob of a kind this node doesn't read")
		otherRef := refOf(netmap.BlobKind(9), "", other)
		set := []netmap.BlobRef{dmRef, deRef, otherRef}
		tn := blobstest.New()
		seed := startNode(t, tn, 1, newMemStore(dm, de, other), fast)
		seed.Update(seed.plan(set))
		relay := startNode(t, tn, 2, nil, fast)
		relay.Update(relay.plan(set, seed))
		device := startNode(t, tn, 3, nil, fast)
		named := deRef
		named.Name = "de"
		device.Update(device.plan([]netmap.BlobRef{named}, relay)) // reaches only the relay
		soon(t, "the relay holding the set", func() bool { return relay.Status().Held == 3 })
		soon(t, "the device holding its list", func() bool { _, ok := device.Get(deRef.SHA256); return ok })
		if st := device.Status(); st.Wanted != 1 || st.Held != 1 {
			t.Errorf("device status %+v", st)
		}
	})
}

func TestNothingIsServedThatIsNotHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		_, unknown := geoip(t, "de", "198.51.100.0/24")
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), fast)
		server.Update(server.plan([]netmap.BlobRef{ref}))
		waitServing(t, tn, server, ref)

		ask := func(req []byte) []byte {
			t.Helper()
			c, err := tn.Dial(context.Background(), overlay(9), netip.AddrPortFrom(server.addr, Port))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err := c.Write(req); err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(c)
			return b
		}
		r := request{sha256: unknown.SHA256}.encode()
		if got := ask(r[:]); !bytes.Equal(got, []byte{byte(statusNotHere)}) {
			t.Errorf("unknown blob: %x", got)
		}
		r = request{sha256: ref.SHA256, offset: ref.Size + 1}.encode()
		if got := ask(r[:]); !bytes.Equal(got, []byte{byte(statusBadRequest)}) {
			t.Errorf("offset past the end: %x", got)
		}
		r = request{sha256: ref.SHA256}.encode()
		r[3] = 2 // another version
		if got := ask(r[:]); !bytes.Equal(got, []byte{byte(statusBadRequest)}) {
			t.Errorf("other version: %x", got)
		}
		r = request{sha256: ref.SHA256, offset: 10}.encode()
		got := ask(r[:])
		if len(got) != responseHeaderSize+len(data)-10 || got[0] != byte(statusOK) ||
			binary.BigEndian.Uint64(got[1:9]) != ref.Size-10 || !bytes.Equal(got[9:], data[10:]) {
			t.Errorf("from offset 10: %x", got)
		}
		if st := server.Status(); st.NotHere != 1 {
			t.Errorf("status %+v", st)
		}

		// A device asking for what the server doesn't hold doesn't get it.
		device := startNode(t, tn, 2, nil, fast)
		device.Update(device.plan([]netmap.BlobRef{unknown}, server))
		bubble.Pass(time.Second)
		if st := device.Status(); st.Held != 0 || st.Rejected != 0 {
			t.Errorf("device status %+v", st)
		}
	})
}

func TestABrokenTransferResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24", "198.51.100.0/24", "2001:db8::/32", "2001:db8:1::/48")
		tn := blobstest.New()
		var mu sync.Mutex
		var offsets []uint64
		tn.Fake(t, netip.AddrPortFrom(overlay(1), Port), func(c net.Conn) {
			var b [requestSize]byte
			if _, err := io.ReadFull(c, b[:]); err != nil {
				return
			}
			req := decodeRequest(b)
			mu.Lock()
			offsets = append(offsets, req.offset)
			first := len(offsets) == 1
			mu.Unlock()
			head := [responseHeaderSize]byte{byte(statusOK)}
			binary.BigEndian.PutUint64(head[1:], uint64(len(data))-req.offset)
			_, _ = c.Write(head[:])
			rest := data[req.offset:]
			if first {
				rest = rest[:len(rest)/2] // and hang up
			}
			_, _ = c.Write(rest)
		})
		device := startNode(t, tn, 2, nil, fast)
		device.Update(device.plan([]netmap.BlobRef{ref}, node{addr: overlay(1)}))
		soon(t, "the device holding the list", func() bool { _, ok := device.Get(ref.SHA256); return ok })
		mu.Lock()
		defer mu.Unlock()
		if len(offsets) != 2 || offsets[0] != 0 || offsets[1] != uint64(len(data)/2) {
			t.Errorf("requests from offsets %v; want 0 then %d", offsets, len(data)/2)
		}
	})
}

func TestAPeerAnnouncingTheWrongLengthIsRejected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		tn := blobstest.New()
		tn.Fake(t, netip.AddrPortFrom(overlay(1), Port), func(c net.Conn) {
			var b [requestSize]byte
			_, _ = io.ReadFull(c, b[:])
			head := [responseHeaderSize]byte{byte(statusOK)}
			binary.BigEndian.PutUint64(head[1:], 1<<40) // far more than the blob
			_, _ = c.Write(head[:])
			_, _ = c.Write(data)
		})
		device := startNode(t, tn, 2, nil, fast)
		device.Update(device.plan([]netmap.BlobRef{ref}, node{addr: overlay(1)}))
		soon(t, "a rejection", func() bool { return device.Status().Rejected > 0 })
		if _, ok := device.Get(ref.SHA256); ok {
			t.Error("held a blob from a peer that broke the protocol")
		}
	})
}

func TestBlobsOverTheLimitsAreSkipped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		small, smallRef := geoip(t, "a", "192.0.2.0/24")
		_, bigRef := geoip(t, "b", "198.51.100.0/24", "203.0.113.0/24", "2001:db8::/32")
		limits := fast
		limits.MaxBlob = int64(bigRef.Size - 1)
		limits.MaxHeld = int64(smallRef.Size)
		tn := blobstest.New()
		device := startNode(t, tn, 2, newMemStore(small), limits)
		_, otherRef := geoip(t, "c", "192.0.2.0/25")
		device.Update(device.plan([]netmap.BlobRef{smallRef, bigRef, otherRef}))
		soon(t, "the small list held", func() bool { _, ok := device.Get(smallRef.SHA256); return ok })
		if st := device.Status(); st.Skipped != 2 || st.Wanted != 1 {
			t.Errorf("status %+v; want b over the per-blob limit and c over the total", st)
		}
	})
}

func TestAMapNamingABadListIsNotRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		junk := []byte("not a list")
		ref := refOf(netmap.BlobGeoIP, "dm", junk)
		tn := blobstest.New()
		store := newMemStore(junk)
		device := startNode(t, tn, 2, store, fast)
		device.Update(device.plan([]netmap.BlobRef{ref}))
		soon(t, "the list failed", func() bool { return device.Status().Failed == 1 })
		if _, ok := device.Get(ref.SHA256); ok {
			t.Error("held a list that doesn't decode")
		}
	})
}

func TestBusyPastThePerPeerLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24", "198.51.100.0/24", "2001:db8::/32")
		limits := fast
		limits.MaxConnsPerPeer = 1
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), limits)
		server.Update(server.plan([]netmap.BlobRef{ref}))
		waitServing(t, tn, server, ref)

		// One connection that never sends its request holds the peer's slot.
		hold, err := tn.Dial(context.Background(), overlay(9), netip.AddrPortFrom(server.addr, Port))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = hold.Close() }()
		soon(t, "the slot taken", func() bool {
			server.mu.Lock()
			defer server.mu.Unlock()
			return server.nconns == 1
		})
		c, err := tn.Dial(context.Background(), overlay(9), netip.AddrPortFrom(server.addr, Port))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		b, _ := io.ReadAll(c)
		if !bytes.Equal(b, []byte{byte(statusBusy)}) {
			t.Errorf("second connection got %x; want busy", b)
		}
		if st := server.Status(); st.Busy != 1 {
			t.Errorf("status %+v", st)
		}
	})
}

func TestServingIsRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(1<<20, time.Now)
		start := time.Now()
		for range 4 {
			if err := l.wait(context.Background(), 64<<10); err != nil {
				t.Fatal(err)
			}
		}
		// One burst is free, the other three take 64 KiB / 1 MiB/s each.
		if d := time.Since(start); d != 187500*time.Microsecond {
			t.Errorf("256 KiB at 1 MiB/s took %v", d)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := l.wait(ctx, 1<<20); !errors.Is(err, context.Canceled) {
			t.Errorf("wait on a cancelled context: %v", err)
		}
	})
}

func TestCheck(t *testing.T) {
	data, ref := geoip(t, "dm", "192.0.2.0/24")
	if err := Check(ref, data); err != nil {
		t.Errorf("good blob: %v", err)
	}
	for name, c := range map[string]struct {
		ref  netmap.BlobRef
		data []byte
		want error
	}{
		"short":         {ref, data[:len(data)-1], ErrMismatch},
		"flipped":       {ref, append(bytes.Clone(data[:len(data)-1]), data[len(data)-1]^1), ErrMismatch},
		"bad list":      {refOf(netmap.BlobGeoIP, "x", []byte("junk")), []byte("junk"), ErrUndecodable},
		"unknown kind":  {refOf(netmap.BlobKind(7), "", []byte("junk")), []byte("junk"), nil},
		"geosite bytes": {refOf(netmap.BlobGeoSite, "", []byte("junk")), []byte("junk"), nil},
	} {
		if err := Check(c.ref, c.data); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestStatusQuotesNothing(t *testing.T) {
	_, ref := geoip(t, "dm", "192.0.2.0/24")
	s := New(Options{})
	s.Update(Plan{Want: []netmap.BlobRef{ref}, Local: []netip.Addr{overlay(1)}, Listen: []netip.Addr{overlay(1)}, Peers: []Peer{{Addrs: []netip.Addr{overlay(2)}}}})
	out := fmt.Sprintf("%+v", s.Status())
	for _, leak := range []string{"100.64", "dm", fmt.Sprintf("%x", ref.SHA256[:4])} {
		if strings.Contains(out, leak) {
			t.Errorf("status %s quotes %q", out, leak)
		}
	}
}

// Through the tunnel every source is a peer's overlay address; a
// connection from anything else gets nothing at all.
func TestOnlyPeersAreServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), fast)
		p := server.plan([]netmap.BlobRef{ref})
		p.Peers = nil
		server.Update(p)
		waitServing(t, tn, server, ref)
		for _, local := range []netip.Addr{overlay(2), {}} {
			c, err := tn.Dial(context.Background(), local, netip.AddrPortFrom(server.addr, Port))
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			req := request{sha256: ref.SHA256}.encode()
			_, _ = c.Write(req[:])
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("from %v: %x", local, b)
			}
			_ = c.Close()
		}
		if st := server.Status(); st.NotPeer != 2 || st.Served != 0 {
			t.Errorf("status %+v", st)
		}
	})
}

// The plan is the access control for the whole transfer, not only its
// start: a peer the new map drops gets nothing more once the plan is in,
// and its connection is reset, so nothing buffered reaches it.
func TestAPeerDroppedFromThePlanIsServedNoMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data := make([]byte, 1<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		ref := refOf(netmap.BlobKind(7), "", data)
		limits := fast
		limits.ServeRate, limits.MinRate = 256<<10, 1
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), limits)
		p := server.plan([]netmap.BlobRef{ref})
		server.Update(p)
		waitServing(t, tn, server, ref)

		c, err := tn.Dial(context.Background(), overlay(9), netip.AddrPortFrom(server.addr, Port))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		req := request{sha256: ref.SHA256}.encode()
		if _, err := c.Write(req[:]); err != nil {
			t.Fatal(err)
		}
		head := make([]byte, responseHeaderSize+1)
		if _, err := io.ReadFull(c, head); err != nil || head[0] != byte(statusOK) {
			t.Fatalf("transfer didn't start: %x, %v", head, err)
		}
		p.Peers = slices.DeleteFunc(p.Peers, func(peer Peer) bool { return slices.Contains(peer.Addrs, overlay(9)) })
		server.Update(p)
		rest, err := io.ReadAll(c)
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("the transfer ended with %v, want a reset", err)
		}
		if got := 1 + len(rest); got >= len(data) {
			t.Errorf("the dropped peer got all %d bytes", got)
		}
	})
}

// Listens follows the listeners: nothing before the port is open, nor once the plan or the
// service has let it go.
func TestListensWhileThePortIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		n := startNode(t, tn, 1, newMemStore(), fast)
		if n.Listens(n.addr) {
			t.Error("listens without a plan")
		}
		p := n.plan(nil)
		n.Update(p)
		soon(t, "listens", func() bool { return n.Listens(n.addr) && !n.Listens(overlay(2)) })
		p.Listen = nil
		n.Update(p)
		soon(t, "stopped", func() bool { return !n.Listens(n.addr) })
		n.Update(n.plan(nil))
		soon(t, "listens again", func() bool { return n.Listens(n.addr) })
		n.stop()
		if n.Listens(n.addr) {
			t.Error("listens after the service ended")
		}
	})
}

// The plan before an Apply comes ahead of the address it listens on. The one after doesn't
// wait for the retry.
func TestANewPlanListensAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		var inPlace atomic.Bool
		limits := fast
		limits.ListenRetry = time.Hour
		s := NewOnNet(Options{Store: newMemStore(), Limits: limits, Answers: serverAnswers}, Net{Dial: tn.Dial, Listen: func(a netip.AddrPort) (net.Listener, error) {
			if !inPlace.Load() {
				return nil, errors.New("no such address here")
			}
			return tn.Listen(a)
		}})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		defer func() { cancel(); <-done }()
		p := Plan{Local: []netip.Addr{overlay(1)}, Listen: []netip.Addr{overlay(1)}}
		s.Update(p)
		synctest.Wait()
		inPlace.Store(true)
		s.Update(p)
		soon(t, "listens", func() bool { return s.Listens(overlay(1)) })
	})
}
