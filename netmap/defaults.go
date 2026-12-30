package netmap

import (
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Defaults are the settings that a node runs with where its user and its own configuration say
// nothing. Nil, or empty, is no default. All but the last two are only for a node that somebody
// uses ([Defaults.WithoutMember]).
type Defaults struct {
	KillSwitch        *bool // while the node isn't connected, nothing leaves the machine
	AllowLocalNetwork *bool // the private networks it is on go direct, past the kill switch too
	ConnectOnBoot     *bool
	SuspendIdleLinks  *bool    // a link that carries nothing is closed until it is needed
	SplitTunnel       string   // one of [SplitTunnels]
	Apps              []string // the only apps of a phone that use the VPN ([IsApp])
	DNSUpstreams      []netip.AddrPort
	// RedialInterval is how often one endpoint is dialed at most
	// (linksettings.RedialIntervalFits).
	RedialInterval *time.Duration
	Links          map[string]LinkTiming // by transport
}

// LinkTiming is the timings of a transport's links. A nil one is the transport's own.
// linksettings.WakeupLimitFits and linksettings.IdleCheckFits say what they mean and may be.
type LinkTiming struct {
	WakeupLimit *time.Duration
	IdleCheck   *IdleCheck
}

// IdleCheck is the range from which the wait before a check of a quiet link is drawn.
type IdleCheck struct{ Min, Max time.Duration }

// The split tunnels: which internet traffic goes through the space.
const (
	SplitTunnelSpace          = "space"           // what the section's rules say
	SplitTunnelOff            = "off"             // all of it
	SplitTunnelDomesticDirect = "domestic-direct" // all but that to [RulePresets].Domestic
)

// SplitTunnels are all of them.
var SplitTunnels = []string{SplitTunnelSpace, SplitTunnelOff, SplitTunnelDomesticDirect}

var app = regexp.MustCompile(`^[A-Za-z]\w*(\.[A-Za-z]\w*)+$`)

// IsApp reports whether name can be the package name of an Android app, as "com.example.app".
func IsApp(name string) bool { return len(name) <= 255 && app.MatchString(name) }

// Usable returns d without the values that no node can use, and the names of those, as the
// program's configuration file has them. [Build] refuses such values, but a node drops them and
// goes on.
func (d Defaults) Usable() (Defaults, []string) {
	var bad []string
	if d.SplitTunnel != "" && !slices.Contains(SplitTunnels, d.SplitTunnel) {
		d.SplitTunnel, bad = "", append(bad, "split_tunnel")
	}
	if slices.ContainsFunc(d.Apps, func(name string) bool { return !IsApp(name) }) {
		d.Apps, bad = nil, append(bad, "apps")
	}
	if slices.ContainsFunc(d.DNSUpstreams, func(a netip.AddrPort) bool {
		return !a.IsValid() || a.Port() == 0 || a.Addr().Zone() != "" || a.Addr().Is4In6()
	}) {
		d.DNSUpstreams, bad = nil, append(bad, "dns.upstream")
	}
	if r := d.RedialInterval; r != nil && !linksettings.RedialIntervalFits(*r) {
		d.RedialInterval, bad = nil, append(bad, "link_redial_interval_ms")
	}
	d.Links = maps.Clone(d.Links)
	for _, name := range slices.Sorted(maps.Keys(d.Links)) {
		l, key := d.Links[name], "transports."+name
		if CheckTransport(name) != nil {
			delete(d.Links, name)
			bad = append(bad, key)
			continue
		}
		if w := l.WakeupLimit; w != nil && !linksettings.WakeupLimitFits(*w) {
			l.WakeupLimit, bad = nil, append(bad, key+".wakeup_limit_seconds")
		}
		if i := l.IdleCheck; i != nil && !linksettings.IdleCheckFits(i.Min, i.Max) {
			l.IdleCheck, bad = nil, append(bad, key+".idle_check")
		}
		d.Links[name] = l
	}
	return d, bad
}

// WithoutMember returns only those of d that are for a node nobody uses, such as a server, and
// the names of the others that d has.
func (d Defaults) WithoutMember() (Defaults, []string) {
	var left []string
	for _, o := range []struct {
		key string
		set bool
	}{
		{"kill_switch", d.KillSwitch != nil}, {"split_tunnel", d.SplitTunnel != ""}, {"allow_local_network", d.AllowLocalNetwork != nil},
		{"connect_on_boot", d.ConnectOnBoot != nil}, {"dns.upstream", len(d.DNSUpstreams) > 0},
		{"suspend_idle_links", d.SuspendIdleLinks != nil}, {"apps", len(d.Apps) > 0},
	} {
		if o.set {
			left = append(left, o.key)
		}
	}
	return Defaults{RedialInterval: d.RedialInterval, Links: d.Links}, left
}

func (d Defaults) validate() error {
	if _, bad := d.Usable(); len(bad) > 0 {
		return fmt.Errorf("defaults: no node can use the value of %s", strings.Join(bad, ", "))
	}
	return nil
}

func defaultsToProto(d Defaults) *netmapv1.Defaults {
	pb := &netmapv1.Defaults{KillSwitch: d.KillSwitch, SplitTunnel: d.SplitTunnel, AllowLocalNetwork: d.AllowLocalNetwork, ConnectOnBoot: d.ConnectOnBoot,
		LinkRedialIntervalMs: inUnits(d.RedialInterval, time.Millisecond), SuspendIdleLinks: d.SuspendIdleLinks, Apps: d.Apps}
	for _, a := range d.DNSUpstreams {
		pb.DnsUpstreams = append(pb.DnsUpstreams, AddrPortString(a))
	}
	for name, l := range d.Links {
		if pb.Links == nil {
			pb.Links = map[string]*netmapv1.LinkTiming{}
		}
		t := &netmapv1.LinkTiming{WakeupLimitSeconds: inUnits(l.WakeupLimit, time.Second)}
		if i := l.IdleCheck; i != nil {
			t.IdleCheck = &netmapv1.IdleCheck{MinSeconds: *inUnits(&i.Min, time.Second), MaxSeconds: *inUnits(&i.Max, time.Second)}
		}
		pb.Links[name] = t
	}
	if proto.Size(pb) == 0 {
		return nil
	}
	return pb
}

// defaultsFromProto refuses nothing, so a value no node can use doesn't cost it the map:
// Usable drops it, an address that doesn't parse too.
func defaultsFromProto(pb *netmapv1.Defaults) Defaults {
	if pb == nil {
		return Defaults{}
	}
	d := Defaults{KillSwitch: pb.KillSwitch, SplitTunnel: pb.GetSplitTunnel(), AllowLocalNetwork: pb.AllowLocalNetwork, ConnectOnBoot: pb.ConnectOnBoot,
		RedialInterval: ofUnits(pb.LinkRedialIntervalMs, time.Millisecond), SuspendIdleLinks: pb.SuspendIdleLinks, Apps: pb.GetApps()}
	for _, s := range pb.GetDnsUpstreams() {
		a, _ := parseAddrPort(s)
		d.DNSUpstreams = append(d.DNSUpstreams, a)
	}
	for name, t := range pb.GetLinks() {
		if d.Links == nil {
			d.Links = map[string]LinkTiming{}
		}
		l := LinkTiming{WakeupLimit: ofUnits(t.WakeupLimitSeconds, time.Second)}
		if i := t.GetIdleCheck(); i != nil {
			l.IdleCheck = &IdleCheck{*ofUnits(&i.MinSeconds, time.Second), *ofUnits(&i.MaxSeconds, time.Second)}
		}
		d.Links[name] = l
	}
	return d
}

func inUnits(d *time.Duration, unit time.Duration) *uint32 {
	if d == nil {
		return nil
	}
	return new(uint32(*d / unit)) //nolint:gosec // Build has checked the bounds
}

func ofUnits(n *uint32, unit time.Duration) *time.Duration {
	if n == nil {
		return nil
	}
	return new(time.Duration(*n) * unit)
}
