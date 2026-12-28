// Package supervisor runs on server nodes: one worker process per space,
// each in its own user, network, mount, PID, IPC, UTS and cgroup namespaces
// (see package worker), wired to the root namespace by a veth pair,
// restarted with backoff when it dies, and never outliving the supervisor.
// In container mode the container is the one space's isolation instead,
// its worker in the container's own namespaces ("Container mode"). It also
// owns the node's public listeners for every space at once, and the root
// namespace's firewall that keeps the spaces apart and lets their egress
// out. See docs/design/server-agent.md "Server agent: one worker per
// space".
//
// # Slots and wiring
//
// Per worker slot n (stable while the space is served, reused after):
//
//	root namespace                         space's namespace
//	tp-space<n>  169.254.100.(4n+1)/30  ── veth0  169.254.100.(4n+2)/30
//	             fd74:7073:7061:<n>::1/64          fd74:7073:7061:<n>::2/64
//	                                       default routes via the root end
//	                                       (netcfg, OwnerSupervisor)
//
// The transit ranges are [DefaultTransitIPv4] (link-local, clear of an
// overlay's 100.64.0.0/10, of a provider's networks and of the metadata
// service address in 169.254.0.0/16) and [DefaultTransitIPv6] (unique local). The
// worker in slot n runs as host user and group [DefaultUIDBase]+n, a range
// above SSSD's id-mapping ceiling and below 2^31 that needs no passwd
// entry.
//
// Each worker process gets a fresh veth pair, created once the process
// exists and deleted with it: the root end lives exactly as long as the
// process's network namespace. The supervisor addresses both ends (no
// duplicate address detection), gives the space default routes via the
// root end through a [netcfg.Configurator] owned as
// [netcfg.OwnerSupervisor] (so the worker's own configurator can't take
// them), sets accept_ra 0 on the root end, and puts a permanent
// neighbour entry for the far end on both ends, so real traffic needs no
// ARP or ND. The worker has no /proc, so the supervisor also sets the
// space's network sysctls itself (loose reverse-path filtering, so the
// overlay's and relays' asymmetric paths aren't dropped, and forwarding,
// for egress): a thread of its own enters a private mount namespace and the
// space's network namespace and writes them through a fresh proc mount.
// Whether anything is forwarded is the space's own table's to say (see
// "Egress").
//
// # The worker process
//
// A worker is `thinkpol worker -space <id>`, the supervisor's own binary
// (/proc/self/exe, even once an update replaced the file; the IPC version
// in Init confirms it), fork+exec'd with an empty environment but the log
// level, in a fresh user namespace with its network, mount, PID, IPC, UTS
// and cgroup namespaces created inside it. The user namespace maps the
// worker's root to the slot's unprivileged host uid and gid, so the
// capabilities it carries across exec (as ambient capabilities:
// NET_ADMIN for its TUN, routes and nftables, NET_RAW for the data plane,
// NET_BIND_SERVICE for its DNS resolver on port 53, plus SYS_ADMIN and
// SETPCAP for setting up its sandbox) apply only inside its own
// namespaces and can't reach the root namespace through the veth's
// link-netnsid. The exec clears its supplementary groups and sets the
// parent-death signal (SIGKILL), from a thread locked for the process's
// whole life, so a worker never outlives the supervisor and its namespace
// dies with it. The worker then pivots into a minimal root, drops
// SYS_ADMIN and everything but the network capabilities, and sets
// no_new_privs (package worker). Worker starts are serialized (forkMu): Go
// writes a child's id maps through fds without close-on-exec, which a
// worker forked meanwhile would inherit.
//
// The worker talks to the supervisor over two unnamed SOCK_SEQPACKET
// socket pairs (package ipc): a control socket (Init, config, lifecycle,
// stream handoff) and a data socket (forwarded datagrams). The supervisor
// sends Init, waits for Ready (ReadyTimeout, 10 s by default) and only then
// routes traffic to the worker, once it has also answered for the shared
// listeners ("Shared listeners"; [WorkerInfo.Ready] is set from then on);
// Stop gives it StopTimeout (5 s) before a kill. [Supervisor.Report] asks a
// ready worker what it says of its data plane, one question outstanding at a
// time, and waits a second at most: a worker that doesn't answer is not
// killed for it.
//
// A worker that exits is restarted with backoff ([DefaultBackoff]: 500 ms,
// doubling up to 30 s, back to 500 ms after a run of a minute), each time
// as a new process in fresh namespaces with a new veth pair. Its output
// goes to an in-memory ring per space (64 KiB), never to a disk; only the
// node owner's space's output also reaches the node's log.
//
// # Resource limits
//
// Each worker is started straight into a leaf cgroup of its own under
// /sys/fs/cgroup/thinkpol (cgroup v2, memory and pids controllers), kept
// across its restarts, with [Options.MemoryMax] and [Options.PidsMax] as
// memory.max and pids.max. Where cgroup v2 isn't available or the
// controllers aren't delegated, the supervisor says so in its log and runs
// workers without a cgroup. PidsMax also reaches the worker in Init, which
// sets it as its own RLIMIT_NPROC whether or not the cgroup exists; memory
// has no rlimit fallback.
//
// Not yet: production builds set no MemoryMax or PidsMax (the node agent
// builds Options without them), so a worker's cgroup has no limits and no
// rlimit is set; see TP-067.
//
// # The root namespace keeps the spaces apart
//
// A worker holds NET_ADMIN only inside its own user namespace, but it still
// owns its veth, so the separation can't rest on the spaces' routes or on
// the kernel trusting a space's packets. The supervisor's nftables tables
// in the root namespace ([TableName] in the inet family, [ArpTableName] in
// the arp family) are rebuilt from the whole set of slots on every change,
// in one atomic flush, before a new worker's veth carries a packet. They:
//
//   - anti-spoof each space to its own transit addresses at prerouting,
//     before conntrack sees its packets (priority raw - 10);
//   - drop what conntrack can't place (invalid, untracked) from a space;
//   - forward to a space's veth only established or related packets of a
//     conntrack entry whose original-direction source is that slot's
//     transit address (replies to its own flows), and drop everything else
//     forwarded to any space;
//   - send what a space forwards through its own chain (see "Egress");
//   - accept on input from a space only established packets of an entry
//     whose original-direction destination is that slot's address (the
//     root's own flows with it), and nothing "related": a forged "port
//     unreachable" or "fragmentation needed" never reaches the root's
//     sockets or its route cache;
//   - drop a space's ARP in the arp table; its ND has link-local sources,
//     which anti-spoof drops. Neither is needed, given the permanent
//     neighbour entries, and neither can flood the root's neighbour table.
//
// Anti-spoof and the binding of every accept to the slot that owns the
// conntrack entry are what isolate. Conntrack takes an ICMP error as
// "related" to whichever flow its inner header quotes, so a space quoting
// another space's flow, or a root flow, in an error it forges gets that
// flow's entry, which no accept of its own slot matches.
//
// Conntrack zones are belt and braces: what a space exchanges with its end
// of the veth pair (its gateway), what it broadcasts, and what the root
// namespace sends it are tracked in the slot's own zone (n+1), apart from
// the root's own flows in zone 0. What a space sends on (egress, its
// dials) stays in zone 0: replies arrive by the uplink before anything
// could tell their zone, and must find their flow to be un-NATed.
// (nftables can set a zone for the original direction only, which would
// solve that, but google/nftables can't express it, and "fib daddr type"
// isn't in every kernel.)
//
// Egress opens exactly what is masqueraded.
//
// # Egress
//
// Each space's traffic leaves through its own veth pair. Inside the space's
// namespace, the supervisor's table (thinkpol-space, family inet) forwards
// replies
// (established, related) and, only when the space has egress and the node
// an uplink, what goes out of veth0 in the families it may use; a family
// granted that the uplink doesn't carry is refused there with ICMP "no
// route", so clients fall back to the other at once (IPv6 on a VPS
// without it) instead of timing out. Without egress, forwarded traffic is
// dropped. The same table SNATs whatever leaves veth0 from another source
// (the overlay range) to the space's transit address, at a fully random
// port in [MasqueradePorts] (32768–60999). The worker owns that namespace
// and could change its table, so the root namespace enforces the same
// egress again.
//
// In the root namespace, the transit ranges are masqueraded wherever they
// leave but to a space, within the same port range, so all spaces exit
// from the node's public address (NAT66 for IPv6). The masquerade keeps
// the port the space's SNAT picked unless another flow holds it. Listeners
// can't bind inside the range ([Supervisor.SetListeners] refuses them), so
// no reply to a space's flow is taken for a connection to a listener, or
// the other way round. A transit source about to leave unmasqueraded is
// dropped (a filter chain after the NAT one).
//
// The uplink is the supervisor's: the interface of the root namespace's
// default route ([egress.FindUplink]), found again on every SetSpaces and
// whenever a default route changes (a route watcher, after 200 ms for a
// burst to settle). A name the tables can't match exactly counts as no
// uplink, and with no uplink no space has egress or dials. With
// [Options.EgressInterface] that uplink is the dials' alone and the
// egress's, and that of the dials with [Dial.ByEgressInterface], is the
// interface named ("The egress interface"). A space's grant
// ([Space.Egress], the families its map allows) counts in the families
// the uplink carries; IPv6 only with a global address, since unique local
// is no internet.
//
// What a space forwards goes, in the root's forward chain, through:
//
//   - a cap on its flows through the root namespace ([Options.MaxFlowsPerSpace];
//     by default a quarter of nf_conntrack_max, 65536 if that can't be
//     read): new ones over it are dropped, so one space can't fill the
//     node's conntrack table;
//   - destinations [Options.EgressAllowed] names (a network that is the
//     node's internet, such as a provider's or the lab's), which skip the
//     next step;
//   - a drop of the destinations no space reaches (see [EgressRefused]:
//     unspecified, loopback, multicast and reserved, link-local with the
//     cloud metadata services, Azure's wire server, RFC 1918, shared
//     address space with Alibaba's metadata address, ULA, IPv4-mapped)
//     and of the transit ranges;
//   - an accept out of the uplink, per family in its effective grant, and
//     for each of [Space.Dials] (the endpoints its own section dials:
//     relays, chains; with p2p links the map's STUN servers and Nostr relays) by
//     address, protocol and port whatever its egress;
//     each only for the space's own flows (original-direction source its
//     transit address). Everything else is dropped.
//
// Replies come back as established flows bound to the space's transit
// address. When a space's effective egress changes, its namespace's table
// is rewritten and the conntrack entries its transit addresses started are
// flushed, so no old flow carries on; the same when a slot is freed.
//
// Other tables' drops still win (a container runtime's or a host
// firewall's FORWARD policy): provisioning's concern.
//
// # Learned addresses
//
// A worker's p2p links (transport p2p) go to addresses that its peers name, so
// it asks for each attempt over the ipc channel ([ipc.KindP2P]), with the port it
// sends from. What [learned.Check] lets pass, checked here again, becomes a Dial
// with that source port: the namespace's tables, the container's and the egress
// interface's rules then have it like the map's. The space's own table refuses its
// members the address and port meanwhile, whatever their egress, since the root's
// tables would take one whose SNAT port is the worker's for the worker. Refused are IPv6, ports below 1024,
// addresses that are never a machine behind a router, and the space's and this
// machine's own networks; a provider's inner networks are not, since two of its
// customers may meet there. A worker holds at most 32 grants of 8 addresses, and
// after 32 gets one in 2 s. They leave by the uplink or not at all: a request with the
// address and port of a udp dial by the egress interface is refused, and a map that
// brings such a dial takes that address from the grants held. What came from the address
// to that port before the grant is forgotten by conntrack, or the worker's packets would
// leave from another port. A grant ends when the worker gives it back, stops or dies,
// and its flows with it.
//
// What a worker's p2p links remember past a restart it can't write
// itself: it sends that ([ipc.KindKept]), at most 64 KiB, and gets it back before its
// first Config. [Options.Keep] stores it, at most once a second. Only the node's own
// space has this.
//
// # The egress interface
//
// With [Options.EgressInterface] the egress accepts, and the space's own
// table, are for that interface ([egress.FindInterface]) and the dials' for
// the uplink. A dial with [Dial.ByEgressInterface] has its accept out of the
// interface and a rule to the interface's routes, and nothing by the uplink. A
// worker gets its new config after the tables and rules, so a dial that moved
// to the interface is never made by the old way. While the interface is
// missing or down no accept names it, and a space's
// new flows are refused with ICMP "no route". Its routes are not in the main
// table (a wg-quick file's "Table = off"), so policy routing takes each
// packet to its own way out: exitroute_linux.go has the rules. The dials are
// told from the members' packets, which share the space's transit address,
// by destination, protocol and port, so the space's own table refuses a
// member's packet to a dial's endpoint; a second rule matches the port as the
// source, which is how a kernel looks up the way back of the dial's answers
// for strict reverse-path filtering. The members' own rules are by source,
// not by a mark, for the same reason: that lookup ignores marks, and asks
// about the interface's own addresses, which so take its table too.
//
// What a site sends after its flow is gone here (the interface was down, the
// supervisor killed) must not go out by the uplink either, nor what the
// kernel says to the site about it: the root table drops both
// (addExitGuard), by the interface's name, so it holds before the watcher
// has seen the interface and while no supervisor runs: Close leaves the
// tables behind, for no space, until the next start or [ClearLeftovers].
//
// The table's unreachable default routes stay when the interface goes, and
// the kernel takes its own with it. The watcher (watchWaysOut) also follows
// links, addresses and deleted rules then, and lays the routes again after
// every change: an interface that went and came back within the settling
// time looks unchanged and has lost them. The rules and routes are the root
// configurator's ([netcfg.OwnerSupervisor]), gone with Close, a successor's
// start and [ClearLeftovers].
//
// The interface's MTU is often below what sites send (1280): the forward
// chain lowers the segment size in the members' TCP handshakes to it. What
// members send that is too long is answered with the root namespace's ICMP
// errors, as on any uplink.
//
// # Root forwarding
//
// Where the root namespace doesn't forward a family some space needs (by
// egress or a dial), the supervisor turns it on, and only then: a node that
// forwards already (a container runtime, its own routing) is left alone,
// and its forwarding isn't the supervisor's to confine. What it turned on
// it confines to the spaces' traffic (the forward chain drops everything
// else of that family), the tables being in place before the switch is
// flipped. Before IPv6 forwarding it sets accept_ra 2 on every interface
// where it is 1, since forwarding makes Linux ignore router advertisements
// at 1, which would cost an RA-configured uplink its default route.
// Turning forwarding on resets other sysctls (IPv4: accept_redirects and
// every interface's forwarding; IPv6: every interface's forwarding), and
// turning it off resets them again, so the record keeps their earlier
// values. An attempt that fails before its switch is flipped puts back
// the accept_ra values it wrote, and nothing else: a switch someone else
// turned on meanwhile stays on. An accept_ra value that can't be put back
// (here, on Close, or by a successor) stays in the record under a switch
// that isn't the supervisor's, so the next attempt or start tries again.
//
// It records what it changed in [DefaultRuntimeDir] (forwarding.json, on a
// tmpfs like the sysctls' own lifetime, so no earlier boot's record is
// ever read), so a successor after a crash adopts the families whose
// switch still holds what was written. Every write is in the record before
// it is made, so a crash at any point leaves nothing unrecorded: the
// accept_ra values are recorded before they are written; then the switch,
// with the earlier values of what flipping it resets, before it is
// flipped; what those hold after is recorded on the next save, and a
// successor that finds them missing takes what they hold then. A record
// that can't be saved fails the attempt, which puts back what it wrote; a
// record of a flipped switch is saved already. The record is written to a
// temporary file and renamed over the old one, so a reader never sees half
// of it (no fsync: a tmpfs keeps it across a crash, and a reboot clears it
// with the sysctls). Only the holder of the node's supervisor role reads
// or writes it, so a successor never starts while its predecessor lives.
// A successor puts back the accept_ra values of a family it doesn't adopt
// (its switch never flipped, or turned off since) that still hold 2. A
// switch someone else turns on after the supervisor read it at 0 is taken
// as the supervisor's: by the live supervisor, which keeps it as its own
// until it puts forwarding back, and, if it died between the record's save
// and its own write of 1, by a successor when it next loads the record,
// however long the service stays down until then. That
// fails closed: the successor's tables confine that forwarding to the
// spaces (dropping, say, a container runtime's forwarded traffic), and it
// turns it off when no space needs it.
//
// It puts everything back, side effects included and each only if still
// unchanged since, when no space needs it and on Close, before it removes
// its tables, never the other way round, or the root would forward
// everything for a moment. Forwarding it can't turn off keeps its tables
// and its record, so the root still forwards nothing else and the next
// start tries again.
//
// A service uninstall leaves no next start, so [ClearLeftovers] does a
// dead supervisor's cleanup there and then: holding the node's supervisor
// role (so never a live one's), it removes the spaces' veths and the
// routes its configurator recorded, puts back the forwarding its record
// names, then removes its tables, which stay, as on Close, while that
// forwarding can't be turned off or the record can't be read.
//
// # Container mode
//
// With [Options.Isolation] [IsolationContainer] the container the server
// runs in is its one space's isolation (docs/design/server-agent.md
// "Container mode"), and nothing above that needs SYS_ADMIN happens: no
// namespaces, veth, transit addresses, cgroups, root forwarding record or
// arp table. New picks the mode's isolator once (isolator_linux.go:
// namespacesIsolation, containerIsolation); nothing else asks which it is.
//
// Before it touches anything (the root configurator, the lock directory,
// a table) container mode checks where it runs, reading only. It refuses
// where /proc/sys/net is writable (statfs: a host, or a privileged
// container, where what it set could be a host's) and in the host's
// network namespace (docker run --network host), told by
// net.core.netdev_max_backlog and net.core.netdev_budget together,
// device-wide sysctls the kernel registers in the initial network
// namespace alone (both, so a kernel making one per namespace doesn't
// refuse every container). It refuses without NET_ADMIN, SETUID, SETGID and KILL
// in its permitted set, naming the --cap-add flags (KILL: the worker is
// another user, and a supervisor without it couldn't kill one that doesn't
// stop). SetSpaces refuses a second space ([ErrOneSpace]).
//
// The worker is fork+exec'd in the supervisor's own namespaces, as the
// slot's user and group ([DefaultUIDBase]) with no supplementary groups,
// carrying as ambient capabilities only those of NET_ADMIN, NET_RAW and
// NET_BIND_SERVICE the container gives the supervisor, with Setsid and the
// parent-death signal as in namespaces mode; Init tells it so
// (ipc.Init.Container) and it sandboxes itself without namespaces (package
// worker). Its /proc entries are another user's, closed to a supervisor
// without SYS_PTRACE, so its namespace isn't opened: it is the
// supervisor's. netcfg.LockDir is made sticky and writable but not
// readable by others (1733), its parent searchable (0711), so the worker
// takes its own configurator's lock there but can't list or replace
// root's.
//
// The container's table (TableName, family inet, in the supervisor's own
// namespace; container_linux.go has it in nft syntax) stands in for the
// root's and the space's: what the space forwards, from its TUN and
// WireGuard devices (the only interfaces of type "none" in a container but
// an egress interface, which is told by its name),
// goes through the flow cap, the refused destinations less
// [Options.EgressAllowed], and out of the uplink, or the egress interface,
// only in the families its grant and that allow (a family granted and not carried refused
// with ICMP "no route"), masqueraded within [MasqueradePorts]; only
// replies come back in. Every packet out meets those rules, not only a
// flow's first, so a grant taken back needs no conntrack flush. A unicast
// packet that comes in on the container's own interfaces (not lo) reaches
// only that interface's addresses (fib daddr . iif type local), so a
// neighbour on the Docker network can't send to an overlay address on the
// worker's devices, which Linux would otherwise accept on any interface.
// The worker's own sockets (meta skuid) reach lo and its own devices, the
// uplink only for its dials and what the space goes out of only for its
// egress, under the same cap and refusals; every other interface is
// refused. With an egress interface what the space forwards is routed by
// the mark the prerouting chain sets, since its overlay addresses aren't
// known here, and the worker's sockets by its user, after the main table's
// routes other than the default one: the overlay's, but the container
// network's too, so a resolver there (egress.dns_upstream) can't be
// asked. While the interface is up the uplink also takes what the table
// can't tell from the interface's own packets, which carry the socket of the
// question inside them: unmarked, not TCP. The questions are marked
// ([routetable.Mark]) and never pass, and neither does what goes to a dial
// with [Dial.ByEgressInterface], or belongs to a connection made by the interface.
// Close leaves the table, as in
// namespaces mode ("The egress interface"). The worker holds NET_ADMIN in that
// namespace, so the table binds a worker that follows its map, not one taken
// over (RESIDUAL-RISKS.md RR68).
//
// Container mode reads sysctls and never writes one: the run line sets
// them (docker run --sysctl). New checks every one it could ever need,
// whatever the map: reverse-path filtering not strict (all and default at
// 0 or 2), forwarding in both families (IPv6's tolerated absent, a kernel
// without IPv6), and ip_unprivileged_port_start 0 unless the container
// gives NET_BIND_SERVICE (the listeners, the worker's resolver on 53); one
// that doesn't hold is an error naming it and the --sysctl that sets it.
// SetSpaces checks again, before it changes anything, that the container
// forwards the families the new space's egress uses: a map refused there
// changes neither the shared listeners' credentials, nor the worker's
// config, nor the grant the table is built from. accept_ra is moot:
// Docker gives a container its addresses and routes, not router
// advertisements, and there is no veth end.
//
// In namespaces mode a /proc/sys that refuses a write is tolerated where
// the value already holds: the root end's accept_ra 0 otherwise fails the
// worker's start, naming net.ipv6.conf.default.accept_ra (a new veth
// takes the default's value), and forwarding the supervisor can't turn on
// is a warning naming the --sysctl of the family that failed.
//
// # Shared listeners
//
// The supervisor owns the node's public address, the scarce resource, and
// listens on the node owner's map's listeners for every space it serves
// ([Supervisor.SetListeners]; guest spaces never open ports). It accepts
// whatever arrives, runs the transport's authentication (its router, a
// [transport.PacketRouter] or [transport.StreamRouter], one per transport,
// shared by all its listeners and kept across their reopens, so replay
// state is per credential, not per socket), maps the credential to a
// space and hands the traffic to that space's worker. The credential tables are the spaces' [Space.Inbound],
// each dataplane.AcceptedInbound of the space's own section, merged per
// transport, with each entry's Space stamped with the space whose map it
// came from, never what the map says. Two links sharing a secret, in one
// space or two, are both rejected rather than one guessed
// ([ListenerInfo.Rejected]). The tables change before the workers do: a
// space leaving is unreachable before its worker stops, and a new one
// routable once its worker is ready.
//
// Whatever fails authentication, is stale or replayed, or authenticates as
// a space no longer served goes to the listener's camouflage, and never
// reaches a worker. On a node with ingress off,
// dataplane.AcceptedInbound keeps only the links that need none, so a
// device's credential is unauthenticated there and gets the camouflage,
// whatever inbound links the section lists. A datagram listener's
// camouflage is its [Listener.Camouflage], nil dropping it
// ([transport.Drop]: udp's own default, and what the node agent passes);
// a stream listener's is always its transport's own (reality splices to
// its target), and SetListeners refuses a stream listener given a
// Camouflage.
//
// A new listener starts serving only once the worker of every space it
// may be routed to (every datagram listener, and a stream listener of a
// transport the space's inbound table has links of) is routed to and
// knows it: a connection routed to a space with no worker attached is
// refused, and what a worker is forwarded or handed names a listener id,
// so a worker closes, as an unknown listener's, whatever names one it
// doesn't have. The worker answers each Listeners message with the ids it
// has now (ListenersKnown). SetListeners opens the new listeners without
// serving them (what connects meanwhile waits in the socket's backlog),
// sends every worker the new Listeners, and serves the listeners it
// opened once every such space's worker has answered with them and is
// attached: a running one, and one starting or restarting, which gets
// them in its first Listeners and is attached (routed to) only once it
// has answered for every listener it may be routed. The wait ends after
// StopTimeout, so a worker that doesn't answer, or doesn't come up, holds
// up no other space longer: the listener is served then, and that space's
// connections are refused until its worker is attached, as during any
// restart. A worker that leaves a Listeners message unanswered for
// StopTimeout, counted from its send or from its last answer, is killed
// and restarted, attached or not; an answer to no Listeners message is a
// protocol error. So a server's first connection after it starts, or
// after a map adds a listener, is served, not dropped, unless a worker
// takes longer than StopTimeout to come up. SetListeners returns once
// its new listeners serve; it has one caller at a time.
//
// Messages on one socket leave in the order their sends take the
// descriptor's write lock: a blocking send holds it while it waits for
// room, and a non-blocking one (Conn.TrySend) takes it too, failing only
// for lack of room. So a stream handed over after a Listeners message
// reaches the worker, which reads its control socket in order, after it.
// SetSpaces relies on that ordering alone for a space that gains a
// transport: its worker is sent the Listeners naming that transport's
// stream listeners before the space's new links are routed. A new
// listener needs the answers instead: a datagram listener's traffic goes
// over the data socket, not ordered against the control socket, and a
// worker not attached yet has to be waited for anyway.
//
// # Datagrams
//
// A datagram transport's connection id tells the Router which credential
// to check; it authenticates the datagram, checks its timestamp and
// filters replays per credential (the transport's own sender windows),
// then the supervisor forwards it, untouched, to the space's current
// worker over the worker's data socket without blocking: a full socket
// drops the datagram (counted as WorkerFull), so a stuck worker stalls
// only its own space. A replay needs only a passive tap to capture, so it
// is dropped before it reaches a worker or costs its space anything,
// within one supervisor's lifetime and, but for RESIDUAL-RISKS.md RR34,
// across its restarts. The worker decrypts and filters again.
//
// Datagrams that already wait at the public socket are read together
// ([transport.BatchConn]), each is judged alone, and neighbours of one space go
// to its worker as one message; replies come back and leave the same way.
// Nothing waits for more to come. A message holds one space's datagrams only,
// and a full socket drops it whole.
//
// The worker's replies come back over the same socket and leave through
// the public socket it names, but only to a source address that one of the
// space's own authenticated, fresh, non-replayed datagrams came from,
// through that listener, in the last 11 minutes (the address is refreshed
// by each such datagram, remembered before the hand-off, since the worker
// is another process and may answer before the hand-off returns, and kept
// even when the worker's socket refuses the datagram; expiry is swept
// every 10 s, and checked exactly on send). Each link keeps its latest 8
// such addresses, a new one evicting that link's oldest, so no link can
// displace another's. A worker can answer its peers, never use the node's
// public address to reach anyone else, whatever egress its space has.
//
// Routers and reply addresses live in memory, and the workers die with the
// supervisor, so a restarted supervisor starts both afresh. Its Routers
// refuse every datagram sealed before the second they started in, so a
// tap's capture of the old supervisor's traffic reaches no worker; what
// still gets in (a capture sealed in that second, by a sender whose clock
// ran ahead, or while the node's clock was behind or stepped back) is the
// udp package's residual (RESIDUAL-RISKS.md RR34). The workers' Listeners
// have no start rule of their own, so a worker restart costs nothing.
//
// # Streams
//
// A stream transport's public listener, bound to its Router, reads the
// start of each connection and decides it, asking the supervisor whether
// the credential's space is served, and says what it decided (a
// [transport.StreamVerdict]: unknown, a space not served, stale and
// replayed are counted like a datagram's); an authenticated one's
// descriptor, the bytes already read and,
// for reality, the descriptor of the target connection the router dialled
// at accept (with what it read from it) go to the space's worker over its
// control socket, without blocking (a full socket refuses the
// connection). What it doesn't hand over it turns away itself, to its
// transport's camouflage (reality splices it to its target from the
// first byte, so a prober meets the target's timing). The public
// listener's handoff settings (for reality: its settings, private key
// and target included, and the target's records, learned here) reach,
// with the Listeners message, only the workers of spaces whose inbound
// table has links of its transport; a space's Listeners are sent again
// when that changes, before its new links are routed ("Shared
// listeners"). Each listener is described with the address it is bound
// to.
//
// The bounds on what a stream listener costs the supervisor are two
// layers. The supervisor's: at most 1024 connections per listener in
// their routing work at once, until the listener says the connection
// only waits for its dialer's bytes (reality: once the target is dialled
// and the mirror is up), so idle connections don't hold these; past it a
// connection goes straight to the camouflage. Each connection is given
// at most 10 s of reads to show who it is (reality then leaves an
// undecided connection spliced to its target). The transport's own:
// reality's listener holds at most 1024 connections whose hello is
// being decided and 1024 spliced to its target, closing what comes past
// either, each costing two descriptors (package reality), so one listener
// holds at most about 4096 descriptors whatever arrives. What those
// bounds close is counted apart (bound-closed in `thinkpol status`), so
// the node owner sees a flood or splices pinned open. None of these
// tells members from strangers before the hello: a sustained flood of
// new connections that send nothing still closes a listener's members,
// and strangers filling the splice bound make the listener close new
// strangers the site would answer, a camouflage tell (RESIDUAL-RISKS.md
// RR38).
//
// # Fair share
//
// [FairShare] is the hook for each guest space's bandwidth cap (token
// buckets per space, or tc classes per veth) and for splitting spare
// capacity under load: the shared listeners ask Allow before forwarding a
// datagram or sending a reply, and Charge once the worker's socket
// accepted it or it went out, for a whole message (at most 64 KiB) at once. A handed-over stream's bytes never pass
// through the supervisor, so its cap sits elsewhere: a pacing rate set on
// the socket before the handoff limits only what the node sends on it;
// uploads need policing (tc ingress, or an IFB device) or a read-rate
// limit. Not yet: production builds pass no FairShare; see TP-040
// (parked).
//
// # The gatekeeper (planned)
//
// Today the supervisor, a root process holding every space's credential
// tables, parses unauthenticated bytes itself: datagram authentication,
// timestamp and replay filtering, and the start of each stream
// connection. That is the known weakness of the current design. Planned:
// everything that parses unauthenticated bytes (the ClientHello peek,
// datagram authentication, timestamp and replay filtering) moves to an
// unprivileged gatekeeper process, sandboxed like a worker, with no space
// keys beyond what verification needs, so a memory-safety bug in that path
// costs the gatekeeper, not the supervisor. The gatekeeper hands what it
// authenticates to the worker the way the supervisor does today (file
// descriptors, forwarded datagrams); the supervisor keeps the namespaces,
// the root firewall and fair share.
//
// What the gatekeeper holds depends on the transport. For `tls` the
// credentials should be asymmetric (the map gives listeners a public key
// to verify, not a shared secret), so a listener's holder can't forge a
// client. A symmetric transport (`udp`) still needs a secret per
// credential, and the gatekeeper is where it lives. `reality` is the
// exception: opening its session id needs the listener's X25519 private
// key, so a `reality` listener's gatekeeper holds that key. In order:
// TP-063 for `udp` (M2), TP-088 for `reality`, and `tls`'s part with
// TP-028 (after the MVP).
//
//archcheck:ports-only it starts and isolates processes (DESIGN.md "Repository layout")
package supervisor
