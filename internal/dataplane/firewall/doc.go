// Package firewall keeps traffic from leaving around the tunnel where
// routing can't: the IPv6 leak guard, an adapter for routetable's Guard
// port that the agent composes with the route table, and the kill switch
// ([KillSwitch]), which the agent applies on its own. Both are nftables on
// Linux, a pf anchor on macOS and the Windows Filtering Platform on Windows.
// On Linux [PassUsers] lets the programs of
// transports past both, by their users, while they run, and confines the user that listens
// for strangers ([Confined]) to its [Reach], away from the tunnel. Both are in one table,
// replaced as a whole, which every renewal puts back. And there [Sites] takes the packets for
// direct sites around the tunnel. Desktop-only: the package
// imports routetable, never the other way round.
//
// # The leak guard
//
// Routing keeps a device's traffic in the tunnel, but not a socket bound
// to an interface (SO_BINDTODEVICE, IPV6_UNICAST_IF, an IPV6_PKTINFO
// ifindex: `ping -I`, NetworkManager's connectivity checks,
// systemd-resolved's per-link DNS): the kernel routes it out of its
// interface whatever the table says. [IPv6Guard] is the firewall half of
// enforcement for IPv6, the [routetable.Guard] the agent hands the route
// table's [routetable.Enforcer]. It refuses IPv6 a process of the device
// sends out of any interface but the TUN and loopback, except what
// [routetable.Exempt] lets out, which the Enforcer picks for the routes
// in place and the last Want (what [routetable.GuardFor] of both
// exempts; the routetable doc's "One rule picks the guard"): the direct
// destinations and the links' endpoints (exactly what the route table
// throws, endpoints as whole addresses), link-local unicast and
// multicast ([routetable.LinkScoped]), the links' marked sockets
// ([routetable.Mark]) and the direct DNS upstreams. So whether IPv6 goes
// into the TUN (an exit node with NAT66), meets an unreachable route (an
// overlay without IPv6) or is refused by an exit node without IPv6, the
// device's own IPv6 leaves a physical interface only to direct
// destinations and entries, on the link, or from the links' own sockets.
//
// Only IPv6 is the guard's: IPv4's interface-bound sockets leave by the
// main table's default route unless the kill switch is in place, a
// separate owner with its own table or anchor (below). The guard is the
// connection's, in place while a device is connected, not the kill
// switch (docs/design/security.md "Kill switch"). Forwarded traffic isn't
// the guard's: nothing forwarded is bound to an interface, and while
// connected routing (rule 5301 on Linux) sends it into the tunnel. While
// the tunnel is down (disconnected, after a crash) routing lets what the
// device routes for others (containers behind NAT, VMs on a NAT network,
// a hotspot's clients) out direct, and only the kill switch holds it: its
// forward chain on Linux, its anchor on macOS (pf filters a forwarded
// packet on its way out too). What is bridged onto the uplink at layer 2
// (Docker's macvlan and ipvlan, libvirt's macvtap, and without
// br_netfilter a bridge enslaving the physical interface) is routed by
// no one here: on Linux it never meets the inet hooks and leaves around
// the kill switch (RESIDUAL-RISKS.md RR61).
//
// When the guard goes in, how it is kept for routes whose re-apply fails,
// and when it is removed (under the route table's owner lock, also by
// [routetable.Clear] after a crash) is the [routetable.Enforcer]'s. A
// device that routes the other nodes' overlay addresses alone (mode
// lan, [routetable.ModeLAN]) has no guard: its
// IPv6 is meant to go around the tunnel. The agent opens its route table
// without one and removes a crashed run's at the start.
//
// The guard has a status of its own, apart from the routes': its failure
// never fails the routes or a connect. An ordinary failure is retried
// every [routetable.RetryAfter] and the health says
// `ipv6_guard_not_enforced`. An OS that can't hold the guard at all
// (Apply's error wraps [routetable.ErrGuardUnsupported]) stops it for good
// for that Enforcer, and the health warns `ipv6_guard_unsupported`, so
// the CLI and the tray can say that IPv6 from interface-bound apps isn't
// confined. That is a decision: such a device still connects rather than
// failing closed.
//
// # Linux: an nftables table
//
// On Linux (desktop only: `linux && !android`) the guard is an nftables
// table of its own, `inet thinkpol-guard` ([GuardTable]), owned by its
// name the way the route table's routes are owned by their protocol, so a
// successor finds what a crashed run left. [NewIPv6Guard] guards the
// calling thread's network namespace, [NewIPv6GuardInNamespace] another
// one without entering it. The table is:
//
//	table inet thinkpol-guard {
//	  set exempt6 { type ipv6_addr; flags interval; elements = <Exempt.Ranges6> }
//	  chain output { type filter hook output priority 2147483647; policy accept;
//	    oifname "lo" accept
//	    oifname <TUN> accept
//	    meta nfproto != ipv6 accept
//	    meta mark <Mark> accept
//	    ip6 daddr @exempt6 accept
//	    icmpv6 type 133-137 ip6 hoplimit 255 accept          (neighbour discovery)
//	    icmpv6 type { 130-132, 143 } ip6 hoplimit 1 accept   (MLD)
//	    meta l4proto tcp counter reject with tcp reset
//	    counter reject with icmpx admin-prohibited
//	  }
//	}
//
// The output chain is hooked after every other output chain
// (NF_IP6_PRI_LAST): a chain that re-marks or reroutes a packet does so
// before the guard sees it, never after. A packet passes when it leaves
// through loopback or the TUN, carries the links' mark (the transports'
// sockets, set by the transport adapter, and the direct DNS upstream's
// sockets: Exempt.Upstreams are left to the mark here), goes to the
// interval set `exempt6` (the direct destinations, the endpoints and the
// link-scoped ranges: exactly the throws, plus the link), or stays on the
// link: neighbour discovery (ICMPv6 133 to 137) only with hop limit 255
// and MLD (130 to 132, 143) only with hop limit 1, whatever their
// destination (a neighbour solicitation to a global address), so a raw
// socket's ND or MLD can't leave the link. Everything else is refused,
// not dropped: TCP gets a reset and the rest an ICMPv6 "administratively
// prohibited", so an app learns at once and falls back to IPv4 or the
// tunnel.
//
// [IPv6Guard.Apply] replaces the whole table in one transaction (add,
// delete, add the table, then the set, its elements and the chain), so
// there is never a moment without a guard, whether or not the table, or
// a crashed run's, was there. A country-sized set (some ten thousand
// prefixes) is one transaction of tens of milliseconds: its elements go
// in messages of 1024 (one netlink attribute stays under its 64 KiB
// limit), over sockets whose buffers are forced to 8 MiB. Applying what
// is in place again compares the table with what it wants and rebuilds it
// if anything differs: its flags, none (a dormant table keeps its rules
// but its chains are unhooked: no guard at all); its chains, exactly one,
// `output` as hooked (another base chain in it could set the links' mark
// before the guard's sees the packet); every rule's expressions in order,
// counters aside; and every set element, in any order (an element added
// is a leak, one removed a refusal). The table stays when the
// process dies, so a crash leaves IPv6 confined as the route table's
// unreachable default does; [IPv6Guard.Close] removes it, and a fresh
// guard's Close removes a crashed run's.
//
// [IPv6Guard.Watch] subscribes to nftables' events and signals, coalesced,
// whenever something of the guard's table changes from outside: a
// deletion (a table, chain, rule or set: `nft flush ruleset`, a firewall
// service's reload), the table updated (made dormant), a chain added or
// updated (its policy), a rule added or replaced, a set element added or
// removed. When the socket overflows (events may have been lost) it
// signals at once and again a second later. The Enforcer then re-applies
// the guard, so it is right again within about a second. The guard's own
// Apply shows up too, and finds the table whole.
//
// What the comparison and the watch don't catch (RESIDUAL-RISKS.md RR11):
// other tables. The guard trusts the links' mark, and checks only its own
// table for who sets it, so a base chain in another table that sets the
// mark at output before the guard's chain lets IPv6 out of a physical
// interface, and isn't seen.
//
// The guard's first request is a dump of the inet tables. Its answer, and
// only its answer, can make the guard unsupported: an error meaning no
// nf_tables in the kernel (EPROTONOSUPPORT, EAFNOSUPPORT, EOPNOTSUPP,
// EINVAL) wraps [routetable.ErrGuardUnsupported]. Any other error, and
// any error of a later request (an EOPNOTSUPP ack to a batch included),
// is an ordinary failure, retried; until the dump succeeds once, each
// request asks again. On such a kernel Close has nothing to remove.
//
// # Linux: reading it back
//
// [InspectIPv6Guard] reads the table as the kernel holds it, for
// diagnostics, whether or not a guard runs: its flags (a dormant table
// guards nothing), its chains as hooked (unreadable on their
// own if they can't be listed), each rule's expressions rendered nft-like
// (raw payloads in nft's `@base,offset,length` bits; an expression the
// renderer doesn't know shows as its type, so the text is no nft input)
// with its counter's values, and the exempt set's intervals as the fewest
// prefixes. No table is no guard, and a table without the set exempts
// nothing: neither is unreadable; a kernel without nf_tables is.
//
// # macOS: a pf anchor
//
// On macOS the guard is a pf anchor, `com.apple/000.thinkpol`
// ([GuardAnchor]), under the hook Apple's main ruleset has for its own
// anchors (`anchor "com.apple/*"`, from /etc/pf.conf, which the system
// loads at boot without enabling pf); /etc/pf.conf is never edited. pf
// evaluates the anchors under com.apple in name order, so the `000.` puts
// ours before Apple's own (200.AirDrop, 250.ApplicationFirewall): no
// quick pass of theirs runs first. Every pfctl run is /sbin/pfctl by its
// absolute path, in the C locale, bounded at 15 s; with no pfctl at all
// the guard is unsupported.
//
// An anchor nothing evaluates guards nothing, so every apply and every
// check reads the main ruleset (`pfctl -s rules`) first. An apply that
// finds no `anchor "com.apple/*"` in it (`pfctl -F all`, a pf.conf loaded
// without the hook, an agent that starts at boot before the system loads
// /etc/pf.conf) puts that one line back, after the others, by an ioctl on
// /dev/pf (DIOCINSERTRULE): the kernel changes no other rule, table or
// state, while a `pfctl -f` of what `-s rules` lists would replace
// whatever came in between and what the listing doesn't show. It goes on
// to load the anchor and kill the states made meanwhile, then fails all
// the same, so the health says `ipv6_guard_not_enforced` until a retry
// (every 5 s) finds the hook still there; software that keeps flushing pf
// keeps it saying so, and gets one line back per apply. Where the kill
// switch put the line back first, the guard's next poll applies it all
// the same, to kill and to say so, and the other way round. Two applies
// at once could leave two such lines, which changes nothing. Where the hook is there but narrowed (`in`, `on en0`, `inet`)
// or listed in a form the guard can't read, or pf refuses the line,
// nothing is loaded or enabled and the apply fails, retried. The device
// stays connected throughout, its routes in place: only interface-bound
// IPv6 is unconfined, where waiting to connect would send everything
// direct. Apple documents none of this: the ioctl is read from XNU's
// source, the same from macOS 11 to 26, and is untested on a real Mac.
//
// With the hook there, four things still let IPv6 past the anchor, and
// while one lasts the guard isn't enforced (`ipv6_guard_not_enforced`,
// retried):
//
//   - a `pass ... quick` above the hook that an outgoing IPv6 packet could
//     match (not `in` only, not `inet` only): evaluation ends there;
//   - such a pass inside an anchor the main ruleset calls above the hook
//     (other VPN and firewall software adds its own, in /etc/pf.conf or at
//     run time), or any pass in a `quick` anchor (pf stops after one once
//     a rule in it matched). The guard follows each call an outgoing IPv6
//     packet could take (not `in` only, not `inet` only), as pfctl lists
//     it: `pfctl -a <name> -s rules`, a wildcard's children by `pfctl -a
//     <name> -s Anchors`, down through the anchors those call (a name
//     relative to the anchor holding the rule, `../` a level up, or
//     absolute after a `/`), up to 16 pfctl runs; a wildcard stops at the
//     guard's own anchor, which ends evaluation for every outgoing IPv6
//     packet that reaches it. An anchor a rule names that doesn't exist
//     holds nothing, as pf runs it; but one a listing named that reads as
//     missing is read by another name than pf's (pfctl printing a nested
//     name otherwise than assumed), and counts as a bypass.
//     An anchor it can't name (an anonymous `anchor { ... }`, which pfctl
//     is taken to list without a name: unverified), a name with a
//     `*` in it but a trailing `/*` wildcard (pfctl's -a would take a
//     trailing `*` off and read another anchor), one with a `"` in it
//     (pfctl prints it as it is, so the name's end can't be found),
//     ending in white space (which `-s Anchors` can't tell from its
//     layout) or holding a newline (a listing names its sibling twice:
//     pf's names are unique), an anchor call with a label (taken as a
//     name it can't read: whether Apple's pfctl prints one is unverified),
//     a listing pf refuses or the guard can't read, and more to read than
//     16 pfctl runs leave it not enforced: what it can't read it can't
//     clear. An anchor after the hook is never reached, and isn't read;
//   - an interface pf skips (`set skip on`) but lo0 and the utun, which
//     the anchor passes anyway: pf evaluates no rule for its packets, and
//     `-s rules` doesn't show it; `pfctl -s Interfaces -v` lists it as
//     "<name> (skip)", even with pf disabled (seen on macOS 26). What it
//     prints there after `set skip on lo0`, unedited, is
//     testdata/pfctl/recorded-interfaces-v-lo0-skip.txt: the guard reads
//     it as lo0 alone and allows it. The guard counts every name listed
//     so, on purpose, as the kill switch does (below): a name no
//     interface has included, for which pfctl's answer is unknown. A skip on
//     a group's name (`set skip on lo`) marks no interface on macOS 26,
//     so neither sees it; whether pf still skips the group's members is
//     unknown (RESIDUAL-RISKS.md RR12). A listing without lo0,
//     which every Mac lists, proves nothing and counts as unread;
//   - an anchor under com.apple whose name sorts before the guard's
//     (`pfctl -a com.apple -s Anchors`): pf keeps anchors sorted by path,
//     so it runs first, and a quick pass in it ends evaluation there. Its
//     existence alone is the bypass. Its rules are
//     walked like any earlier anchor's, within the same 16 runs: what they
//     hold is reported too and is part of the kill's identity (below), and
//     one the guard can't read leaves pf unreadable. A stock Mac is
//     expected to have only Apple's two.
//
// These are checked last in every apply, after the load and the enable,
// so what pf does filter stays guarded meanwhile, and in every poll. The
// guard reports them; it doesn't undo other software's pf settings.
//
// The anchor's rules are IPv6 only (IPv4's decisions stay whoever
// else's), outgoing only and stateless: pf keeps at most 10000 states by
// default, and a pass with state on the utun would put every tunnelled
// connection there. In order:
//
//	pass out quick on lo0 inet6 all no state
//	pass out quick on <utun> inet6 all no state
//	pass out quick inet6 from any to <thinkpol_exempt6> no state
//	pass out quick inet6 proto { tcp, udp } from any to <upstream> port <its port> no state   (each upstream)
//	pass out quick inet6 proto ipv6-icmp from any to <upstream> icmp6-type { 135, 136 } no state   (each upstream address)
//	pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state
//	block return out quick inet6 all
//
// What each rule is for:
//
//   - The table `thinkpol_exempt6` holds Exempt.Direct's IPv6 (the direct
//     destinations and the entry nodes, as whole addresses like Linux's
//     throws) and link-local unicast and multicast, merged into the
//     fewest prefixes. The link-scoped ranges are all neighbour discovery
//     needs: a neighbour solicitation to a global address leaves only if
//     that address is exempt.
//   - DNS, TCP and UDP, passes to each IPv6 direct DNS upstream on its own
//     port, one rule pair per upstream (Exempt.Upstreams, which carry
//     their ports). macOS has no socket mark, so the upstreams' sockets
//     are bound to the physical interface instead (ifbind), and only DNS
//     to them is exempt, not every socket's traffic to that address. The
//     resolver asks plain DNS, no DoT. A link-local upstream is in the
//     exempt table already, and pf couldn't name it without its
//     interface.
//   - Neighbour solicitations and advertisements (135, 136) pass to each
//     upstream's address: only an on-link upstream needs them, for its
//     unicast neighbour probes; for one off the link they are two ICMPv6
//     types a router could forward, nothing more.
//   - MLD (ICMPv6 130 to 132, 143) passes to multicast (ff00::/8), any
//     scope.
//   - `block return` refuses the rest: TCP gets a reset, the rest an
//     ICMPv6 unreachable, so apps fail at once.
//
// pf can't match a hop limit. Linux passes neighbour discovery only with
// 255 and MLD only with 1, so there a raw socket's ND or MLD can't leave
// the link; here MLD-typed ICMPv6 can go to any multicast group, with
// whatever hop limit its sender (root) gives it, and the multicast
// destination is all that keeps it on the link.
//
// # macOS: loading and checking
//
// The table goes in with the rules in one `pfctl -a com.apple/000.thinkpol
// -f - -o none`: one pf transaction, so the rules and the table they look
// up change together, and a failed load leaves what was there, a guard at
// least as strict as either. The rule optimizer is off: pf.conf(5)'s
// default, `basic`, re-orders rules (and may merge them into a table),
// and the guard checks the listing it reads back in the order and shape
// it wrote, so a re-ordered listing would fail every load. A table
// defined with a list gets exactly that list on every load. It isn't
// `const`: that would stop `pfctl -T add`, but OpenBSD's pf refuses to
// change a const table in place, and a reload that can't narrow the table
// would leave a wide preset's exemptions behind; the guard's poll undoes a
// `-T add` instead.
//
// After a load the guard reads the anchor back: its rules, which pfctl
// lists its own way (protocol and ICMPv6 type names, implied options, a
// list expanded into one rule per item), each checked for the words it
// must hold and every pass for `no state`; and every entry of the table,
// which must be exactly what it loaded. It keeps that listing, and every
// later check compares the anchor with it exactly, line for line and
// entry for entry.
//
// A load pfctl takes but whose read-back the guard refuses (a listing out
// of order or shape, a table unlike the one loaded) stays in place, not
// flushed, and the apply fails and is retried. pf enforces it whenever pf
// is on, on the guard's reference after an earlier good load or on
// another enabler's (the Application Firewall's); the guard never takes a
// reference for it. Flushing would leave an empty anchor, which passes
// all IPv6. The guard's rules are all `quick` and end in the block, so a
// re-ordered listing is never wider than the rules written. A listing
// with other rules than those written (a pass that lost a word, a pass
// with state) or a table wider than the one loaded takes more than the
// written load: someone changing the anchor between the load and the
// read-back, or a pfctl that optimized it anyway (`basic` may merge rules
// into a table); either is enforced as it is until a retry reads the
// anchor back whole. Reloading the last verified guard instead was
// rejected: it guards the previous Exempt, so after a preset moves an
// address from direct to tunnelled it would exempt that address around
// the tunnel; and its own read-back can be refused the same way.
//
// pf passes a packet that matches a state without evaluating any rule
// (its state policy is floating). So the guard lists the states (`pfctl
// -s states`) and kills the IPv6 ones whose other end isn't in the exempt
// table, each by its two ends, `pfctl -k <host's end> -k <other end>` and
// the reverse; states to exempt destinations and IPv4 ones are left
// alone. An upstream's address isn't exempt for this: `-k` names hosts,
// not ports, so its states go too, and DNS goes on through its stateless
// rule. Killing a tunnelled connection's state is harmless the same way:
// the anchor passes it statelessly.
//
// It kills them after a load, after enabling pf (states from before),
// after pf found off by an apply or a poll (pf passes anything while off,
// and someone else may turn it back on before the guard does; the poll
// reads pf's status first, a failing guard's too, whose 5 s retries read
// it anyway), and
// after an apply that failed (a quick pass above the hook keeps state by
// default, and its states outlive it), with one exception: while the
// same bypasses last, the retries don't kill again. What a bypass lets
// through needs no state, and the anchor lets nothing outgoing make one,
// so a kill would only take what the bypass makes anew. "The same" is
// what the check found and the text of every rule it read up to the hook,
// each with the anchor calls that led to it and whether a quick anchor
// holds it, not its error's words: any change to them kills, taking what
// the one gone let be made: a second quick pass above the hook, an
// earlier anchor's rules changing under the same name, a call narrowed to
// an interface or made quick, a block put above a pass. So does a check,
// an apply's or a poll's, that saw otherwise in between without killing,
// one that couldn't read pf (it can't tell they are the same), and a main
// ruleset without the hook, seen by either (pf ran no anchor meanwhile).
// None found is known, not unknown: a retry after a failure that let
// nothing past the anchor (pf's status unreadable a while) doesn't kill
// again. The identity is the rules' text, not what they refer to: a
// bypass narrowed through a table's contents (`to <t>`, the table
// flushed) or an interface's addresses changing under the same rules
// doesn't kill, and its states live on, though the guard keeps saying it
// isn't enforced. Nor does a bypass that comes and goes between two
// polls, seen by no check (RESIDUAL-RISKS.md RR11).
//
// # macOS: enabling pf by reference
//
// pf is enabled by reference: `pfctl -E` takes one and prints its token,
// which goes at once to a record, /private/var/db/thinkpol/pf-guard.token
// in [netcfg.StateDir], with the boot session and the pid of that pfctl.
// So the guard neither turns off a pf someone else enabled (the
// Application Firewall holds a reference of its own when it is on) nor
// leaves pf on when it goes. pf is enabled after the anchor is loaded, so
// it comes on with the guard in place.
//
// A token `pfctl -E` doesn't print readably is looked up in `pfctl -s
// References` by that pid; until it is found it is recorded by pid alone,
// and the apply and the close both fail, so a reference is never held
// unrecorded or forgotten. The apply fails last: while pf is on (by that
// reference or another), it finishes enforcing (the bypass check, the
// state kill), then reports the unread token, so the apply that turns pf
// back on after a `pfctl -d` kills what pf passed while off even when the
// new token can't be read, and a retry while the token stays unread kills
// only as any other would (above). With pf off, the apply stops at the
// token, before the check and the kill: they would vouch for states pf
// goes on passing, and no second reference is taken while the guard
// can't name the one it holds; pf stays off until `pfctl -s References`
// names that token or no longer lists its pid, or something else turns
// pf on (RESIDUAL-RISKS.md RR11). A reference is released (`pfctl -X`) only while
// `pfctl -s References` lists that token as taken by that pid: a token is
// a kernel address's hash and a pid is reused in time, so a released
// value can come back as someone else's; both matching is as close as pf
// lets anyone tell. If the guard finds pf off (someone ran `pfctl -d`), it
// takes a new reference first, records it, then releases the old one if
// pf still lists it; if that release fails, the Apply finishes enforcing
// (the bypass check, the state kill), then says so, and the old reference
// stays owed: the next Apply or Close retries it. If the record write
// fails, the Apply fails and the guard keeps the old reference owed: the
// Apply whose write succeeds releases it as above, and a Close before
// that releases it, then the new one (failing, and kept for the next
// Close in this run, while it can't). The record is replaced whole or
// not at all, so a failed write leaves it naming the old reference, and
// the guard never takes it over again as its own. Only this run knows
// the new reference: after a crash the next start's routetable.Clear
// releases the old one through the record, and the new one stays with pf
// unrecorded (as do older owed ones, after more than one failed write).
// While pf is on, the reference the guard knows is kept without reading
// whether pf still lists it, by the apply and the poll alike: a `pfctl
// -d` and someone's `pfctl -e` between two polls leave pf on by theirs
// alone, the states made meanwhile unkilled.
//
// `pfctl -s References` is read by the columns its header names: a line's
// first field is the pid, and the token is the field where the header's
// TOKEN starts, whatever the process name (spaces included) and the
// timestamp look like. While pf holds no reference, pfctl prints only "No
// pf starter references held", without the header, and nothing but its
// ALTQ chatter on stderr: a listing of none. A listing without the header
// otherwise, a header with no reference under it, a line out of those
// columns, one cut short, or that answer with anything else on stderr is
// one the guard can't read, and a reference not found in it proves
// nothing: looking a token up by pid and releasing both fail, so the
// record stays and the next Close (or routetable.Clear's) tries again. pf
// stays enabled on that reference meanwhile, rather than the guard
// forgetting a reference pf still holds.
//
// # macOS: polling
//
// pf has no event stream, so [IPv6Guard.Watch] polls every 10 s: pf
// enabled, then the hook, what bypasses it (the skipped interfaces, the
// anchors under com.apple) and the anchor's rules and table (six pfctl
// runs, each bounded at 15 s), and whether its last apply failed, so a
// retry is due. pf found off ends the poll; so does a failed apply, after
// pf's status alone (one run), which is read first so that pf seen off
// marks the states for killing whatever else is wrong.
// A main ruleset that calls anchors above the hook, or an anchor under
// com.apple before the guard's, costs one more run per anchor read (and
// per wildcard's listing), up to 16 more; a stock Mac's costs none. The
// poll holds the guard's lock throughout, so at worst (22 runs, each
// hung until its 15 s bound) an Apply waits about 5.5 minutes behind it.
// The Enforcer then puts back what changed: `pfctl -d`, a flush, an entry
// added, a main ruleset flushed or replaced are undone within about 10 s,
// not a second as on Linux; a bypass is reported within as long.
//
// # macOS: crashes and reboots
//
// The anchor and the reference stay when the agent dies, so a crash
// leaves IPv6 confined, as the route table's reject routes do (fail
// closed). The next start's [routetable.Clear], under the route table's
// owner lock, closes a fresh guard, which flushes the anchor's rules and
// table (`-F rules`, `-F Tables`: `-F all` would also flush pf's global
// state table and statistics; after each flush, whatever pfctl answered,
// the anchor is listed: it counts as empty once it lists no rule and pf
// answers that the guard's table doesn't exist) and releases the recorded
// reference. A guard that applies instead takes that reference over. The
// anchor goes before the reference, so pf is never left off with the
// anchor still meant to be in place. A reboot takes both, and the record,
// stamped with an earlier boot, is dropped without releasing anything.
// [IPv6Guard.Apply] and [IPv6Guard.Close] change pf, and only the
// Enforcer calls them, holding its owner lock; Watch only reads.
//
// # macOS: reading it back
//
// [InspectIPv6Guard] reads the guard as pf holds it, for diagnostics,
// running listings only (`-s ...`, a table's `-T show`; never a load, -E,
// -X, -F, -k, -d or -z) and opening the record's directory without making
// it: the anchor's rules with their counters (`-s rules -v`: each rule's
// line, its "[ Evaluations: ... Packets: ... Bytes: ... States: ... ]"
// line, and the optional "[ Inserted: ... ]" line, with or without "State
// Creations"), the exempt table, `-s info`'s Status line, and what the
// guard's check reads (readBypass, shared with checkBypass): its verdict on
// the main ruleset with the lines up to the hook as evidence, every name pf
// skips, the anchors before the guard's. Not what the anchors above the
// hook hold (the main ruleset's lines name them): GuardCheck is the main
// ruleset's verdict alone, and can say `hooked` while the guard reports a
// pass in such an anchor. Then the record's
// reference, by its pid, with whether `-s References` lists it as taken by
// that pid; the token stays in the record. A listing with a line it can't
// read (no rule, counters out of place, unreadable or past uint64, a rule
// without counters, a line too long to read; in References, as the guard
// reads it, above) is unreadable as a whole, naming the line: half a
// listing could hide the rule that matters. A record of another boot is
// stale; one that isn't a regular file or can't be parsed is unreadable,
// said in fixed words (trusteddir's errors never quote a record either). A
// missing anchor is an empty one, and with no pfctl at all everything is
// unreadable.
//
// Apply, Close and InspectIPv6Guard alike, pfctl's answers of absence are
// each one exact line, alone on stderr but for its ALTQ chatter (its two
// exact lines, "No ALTQ support in kernel" and "ALTQ related functions
// disabled"; a rule's label saying ALTQ is a rule): a missing anchor's
// rules, `pfctl: DIOCGETRULES: Invalid argument` ([AnchorMissing]); a
// missing anchor's children (`-s Anchors`), `Anchor '<name>' not found.`
// with nothing listed, whatever the exit status (pfctl's source, which
// exits 0; both unrecorded); a missing table, `pfctl: Table does not
// exist.` (macOS answers it for a missing anchor's table too) or `pfctl:
// Anchor or Ruleset does not exist.`. Any other failure, an "Invalid
// argument" of another ioctl included, is an error, never an empty anchor
// or table. The parsers are tested on listings a real Mac printed
// (testdata/pfctl/recorded-*, sanitized), and on built ones for the rest.
//
// # What the macOS guard doesn't do
//
//   - Match MLD's hop limit (above).
//   - See a `nat pass` (or `binat pass`) that matches outgoing IPv6: pf
//     passes what it translates without the filter rules, and `-s rules`
//     doesn't list translation rules.
//   - Show in diagnostics what the anchors above the hook hold.
//   - Undo what lets IPv6 past it (above): it reports it.
//   - Confine IPv4: that is the kill switch's.
//
// On a real Mac the guard loads and passes its own check; that it blocks
// its leak paths there is untested.
//
// Its readings of pf ([ParsePfEnabled], [SkippedNames], [AnchorMissing])
// and of its own record ([GuardReferenceHeld]: a record of another boot,
// a symlink or a non-regular file holds nothing) are exported for the
// device-test harness (lab/devicetest), which compares pf with its
// baseline through them, so a restore takes as absence only the answers
// the guard does (above), and only from a pfctl that exited (not one cut
// off at its timeout).
//
// # Windows
//
// The guard is one sublayer of the Windows Filtering Platform (WFP), at the
// heaviest weight, where Windows asks about each flow as it starts or
// arrives (ALE_AUTH_CONNECT and ALE_AUTH_RECV_ACCEPT). guardFilters decides
// its filters, the first that matches winning, on every desktop OS for the
// tests; wfp_windows.go puts them in through tailscale/wf. The kill switch
// (below) is a second sublayer made by the same code, and a flow must pass
// both. A list of addresses longer than 10,000, as many as a filter is known to
// take, is split across filters.
//
//	permit  loopback
//	permit  thinkpol.exe, by its file
//	permit  the TUN, by its LUID
//	block   Windows' DNS client to anything but multicast, on any port
//	block   remote ports 53 and 853
//	block   the overlay's networks (connecting)
//	permit  neighbour and router discovery (ICMPv6 133-137)
//	permit  [routetable.Exempt]'s IPv6: direct, endpoints, link-scoped
//	block   IPv6
//
// It does more than the other OSes' guards, as Windows' routing does less:
//
//   - DNS. Windows sends lookups to the resolver of whichever adapter it
//     likes, and its DNS client may use HTTPS to a resolver on any port, so
//     the client is held by its identity (the service Dnscache) and every
//     other program by the ports. No program asks a resolver on the local network or a
//     direct one (RR85), but for thinkpol's own.
//   - The overlay's networks, which no reject route keeps off the uplink.
//
// The permits are soft: Windows' own firewall and any other program's may
// still refuse what they let through. Another program's permit may decide
// before the blocks do (RR78); [InspectIPv6Guard] lists those.
//
// Every Apply replaces the whole set in one transaction, so a flow meets the
// old set or the new one, and a flow both let through goes on. Windows asks
// again about the open flows a change concerns: one no longer let through
// stops. A send refused by a filter may still report success, so nothing may
// judge the guard by one.
//
// The filters are neither tied to the process nor kept over a restart of
// Windows. So a crash leaves them, as on the other OSes: IPv6, DNS and the
// overlay stay refused past the tunnel until the next start, a rollback or a
// restart, and other IPv4 goes direct (RR18). A session that dies with the
// process would open all of that at a crash. If Windows' firewall engine
// restarts they are gone until the next Apply (a minute at most); nothing
// watches for it, as only an administrator can stop it, and that stops
// thinkpol's service first.
//
// Not guarded: what the machine forwards for others, and IPv4 past the
// tunnel, both the kill switch's (RR21).
//
// # Letting the space in
//
// Windows' own firewall drops every connection that no rule of its own lets in, on a
// Private network too. So while the node is connected [LetIn] keeps one there, through the
// firewall's COM interfaces (netfw.h), as [MayEnter] says: for the TUN's adapter alone and
// the space's addresses alone, whatever the network's profile. Any rule that blocks still
// wins, as a hard permit in WFP would not have it.
//
// Such a rule lasts, a restart of Windows included. After a crash it stays until the next
// start, a rollback or an uninstall, and lets nobody in meanwhile: the adapter goes with
// the process. A change removes the rule and adds the new one, so open connections may
// stall for that moment. While Windows' firewall service is stopped the rule can't be
// changed: the node tries again until it can, and what a disconnect then leaves goes at
// the next start. On the other OSes the machine's own firewall is its owner's.
//
// # The kill switch
//
// [KillSwitch] lets nothing out of any interface but loopback except
// what [KillSwitchRules] allows, both families, a socket bound to an
// interface or not: the entry nodes and, where it is allowed, the local network, in Allow;
// while connected the TUN, the direct destinations (Direct) and, on
// macOS, DNS to the direct upstreams; on Linux the links' marked
// sockets; and always DHCP (v4 and v6) and the link's neighbour
// discovery and MLD. DNS (UDP and TCP ports 53 and 853: plain, over TLS,
// over QUIC) to NoDNS is refused before Allow is looked at (after the
// links' marked sockets on Linux): the agent puts the local network there while
// down with the local network allowed, on macOS but the entry nodes whose transport is on
// port 53 or 853 (RESIDUAL-RISKS.md RR62).
// Everything else is refused (a reset, an ICMP error).
// What is allowed, and when it is in place, is the agent's choice (the
// agent/adapters/host package doc, "The kill switch"; on a device that routes the
// overlay alone, never: it would refuse everything outside the overlay);
// the firewall applies it, checks it is whole, and removes it. It is an
// owner of its own, apart from the guard: the guard is the connection's
// and goes on a disconnect, the kill switch may stay. Its table or
// anchor outlives the process on purpose: a crash or a stop leaves it in
// place, and a fresh kill switch's Close removes whatever a run left.
//
// On Linux it is the table `inet thinkpol-killswitch` ([KillSwitchTable]),
// built, replaced and compared the way the guard's is (one transaction;
// a re-apply compares flags, both chains, every rule and every set
// element, and rebuilds what differs):
//
//	table inet thinkpol-killswitch {
//	  set allow4, allow6 { flags interval; elements = <Allow> }
//	  set direct4, direct6 { flags interval,timeout; timeout 30s; elements = <Direct> }
//	  set nodns4, nodns6 { flags interval; elements = <NoDNS> }
//	  chain output { type filter hook output priority 2147483647; policy accept;
//	    oifname "lo" accept; oifname <TUN> accept (connected); meta mark <Mark> accept
//	    ip daddr @nodns4, ip6 daddr @nodns6: udp dport { 53, 853 } reject; tcp dport { 53, 853 } reject with tcp reset
//	    ip daddr @allow4 accept; ip6 daddr @allow6 accept
//	    ip daddr @direct4 accept; ip6 daddr @direct6 accept
//	    udp 68 -> 67 accept (IPv4); udp 546 -> 547 to ff02::1:2 or fe80::/10 accept (IPv6)
//	    neighbour discovery (hop limit 255) and MLD (hop limit 1) accept, as the guard's
//	    meta l4proto tcp reject with tcp reset; reject with icmpx admin-prohibited
//	  }
//	  chain forward { type filter hook forward priority 2147483647; policy accept;
//	    oifname <TUN> accept; iifname <TUN> accept (connected)
//	    iifname <bridge> oifname <bridge> accept (each bridge on its own)
//	    the same DNS refusals as output
//	    ip daddr @allow4, @direct4 accept; ip6 daddr @allow6, @direct6 accept
//	    ct direction reply: ip saddr @allow4, @direct4 accept; ip6 saddr @allow6, @direct6 accept
//	    meta l4proto tcp reject with tcp reset; reject with icmpx admin-prohibited
//	  }
//	}
//
// Both chains are hooked last, as the guard's; a packet must pass every
// table's chain at its hook. The forward chain confines what the device
// routes for others (container bridges, VM NAT, a hotspot), which never
// meets output: into and out of the TUN, to the allowed and direct
// destinations, and their replies (by source, in conntrack's reply
// direction only, so a client can't spoof its way out). With
// br_netfilter (bridge-nf-call-iptables, set by Docker up to 27 and by
// Kubernetes) a frame bridged between two ports of one bridge meets the
// forward hook as well, the bridge its in and out interface. It passes
// within a bridge on its own: every port a veth or a tap (containers,
// VMs) and no default or gatewayed route (by RTA_GATEWAY or RTA_VIA) out
// of it, of either family, in any table, whether the route names the
// bridge, one of its ports or a device on top of either (br0.100, a VLAN
// on a port), so it never leads off the machine; a packet routed back
// out of such a bridge passes too. A bridge with another port (the
// uplink enslaved, Wi-Fi, a VLAN, a bond, a VXLAN) or a route beyond its
// link (the host's default route on br0, on a veth uplink enslaved in it
// as inside a container, or on a VLAN on top of it) passes nothing
// within it: a VM's frame bridged from its tap to eth0 would otherwise
// leave for the internet. A unicast route that names no interface (one
// by a nexthop object, dumped as RTA_NH_ID alone with
// nexthop_compat_mode=0, which netlink doesn't read) can't be placed:
// then no bridge passes. There is a rule per such bridge (nftables' inet
// family has no bridge-port key, and an xt physdev match would leave the
// table unlistable by nft). An Apply lists the bridges and puts the rules
// in; from before that until Close the kill switch also listens to the
// kernel's link and route messages, and at each one that may lead a
// bridge out (a link new or changed, a route added, messages
// lost) lists them again and deletes the rules of those no longer on
// their own: within milliseconds, tunnel up or down, whatever the node
// loop is doing. It only deletes, so containers starting write nothing; a
// bridge that is new, or on its own again, passes from the next Apply.
// What it can't see: a bridge whose veth uplink has no default route yet
// (DHCP pending) passes until the route appears. When the messages end or
// the links or routes can't be listed, no bridge passes; an Apply that
// can't listen or list puts the rest in and fails, wrapping
// [ErrKillSwitchInPlace], so the agent reports it and tries again. A forward
// chain, not postrouting: reject is refused at postrouting, and output
// already holds what the device sends itself. What it refuses, a
// published container port reached from the local network while that isn't allowed
// included, is the kill switch working: everything not allowed is
// refused, whoever routes it. Direct's elements expire [DirectTimeout]
// after they were put in, and every Apply, a re-apply of what is in place
// included, puts them in again (flush and add, one transaction): the
// agent re-applies at every 10 s tick, at most about 15 s apart, so only
// a dead agent (or a node loop stalled for about 15 s) lets them go,
// leaving the entry nodes and the local network. [KillSwitch.SetDirectTimeout] replaces
// DirectTimeout: the agent sets three re-apply periods, DirectTimeout
// itself unless a lab node shortened the period, and tests run the expiry
// in seconds with it. A kernel without nf_tables makes it unsupported
// ([ErrKillSwitchUnsupported]), by the guard's probe.
//
// On macOS it is the anchor `com.apple/001.thinkpol-killswitch`
// ([KillSwitchAnchor]) under Apple's hook, sorting after the guard's (an
// anchor before the guard's is a bypass to it), with a table of both
// families (Allow and Direct together: pf can't expire an entry, so a
// dead agent's direct destinations stay until the next start narrows
// them) and one of NoDNS, loaded with its rules in one
// `pfctl -f - -o none`:
//
//	pass out quick on lo0 all no state
//	pass out quick on <utun> all no state                                             (connected; the direct sites' too)
//	block return out quick proto { tcp, udp } from any to <thinkpol_killswitch_nodns> port 53
//	block return out quick proto { tcp, udp } from any to <thinkpol_killswitch_nodns> port 853
//	pass out quick from any to <thinkpol_killswitch> no state
//	pass out quick proto { tcp, udp } from any to <upstream> port <its port> no state (each upstream, connected)
//	pass out quick inet proto udp from any port <from> to <address> port <its port> user root no state (each of Learned; or tcp, or from any port)
//	pass out quick inet proto { tcp, udp } from any to <thinkpol_sites> user root no state (with SitesTUN)
//	pass out quick inet proto udp from any port 68 to any port 67 no state
//	pass out quick inet6 proto udp from any port 546 to { ff02::1:2, fe80::/10 } port 547 no state
//	pass out quick inet6 proto ipv6-icmp all icmp6-type { 133, 134, 135, 136, 137 } no state
//	pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state
//	block return out quick all
//
// [PassSites] changes what the table thinkpol_sites holds without loading the
// rest again: a connection to a direct site waits for it. pf has the table for
// as long as the anchor, so what was in it when the agent died passes for root
// until the next start.
//
// pf can't match a hop limit: neighbour discovery passes by its ICMPv6
// type to any destination, MLD only to multicast. Every Apply puts Apple's
// hook back into a main ruleset without it, as the guard does (above):
// until then pf evaluated nothing of the anchor. Such an Apply kills the
// states made meanwhile, enforces, and still fails, with
// [ErrKillSwitchOverridden], so the status says so until the next one finds
// the hook. It then reads the anchor back (the rules checked for
// their words, as the guard's, the tables entry for entry) and reloads
// what differs (a load pf took is enabled even when its read-back fails:
// with pf off, its rules would be evaluated not at all; Apply then fails
// wrapping [ErrKillSwitchInPlace], and, loading again at each Apply,
// kills states again only for a text it hasn't killed for), holds pf
// on by a reference of its own (`pfctl -E`, recorded in
// pf-killswitch.token next to the guard's record, released by Close
// under the guard's rules: the reference machinery is shared), and after
// a load or pf found off kills the states, of either family, whose other
// end isn't in its table. An interface pf skips (`set skip on`) is
// filtered by no rule: lo0 and, connected, the TUN cost nothing (the
// anchor passes them), any other carries everything past the kill
// switch. So last, every Apply that loads (or finds its anchor intact),
// enables pf and kills the refused states cleanly reads `pfctl -s
// Interfaces -v` as the guard does and fails with
// [ErrKillSwitchOverridden] (which wraps [ErrKillSwitchInPlace]) while pf
// skips any name but lo0 and, connected, the TUN, naming them: the
// agent's status then says the kill switch isn't enforced
// (`kill_switch_not_enforced`) and its log names the interfaces, until
// an Apply finds the skip gone (the agent applies again no sooner than
// 5 s after, at worst about 15 s). It never edits pf.conf or removes a skip:
// that is someone else's. A Mac's listing names lo0, skipped or not,
// even with pf disabled (seen on macOS 26),
// so a listing without lo0 fails Apply, in place, as one
// pfctl refuses does (both [ErrKillSwitchOverridden] too, unless pf's
// reference is still to be released or read: then [ErrKillSwitchInPlace]
// alone, retried at once). A `pass ... quick` in the main ruleset above
// the hook, but one for `in`, lo0 or the TUN alone, is told the same way
// (the hook goes in after such a rule when another program's ruleset came
// without it), and its states are killed once it is gone. A name listed skipped
// counts whether an interface has it or not: what pfctl lists for a
// name no interface has is unknown, and counting it over-reports, the safe side. A
// skip on a group's name (`set skip on lo`) lists nothing on macOS 26,
// so it isn't seen; whether pf still skips the group's members is
// unknown. It doesn't look into the anchors above the hook or
// before its own, nor for the other ways past its anchor (RESIDUAL-RISKS.md RR57):
// while the guard is in place, its quick passes decide IPv6 first, and
// what they pass is what the connected shape passes, but link-local
// unicast and multicast, which the guard passes whole. With no pfctl at
// all it is unsupported.
//
// On Windows it is a sublayer of its own, made, replaced and removed as the
// guard's is ("Windows" above); [KillSwitch.Close] leaves the guard's whole,
// and the other way round. killSwitchFilters decides its filters:
//
//	permit  loopback; thinkpol.exe; the TUN (connected)
//	block   Windows' DNS client to anything but multicast; remote ports 53 and 853
//	permit  the system, to Learned alone (connecting, IPv4)
//	permit  Allow and Direct
//	permit  DHCP: UDP 68 with 67, and 546 with 547 at ff02::1:2 or fe80::/10
//	permit  neighbour and router discovery (ICMPv6 133-137)
//	permit  MLD (ICMPv6 130-132, 143) with ff00::/8 or fe80::/10
//	permit  forwarded: into and out of the TUN (connected); to and from Allow
//	        and Direct but for local addresses ([lists.Local])
//	block   everything else, forwarded too
//
// DNS past the TUN is refused in every shape, to an entry node too, so NoDNS and
// Upstreams have no filter: thinkpol's own passes as the program's. Each
// filter is there for both directions, so a neighbour's connection to this
// machine is held as the machine's own are; and as each Apply changes every
// place Windows asks at, the flows open before it, whoever began them, are
// asked about again at their next packet.
//
// A program may take packets out of the system and send them again (those built on the
// WinDivert driver do). Windows asks about such a packet anew, as the system's
// (process 4), whoever's it was. By then it has passed once as its own program's, so
// what is refused never gets there. thinkpol's come back to an entry node by Allow, and
// to a p2p link's far end, a STUN server or a Nostr relay by Learned: the address, the
// port and, of a p2p link, its socket's port on this machine. A filter holds all of one
// local port's, so any of its addresses passes with any of their ports. The system's
// other traffic stays refused, and thinkpol's own to direct sites and resolvers with it
// (RESIDUAL-RISKS.md RR116).
//
// After a crash the set stays as it was, as on macOS: the TUN's filters name
// an adapter that is gone, by its LUID and its index, and the direct destinations stay reachable until
// the next start narrows them (RESIDUAL-RISKS.md RR18). A restart of Windows
// clears it (RR77).
//
// What Windows forwards for others (a hotspot, ICS, WinNAT) is asked about
// packet by packet, without ports or a direction: hence no local address,
// which may be a resolver, and what Allow and Direct send passes whether or
// not it was asked for. It is dropped, not refused, and unproven (RR88).
//
// # The kill switch: reading it back
//
// [InspectKillSwitch] reads the kill switch as the host holds it, for
// diagnostics, whether or not one runs (a crashed or stopped run's
// shows), in the guard's readers' terms ([KillSwitchReport]). On Linux:
// the table's flags, both chains as hooked, every rule rendered as the
// guard's are (a conntrack key too: `ct direction reply`) with its
// counter's values, and each set by name with its size, the intervals it
// holds (a direct set's expired ones gone). On macOS, listings only (`-s
// rules -v`, `-T show`, `-s info`, `-s References`) and the record read
// without making its directory: the anchor's rules with their counters,
// each table's size (`-T show`'s lines; a table pf doesn't hold is left
// out), pf's enabled state, and the kill switch's own `pfctl -E`
// reference with whether pf lists it as held, the guard's apart. Only
// the sizes of the sets and tables: their entries are public addresses,
// and the direct ones may run to thousands. On Windows: the sublayer's
// filters, first the one that decides first, with how many addresses each
// holds and its adapter; the other programs' filters that may decide before
// them are in the guard's report. No table, an anchor listing no rules, or
// no filter is no kill switch, not an unreadable one; a part that can't be
// read says why, as the guard's report does.
package firewall
