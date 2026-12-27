package udp

import (
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

func (f *fixture) asks(c *memConn, q []byte) {
	f.t.Helper()
	if err := c.WriteBatch([][]byte{q}, f.listener.Addr()); err != nil {
		f.t.Fatal(err)
	}
	synctest.Wait()
}

func (f *fixture) answers(c *memConn) [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ds [][]byte
	for _, d := range c.queue {
		ds = append(ds, d.B)
	}
	c.queue = nil
	return ds
}

func listenerAt(f *fixture) netip.AddrPort { return unmapped(f.listener.Addr()) }

func unmapped(a net.Addr) netip.AddrPort {
	ap := a.(*net.UDPAddr).AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func TestAQuestionIsAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c := f.net.listen("")
		a := f.tr.NewAsker(f.peer.Credential)
		for range 100 { // the lengths are random
			q := a.Question(listenerAt(f))
			f.asks(c, q)
			ds := f.answers(c)
			if len(ds) != 1 {
				t.Fatalf("%d answers", len(ds))
			}
			if len(ds[0]) > len(q) {
				t.Fatalf("an answer of %d bytes to a question of %d", len(ds[0]), len(q))
			}
			to, seen, ok := a.Answer(ds[0])
			if !ok || to != listenerAt(f) || seen != unmapped(c.addr) {
				t.Fatalf("got %v %v %v, want %v %v", to, seen, ok, listenerAt(f), c.addr)
			}
			if to, _, _ := a.Answer(ds[0]); to.IsValid() {
				t.Fatal("the same answer taken twice")
			}
		}
		if n := f.camo.Calls(); n != 0 {
			t.Errorf("%d datagrams went to the camouflage", n)
		}
	})
}

func TestAQuestionTouchesNoLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c := f.net.listen("")
		f.asks(c, f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f)))
		f.expectNoAccept()

		dialed := f.dial()
		write(t, dialed, "one")
		l := f.accept()
		got, back := reads(l), reads(dialed)
		expectPacket(t, got, []byte("one"))
		f.answers(c)
		f.asks(c, f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f)))
		write(t, l, "still to the dialer")
		expectPacket(t, back, []byte("still to the dialer"))
		if n := len(f.answers(c)); n != 1 {
			t.Errorf("%d datagrams came to where the question was asked, want its answer", n)
		}
		write(t, dialed, "two")
		expectPacket(t, got, []byte("two"))
	})
}

func TestQuestionsNotAnswered(t *testing.T) {
	tests := map[string]func(f *fixture) (q []byte, asksBefore int){
		"a stranger's": func(f *fixture) ([]byte, int) {
			return f.tr.NewAsker(transporttest.SymmetricPeer().Credential).Question(listenerAt(f)), 0
		},
		"changed on the way": func(f *fixture) ([]byte, int) {
			q := f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f))
			q[len(q)-1] ^= 1
			return q, 0
		},
		"too old": func(f *fixture) ([]byte, int) {
			q := f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f))
			f.clock.advance(transport.MaxClockSkew + time.Second)
			return q, 0
		},
		"from before the start": func(f *fixture) ([]byte, int) {
			q := f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f))
			f.clock.advance(2 * time.Second)
			f.restart()
			return q, 0
		},
		"too short for its answer": func(f *fixture) ([]byte, int) {
			now := f.clock.now()
			return seal(nil, newAEAD(f.peer.Credential, toBeAnswered), connIDFor(f.peer.Credential, toBeAnswered, epochOf(now)), newSenderID(now), now, 0,
				make([]byte, maxAnswer-1), transport.Padding{}), 0
		},
		"past the bound": func(f *fixture) ([]byte, int) {
			return f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f)), maxQuestions
		},
	}
	for name, ask := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				c := f.net.listen("")
				q, before := ask(f)
				for range before {
					f.asks(c, f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f)))
				}
				if n := len(f.answers(c)); n != before {
					t.Fatalf("%d of %d questions answered", n, before)
				}
				f.asks(c, q)
				if n := len(f.answers(c)); n != 0 {
					t.Errorf("%d answers", n)
				}
				if n := f.camo.Calls(); n != 1 {
					t.Errorf("the camouflage got %d datagrams", n)
				}
			})
		})
	}
}

// A tap that shows a question again gets silence for as long as it is fresh,
// taking the credential out and back in included.
func TestAReplayedQuestionIsNotAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c, tap := f.net.listen(""), f.net.listen("")
		q := f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f))
		f.asks(c, q)
		f.asks(tap, q)
		f.table.Set(nil)
		synctest.Wait()
		f.table.Set([]transport.PeerLink{f.peer.PeerLink})
		synctest.Wait()
		for range 10 {
			bubble.Pass(time.Minute)
			f.asks(tap, q)
		}
		if n := len(f.answers(tap)); n != 0 {
			t.Errorf("%d replays answered", n)
		}
		f.asks(c, f.tr.NewAsker(f.peer.Credential).Question(listenerAt(f)))
		if n := len(f.answers(c)); n != 2 {
			t.Errorf("%d genuine questions answered, want 2", n)
		}
	})
}

func TestTheRouterPassesAQuestionOnce(t *testing.T) {
	tr := New(Options{})
	p := transporttest.SymmetricPeer()
	r := tr.PacketRouter(transport.NewPeerTable(p.PeerLink))
	q := tr.NewAsker(p.Credential).Question(netip.MustParseAddrPort("192.0.2.1:4500"))
	for _, want := range []transport.Verdict{transport.Routed, transport.Replayed} {
		if id, v := r.RouteDatagram(q); v != want || id != p.Peer {
			t.Errorf("got %v for %v, want %v", v, id, want)
		}
	}
}

func TestAnUnaskedAnswer(t *testing.T) {
	tr := New(Options{})
	secret := transporttest.SymmetricPeer().Credential
	a := tr.NewAsker(secret)
	if to, seen, ok := a.Answer(tr.Unasked(secret)); !ok || to.IsValid() || seen.IsValid() {
		t.Errorf("got %v %v %v, want only the secret proven", to, seen, ok)
	}
	if _, _, ok := a.Answer(tr.Unasked(transporttest.SymmetricPeer().Credential)); ok {
		t.Error("another secret's taken")
	}
	if _, _, ok := a.Answer(nil); ok {
		t.Error("nothing taken for an answer")
	}
}

func TestALinkOnASocketThatIsNotConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c := f.net.listen("")
		dialed := f.tr.DialOn(c, f.listener.Addr(), transport.DialConfig{Credential: f.peer.Credential})
		write(t, dialed, "there")
		l := f.accept()
		expectPacket(t, reads(l), []byte("there"))
		write(t, l, "and back")
		expectPacket(t, reads(dialed), []byte("and back"))
		if dialed.RemoteAddr().String() != f.listener.Addr().String() || l.RemoteAddr().String() != c.addr.String() {
			t.Errorf("the link is from %v to %v", l.RemoteAddr(), dialed.RemoteAddr())
		}
		_ = dialed.Close()
		if err := c.WriteBatch(nil, f.listener.Addr()); err == nil {
			t.Error("the socket is still open")
		}
	})
}
