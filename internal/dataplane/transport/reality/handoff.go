package reality

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"

	xreality "github.com/xtls/reality"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// This file is the worker's side of reality behind a shared listener.

// Handoff's listener checks the seal and the short id against its own table again, not
// the replay cache: the router admitted the hello once.
func (t *Transport) Handoff(address string, settings []byte, admission transport.Admission) (transport.HandoffListener, error) {
	ls, err := parseListen(settings)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, invalid("handoff address %q: %v", address, err)
	}
	return newListener(t, nil, net.TCPAddrFromAddrPort(addr), ls, admission, helloCheck{t: t}), nil
}

// What a target sends after its handshake is a few TLS 1.3 records, each a header, a
// byte of type and a tag at least.
const (
	maxRecords    = 256
	minRecordSize = recordHeaderSize + 1 + 16
	maxRecordSize = recordHeaderSize + 1<<14 + 256
)

func validRecords(lens []int) bool {
	return len(lens) <= maxRecords && !slices.ContainsFunc(lens, func(n int) bool { return n < minRecordSize || n > maxRecordSize })
}

// takeRecords puts what REALITY learned of the target's records into this process's
// store, where REALITY's server reads them, and allocates and indexes by them.
func (ls listenSettings) takeRecords(learned []byte) error {
	var records map[string][]int
	if err := json.Unmarshal(learned, &records); err != nil {
		return invalid("the target's records: %v", err)
	}
	for name := range ls.names {
		for alpn := range detectedALPNs {
			key := recordsKey(ls.target.String(), name, alpn)
			lens, ok := records[key]
			if !ok || !validRecords(lens) {
				return invalid("the target's records for %q: %d", key, len(lens))
			}
			xreality.GlobalPostHandshakeRecordsLens.Store(key, append([]int{}, lens...))
		}
	}
	return nil
}

func (l *listener) ServeStream(h transport.StreamHandoff) { go l.serveHandoff(h) }

func (l *listener) serveHandoff(h transport.StreamHandoff) {
	err := l.settings.takeRecords(h.Learned)
	if h.Target == nil {
		err = errors.New("no connection to the target")
	}
	if err != nil {
		l.t.log.Warn("reality: closing a connection that was handed over", "err", err)
		h.Close()
		return
	}
	record := h.Consumed
	sh, peer, ok := l.authenticate(record)
	if !ok {
		var tail []byte
		if len(record) >= heldBack {
			tail = record[len(record)-heldBack:]
		}
		l.doorway.splice(h.Conn, h.Target, tail, h.TargetRead)
		return
	}
	if !l.doorway.live.track(h.Conn, h.Target) {
		h.Close()
		return
	}
	defer l.doorway.live.untrack(h.Conn, h.Target)
	ht := &handedTarget{Conn: h.Target, held: h.TargetRead, skip: len(record) - heldBack}
	l.handshake(h.Conn, record, sh, peer, func(context.Context, string, string) (net.Conn, error) { return ht, nil })
}
