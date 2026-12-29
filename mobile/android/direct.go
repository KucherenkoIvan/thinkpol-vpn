package android

import (
	"net/netip"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	maxConnections = 1024
	maxSockets     = 512
	tcpBuffer      = 128 << 10
)

// direct opens what the rules send direct though Android has left it in the VPN: this process
// is outside, so its sockets leave by the phone's own network. It is one VPN's: its end closes
// everything, and nothing opens by an answer that was given for that VPN.
type direct struct {
	*ipstack.Forwarder
	sites *dns.Sites
	ways  atomic.Pointer[ways]
}

// ways are the rules: set is what goes direct by its address, and site where a connection to a
// site goes, nil where the rules don't count, as in mode lan.
type ways struct {
	set  *lists.Set
	site func(name string, at netip.Addr) netmap.Action
}

// newDirect asks no app whether it's there still, which would wake the phone.
func newDirect(w ways, sites *dns.Sites, out func(packet []byte)) (*direct, error) {
	d := &direct{sites: sites}
	d.ways.Store(&w)
	var err error
	d.Forwarder, err = ipstack.NewForwarder(ipstack.Options{
		MTU: MTU, Out: out, Goes: d.goes, Target: d.targetOf, Buffer: tcpBuffer,
		Connections: ipstack.Bound{All: maxConnections, One: maxConnections},
		Sockets:     ipstack.Bound{All: maxSockets, One: maxSockets},
	})
	return d, err
}

func (d *direct) goes(t ipstack.Target) bool {
	w := d.ways.Load()
	if t.Name != "" {
		return w.site != nil && w.site(t.Name, t.At) == netmap.Direct
	}
	return w.set.Contains(t.At)
}

// targetOf has no address for a site that isn't remembered.
func (d *direct) targetOf(to netip.Addr) (t ipstack.Target, stands bool) {
	if !dns.IsSite(to) {
		return ipstack.Target{At: to}, false
	}
	name, real := d.sites.At(to)
	return ipstack.Target{Name: name, At: real}, true
}

func (d *direct) change(w ways) {
	d.ways.Store(&w)
	d.Recheck()
}

func (d *direct) close() {
	d.ways.Store(&ways{}) // for wayTo
	d.Close()
}

// wayTo is where a new connection to a site goes.
func (d *direct) wayTo(site netip.Addr) (ipstack.Target, netmap.Action) {
	t, _ := d.targetOf(site)
	w := d.ways.Load()
	if w.site == nil || !t.At.IsValid() {
		return t, netmap.Block
	}
	return t, w.site(t.Name, t.At)
}
