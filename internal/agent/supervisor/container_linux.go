//go:build linux && !android

package supervisor

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// Container mode (Options.Isolation IsolationContainer): the container the
// server runs in is its one space's isolation. The worker runs in the
// container's own namespaces as an unprivileged user, and the supervisor's
// table in the same namespace confines what the space forwards and what the
// worker's own sockets send, as the root namespace's tables do in
// namespaces mode:
//
//	table inet thinkpol-supervisor {
//	  chain forward { hook forward priority filter; policy drop;
//	    meta iiftype none meta mark set meta mark | spaceMark
//	    meta iiftype none goto space_out
//	    meta oiftype none ct state established,related accept }
//	  chain space_out {
//	    ct state new ct count over <MaxFlowsPerSpace> drop
//	    daddr in EgressAllowed goto space_accept
//	    daddr in egressBlocked drop
//	    goto space_accept }
//	  chain space_accept {
//	    per family with egress: oifname <uplink> meta nfproto <family> accept
//	    per family granted that the uplink doesn't carry:
//	      meta nfproto <family> reject with icmpx no-route
//	    drop }
//	  chain input { hook input priority filter;
//	    meta iiftype != none iifname != lo meta pkttype host
//	      fib daddr . iif type != local drop }
//	  chain output { hook output priority filter;
//	    meta skuid <the worker's uid> goto worker_out }
//	  chain worker_out {
//	    oifname lo accept
//	    meta oiftype none accept
//	    oifname != <uplink> drop
//	    ct state established,related accept
//	    ct state new ct count over <MaxFlowsPerSpace> drop
//	    daddr in EgressAllowed goto worker_accept
//	    daddr in egressBlocked drop
//	    goto worker_accept }
//	  chain worker_accept {
//	    per family with egress: meta nfproto <family> accept
//	    per dial: daddr A meta l4proto <proto> th dport P accept
//	    drop }
//	  chain postrouting { type nat hook postrouting priority srcnat;
//	    meta mark & spaceMark != 0 oifname <uplink> masquerade to :MasqueradePorts }
//	}
//
// The space's interfaces are the worker's TUN and WireGuard devices, the
// only ones of type "none" (ARPHRD_NONE) in a container: Docker's are
// Ethernet (veth) and loopback, so the table needs no interface name of
// the worker's. Postrouting has no input interface to match, so the
// forward chain marks the space's packets (spaceMark, one bit of the
// packet mark) for the masquerade. Every packet the space forwards out (not only a flow's
// first) goes through space_out, so a grant taken back stops its flows at
// once, with no conntrack flush. The input chain holds the container's
// own interfaces to the strong host model: a packet that comes in on one
// (a neighbour on the Docker network) reaches only that interface's own
// addresses, never an overlay address on the worker's devices, which
// Linux would otherwise accept on any interface. The worker holds
// NET_ADMIN in the same namespace, so unlike the root namespace's tables
// this one binds a worker that follows its map, not one taken over
// (RESIDUAL-RISKS.md RR68).

// containerIsolation runs the one space's worker in the container's own
// namespaces as an unprivileged user, kept by the container's table.
type containerIsolation struct {
	s *Supervisor
	// workerCaps are the capabilities the worker carries
	// (containerWorkerCaps).
	workerCaps []uintptr
}

// checkContainer is what container mode checks before it touches
// anything: that it runs confined (checkConfined), holds the capabilities
// it needs, and finds every sysctl it could ever need already set. It
// returns the capabilities the worker carries.
func checkContainer(sys netSysctls) ([]uintptr, error) {
	if err := checkConfined(sys); err != nil {
		return nil, err
	}
	permitted, err := permittedCaps()
	if err == nil {
		err = checkContainerCaps(permitted)
	}
	if err != nil {
		return nil, err
	}
	workerCaps := containerWorkerCaps(permitted)
	if err := checkContainerSysctls(sys, slices.Contains(workerCaps, unix.CAP_NET_BIND_SERVICE)); err != nil {
		return nil, err
	}
	return workerCaps, nil
}

// start shares the lock directory with the worker and puts the
// container's table in place: no veths, forwarding record or cgroups (the
// container's own cgroup is the space's), and no sysctl written.
func (c *containerIsolation) start() error {
	s := c.s
	fail := func(err error) error {
		if err := removeIsolation(); err != nil {
			s.log.Error("removing the container's table", "err", err)
		}
		return err
	}
	if err := s.root.Apply(context.Background(), netcfg.Config{}); err != nil {
		return fail(err)
	}
	if err := shareLockDir(); err != nil {
		return fail(fmt.Errorf("the configurators' lock directory: %w", err))
	}
	s.refreshUplink()
	if err := c.apply(nil); err != nil {
		return fail(err)
	}
	return nil
}

