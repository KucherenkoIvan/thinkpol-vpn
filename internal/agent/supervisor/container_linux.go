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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Container mode's table confines what the space forwards and what the
// worker's own sockets send, as the root namespace's tables do in namespaces
// mode:
//
//	table inet thinkpol-supervisor {
//	  chain prerouting { hook prerouting priority mangle;
//	    meta iiftype none meta mark set meta mark | spaceMark }
//	  chain forward { hook forward priority filter; policy drop;
//	    with Options.EgressInterface: meta iiftype none oifname <exit>
//	      tcp flags syn tcp option maxseg size set rt mtu
//	    meta iiftype none ct state invalid,untracked drop
//	    meta iiftype none goto space_out
//	    meta oiftype none ct state established,related accept }
//	  chain space_out {
//	    ct state new ct count over <MaxFlowsPerSpace> drop
//	    daddr in EgressAllowed goto space_accept
//	    daddr in egressBlocked drop
//	    goto space_accept }
//	  chain space_accept {
//	    per family with egress: oifname <exit> meta nfproto <family> accept
//	    per family granted that the egress interface doesn't carry:
//	      meta nfproto <family> reject with icmpx no-route
//	    drop }
//	  chain input { hook input priority filter;
//	    meta iiftype != none iifname != lo meta pkttype host
//	      fib daddr . iif type != local drop
//	    with Options.EgressInterface: strays(<exit>) drop }
//	  chain output { hook output priority filter;
//	    with Options.EgressInterface: meta oiftype != none oifname != lo
//	      ct state related drop
//	    with Options.EgressInterface: oifname <exit> ct mark set exitFlow
//	    with Options.EgressInterface: meta oiftype != none oifname != lo
//	      ct mark exitFlow drop
//	    meta skuid <the worker's uid> goto worker_out
//	    per program's user: meta skuid <uid> goto program_out }
//	  chain worker_out {
//	    oifname lo accept
//	    meta oiftype none accept
//	    ct state new ct count over <MaxFlowsPerSpace> drop
//	    per learned address (grants): oifname <uplink> daddr A meta l4proto udp
//	      th sport <the worker's> th dport P accept
//	      and drop, whatever the interface
//	    daddr in EgressAllowed goto worker_accept
//	    daddr in egressBlocked drop
//	    goto worker_accept }
//	  chain worker_accept {
//	    per dial by the interface: daddr A meta l4proto <proto> th dport P
//	      oifname <exit> accept
//	    per dial by the interface: daddr A meta l4proto <proto> th dport P drop
//	    per family with egress: oifname <exit> meta nfproto <family> accept
//	    per other dial: oifname <uplink> daddr A meta l4proto <proto> th dport P accept
//	    with Options.EgressInterface, while there is an egress interface:
//	      oifname <uplink> meta l4proto != tcp meta mark != routetable.Mark accept
//	    drop }
//	  chain program_out {
//	    oifname lo daddr { 127.0.0.0/8, ::1 } accept
//	    ct state established accept
//	    ct state new ct count over <MaxFlowsPerSpace> drop
//	    daddr in EgressAllowed goto program_accept
//	    daddr in egressBlocked drop
//	    goto program_accept }
//	  chain program_accept { oifname <uplink> accept; drop }
//	  chain gate { hook output priority filter;
//	    meta skuid <GateUID> ct state established accept
//	    per listener's site: meta skuid <GateUID> daddr A meta l4proto tcp th dport P accept
//	    per datagram listener: meta skuid <GateUID> meta l4proto udp th sport P accept
//	    meta skuid <GateUID> drop }
//	  chain postrouting { type nat hook postrouting priority srcnat;
//	    meta mark & spaceMark != 0 oifname <exit> masquerade to :MasqueradePorts }
//	}
//
// The space's interfaces are the worker's TUN and WireGuard devices, the only
// ones of type "none" (ARPHRD_NONE) in a container: Docker's are Ethernet and
// loopback. An egress interface is of that type too (WireGuard's is), so with one
// every "type none" above also asks for another name, and the input chain's rule
// holds for it as well. Postrouting has no input interface to match, and neither
// has a routing rule, so the prerouting chain marks the space's packets for the
// masquerade and routeExit. What conntrack can't place isn't masqueraded, so it
// is dropped: it would leave with a member's address. A kernel tunnel's own
// packets carry the socket of what it wraps, so by user a provider's WireGuard
// packets around the worker's DNS questions are the worker's: they leave by the
// uplink. The questions themselves have a mark (servers.WorkerConfig.EgressInterface),
// which wrapping takes off, and never do. The kernel's ICMP errors to a site,
// which take the main table's route, are dropped, and so is all else of a flow that
// went by the egress interface: with the interface or the rules gone the kernel would
// send the last packets of a dead worker's connections, which no user owns, by the
// uplink. <exit> and <uplink> are as in namespaces mode. Every packet the space forwards goes through space_out, not
// only a flow's first, so a grant taken back needs no conntrack flush. The input
// chain keeps a neighbour on the Docker network from reaching an overlay address
// on the worker's devices, which Linux would otherwise accept on any interface.
// The worker holds NET_ADMIN in the same namespace, so this table binds a worker
// that follows its map, not one taken over (RESIDUAL-RISKS.md RR68).

