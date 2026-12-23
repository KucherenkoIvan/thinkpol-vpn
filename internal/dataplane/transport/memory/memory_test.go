package memory_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

func TestConformance(t *testing.T) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		t.Run(sem.String(), func(t *testing.T) {
			network := memory.NewNetwork(sem)
			var endpoints atomic.Int64
			transporttest.Run(t, transporttest.Harness{
				Listen: func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
					if address == "" {
						address = fmt.Sprintf("listener-%d", endpoints.Add(1))
					}
					l, err := network.Listen(context.Background(), transport.ListenConfig{Address: address}, transport.Admission{Peers: peers, Camouflage: camouflage})
					if err != nil {
						t.Fatal(err)
					}
					return l, transporttest.Endpoint{Address: address}
				},
				Dialer:    network.Dialer(),
				Transport: network,
				InMemory:  true,
				KeepsTwo:  sem == memory.Stream,
				Refused: []transport.Shaping{
					{Padding: transporttest.Buckets(1280)},
					{Padding: transport.Padding{Mode: transport.PadRandom, Max: 16}},
					{BatchWindow: time.Millisecond},
					{Jitter: time.Millisecond},
					{CoverInterval: time.Second},
				},
			})
		})
	}
}

// With AcceptShaping, shaped maps run in-process: links carry on as
// unshaped ones do.
func TestConformanceAcceptShaping(t *testing.T) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		t.Run(sem.String(), func(t *testing.T) {
			network := memory.NewNetwork(sem, memory.AcceptShaping())
			var endpoints atomic.Int64
			transporttest.Run(t, transporttest.Harness{
				Listen: func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
					if address == "" {
						address = fmt.Sprintf("listener-%d", endpoints.Add(1))
					}
					l, err := network.Listen(context.Background(), transport.ListenConfig{Address: address}, transport.Admission{Peers: peers, Camouflage: camouflage})
					if err != nil {
						t.Fatal(err)
					}
					return l, transporttest.Endpoint{Address: address}
				},
				Dialer:    network.Dialer(),
				Transport: network,
				InMemory:  true,
				Shaping: transport.Shaping{
					Padding:       transporttest.Buckets(256, 1280),
					BatchWindow:   time.Millisecond,
					Jitter:        time.Millisecond,
					CoverInterval: time.Second,
				},
			})
		})
	}
}

func TestRegistry(t *testing.T) {
	dg, st := memory.NewNetwork(memory.Datagram), memory.NewNetwork(memory.Stream)
	if _, err := transport.NewRegistry(dg, st); err == nil {
		t.Fatal("registered one name twice")
	}
	r, err := transport.NewRegistry(dg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := r.Get(memory.Name); !ok || got != dg {
		t.Fatalf("Get(%q) = %v, %v", memory.Name, got, ok)
	}
	if _, ok := r.Get("tls"); ok {
		t.Fatal("found a transport that isn't registered")
	}
	if names := r.Names(); len(names) != 1 || names[0] != memory.Name {
		t.Fatalf("Names() = %v", names)
	}
}

// TestConcurrentClosesFreeTheEndpoint: a Close that lost the race waits
// for the winner, so whichever Close returns, the endpoint is free: a dial
// is refused, not met by a listener still closing. The listener holds
// links, so its teardown takes long enough for a Close that didn't wait to
// be seen.
func TestConcurrentClosesFreeTheEndpoint(t *testing.T) {
	peer := transporttest.SymmetricPeer()
	cfg, accept := transport.ListenConfig{Address: "endpoint"}, transport.Admission{Peers: transport.NewPeerTable(peer.PeerLink)}
	dial := transport.DialConfig{Credential: peer.Credential}
	network := memory.NewNetwork(memory.Datagram)
	for range 50 {
		l, err := network.Listen(context.Background(), cfg, accept)
		if err != nil {
			t.Fatal(err)
		}
		go func() { // the links wait in the accept queue until taken
			for {
				if _, _, err := l.Accept(context.Background()); err != nil {
					return
				}
			}
		}()
		for range 200 {
			if _, err := network.Dial(context.Background(), "endpoint", dial); err != nil {
				t.Fatal(err)
			}
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_ = l.Close()
				if _, err := network.Dial(context.Background(), "endpoint", dial); err == nil || errors.Is(err, net.ErrClosed) {
					t.Errorf("a dial after Close returned: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
	}
}

// With Latency a packet arrives that long after it was written, in order. What
// an end wrote before it closed still arrives, and a stream closes after it.
func TestLatencyDelaysPacketsAndTheClose(t *testing.T) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		t.Run(sem.String(), func(t *testing.T) { testLatency(t, sem) })
	}
}

func testLatency(t *testing.T, sem memory.Semantics) {
	synctest.Test(t, func(t *testing.T) {
		const d = 30 * time.Millisecond
		network := memory.NewNetwork(sem, memory.Latency(d))
		cred := []byte("secret")
		peers := transport.NewPeerTable(transport.PeerLink{Peer: transport.Identity{Node: transport.NodeID{1}}, Verifier: cred})
		ln, err := network.Listen(context.Background(), transport.ListenConfig{Address: "far"}, transport.Admission{Peers: peers})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		client, err := network.Dial(context.Background(), "far", transport.DialConfig{Credential: cred})
		if err != nil {
			t.Fatal(err)
		}
		server, _, err := ln.Accept(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for _, p := range []string{"one", "two"} {
			if err := client.WritePacket([]byte(p)); err != nil {
				t.Fatal(err)
			}
		}
		_ = client.Close()
		buf := make([]byte, transport.MaxPacketSize)
		for _, want := range []string{"one", "two"} {
			n, err := server.ReadPacket(buf)
			if err != nil || string(buf[:n]) != want {
				t.Fatalf("read %q, %v; want %q", buf[:n], err, want)
			}
			if since := time.Since(start); since != d {
				t.Fatalf("%q arrived after %v, want %v", want, since, d)
			}
		}
		if sem == memory.Datagram {
			return
		}
		if _, err := server.ReadPacket(buf); err == nil {
			t.Fatal("the far end stayed open after the close arrived")
		}
	})
}
