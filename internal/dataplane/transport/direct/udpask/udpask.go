// Package udpask is direct's observer at one of the space's own servers: udp's sealed
// question to a listener that this machine has a link's secret for.
package udpask

import (
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

type question struct {
	*udp.Asker
	at netip.AddrPort
}

// New is for one attempt.
func New(at netip.AddrPort, secret []byte) direct.Observer {
	return question{udp.New(udp.Options{}).NewAsker(secret), at}
}

// Of is New at a link's endpoint; ok is false if nobody there takes the question.
func Of(transportName, address string, cfg transport.DialConfig) (o direct.Observer, ok bool) {
	at, err := netip.ParseAddrPort(address)
	if err != nil || transportName != udp.Name {
		return nil, false
	}
	return New(at, cfg.Credential), true
}

func (q question) At() netip.AddrPort { return q.at }
func (q question) Question() []byte   { return q.Asker.Question(q.at) }

func (q question) Answer(d []byte) (netip.AddrPort, bool) {
	to, seen, _ := q.Asker.Answer(d)
	return seen, to.IsValid()
}