type containerIsolation struct {
	s          *Supervisor
	workerCaps []uintptr
}

// checkContainer runs before container mode touches anything. It returns the
// capabilities the worker carries.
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

// start: the container's own cgroup is the space's, and no sysctl is written.
func (c *containerIsolation) start() error {
	s := c.s
	fail := func(err error) error {
		if err := c.close(); err != nil {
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

// place does nothing: the container's namespaces and cgroup are the space's.
func (c *containerIsolation) place(*worker) {}

// checkSpaces also refuses a space whose egress the container doesn't forward: here,
// before the map has changed anything.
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

// sysProcAttr: Go keeps the ambient capabilities across the uid change
// (PR_SET_KEEPCAPS).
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

// apply flushes no old flows: every packet the space forwards meets the table.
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

// membersRouting: the worker's own packets are the members' DNS questions and answers
// and the dials. What it sends an overlay address keeps to the main table's route.
func (c *containerIsolation) membersRouting() membersRouting {
	var r membersRouting
	for _, f := range []netcfg.Family{netcfg.IPv4, netcfg.IPv6} {
		r.before = append(r.before, netcfg.Rule{Family: f, Mark: spaceMark, Table: exitTable})
		r.main = append(r.main, netcfg.Rule{Family: f, UID: c.s.opts.UIDBase, SuppressDefaultRoutes: true})
		r.after = append(r.after, netcfg.Rule{Family: f, UID: c.s.opts.UIDBase, Table: exitTable})
	}
	return r
}

func (c *containerIsolation) release(*worker) {}

// close: as Supervisor.clearIsolation. The container's network may outlive the agent.
func (c *containerIsolation) close() error {
	if c.s.opts.EgressInterface == "" {
		return removeIsolation()
	}
	return buildContainerTable(containerState{egressInterface: c.s.opts.EgressInterface, uid: c.s.opts.UIDBase})
}

// containerCaps: NET_ADMIN for the table and routes, SETUID and SETGID to start the
// worker as its own unprivileged user, KILL to stop a worker of another user.
var containerCaps = []struct {
	cap  uintptr
	name string
}{
	{unix.CAP_NET_ADMIN, "NET_ADMIN"},
	{unix.CAP_SETUID, "SETUID"},
	{unix.CAP_SETGID, "SETGID"},
	{unix.CAP_KILL, "KILL"},
}

// containerWorkerCaps leaves out SYS_ADMIN and SETPCAP (the worker sets up no
// sandbox namespaces), and what the container doesn't give the supervisor: ambient
// capabilities must be permitted to the parent.
func containerWorkerCaps(permitted uint64) []uintptr {
	var caps []uintptr
	for _, c := range []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW, unix.CAP_NET_BIND_SERVICE} {
		if permitted&(1<<c) != 0 {
			caps = append(caps, c)
		}
	}
	return caps
}

func permittedCaps() (uint64, error) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return 0, fmt.Errorf("capget: %w", err)
	}
	return uint64(data[0].Permitted) | uint64(data[1].Permitted)<<32, nil
}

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

// shareLockDir lets the worker, another user, take its own configurator's lock in
// netcfg.LockDir: it can create its lock file (1733) but not list, remove or replace
// root's.
func shareLockDir() error {
	if err := os.MkdirAll(netcfg.LockDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(netcfg.LockDir), 0o711); err != nil {
		return err
	}
	return os.Chmod(netcfg.LockDir, 0o1733)
}

var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}

type containerState struct {
	// uplink and exit are waysOut's; empty: no dials, no egress.
	// egressInterface is Options.EgressInterface.
	uplink, exit, egressInterface string

	uid     uint32
	workers int
	// egress are the families granted and carried; granted those granted,
	// carried or not.
	egress, granted [2]bool
	dials, learned  []Dial
	programs        []uint32
	maxFlows        int
	egressAllowed   []netip.Prefix
	gate            gateReach
}