// place: no veth pair, no transit addresses, no cgroup: the container's
// namespaces and cgroup are the space's.
func (c *containerIsolation) place(*worker) {}

// checkSpaces refuses a second space, and a space whose egress the
// container doesn't forward (checkContainerForwarding): refused here, the
// map changes nothing, neither the inbound credentials nor the worker's
// config nor the grant the table is built from.
func (c *containerIsolation) checkSpaces(want map[netmap.SpaceID]Space) error {
	if len(want) > 1 {
		return fmt.Errorf("%w (%d asked)", ErrOneSpace, len(want))
	}
	for id, sp := range want {
		if err := checkContainerForwarding(c.s.opts.sysctls, c.s.effective(sp.Egress)); err != nil {
			return fmt.Errorf("supervisor: space %s: %w", id, err)
		}
	}
	return nil
}

// sysProcAttr starts the worker in the container's own namespaces, as its
// unprivileged user and group with no supplementary groups (SETUID,
// SETGID), carrying workerCaps as ambient capabilities (Go keeps them
// across the uid change, PR_SET_KEEPCAPS).
func (c *containerIsolation) sysProcAttr(w *worker) *syscall.SysProcAttr {
	a := workerProcAttr()
	a.Credential = &syscall.Credential{Uid: w.uid, Gid: w.uid, Groups: []uint32{}}
	a.AmbientCaps = c.workerCaps
	return a
}

// holdsNS: the worker's namespace is the supervisor's own, and as another
// user its /proc entries are closed to a supervisor without SYS_PTRACE.
func (c *containerIsolation) holdsNS() bool { return false }

func (c *containerIsolation) wire(*worker, *process) (*wiring, error) { return nil, nil }

func (c *containerIsolation) initFor(w *worker) ipc.Init {
	return ipc.Init{Space: w.space.String(), UID: w.uid, GID: w.uid, PidsMax: c.s.opts.PidsMax, Container: true}
}

// apply rebuilds the container's table for what the supervisor serves
// now, once the container forwards the families the space has egress in.
// Every packet the space forwards meets the table, so old flows need no
// flush.
func (c *containerIsolation) apply(map[*worker]spaceEgress) error {
	s := c.s
	s.mu.Lock()
	st, err := s.containerState()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if f := s.opts.failIsolation; f != nil {
		if err := f.fail(st.workers); err != nil {
			return err
		}
	}
	if err := checkContainerForwarding(s.opts.sysctls, st.egress); err != nil {
		return err
	}
	return buildContainerTable(st)
}

func (c *containerIsolation) release(*worker) {}

func (c *containerIsolation) close() error { return removeIsolation() }

// containerCaps are the capabilities the supervisor needs in container
// mode, each with what for: NET_ADMIN for its table and routes (and the
// worker's TUN, routes and tables), SETUID and SETGID to start the worker as
// its own unprivileged user, KILL to stop a worker of another user that
// doesn't stop when asked.
var containerCaps = []struct {
	cap  uintptr
	name string
}{
	{unix.CAP_NET_ADMIN, "NET_ADMIN"},
	{unix.CAP_SETUID, "SETUID"},
	{unix.CAP_SETGID, "SETGID"},
	{unix.CAP_KILL, "KILL"},
}

// containerWorkerCaps are the capabilities the worker may carry in container
// mode: workerAmbientCaps less SYS_ADMIN and SETPCAP (it sets up no
// sandbox), and of those only the ones the container gives the supervisor
// (ambient capabilities must be permitted to the parent): NET_ADMIN always,
// NET_RAW and NET_BIND_SERVICE where the container adds them.
func containerWorkerCaps(permitted uint64) []uintptr {
	var caps []uintptr
	for _, c := range []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW, unix.CAP_NET_BIND_SERVICE} {
		if permitted&(1<<c) != 0 {
			caps = append(caps, c)
		}
	}
	return caps
}

// permittedCaps reads the process's permitted capability set.
func permittedCaps() (uint64, error) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return 0, fmt.Errorf("capget: %w", err)
	}
	return uint64(data[0].Permitted) | uint64(data[1].Permitted)<<32, nil
}

