package udp

import (
	"crypto/cipher"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A question ("how do you see me?") and its answer are sealed like any datagram,
// under keys and connection ids of their own: a receiver that doesn't know them
// takes them for a stranger's, and no link of the credential is touched.
const (
	toBeAnswered direction = "question"
	answered     direction = "answer"
)

const (
	// maxAnswer is the question's id and an IPv6 address and port. A question
	// carries as much, so its answer is never the bigger one.
	maxAnswer  = senderSize + 18
	askPadding = 256
	// maxQuestions of one credential are answered while they are fresh: all of
	// them are remembered, or a replayed one would be answered again.
	maxQuestions = 256
)

// Asker asks listeners that have its secret how they see the socket it asks from.
type Asker struct {
	t      *Transport
	secret []byte
	send   cipher.AEAD
	recv   cipher.AEAD

	mu    sync.Mutex
	in    idWindow
	asked map[senderID]netip.AddrPort // not answered yet
}

func (t *Transport) NewAsker(secret []byte) *Asker {
	return &Asker{
		t: t, secret: secret, send: newAEAD(secret, toBeAnswered), recv: newAEAD(secret, answered),
		asked: map[senderID]netip.AddrPort{},
	}
}

// Question is a datagram for the caller to send to a listener's address.
func (a *Asker) Question(to netip.AddrPort) []byte {
	now := a.t.now()
	id := newSenderID(now)
	a.mu.Lock()
	a.asked[id] = to
	a.mu.Unlock()
	return seal(nil, a.send, connIDFor(a.secret, toBeAnswered, epochOf(now)), id, now, 0, make([]byte, maxAnswer),
		transport.Padding{Mode: transport.PadRandom, Max: askPadding})
}

// Answer reads one. to is where its question went, seen is how the listener saw the
// asking socket; both are invalid for an answer nobody waits for (Unasked). ok is
// whether d proves the secret at all.
func (a *Asker) Answer(d []byte) (to, seen netip.AddrPort, ok bool) {
	now := a.t.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	id, ok := idOf(d)
	if !ok || !a.in.recognises(a.secret, answered, epochOf(now), id) {
		return to, seen, false
	}
	o, err := open(nil, a.recv, d)
	if err != nil || !o.fresh(now) {
		return to, seen, false
	}
	p, _ := nextFrame(o.frames)
	if len(p) < senderSize {
		return to, seen, true
	}
	question := senderID(p[:senderSize])
	if to, ok = a.asked[question]; !ok || seen.UnmarshalBinary(p[senderSize:]) != nil {
		return netip.AddrPort{}, netip.AddrPort{}, true
	}
	delete(a.asked, question)
	return to, seen, true
}

// Unasked is an answer to no question: it opens the way through the sender's NAT,
// and shows an Asker with the secret where it came from.
func (t *Transport) Unasked(secret []byte) []byte {
	now := t.now()
	return seal(nil, newAEAD(secret, answered), connIDFor(secret, answered, epochOf(now)), newSenderID(now), now, 0, nil,
		transport.Padding{Mode: transport.PadRandom, Max: askPadding})
}

// answer goes to where the question q came from, and is no longer than it.
func (l *Listener) answer(e *peerEntry, q []byte, id senderID, from net.Addr, now time.Time) {
	ua, ok := from.(*net.UDPAddr)
	if !ok {
		return
	}
	ap := ua.AddrPort()
	seen, err := netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port()).MarshalBinary()
	if err != nil {
		return
	}
	p := append(id[:], seen...)
	d := seal(nil, newAEAD(e.link.Verifier, answered), connIDFor(e.link.Verifier, answered, epochOf(now)), newSenderID(now), now, 0, p,
		transport.Padding{Mode: transport.PadRandom, Max: uint16(max(0, len(q)-Overhead-len(p)))}) //nolint:gosec // q is at most maxDatagram
	_ = l.pc.WriteBatch([][]byte{d}, from) // lost, as on the network: it is asked again
}

type question struct {
	id   senderID
	sent uint32
}

// ask reports whether a question is new, and remembers it.
func (s *senders) ask(id senderID, sent uint32, now time.Time) bool {
	if later(sent, s.newest) {
		s.newest = sent
	}
	if slices.ContainsFunc(s.questions, func(q question) bool { return q.id == id }) {
		return false
	}
	s.questions = slices.DeleteFunc(s.questions, func(q question) bool { return !transport.FreshUnix(q.sent, now) })
	if len(s.questions) == maxQuestions {
		return false
	}
	s.questions = append(s.questions, question{id, sent})
	return true
}
