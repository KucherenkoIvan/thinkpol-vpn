package reality

import (
	"bytes"
	"crypto/ecdh"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Whoever took a member's hello off the wire before the server got it can
// have it answered by REALITY itself, and count how many ChangeCipherSpec
// records the server takes after it. A worker's connections take as many as
// the listener's own, so the count doesn't tell which one answered.
func TestAWorkerTakesAsManyChangeCipherSpecsAsTheListener(t *testing.T) {
	t.Parallel()
	tr := newTransport(Options{})
	k := newKeys(t)
	private, err := ecdh.X25519().NewPrivateKey(k.private)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := shortIDs()
	alone := listenFor(t, tr, k, 0, peerLink(id))
	shared := startShared(t, tr, theTarget(t), k, map[transport.SpaceID][]transport.PeerLink{randomSpace(): {peerLink(id)}})
	const taken = 32 // REALITY's default
	for name, address := range map[string]string{"the listener": alone.Addr().String(), "a worker": shared.addr()} {
		c, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		// answers reads until the server closes or sends nothing for wait,
		// and says which.
		answers := func(wait time.Duration) (closed bool) {
			buf := make([]byte, 1<<16)
			for {
				_ = c.SetReadDeadline(time.Now().Add(wait))
				if _, err := c.Read(buf); err != nil {
					return !errors.Is(err, os.ErrDeadlineExceeded)
				}
			}
		}
		ccs := []byte{20, 3, 3, 0, 1, 1}
		if _, err := c.Write(helloRecord(t, private, shortID(id), uint32(time.Now().Unix()))); err != nil {
			t.Fatal(err)
		}
		// Nothing tells that REALITY took the records and waits for more: a window.
		if answers(300 * time.Millisecond) {
			t.Fatalf("%s closed on the hello", name)
		}
		if _, err := c.Write(bytes.Repeat(ccs, taken)); err != nil {
			t.Fatal(err)
		}
		if answers(300 * time.Millisecond) {
			t.Errorf("%s took fewer than %d ChangeCipherSpec records", name, taken)
			continue
		}
		if _, err := c.Write(ccs); err != nil {
			t.Fatal(err)
		}
		if !answers(5 * time.Second) {
			t.Errorf("%s took more than %d ChangeCipherSpec records", name, taken)
		}
	}
}