// checkContainerCaps refuses container mode without a capability it needs,
// naming it and the docker run flag that adds it.
func checkContainerCaps(permitted uint64) error {
	var missing []string
	for _, c := range containerCaps {
		if permitted&(1<<c.cap) == 0 {
			missing = append(missing, c.name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	flags := make([]string, len(missing))
	for i, m := range missing {
		flags[i] = "--cap-add " + m
	}
	return fmt.Errorf("container isolation needs the %s capabilities: start the container with %s",
		strings.Join(missing, ", "), strings.Join(flags, " "))
}

// shareLockDir lets the worker, another user, take its own configurator's
// lock in netcfg.LockDir, which only root could write: in namespaces mode
// the worker has a /run of its own. The directory becomes sticky and
// writable but not readable by others (1733), so the worker can create its
// lock file but not list, remove or replace root's; its parent, the
// supervisor's runtime directory, only searchable (0711).
func shareLockDir() error {
	if err := os.MkdirAll(netcfg.LockDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(netcfg.LockDir), 0o711); err != nil {
		return err
	}
	return os.Chmod(netcfg.LockDir, 0o1733)
}

// containerState is what the container's table is built from.
type containerState struct {
	// uplink is the container's uplink; empty: no egress, no dials.
	uplink string
	// uid is the worker's user.
	uid uint32
	// workers is how many there are: none, or the one.
	workers int
	// egress are the families the space may send to the internet (granted
	// and carried); granted those it was granted, carried or not.
	egress, granted [2]bool
	dials           []Dial
	maxFlows        int
	egressAllowed   []netip.Prefix
}

// containerState snapshots what the table needs; the caller holds s.mu.
// Container mode serves one space (checkSpaces), whose worker is in slot
// 0 and so runs as UIDBase: the table names that user before the worker
// runs, and the worker's own uid once it does, refusing any other.
func (s *Supervisor) containerState() (containerState, error) {
	st := containerState{uplink: s.uplink.Name, uid: s.opts.UIDBase, workers: len(s.workers), maxFlows: s.maxFlows, egressAllowed: s.opts.EgressAllowed}
	if st.workers > 1 {
		return st, fmt.Errorf("container isolation with %d workers", st.workers)
	}
	for _, w := range s.workers {
		if w.uid != s.opts.UIDBase {
			return st, fmt.Errorf("container isolation: the worker runs as uid %d, not %d", w.uid, s.opts.UIDBase)
		}
		st.uid = w.uid
		grant, dials := w.egressRules()
		st.egress, st.dials = s.effective(grant), dials
		st.granted = [2]bool{grant.IPv4, grant.IPv6}
	}
	return st, nil
}

// buildContainerTable installs the container's table for st in one flush.
func buildContainerTable(st containerState) error {
	c, err := nftables.New()
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: TableName}
	c.AddTable(table)
	c.DelTable(table)
	c.AddTable(table)
	policyDrop, policyAccept := nftables.ChainPolicyDrop, nftables.ChainPolicyAccept
	base := func(name string, typ nftables.ChainType, hook *nftables.ChainHook, prio *nftables.ChainPriority, policy *nftables.ChainPolicy) *nftables.Chain {
		return c.AddChain(&nftables.Chain{Name: name, Table: table, Type: typ, Hooknum: hook, Priority: prio, Policy: policy})
	}
	regular := func(name string) *nftables.Chain { return c.AddChain(&nftables.Chain{Name: name, Table: table}) }
	forward := base("forward", nftables.ChainTypeFilter, nftables.ChainHookForward, nftables.ChainPriorityFilter, &policyDrop)
	spaceOut, spaceAccept := regular("space_out"), regular("space_accept")
	input := base("input", nftables.ChainTypeFilter, nftables.ChainHookInput, nftables.ChainPriorityFilter, &policyAccept)
	output := base("output", nftables.ChainTypeFilter, nftables.ChainHookOutput, nftables.ChainPriorityFilter, &policyAccept)
	workerOut, workerAccept := regular("worker_out"), regular("worker_accept")
	nat := base("postrouting", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, nftables.ChainPriorityNATSource, &policyAccept)
	add := func(chain *nftables.Chain, exprs ...expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}

	add(forward, all(ifType(expr.MetaKeyIIFTYPE), setMarkBit(spaceMark))...)
	add(forward, all(ifType(expr.MetaKeyIIFTYPE), jump(spaceOut))...)
	add(forward, all(ifType(expr.MetaKeyOIFTYPE), ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), accept())...)
	addFlowCap(add, spaceOut, st.maxFlows)
	addRefusals(add, spaceOut, spaceAccept, st.egressAllowed, egressBlocked)
	if st.uplink != "" {
		for i, fam := range []byte{unix.NFPROTO_IPV4, unix.NFPROTO_IPV6} {
			switch {
			case st.egress[i]:
				add(spaceAccept, all(linkExact(expr.MetaKeyOIFNAME, st.uplink), nfprotoIs(fam), accept())...)
			case st.granted[i] && (st.egress[0] || st.egress[1]):
				add(spaceAccept, all(nfprotoIs(fam), []expr.Any{&expr.Counter{},
					&expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_NO_ROUTE}})...)
			}
		}
	}
	add(spaceAccept, drop(nil)...)

	add(input, drop(all(ifTypeNot(expr.MetaKeyIIFTYPE), linkNot(expr.MetaKeyIIFNAME, "lo"), pktTypeHost(), notLocalToIIF()))...)

	add(output, all(skuid(st.uid), jump(workerOut))...)
	add(workerOut, all(linkExact(expr.MetaKeyOIFNAME, "lo"), accept())...)
	add(workerOut, all(ifType(expr.MetaKeyOIFTYPE), accept())...)
	if st.uplink == "" {
		add(workerOut, drop(nil)...)
	} else {
		add(workerOut, drop(linkNot(expr.MetaKeyOIFNAME, st.uplink))...)
		add(workerOut, all(ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), accept())...)
		addFlowCap(add, workerOut, st.maxFlows)
		addRefusals(add, workerOut, workerAccept, st.egressAllowed, egressBlocked)
		for i, fam := range []byte{unix.NFPROTO_IPV4, unix.NFPROTO_IPV6} {
			if st.egress[i] {
				add(workerAccept, all(nfprotoIs(fam), accept())...)
			}
		}
		for _, d := range st.dials {
			add(workerAccept, all(dialMatch(d), accept())...)
		}
	}
	add(workerAccept, drop(nil)...)

	if st.uplink != "" {
		add(nat, all(markBit(spaceMark), linkExact(expr.MetaKeyOIFNAME, st.uplink), []expr.Any{
			&expr.Counter{},
			&expr.Immediate{Register: 2, Data: binaryutil.BigEndian.PutUint16(MasqueradePorts[0])},
			&expr.Immediate{Register: 3, Data: binaryutil.BigEndian.PutUint16(MasqueradePorts[1])},
			&expr.Masq{ToPorts: true, RegProtoMin: 2, RegProtoMax: 3},
		})...)
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("nftables: the container's table: %w", err)
	}
	return nil
}

