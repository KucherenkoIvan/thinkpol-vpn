package lab

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// KeepEnv, when set, leaves a failed test's lab running for inspection;
// make lab-down removes it.
const KeepEnv = "THINKPOL_LAB_KEEP"

// badLink is the network every lab has unless its topology says why not
// (Topology.Clean): netem on each cable into a node and into a network's
// router. A packet from one network to another crosses two: 20 ms and 1%
// of the packets lost in a round trip, 20 Mbit/s.
const badLink = "delay 5ms loss 0.25% rate 20mbit"

// ranks are the tests whose labs start before all others', the longest first: those over
// 150 s, over 100 s and over 55 s. Last, they would have the whole run wait for them.
var ranks = []*regexp.Regexp{
	regexp.MustCompile("^(TestAHomeComputerRelays|TestAMachineJoinsAtAHomeComputer|TestAMachineSwitchesSpaces|TestASpaceBeginsInTheAdminApp)(/|$)"),
	regexp.MustCompile("^(TestAChainSwitchesUnderATransfer|TestAMachineIsSetUpOverSSH|TestAMachineJoinsByALink|TestANewMapSpreadsByItself|" +
		"TestAP2PLink.*|TestASpaceIsRestoredFromABackup|TestAServersLinkLeavesByTheEgressInterface|TestLinksStayUpAtProductionTimings|" +
		"TestOutsideTools|TestServiceUnderSystemd|TestTwoHomeRelaysFindAThirdNode)(/|$)"),
	regexp.MustCompile("^(TestADeviceStartsOnTheFastestEntry|TestALinkThatFailsSaysWhy|TestAMachineLeavesItsSpace|" +
		"TestAMembersMachineLetsOthersIn|TestAQuietDeviceHasNoLink|TestASaturatedCleanUplinkDoesNotRedial|TestASpaceOfTwoHomes|TestAStrangerGetsTheSitesAnswer|" +
		"TestBadTransportProgramsHurtOnlyThemselves|TestConnectionsSwitchOnABadNetwork|TestDevicesFollowTheSpacesDefaults|" +
		"TestIdleLinksProbeWithinTheirRange|TestLinksUnderTraffic|TestMembersLeaveByTheEgressInterface|TestNobodyOutsideTheSpaceIsAsked|" +
		"TestNodesMeetWithoutTheirServers|TestTheAdminAppPublishes|TestTheAppHearsOfACutBetweenServers|TestTwoNodesCheckTheirQuietLinkAsTheMapSays)(/|$)"),
}

func rankOf(test string) int {
	if i := slices.IndexFunc(ranks, func(r *regexp.Regexp) bool { return r.MatchString(test) }); i >= 0 {
		return i
	}
	return len(ranks)
}

// Lab is one running topology.
type Lab struct {
	Topology Topology
	id       string // its directory's name, its cgroup's and its switch's namespace
	nodes    map[string]*Node
}

// Start brings up a lab for the test and removes it when the test ends.
func Start(t testing.TB, topo Topology) *Lab {
	t.Helper()
	l := newLab(topo)
	if os.Getenv(mountsEnv) != "" { // in the hub
		t.Cleanup(leave)
		if err := turn(rankOf(t.Name())); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if t.Failed() && os.Getenv(KeepEnv) != "" {
			hub, _ := os.Hostname()
			t.Logf("lab kept: docker exec -it %s sh -c 'nsenter -t $(cat %s/NODE/pid) -a'; make lab-down removes it", cmp.Or(os.Getenv(HubEnv), hub), l.dir())
			return
		}
		if err := l.down(); err != nil {
			t.Error(err)
		}
	})
	if err := l.up(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l
}