// containerState: the caller holds s.mu. The one worker is in slot 0 and so runs as
// UIDBase: the table names that user before the worker runs.
func (s *Supervisor) containerState() (containerState, error) {
	st := containerState{uplink: s.uplink.Name, exit: s.exit.Name, egressInterface: s.opts.EgressInterface, uid: s.opts.UIDBase, workers: len(s.workers), maxFlows: s.maxFlows, egressAllowed: s.opts.EgressAllowed, programs: s.opts.ProgramUsers, gate: s.gateReach}
	if st.workers > 1 {
		return st, fmt.Errorf("container isolation with %d workers", st.workers)
	}
	for _, w := range s.workers {
		if w.uid != s.opts.UIDBase {
			return st, fmt.Errorf("container isolation: the worker runs as uid %d, not %d", w.uid, s.opts.UIDBase)
		}
		st.uid = w.uid
		grant, dials := w.egressRules()
		st.egress, st.dials, st.learned = s.effective(grant), dials, w.learned()
		st.granted = [2]bool{grant.IPv4, grant.IPv6}
	}
	return st, nil
}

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
	prerouting := base("prerouting", nftables.ChainTypeFilter, nftables.ChainHookPrerouting, nftables.ChainPriorityMangle, &policyAccept)
	forward := base("forward", nftables.ChainTypeFilter, nftables.ChainHookForward, nftables.ChainPriorityFilter, &policyDrop)
	spaceOut, spaceAccept := regular("space_out"), regular("space_accept")
	input := base("input", nftables.ChainTypeFilter, nftables.ChainHookInput, nftables.ChainPriorityFilter, &policyAccept)
	output := base("output", nftables.ChainTypeFilter, nftables.ChainHookOutput, nftables.ChainPriorityFilter, &policyAccept)
	workerOut, workerAccept := regular("worker_out"), regular("worker_accept")
	nat := base("postrouting", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, nftables.ChainPriorityNATSource, &policyAccept)
	add := func(chain *nftables.Chain, exprs ...expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}

	fromSpace, toSpace := ifType(expr.MetaKeyIIFTYPE), ifType(expr.MetaKeyOIFTYPE)
	if st.egressInterface != "" {
		fromSpace = append(fromSpace, linkNot(expr.MetaKeyIIFNAME, st.egressInterface)...)
		toSpace = append(toSpace, linkNot(expr.MetaKeyOIFNAME, st.egressInterface)...)
		add(forward, all(fromSpace, linkExact(expr.MetaKeyOIFNAME, st.egressInterface), clampMSS())...)
		add(input, drop(all(linkExact(expr.MetaKeyIIFNAME, st.egressInterface), pktTypeHost(), notLocalToIIF()))...)
		add(input, drop(strays(st.egressInterface))...)
		holdToExit(add, output, st.egressInterface)
	}
	add(prerouting, all(fromSpace, setMarkBit(spaceMark))...)
	add(forward, drop(all(fromSpace, ctState(expr.CtStateBitINVALID|expr.CtStateBitUNTRACKED)))...)
	add(forward, all(fromSpace, jump(spaceOut))...)
	add(forward, all(toSpace, ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), accept())...)
	addFlowCap(add, spaceOut, st.maxFlows)
	addRefusals(add, spaceOut, spaceAccept, st.egressAllowed, egressBlocked)
	add(input, drop(all(ifTypeNot(expr.MetaKeyIIFTYPE), linkNot(expr.MetaKeyIIFNAME, "lo"), pktTypeHost(), notLocalToIIF()))...)

	add(output, all(skuid(st.uid), jump(workerOut))...)
	add(workerOut, all(linkExact(expr.MetaKeyOIFNAME, "lo"), accept())...)
	add(workerOut, all(toSpace, accept())...)
	addFlowCap(add, workerOut, st.maxFlows)
	st.addLearned(add, workerOut)
	addRefusals(add, workerOut, workerAccept, st.egressAllowed, egressBlocked)
	st.addAccepts(add, spaceAccept, workerAccept)
	st.addPrograms(add, regular, output)
	addGate(c, table, st.gate)

	if st.exit != "" {
		add(nat, all(markBit(spaceMark), linkExact(expr.MetaKeyOIFNAME, st.exit), []expr.Any{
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

// addLearned come before the refusals: a provider's inner networks are among those. By
// the uplink or not at all: the accepts below have the egress interface too.
func (st *containerState) addLearned(add func(*nftables.Chain, ...expr.Any), worker *nftables.Chain) {
	for _, d := range st.learned {
		if st.uplink != "" {
			add(worker, all(linkExact(expr.MetaKeyOIFNAME, st.uplink), dialMatch(d), accept())...)
		}
		add(worker, drop(dialMatch(d))...)
	}
}

// holdToExit keeps what the kernel itself sends off the other interfaces: its ICMP
// errors, and what is left of the connections by exit.
func holdToExit(add func(*nftables.Chain, ...expr.Any), output *nftables.Chain, exit string) {
	elsewhere := all(ifTypeNot(expr.MetaKeyOIFTYPE), linkNot(expr.MetaKeyOIFNAME, "lo"), linkNot(expr.MetaKeyOIFNAME, exit))
	add(output, drop(all(elsewhere, ctState(expr.CtStateBitRELATED)))...)
	add(output, all(linkExact(expr.MetaKeyOIFNAME, exit), setExitFlow())...)
	add(output, drop(all(elsewhere, isExitFlow()))...)
}

// addAccepts are the last two chains: what the space forwards and what the worker sends.
func (st *containerState) addAccepts(add func(*nftables.Chain, ...expr.Any), space, worker *nftables.Chain) {
	// First: the interface's own packets, let out by the uplink below, look like a
	// udp dial's.
	for _, d := range st.dials {
		if !d.ByEgressInterface {
			continue
		}
		if st.exit != "" {
			add(worker, all(dialMatch(d), linkExact(expr.MetaKeyOIFNAME, st.exit), accept())...)
		}
		add(worker, drop(dialMatch(d))...)
	}
	for i, fam := range []byte{unix.NFPROTO_IPV4, unix.NFPROTO_IPV6} {
		switch {
		case st.egress[i]:
			add(space, all(linkExact(expr.MetaKeyOIFNAME, st.exit), nfprotoIs(fam), accept())...)
			add(worker, all(linkExact(expr.MetaKeyOIFNAME, st.exit), nfprotoIs(fam), accept())...)
		case st.granted[i] && (st.exit != "" || st.egressInterface != ""):
			add(space, all(nfprotoIs(fam), noRoute())...)
		}
	}
	add(space, drop(nil)...)
	if st.uplink != "" {
		for _, d := range st.dials {
			if !d.ByEgressInterface {
				add(worker, all(linkExact(expr.MetaKeyOIFNAME, st.uplink), dialMatch(d), accept())...)
			}
		}
		if st.egressInterface != "" && st.exit != "" {
			add(worker, all(linkExact(expr.MetaKeyOIFNAME, st.uplink), []expr.Any{
				&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
				&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
				&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
				&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(routetable.Mark)},
			}, accept())...)
		}
	}
	add(worker, drop(nil)...)
}

func (st *containerState) addPrograms(add func(*nftables.Chain, ...expr.Any), regular func(name string) *nftables.Chain, output *nftables.Chain) {
	if len(st.programs) == 0 {
		return
	}
	out, accepting := regular("program_out"), regular("program_accept")
	for _, uid := range st.programs {
		add(output, all(skuid(uid), jump(out))...)
	}
	for _, p := range loopback {
		add(out, all(linkExact(expr.MetaKeyOIFNAME, "lo"), daddrIn(p), accept())...)
	}
	add(out, all(ctState(expr.CtStateBitESTABLISHED), accept())...)
	addFlowCap(add, out, st.maxFlows)
	addRefusals(add, out, accepting, st.egressAllowed, egressBlocked)
	if st.uplink != "" {
		add(accepting, all(linkExact(expr.MetaKeyOIFNAME, st.uplink), accept())...)
	}
	add(accepting, drop(nil)...)
}

func addFlowCap(add func(*nftables.Chain, ...expr.Any), chain *nftables.Chain, maxFlows int) {
	if maxFlows > 0 {
		add(chain, drop(all(ctState(expr.CtStateBitNEW),
			[]expr.Any{&expr.Connlimit{Count: uint32(maxFlows), Flags: connlimitOver}}))...)
	}
}

// spaceMark is the packet mark bit the prerouting chain sets.
const spaceMark = 1 << 30

// exitFlow is the conntrack mark of what the container itself sent by the egress
// interface.
const exitFlow = 1 << 30

// setExitFlow is "ct mark set exitFlow".
func setExitFlow() []expr.Any {
	return []expr.Any{
		&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(exitFlow)},
		&expr.Ct{Register: 1, SourceRegister: true, Key: expr.CtKeyMARK},
	}
}

// isExitFlow is "ct mark exitFlow".
func isExitFlow() []expr.Any {
	return []expr.Any{
		&expr.Ct{Register: 1, Key: expr.CtKeyMARK},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(exitFlow)},
	}
}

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

// ifType is "meta iiftype|oiftype none": the worker's TUN and WireGuard devices. A
// packet without that interface doesn't match (none has an input interface at
// postrouting).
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

// pktTypeHost is "meta pkttype host": it leaves out broadcast and multicast (ARP,
// neighbour discovery).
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

func linkNot(key expr.MetaKey, link string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: append([]byte(link), 0)},
	}
}
