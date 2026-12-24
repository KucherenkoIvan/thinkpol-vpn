package reality

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"

	xreality "github.com/xtls/reality"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// This file is the worker's side of reality behind a shared listener.

// Handoff puts what REALITY learned of the target's records into this process's
// store, where REALITY's server reads them. The listener checks the seal and the
// short id against its own table again, not the replay cache: the router admitted
// the hello once.
func (t *Transport) Handoff(address string, settings []byte, admission transport.Admission) (transport.HandoffListener, error) {
	var hs handoffSettings
	if err := json.Unmarshal(settings, &hs); err != nil {
		return nil, invalid("handoff settings: %v", err)
	}
	ls, err := parseListen(hs.Listener)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, invalid("handoff address %q: %v", address, err)
	}
	dest := ls.target.String()
	records := map[string][]int{}
	for name := range ls.names {
		for alpn := range detectedALPNs {
			key := recordsKey(dest, name, alpn)
			lens, ok := hs.Records[key]
			if !ok {
				return nil, invalid("handoff settings: no records for %q", key)
			}
			records[key] = append([]int{}, lens...)
		}
	}
	for key, lens := range records {
		xreality.GlobalPostHandshakeRecordsLens.Store(key, lens)
	}
	return newListener(t, nil, net.TCPAddrFromAddrPort(addr), ls, admission, helloCheck{t: t}), nil
}

func (l *listener) ServeStream(h transport.StreamHandoff) { go l.serveHandoff(h) }

func (l *listener) serveHandoff(h transport.StreamHandoff) {
	if h.Target == nil {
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
		l.gate.splice(h.Conn, h.Target, tail, h.TargetRead)
		return
	}
	if !l.gate.live.track(h.Conn, h.Target) {
		h.Close()
		return
	}
	defer l.gate.live.untrack(h.Conn, h.Target)
	ht := &handedTarget{Conn: h.Target, held: h.TargetRead, skip: len(record) - heldBack}
	l.handshake(h.Conn, record, sh, peer, func(context.Context, string, string) (net.Conn, error) { return ht, nil })
}