// addFlowCap drops a chain's new flows over maxFlows (0: no cap).
func addFlowCap(add func(*nftables.Chain, ...expr.Any), chain *nftables.Chain, maxFlows int) {
	if maxFlows > 0 {
		add(chain, drop(all(ctState(expr.CtStateBitNEW),
			[]expr.Any{&expr.Connlimit{Count: uint32(maxFlows), Flags: connlimitOver}}))...)
	}
}

// spaceMark is the packet mark bit the container's forward chain sets on
// what the space forwards, for its masquerade.
const spaceMark = 1 << 30

// setMarkBit is "meta mark set meta mark | bit".
func setMarkBit(bit uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4,
			Mask: binaryutil.NativeEndian.PutUint32(^bit), Xor: binaryutil.NativeEndian.PutUint32(bit)},
		&expr.Meta{Key: expr.MetaKeyMARK, SourceRegister: true, Register: 1},
	}
}

// markBit is "meta mark & bit != 0".
func markBit(bit uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: binaryutil.NativeEndian.PutUint32(bit), Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)},
	}
}

// ifType is "meta iiftype|oiftype none": the worker's TUN and WireGuard
// devices (ARPHRD_NONE). A packet without that interface doesn't match
// (none has an input interface at postrouting).
func ifType(key expr.MetaKey) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint16(unix.ARPHRD_NONE)},
	}
}

// ifTypeNot is "meta iiftype|oiftype != none".
func ifTypeNot(key expr.MetaKey) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: binaryutil.NativeEndian.PutUint16(unix.ARPHRD_NONE)},
	}
}

// pktTypeHost is "meta pkttype host": a frame sent to this host's own
// link address, not a broadcast or multicast (ARP, neighbour discovery).
func pktTypeHost() []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyPKTTYPE, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.PACKET_HOST}},
	}
}

// notLocalToIIF is "fib daddr . iif type != local": the destination
// isn't an address of the interface the packet came in on.
func notLocalToIIF() []expr.Any {
	return []expr.Any{
		&expr.Fib{Register: 1, FlagDADDR: true, FlagIIF: true, ResultADDRTYPE: true},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(unix.RTN_LOCAL)},
	}
}

// skuid is "meta skuid <uid>": a packet of a socket the user owns.
func skuid(uid uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(uid)},
	}
}

// linkNot matches packets whose interface isn't link, by its whole name.
func linkNot(key expr.MetaKey, link string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: append([]byte(link), 0)},
	}
}
