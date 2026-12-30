package lab

import (
	"fmt"
	"slices"
)

// Topology is what a test asks the lab for: networks, and the nodes on them.
type Topology struct {
	Networks []Network
	Nodes    []NodeSpec
	// Clean says why the lab's links have no delay, loss and rate limit
	// (badLink), for a test that can't have them; empty, they do.
	Clean string
}

// Network is a lab network: an IPv4 /24 and a unique-local IPv6 /64.
type Network struct {
	Name string
	// Public gives it documentation addresses (192.0.2.0/24), which count as the internet's,
	// not private ones: for one network of a lab.
	Public bool
}

// NodeSpec declares one node: root with NET_ADMIN, NET_RAW and SYS_ADMIN,
// namespaces and a copy of the image's filesystem of its own,
// /dev/net/tun, and the run's binaries on its PATH.
type NodeSpec struct {
	Name     string
	Networks []string // the topology networks the node is attached to
	// Gateway names the node that becomes this node's default route, over
	// IPv4 and IPv6, on the first network they share. Without a gateway the
	// node has no default route.
	Gateway string
	// Forward turns on IPv4 and IPv6 forwarding (routers, relays, exit nodes).
	Forward bool
	// Systemd runs systemd as the node's PID 1, for tests of a service
	// under it; Node.Restart reboots it. systemd-resolved, systemd-networkd
	// and nginx are masked.
	Systemd bool
	// Confined gives the node what container mode asks for
	// (docs/runbook-by-hand.md "Running a relay in a container"):
	// its sysctls, and a read-only /proc/sys/net. In
	// a test on the host (TestContainer…) the node is a real container,
	// started with the runbook's own run line.
	Confined bool
}

// NetRelay is a confined node's network (WithConfined).
const NetRelay = "relay"

// WithConfined returns the topology with the node name confined
// (NodeSpec.Confined) on NetRelay, a network of its own that only the
// router joins besides it, as its gateway: the dedicated Docker network
// the runbook asks for, the router standing in for the Docker host's own
// end of it.
func (t Topology) WithConfined(name string) Topology {
	router := t.node(Router)
	router.Networks = append(slices.Clone(router.Networks), NetRelay)
	return t.WithNetworks(Network{Name: NetRelay}).
		With(router, NodeSpec{Name: name, Networks: []string{NetRelay}, Gateway: Router, Confined: true})
}

// Names used by Standard.
const (
	NetDevices = "devices"
	NetServers = "servers"

	Router   = "router"
	DeviceA  = "device-a"
	DeviceB  = "device-b"
	Server1  = "server-1"
	Server2  = "server-2"
	Internet = "internet"
)

// Standard is the usual lab: devices on one network, servers and the
// internet target on another, and a router joining the two. Everything a
// device sends to a server or the internet crosses the router, which is
// where packets are captured, as a censor would see them.
func Standard() Topology {
	device := func(name string) NodeSpec {
		return NodeSpec{Name: name, Networks: []string{NetDevices}, Gateway: Router}
	}
	server := func(name string) NodeSpec {
		return NodeSpec{Name: name, Networks: []string{NetServers}, Gateway: Router, Forward: true}
	}
	return Topology{
		Networks: []Network{{Name: NetDevices}, {Name: NetServers}},
		Nodes: []NodeSpec{
			{Name: Router, Networks: []string{NetDevices, NetServers}, Forward: true},
			device(DeviceA),
			device(DeviceB),
			server(Server1),
			server(Server2),
			{Name: Internet, Networks: []string{NetServers}, Gateway: Router},
		},
	}
}

// Names used by Upstream.
const (
	NetWorld   = "world"
	Camouflage = "camouflage"
)

// Upstream is Standard with a camouflage target, the real site a
// disguised entry forwards unrecognized clients to, on a network of its
// own behind the router: an entry node's connection to it crosses the router,
// where an observer sees it, as a client's
// connection to the entry does.
func Upstream() Topology {
	t := Standard().WithNetworks(Network{Name: NetWorld})
	return t.With(
		NodeSpec{Name: Router, Networks: []string{NetDevices, NetServers, NetWorld}, Forward: true},
		NodeSpec{Name: Camouflage, Networks: []string{NetWorld}, Gateway: Router},
	)
}

// With returns a copy of the topology with nodes added, or replaced when a
// node of the same name exists.
func (t Topology) With(nodes ...NodeSpec) Topology {
	t.Nodes = slices.Clone(t.Nodes)
	for _, n := range nodes {
		if i := t.nodeIndex(n.Name); i >= 0 {
			t.Nodes[i] = n
		} else {
			t.Nodes = append(t.Nodes, n)
		}
	}
	return t
}

// Only returns a copy of the topology with just the named nodes, and the
// networks they are on.
func (t Topology) Only(names ...string) Topology {
	var nodes []NodeSpec
	for _, name := range names {
		nodes = append(nodes, t.node(name))
	}
	t.Nodes = nodes
	t.Networks = slices.DeleteFunc(slices.Clone(t.Networks), func(net Network) bool {
		return !slices.ContainsFunc(nodes, func(n NodeSpec) bool { return slices.Contains(n.Networks, net.Name) })
	})
	return t
}

// WithNetworks returns a copy of the topology with networks added.
func (t Topology) WithNetworks(networks ...Network) Topology {
	t.Networks = append(slices.Clone(t.Networks), networks...)
	return t
}

// WithCleanLinks returns a copy of the topology whose links have no delay,
// loss or rate limit, because of why.
func (t Topology) WithCleanLinks(why string) Topology {
	t.Clean = why
	return t
}

func (t Topology) nodeIndex(name string) int {
	return slices.IndexFunc(t.Nodes, func(n NodeSpec) bool { return n.Name == name })
}

// node is the named node's spec; an unknown name is a bug in the test and
// panics.
func (t Topology) node(name string) NodeSpec {
	i := t.nodeIndex(name)
	if i < 0 {
		panic(fmt.Sprintf("lab topology: no node %q", name))
	}
	return t.Nodes[i]
}

// sharedNetwork is the first of n's networks that other is also on.
func sharedNetwork(n, other NodeSpec) string {
	for _, net := range n.Networks {
		if slices.Contains(other.Networks, net) {
			return net
		}
	}
	return ""
}
