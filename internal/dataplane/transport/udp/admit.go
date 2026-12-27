package udp

import (
	"crypto/cipher"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// admitLadder is the ladder the package doc describes under "What a receiver
// accepts". The caller holds its lock across the call and delivers the packets
// itself.
type admitLadder struct {
	counters counters
	start    transport.StartRule
}

// startedAt is for a receiver whose memory of senders starts empty. The dialer
// and a Listener behind a Router have the zero StartRule, refusing nothing.
func startedAt(t *Transport) transport.StartRule { return transport.StartedAt(t.now(), t.elapsed) }

// admit opens d into dst; the caller keeps set current. The entry it returns is
// the one d authenticated under.
func (a *admitLadder) admit(dst []byte, set *peerSet, table *senderHistories, d []byte, now time.Time) (*peerEntry, opened, verdict) {
	id, ok := idOf(d)
	if !ok {
		a.counters.unauthenticated.Add(1)
		return nil, opened{}, dropUnauthenticated
	}
	e, dir := set.lookup(id, epochOf(now))
	if e == nil {
		a.counters.unauthenticated.Add(1)
		return nil, opened{}, dropUnauthenticated
	}
	if dir == toBeAnswered {
		o, v := a.admitQuestion(dst, table.historyOf(e.link.Verifier), e.link.Verifier, d, now)
		return e, o, v
	}
	o, v := a.admitOne(dst, table.historyOf(e.link.Verifier), e.recv, d, now)
	return e, o, v
}

// admitOne is admit from the open on, for the dialer, which checks its own
// connection id. It counts only what it turns away: packets are counted by the
// caller, once delivered.
func (a *admitLadder) admitOne(dst []byte, s *senders, recv cipher.AEAD, d []byte, now time.Time) (opened, verdict) {
	o, v := a.openFresh(dst, recv, d, now)
	if v < deliver {
		return opened{}, v
	}
	v = s.admit(o.sender, o.counter, o.sent, now)
	switch v {
	case dropReplay:
		a.counters.replayed.Add(1)
		return opened{}, dropReplay
	case dropStale:
		a.counters.staleSender.Add(1)
		return opened{}, dropStale
	}
	return o, v
}

func (a *admitLadder) admitQuestion(dst []byte, s *senders, secret, d []byte, now time.Time) (opened, verdict) {
	o, v := a.openFresh(dst, newAEAD(secret, toBeAnswered), d, now)
	switch {
	case v < deliver:
		return opened{}, v
	case len(o.frames) < frameHeader+maxAnswer: // its answer would be the longer one
		a.counters.unauthenticated.Add(1)
		return opened{}, dropUnauthenticated
	case !s.ask(o.sender, o.sent, now):
		a.counters.replayed.Add(1)
		return opened{}, dropReplay
	}
	o.packets = 0 // none for a link
	return o, toAnswer
}

func (a *admitLadder) openFresh(dst []byte, recv cipher.AEAD, d []byte, now time.Time) (opened, verdict) {
	o, err := open(dst, recv, d)
	switch {
	case err != nil:
		a.counters.unauthenticated.Add(1)
		return opened{}, dropUnauthenticated
	case !o.fresh(now), a.start.Refuses(o.sent, now):
		a.counters.staleTimestamp.Add(1)
		return opened{}, dropStaleTimestamp
	}
	return o, deliver
}

// senderHistories keeps a secret's history after it leaves the peer table for as
// long as one of its datagrams could still be fresh, so taking a secret out and
// putting it back doesn't reopen it to replays. Guarded by its owner's lock.
type senderHistories struct {
	histories map[string]*senders // by secret
	retired   map[string]*senders // of secrets gone from the table
}

func newSenderHistories() *senderHistories {
	return &senderHistories{histories: make(map[string]*senders), retired: make(map[string]*senders)}
}

// historyOf: m[string(secret)] lookups don't copy secret.
func (t *senderHistories) historyOf(secret []byte) *senders {
	if s, ok := t.histories[string(secret)]; ok {
		return s
	}
	s, ok := t.retired[string(secret)]
	if !ok {
		s = &senders{}
	} else {
		delete(t.retired, string(secret))
	}
	t.histories[string(secret)] = s
	return s
}

// follow re-ties the histories to a peer table just indexed.
func (t *senderHistories) follow(set *peerSet, now time.Time) {
	for key, s := range t.retired {
		if !transport.FreshUnix(s.newest, now) {
			delete(t.retired, key)
		}
	}
	for key, s := range t.histories {
		if set.bySecret[key] == nil {
			t.retired[key] = s
			delete(t.histories, key)
		}
	}
	for key := range set.bySecret {
		t.historyOf([]byte(key))
	}
}
