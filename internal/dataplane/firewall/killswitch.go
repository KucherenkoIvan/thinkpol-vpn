package firewall

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// KillSwitchRules is what the kill switch lets out of every interface but
// loopback; anything else a process of the device sends is refused, both
// families.
type KillSwitchRules struct {
	// TUN is empty while the tunnel is down.
	TUN string
	// Mark is the links' socket mark (routetable.Mark), zero for none. macOS and
	// Windows, without socket marks, ignore it.
	Mark uint32
	// Allow holds the destinations any socket may reach even once the agent is
	// dead: the entry nodes, and, where it is allowed, the local network.
	Allow *lists.Set
	// Direct holds the destinations sent around the tunnel while connected. On
	// Linux they expire DirectTimeout after the last Apply, so an agent that
	// dies leaves only Allow; pf and Windows' firewall can't expire them, so macOS
	// and Windows keep them until the next start.
	Direct *lists.Set
	// Upstreams are the direct DNS upstreams, for macOS: Linux has the mark, and
	// Windows lets all of thinkpol out.
	Upstreams []netip.AddrPort
	// Learned are the p2p links' ways, and those to the map's STUN servers and Nostr
	// relays, for macOS, as Upstreams
	// are.
	Learned []LearnedWay
	// NoDNS are destinations DNS (UDP and TCP ports 53 and 853) is refused to
	// even where Allow lets the rest out, so the OS's own resolvers (a home
	// router forwarding in the clear) get no lookups while the tunnel is down.
	// Windows refuses it to everything past the tunnel, always.
	NoDNS *lists.Set
}

// LearnedWay lets root's UDP, or TCP, to one address and port, IPv4.
type LearnedWay struct {
	TCP  bool
	From uint16 // the local port, 0 for any
	To   netip.AddrPort
}

func (r KillSwitchRules) Equal(o KillSwitchRules) bool {
	return slices.Equal(r.Learned, o.Learned) && r.equalButLearned(o)
}

func (r KillSwitchRules) equalButLearned(o KillSwitchRules) bool {
	return r.TUN == o.TUN && r.Mark == o.Mark && r.Allow.Equal(o.Allow) && r.Direct.Equal(o.Direct) &&
		slices.Equal(r.Upstreams, o.Upstreams) && r.NoDNS.Equal(o.NoDNS)
}

// LocalNetworkScoped is what allow_local_network lets out besides the subnets the device is on:
// what never leaves the local network, whichever it is. Multicast is of link-local and
// site-local scope only (mDNS, SSDP): a wider scope may be routed beyond it.
var LocalNetworkScoped = []netip.Prefix{
	netip.MustParsePrefix("224.0.0.0/24"),   // link-local multicast (RFC 5771)
	netip.MustParsePrefix("239.255.0.0/16"), // site-local scope (RFC 2365)
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff02::/16"), // link-local scope (RFC 4291)
	netip.MustParsePrefix("ff05::/16"), // site-local scope
}

// DirectTimeout is how long, on Linux, Direct stays after the last Apply. The
// agent applies again at most about 15 s apart, so only a dead or stalled
// agent lets it expire; longer would leave a dead agent's direct destinations
// open longer.
const DirectTimeout = 30 * time.Second

// ErrKillSwitchUnsupported: no nf_tables in the kernel, or no pfctl.
var ErrKillSwitchUnsupported = errors.New("firewall: the OS can't hold the kill switch")

// ErrKillSwitchInPlace marks an Apply error after which the rules are enforced
// all the same, but not as asked in full. Any other Apply error leaves what
// was in place before.
var ErrKillSwitchInPlace = errors.New("firewall: the kill switch is in place, but")

// ErrKillSwitchOverridden marks the ErrKillSwitchInPlace errors that come only
// from what other software did to pf (macOS): it skips an interface, or its
// flush took Apple's hook out, which is back now. The agent doesn't hurry the
// next Apply for them, so it never races that software.
var ErrKillSwitchOverridden = fmt.Errorf("%w", ErrKillSwitchInPlace)

var errKillSwitchClosed = errors.New("firewall: the kill switch is closed") //nolint:unused // unused on Windows only

// KillSwitchReport is the kill switch as the host holds it, whether or not a
// KillSwitch runs. An Unreadable field says why its part couldn't be read.
type KillSwitchReport struct {
	// Unreadable: why nothing of it could be read.
	Unreadable string
	// Where is like "nftables table inet thinkpol-killswitch" or "pf anchor
	// com.apple/001.thinkpol-killswitch".
	Where string
	// PresentUnknown: the anchor's rules were unreadable.
	Present, PresentUnknown bool
	Rules                   []routetable.GuardRuleReport
	RulesUnreadable         string
	// Sets has only sizes: the entry nodes are public addresses, and the direct
	// ones may run to thousands.
	Sets           []KillSwitchSetReport
	SetsUnreadable string
	// NFTables is set on Linux.
	NFTables *routetable.NFTablesReport
	// PF is set on macOS.
	PF *KillSwitchPFReport
}

type KillSwitchSetReport struct {
	Name string
	// Entries counts intervals on Linux, and what `pfctl -T show` lists on
	// macOS.
	Entries    int
	Unreadable string
}

type KillSwitchPFReport struct {
	Enabled           bool
	EnabledUnreadable string
	// Reference is the `pfctl -E` reference the kill switch's record names.
	Reference           *routetable.PFReferenceReport
	ReferenceUnreadable string
}
