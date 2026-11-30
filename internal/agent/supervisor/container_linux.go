//go:build linux && !android

package supervisor

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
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
//	    meta iiftype none oifname <uplink> masquerade to :MasqueradePorts }
//	}
//
// The space's interfaces are the worker's TUN and WireGuard devices, the
// only ones of type "none" (ARPHRD_NONE) in a container: Docker's are
// Ethernet (veth) and loopback, so the table needs no interface name of
// the worker's. Every packet the space forwards out (not only a flow's
// first) goes through space_out, so a grant taken back stops its flows at
// once, with no conntrack flush. The worker holds NET_ADMIN in the same
// namespace, so unlike the root namespace's tables this one binds a worker
// that follows its map, not one taken over (RESIDUAL-RISKS.md RR68).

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
	// egress are the families the space may send to the internet (granted
	// and carried); granted those it was granted, carried or not.
	egress, granted [2]bool
	dials           []Dial
	maxFlows        int
	egressAllowed   []netip.Prefix
}

// containerState snapshots what the table needs; the caller holds s.mu.
func (s *Supervisor) containerState() containerState {
	st := containerState{uplink: s.uplink.Name, uid: s.opts.UIDBase, maxFlows: s.maxFlows, egressAllowed: s.opts.EgressAllowed}
	for _, w := range s.workers {
		grant, dials := w.egressRules()
		st.uid, st.egress, st.dials = w.uid, s.effective(grant), dials
		st.granted = [2]bool{grant.IPv4, grant.IPv6}
	}
	return st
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
	output := base("output", nftables.ChainTypeFilter, nftables.ChainHookOutput, nftables.ChainPriorityFilter, &policyAccept)
	workerOut, workerAccept := regular("worker_out"), regular("worker_accept")
	nat := base("postrouting", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, nftables.ChainPriorityNATSource, &policyAccept)
	add := func(chain *nftables.Chain, exprs ...expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}

	add(forward, all(ifType(expr.MetaKeyIIFTYPE), jump(spaceOut))...)
	add(forward, all(ifType(expr.MetaKeyOIFTYPE), ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), accept())...)
	addRefusals(add, spaceOut, spaceAccept, st)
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

	add(output, all(skuid(st.uid), jump(workerOut))...)
	add(workerOut, all(linkExact(expr.MetaKeyOIFNAME, "lo"), accept())...)
	add(workerOut, all(ifType(expr.MetaKeyOIFTYPE), accept())...)
	if st.uplink == "" {
		add(workerOut, drop(nil)...)
	} else {
		add(workerOut, drop(linkNot(expr.MetaKeyOIFNAME, st.uplink))...)
		add(workerOut, all(ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), accept())...)
		addRefusals(add, workerOut, workerAccept, st)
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
		add(nat, all(ifType(expr.MetaKeyIIFTYPE), linkExact(expr.MetaKeyOIFNAME, st.uplink), []expr.Any{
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

// addRefusals fills a refusal chain (space_out, worker_out): the flow cap,
// then the destinations no space reaches, less what EgressAllowed names,
// then on to the accepting chain.
func addRefusals(add func(*nftables.Chain, ...expr.Any), out, accepting *nftables.Chain, st containerState) {
	if st.maxFlows > 0 {
		add(out, drop(all(ctState(expr.CtStateBitNEW),
			[]expr.Any{&expr.Connlimit{Count: uint32(st.maxFlows), Flags: connlimitOver}}))...)
	}
	for _, p := range st.egressAllowed {
		add(out, all(daddrIn(p), jump(accepting))...)
	}
	for _, p := range egressBlocked {
		add(out, drop(daddrIn(p))...)
	}
	add(out, jump(accepting)...)
}

// ifType is "meta iiftype|oiftype none": the worker's TUN and WireGuard
// devices (ARPHRD_NONE). A packet without that interface (a locally made
// one at postrouting) doesn't match.
func ifType(key expr.MetaKey) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint16(unix.ARPHRD_NONE)},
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