// RunInNode runs a command in a node of its own, alone on a network, in
// the working directory dir, with this process's output, and returns its
// exit code: a package's tests that need a node.
func RunInNode(ctx context.Context, dir string, args ...string) (int, error) {
	l := newLab(Topology{
		Networks: []Network{{Name: "lab"}},
		Nodes:    []NodeSpec{{Name: "gotest", Networks: []string{"lab"}}},
	})
	err := l.up(ctx)
	code := 1
	if err == nil {
		cmd := l.Node("gotest").command(append([]string{"sh", "-c", `cd "$0" && exec "$@"`, dir}, args...)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err = cmd.Run(); cmd.ProcessState != nil {
			code, err = cmd.ProcessState.ExitCode(), nil
		}
	}
	return code, errors.Join(err, l.down())
}

func newLab(topo Topology) *Lab {
	l := &Lab{Topology: topo, id: strings.ToLower(rand.Text()[:8]), nodes: map[string]*Node{}}
	for i, spec := range topo.Nodes {
		n := &Node{Name: spec.Name, spec: spec, lab: l, addrs: map[string]NodeAddr{}, container: spec.Confined && os.Getenv(HubEnv) != ""}
		for _, network := range spec.Networks {
			k := slices.IndexFunc(topo.Networks, func(net Network) bool { return net.Name == network })
			if k < 0 {
				panic(fmt.Sprintf("lab topology: node %q is on undeclared network %q", spec.Name, network))
			}
			// The same in every lab: no two can reach each other.
			ip := [4]byte{172, 20, byte(k), byte(i + 2)}
			if topo.Networks[k].Public {
				ip = [4]byte{192, 0, 2, byte(i + 2)}
			}
			n.addrs[network] = NodeAddr{
				IPv4: netip.AddrFrom4(ip),
				IPv6: netip.MustParseAddr(fmt.Sprintf("fd1a:b000:0:%x::%x", k, i+2)),
			}
		}
		l.nodes[spec.Name] = n
	}
	return l
}

func (l *Lab) dir() string    { return "/lab/" + l.id }
func (l *Lab) cgroup() string { return "/sys/fs/cgroup/lab/" + l.id }

func (l *Lab) up(ctx context.Context) error {
	if os.Getenv(HubEnv) == "" && os.Getenv(mountsEnv) == "" {
		return errors.New("lab: this test runs through make lab-gotest or make lab-test")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// The switch: a network namespace with a bridge for each lab network,
	// which only passes frames.
	var s strings.Builder
	fmt.Fprintf(&s, "mkdir -p %s %s\necho '+cpu +memory +pids' > %[2]s/cgroup.subtree_control\n", l.dir(), l.cgroup())
	fmt.Fprintf(&s, "ip netns add %[1]s\nip netns exec %[1]s sh -c 'echo 1 > /proc/sys/net/ipv6/conf/default/disable_ipv6'\n", l.id)
	for k := range l.Topology.Networks {
		fmt.Fprintf(&s, "ip -n %s link add br%d up type bridge mcast_snooping 0\n", l.id, k)
	}
	nodes := slices.Collect(maps.Values(l.nodes))
	s.WriteString(startNodes(nodes...))
	if _, err := hubScript(ctx, s.String()); err != nil {
		return fmt.Errorf("lab %s: start: %w", l.id, err)
	}
	for _, n := range nodes {
		if n.container {
			if err := n.runContainer(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Lab) down() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var s strings.Builder
	fmt.Fprintf(&s, "echo 1 > %s/cgroup.kill\n", l.cgroup())
	var errs []error
	for _, n := range l.nodes {
		if n.container {
			// Docker removes it after that (--rm): minutes on a busy disk.
			_, err := run(ctx, nil, "docker", "kill", n.containerName())
			errs = append(errs, err)
			s.WriteString("nft flush ruleset\n")
			for _, network := range n.spec.Networks {
				// It goes with the switch's namespace, but not at once.
				fmt.Fprintf(&s, "ip link del %s\n", n.Interface(network))
			}
			continue
		}
		fmt.Fprintf(&s, "[ ! -e %[1]s/alive ] || flock %[1]s/alive true\n", n.dir())
	}
	fmt.Fprintf(&s, "ip netns del %s\nfind %s -depth -type d -exec rmdir {} +\nrm -rf %s\n", l.id, l.cgroup(), l.dir())
	if _, err := hubScript(ctx, s.String()); err != nil {
		errs = append(errs, fmt.Errorf("lab %s: tear down: %w", l.id, err))
	}
	return errors.Join(errs...)
}

// startNodes is the script that starts nodes, all at once, connects them,
// and only then lets their main processes start.
func startNodes(nodes ...*Node) string {
	var s strings.Builder
	s.WriteString("pids=\n")
	for _, n := range nodes {
		if !n.container {
			systemd := ""
			if n.spec.Systemd {
				systemd = "1"
			}
			fmt.Fprintf(&s, "sh %s/lab/node.sh %s %s %s \"$%s\" '%s' & pids=\"$pids $!\"\n",
				SrcDir, n.dir(), n.cgroup(), n.Name, mountsEnv, systemd)
		}
	}
	s.WriteString("for p in $pids; do wait \"$p\"; done\n")
	for _, n := range nodes {
		s.WriteString(n.connect())
	}
	return s.String()
}

// connect is the script that plugs the node into its networks, gives it its
// addresses, routes, forwarding and names, and lets it start.
func (n *Node) connect() string {
	l, i := n.lab, n.lab.Topology.nodeIndex(n.Name)
	var ports, inside strings.Builder
	for _, kv := range n.sysctls() {
		k, v, _ := strings.Cut(kv, "=")
		fmt.Fprintf(&inside, "echo %s > /proc/sys/%s\n", v, strings.ReplaceAll(k, ".", "/"))
	}
	for e, network := range n.spec.Networks {
		k := slices.IndexFunc(l.Topology.Networks, func(net Network) bool { return net.Name == network })
		port, eth, a := n.port(network), n.Interface(network), n.addrs[network]
		// The peer's index is known only when both are given.
		fmt.Fprintf(&ports, "ip -n %s link add %s index %d type veth peer name %s index %d address 02:00:00:00:%02x:%02x netns \"$pid\"\n",
			l.id, port, 1000+100*i+k, eth, firstIndex+e, k, i+2)
		fmt.Fprintf(&ports, "ip -n %s link set %s master br%d up\n", l.id, port, k)
		if l.Topology.Clean == "" {
			fmt.Fprintf(&ports, "tc -n %s qdisc add dev %s root netem %s\n", l.id, port, badLink)
		}
		// A packet at a time, as a network card sends them: netem would lose
		// a whole 64 KB segment at once.
		fmt.Fprintf(&inside, "ip link set %s gso_max_segs 1\n", eth)
		// The link-local address too is there from the start, not after a
		// second of duplicate address detection.
		fmt.Fprintf(&inside, "echo 0 > /proc/sys/net/ipv6/conf/%s/accept_dad\n", eth)
		fmt.Fprintf(&inside, "ip link set %s up\nip addr add %s/24 dev %[1]s\nip addr add %[3]s/64 dev %[1]s nodad\n", eth, a.IPv4, a.IPv6)
	}
	if n.spec.Gateway != "" {
		gw := l.Topology.node(n.spec.Gateway)
		a := l.nodes[gw.Name].Addr(sharedNetwork(n.spec, gw))
		fmt.Fprintf(&inside, "ip route add default via %s\nip -6 route add default via %s\n", a.IPv4, a.IPv6)
	}
	// No resolver: nodes find each other through /etc/hosts.
	fmt.Fprintf(&inside, "printf 'nameserver 127.0.0.1\\noptions timeout:1 attempts:1\\n' > /etc/resolv.conf\ncat > /etc/hosts <<'EOF'\n%sEOF\n", l.hostsFor(n.spec))
	if n.spec.Confined && !n.container {
		inside.WriteString("mount -o remount,bind,ro /proc/sys/net\n")
	}
	start := fmt.Sprintf("echo > %s/go\n", n.dir())
	pid := fmt.Sprintf("$(cat %s/pid)", n.dir())
	if n.container {
		// A real container joins the hub's own network namespace.
		start, pid = "", "1"
	}
	return fmt.Sprintf("pid=%s\n%snsenter -t \"$pid\" -m -n sh -e <<'NODE'\n%sNODE\n%s", pid, ports.String(), inside.String(), start)
}

// firstIndex is a node's first interface's index, the next's one more:
// clear of the tunnel devices some kernels put in every namespace.
const firstIndex = 100

func (n *Node) sysctls() []string {
	switch {
	case n.container:
		return nil // the run line's
	case n.spec.Confined:
		return []string{"net.ipv4.conf.all.rp_filter=2", "net.ipv4.conf.default.rp_filter=2", "net.ipv4.ip_forward=1", "net.ipv6.conf.all.forwarding=1"}
	case n.spec.Forward:
		return []string{"net.ipv4.ip_forward=1", "net.ipv6.conf.all.forwarding=1"}
	}
	return nil
}

// Node returns a node of the lab's topology; an unknown name is a bug in the
// test and panics.
func (l *Lab) Node(name string) *Node {
	n, ok := l.nodes[name]
	if !ok {
		panic(fmt.Sprintf("lab: no node %q", name))
	}
	return n
}

// hostsFor is reader's /etc/hosts: every node by name, at its address on the
// first network it shares with reader, or else on its first network.
func (l *Lab) hostsFor(reader NodeSpec) string {
	var b strings.Builder
	b.WriteString("127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n")
	for _, other := range l.Topology.Nodes {
		net := sharedNetwork(other, reader)
		if net == "" {
			net = other.Networks[0]
		}
		a := l.nodes[other.Name].addrs[net]
		for _, ip := range []netip.Addr{a.IPv4, a.IPv6} {
			if ip.IsValid() {
				fmt.Fprintf(&b, "%s\t%s\n", ip, other.Name)
			}
		}
	}
	return b.String()
}
