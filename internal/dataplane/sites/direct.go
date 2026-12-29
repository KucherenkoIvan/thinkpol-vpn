package sites

import (
	"net/netip"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Ways are the rules: Direct is what goes direct by its address, and Site where a connection
// to a site goes, nil where the rules don't count, as in mode lan.
type Ways struct {
	Direct *lists.Set
	Site   func(name string, at netip.Addr) netmap.Action
}

// Direct opens what the rules send direct by sockets of this process.
type Direct struct {
	*ipstack.Forwarder
	sites *dns.Sites
	ways  atomic.Pointer[Ways]
}

// NewDirect has the rules decide for o.Goes, if o has none, and sites say what an address
// stands for.
func NewDirect(w Ways, sites *dns.Sites, o ipstack.Options) (*Direct, error) {
	d := &Direct{sites: sites}
	d.ways.Store(&w)
	if o.Goes == nil {
		o.Goes = d.goes
	}
	o.Target = d.targetOf
	var err error
	d.Forwarder, err = ipstack.NewForwarder(o)
	return d, err
}

func (d *Direct) goes(t ipstack.Target) bool {
	w := d.ways.Load()
	if t.Name != "" {
		return w.Site != nil && w.Site(t.Name, t.At) == netmap.Direct
	}
	return w.Direct.Contains(t.At)
}

// targetOf has no address for a site that isn't remembered.
func (d *Direct) targetOf(to netip.Addr) (t ipstack.Target, stands bool) {
	if !dns.IsSite(to) {
		return ipstack.Target{At: to}, false
	}
	name, real := d.sites.At(to)
	return ipstack.Target{Name: name, At: real}, true
}

func (d *Direct) Change(w Ways) {
	d.ways.Store(&w)
	d.Recheck()
}

func (d *Direct) Close() {
	d.ways.Store(&Ways{}) // for wayTo
	d.Forwarder.Close()
}

// wayTo is where a new connection to a site goes.
func (d *Direct) wayTo(site netip.Addr) (ipstack.Target, netmap.Action) {
	t, _ := d.targetOf(site)
	w := d.ways.Load()
	if w.Site == nil || !t.At.IsValid() {
		return t, netmap.Block
	}
	return t, w.Site(t.Name, t.At)
}
