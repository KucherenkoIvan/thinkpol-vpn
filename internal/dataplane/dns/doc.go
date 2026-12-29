// Package dns is the resolver on the node's overlay address, and what
// points the OS's resolver at it (docs/design/routing.md "DNS").
//
// DNS is routing: [Server] answers the space's overlay names itself,
// `<device>.<space>.tpol.internal`, or `thinkpol` for `tpol` (`.internal` is
// reserved for private use, so a space's name can never shadow a real
// domain), sends the names the
// rules make `direct` to a domestic upstream, and every other name
// through the tunnel to a resolver at the exit. So no name leaves outside
// the tunnel unless the rules say it may, and GeoIP isn't fed a CDN's
// answers from the wrong country.
//
// # Who it answers
//
// The engine gives the server a new [Config] with every map and rule
// change ([Server.Update]):
//
//   - on a device, it listens on the device's overlay addresses and
//     answers the device itself only: [Config.Clients] are those
//     addresses, which the node's own processes ask from; a peer's address
//     never is one of them, whatever its WireGuard device allows it;
//   - on an exit node (a server that allows egress), the same server is the
//     resolver at the exit node: it listens on the exit node's overlay addresses,
//     takes queries from the space's overlay networks only, and sends
//     every name to its own upstream ([Config.Route] nil: every name
//     direct);
//   - any other server runs none.
//
// A query from any other source is answered REFUSED; anything but one
// query (a response, another opcode, several questions) NOTIMP. An
// address it can't listen on yet (the TUN coming up) is retried every
// second, and said once in the log.
//
// # Names
//
// The overlay's names come from devices' sections of the map only (the
// space's name, the device's own and its peers'), so a device can name
// exactly the nodes it has as peers and a server holds no member names.
// The resolver serves the names of the peers WireGuard has now: a peer
// the map takes away leaves DNS with it. A name that isn't a valid label,
// or that two nodes claim, names neither; a space whose name isn't a
// valid label has no zone. A reverse lookup answers the first zone's name.
// Overlay answers are authoritative, with a TTL of 30 s.
//
// Some names are never forwarded:
//
//   - any name with an `internal` label anywhere, a search list's retry
//     of an overlay name (`peer.space.tpol.internal.lan`) included: one ending
//     in `internal` is answered from the zones, any other is NXDOMAIN;
//   - a reverse name under the overlay networks (or covering part of
//     them): an address's is answered (PTR) from the zone, a zone's is
//     NXDOMAIN;
//   - `resolver.arpa` (RFC 9462) is NXDOMAIN, so the OS never discovers
//     an encrypted resolver to upgrade to (DDR) that would bypass the
//     node.
//
// A name with escaped characters (`a\.b`) is refused: it would be matched
// by the rules as another name than the one asked.
//
// # Which way a name goes
//
// On a device, [Config.Route] is the device's effective rule list read by
// name (`rules.CompileNames`, in dataplane/rules): `domain` matches the
// name exactly, `domain-suffix` the name and every name below it,
// `default` every name; address matchers can't decide a name and are
// passed over. The fail-closed rules are the route table's: a matcher
// whose names aren't known (geosite, an unknown one) matches nothing and,
// unless it is `direct` itself, turns every later `direct` rule off; an
// unknown action or a chain that can't carry traffic blocks; a name no
// rule matches is blocked; with no rules at all every name is `direct`.
// A chain whose exit isn't a peer now blocks too.
//
// A [Route] is direct ([RouteDirect]), to a chain's exit ([RouteTunnel],
// at the exit node's overlay address) or blocked ([RouteBlock]: SERVFAIL,
// asking no one). A name's rule picks only the upstream: the addresses in
// the answer are routed by the address rules like any other, but where
// [Sites] gives the site an address of the node's own (package sites). A reverse
// name (PTR) of an address outside the overlay goes where its address's
// packets go ([Config.RouteAddr], the compiled rule table); a reverse
// zone that isn't one address is blocked, since no rule says where it
// goes.
//
// # Known leak: the CNAME
//
// A `direct` name whose answer is a CNAME into a tunnel-bound name is
// answered whole by the domestic upstream: the chain is resolved
// upstream, so the domestic upstream learns that the target was resolved.
// That is inherent in forwarding; the target's addresses are still routed
// by the rules. The alternative, resolving the chain's tunnel-bound tail
// again through the exit node's resolver, was weighed: it hides the target but
// takes a second lookup per aliased name and splits one answer between
// two resolvers. The leak is accepted (RESIDUAL-RISKS.md RR1).
//
// # Upstreams
//
// `direct` names go to the domestic upstream, [Options.Upstreams] until
// [Server.SetUpstreams] replaces them (the OS's resolvers changed, or a
// worker's later config named others): on a device, config.json's `dns.upstream`, else the space's, else
// the resolvers the OS used before the node took over ([SystemUpstreams],
// read before the OS is pointed at the node, never the node's own
// addresses). While the OS's resolvers are followed, a change of them
// (see below) replaces the upstreams. In route-table mode the direct
// upstream's sockets carry the links' socket mark ([Options.Control]; on
// macOS they are bound to the physical interface instead), so they leave
// around the tunnel (TP-018, TP-019).
//
// Tunnel-bound names go to the resolver on the chain's exit's overlay
// address, at [Options.TunnelPort]. A device binds those sockets to the
// TUN ([BindToInterface]: SO_BINDTODEVICE on Linux, IP_BOUND_IF and
// IPV6_BOUND_IF on macOS, IP_UNICAST_IF on Windows; elsewhere they fail to
// open), and the overlay
// always routes into the TUN, so such a query leaves through the tunnel
// or not at all.
//
// Every exit (a server that allows egress) runs that resolver for the
// space's overlay, asking its own upstream: `egress.dns_upstream`, else the
// well-known public resolvers, Quad9 then Cloudflare over IPv4, then both
// over IPv6, port 53. When the uplink carries only one family, that
// family's go first, as of the last map applied: a later map's order and
// upstreams reach the running worker (SetUpstreams), an uplink change
// alone re-runs nothing. Not the host's own resolvers: on most clouds
// they sit on private or link-local addresses, which the worker's egress
// refuses, and widening it would open the provider's private network,
// metadata services included, to every space. An upstream the worker's
// egress refuses is not asked; on an exit node it is named in health
// (`dns_upstream_refused`) and in the log, with a hint (`egress.dns_upstream`,
// or `egress.private_prefixes` where allowing it is worth it), while a server
// whose section allows no egress reports nothing: it is not an exit node, and
// no device asks its resolver. With none left, tunnel-bound names fail.
//
// A query is forwarded with only the resolver's own EDNS record (a 1232
// byte buffer, the DNS flag day's, and the client's DO bit): none of the
// client's options (its subnet, cookies) travel upstream. Upstreams are
// tried in order, each with a timeout of two seconds; SERVFAIL or REFUSED
// from one moves on to the next, and when none answers the client gets
// SERVFAIL. When one answers after others stayed silent, the silent ones
// go to the end of the order, so only the first names wait for them; no
// timer brings them back, only the silence of the others or new upstreams.
// An exit node is asked at one address and given five seconds: enough for it to
// find two of its upstreams silent and ask a third. When most of at least
// ten queries in the last minute got no answer ([Server.Unanswered]),
// health says so (`dns_no_answer`); an exit node's SERVFAIL counts as none,
// since that is how it says its own upstreams are silent. Each try asks
// over UDP from a fresh socket connected to the upstream, with a random
// ID, once more halfway through its time in case a datagram was lost, and
// again over TCP when the answer is truncated or the socket gets a
// datagram that isn't the answer (another ID or question, garbage, too
// big): someone may be guessing at the query to answer it first. An
// attacker on the path to a direct upstream can still answer first; only
// DoT or DNSSEC validation would stop that. At most 256 queries are
// forwarded at once, 32 of one client; more are SERVFAIL.
//
// Answers are cached per route ([DefaultCacheSize] answers by default,
// least recently used first out): a direct upstream's answer is never
// served for a name that goes through the tunnel. Only NOERROR and
// NXDOMAIN answers that aren't truncated and pack into 4 KiB are kept,
// for their lowest TTL (at most an hour) or, negative, their SOA's (at
// most five minutes; 30 s without an SOA). The cache is flushed on every
// [Server.Update] (every map or rule change) and whenever the direct
// upstreams change.
//
// # Pointing the OS at it
//
// While a device is connected, the OS resolves through its resolver
// ([SetSystem]), and gets its own configuration back when the device
// disconnects or stops ([System.Restore]). [System.Update] points it at a
// new configuration over the current one: there is no moment the OS's own
// is back. [RestoreSystem], called when the node starts (after the host
// lock: one agent per host), puts back what a node that crashed or a
// machine that went down while connected left behind.
//
// A [SystemConfig.Supplemental] configuration (a device in
// mode lan, beside another VPN) sends the names under Search alone
// to the node: macOS gets the node's own service with those match
// domains, never the default resolver and no other service overridden;
// Linux gets them as routing-only domains on the TUN in systemd-resolved,
// not its default route, and resolv.conf is left alone (nothing is set
// without resolved); Windows gets a name rule. Every other name stays with
// the OS's own resolvers, so other resolvers are no problem then. A
// configuration that isn't in effect is [ErrNamesUnresolved]
// (`space_names_not_resolved`), not unprotected.
//
// While the node runs, the OS searches only the space's zone
// ([SystemConfig.Search]): a name that fails is never retried under the
// OS's own search domains, which the rules may send elsewhere, at the
// cost of short LAN names (`printer` for `printer.lan`) while connected.
//
// Unless `dns.upstream` is set, the OS's own resolvers are followed:
// [SystemConfig.Upstreams] is told whenever another program changes them
// while the node runs, and they become the direct upstream. A failed
// read keeps the previous upstreams. A failed first read (before the OS
// is pointed, [SystemConfig.UpstreamsUnknown]) leaves none, and is
// [ErrUpstreamsStale] (`dns_upstreams_stale`) until a read works; that
// first good read is told whether or not it changed anything. On the
// /etc/resolv.conf path, a failed read of a change is stale too, until
// a read works.
// `dns_upstreams_stale` is degraded, not `dns_not_protected`: the OS
// still resolves through the node, only `direct` names may not resolve.
//
// # Linux: systemd-resolved
//
// Whenever systemd-resolved runs (it owns its name on the system bus),
// the TUN becomes its link for every name, over D-Bus: the resolver's
// addresses, the routing domain `~.` plus the search domains, the default
// route, and nothing resolved would add on its own (LLMNR, mDNS, its own
// DNS-over-TLS or DNSSEC checks, which the node's resolver doesn't
// answer). Restore reverts the link (RevertLink; resolved also drops it
// when the TUN goes away).
//
// When /etc/resolv.conf sends everything to resolved's stub, resolved is
// the OS's resolver and its uplink servers
// (/run/systemd/resolve/resolv.conf) are the OS's own: they are read
// again every 5 s and become the domestic upstream when they change. A
// missing, unreadable or empty uplink file is a failed read: a stub host
// whose resolved never writes that file stays stale. An empty one is
// never an answer with no upstreams: resolved's writer writes its header
// comment even when it knows no servers, and replaces the file
// atomically (a temporary file renamed over it), so a zero-byte uplink
// is a file caught mid-write or truncated, and the rule assumes
// resolved's writer. An empty /etc/resolv.conf itself can be a good
// read (see the next section).
//
// # Linux: /etc/resolv.conf
//
// Unless /etc/resolv.conf sends everything to resolved's stub and
// resolved runs, the file is rewritten too: the
// resolver's addresses, the search domains, the original's options, and
// the original itself in comment lines (as a symlink's target, when it
// was one), so it comes back at the node's next start even after a crash
// or a reboot, with nothing kept anywhere else. The rewrite is atomic (a
// new file, synced, renamed over it); only a file that can't be renamed
// over (a bind mount, as /etc/resolv.conf often is in containers: EBUSY,
// EXDEV) is rewritten in place, and is empty between the open's
// truncation and the write (RESIDUAL-RISKS.md RR63). A rewrite writes
// only over the file it read: once its new file is synced, right before
// the rename, it reads the path again, and if another program wrote it
// since the read (an in-place writer's next line, while the new file
// was synced) it writes nothing, and the watch settles that write
// (below). A take-back past the settle's cap writes over whatever is
// there: the cap takes a write that hasn't settled anyway, and a writer
// that writes again within every take-back (faster than the sync, as on
// a loaded disk) would never be taken back. Restore puts the original
// back, as a file or the symlink it was, over the managed file only: a
// resolv.conf another program wrote before Restore read it is left
// alone. It doesn't read the path again before its rename: another
// program's write between its read and its rename (while its new file
// is synced) is renamed over, and the original it put back, the
// previous network's resolvers, stays after the node stops until that
// program writes again (RESIDUAL-RISKS.md RR5).
//
// The file is watched (inotify on its directory, set up before the
// take-over, and polled every 2 s as a backstop) and taken back if
// another program rewrites it, at once or once the write settles
// (below); what that program wrote becomes the new original, and the
// resolvers it names the domestic upstream.
// resolved's stubs (127.0.0.53, 127.0.0.54) are never used as a direct
// upstream: a file naming only them falls back to resolved's uplink
// file, and if that yields nothing the previous upstreams are kept (and the log says
// to set `dns.upstream`). Behind
// the stub, a read of the OS's resolvers is a read of the uplink file;
// a missing uplink file, a dangling link or an empty file is a failed
// read. A rewrite whose read fails is still the new original, so no
// later check sees it change; a read is owed instead. While the uplink
// can't be read, the previous upstreams are kept and reported stale
// ([ErrUpstreamsStale]) until a read works. A file or an uplink that
// reads but names no server keeps them too, the log says to set
// `dns.upstream`, and Problem reports [ErrNoSystemUpstream] (not
// unprotected) until a read names one again.
//
// How another program's write is taken back depends on how it was
// written. A file renamed over the path (as an atomic writer,
// dhclient-script's mv or NetworkManager do) was complete before it got
// the name: when the change events since the last read, and any that
// came while it was read (each one makes the watch read the file again),
// are renames into the path only, it is taken at once (lost events, an
// inotify queue overflow, count as a write). Any other write is read only once
// it has settled: the file stays the same, with no change event, for
// 500 ms, and a settle never runs past 2 s from its start, so a writer
// that never goes quiet (another program fighting over the file) is
// taken back anyway. That covers a write into the file in place, and a
// new file created at the path (`rm` then `cat >`, an editor or install
// writing a new file): it is created at the open, before its first byte,
// and the creation's event comes then. Some writers truncate
// the file and then append a line at a time (the example script of
// busybox udhcpc before 1.22, which later versions replaced with a
// temporary file and a mv, and copies of it that distributions still
// ship); `cat >` in dhcpcd's hooks truncates and writes through one
// open, with one close, so only the poll can catch that file empty.
// Taking a file before its writer is done would rename the managed file
// over a half-written one, and the writer's later lines would land in
// the managed file, outside its original. Where it can't be told which
// way a file was written (no file at all; the poll, which has no event;
// a bind mount, where every write is in place, the node's own too; a
// change made after the take-over's write and before the file is read
// once the watch has started, whose event can't be told from the
// take-over's own: inotify merges another program's rename into the
// path with the take-over's when they are queued back to back, so the
// file is read once the watch has started, and anything but the node's
// own write is a change, a rename in the moment between the start and
// that read included), the write settles.
// Problem reports [ErrUnprotected] by one rule, with no model of how
// the other program writes, once the watch has seen the
// write: at once on a change event, within the 2 s poll otherwise (a
// change no event reports; we suspect that is every write in place on a
// bind mount, whose events go to the source file's own directory, not
// the watched /etc, but haven't verified it). From then on it reports
// while another program's file is in place, and for 4 s (the hold, twice
// the cap) after the node takes back another program's write, however it
// was taken. A program that writes the file again within 4.5 s of losing
// it (a settle and the hold), at any period, is reported for as long as
// it does; one write (a DHCP renewal) is reported for a few seconds, 6 s
// at most from when it is seen (the cap and the hold), and it may be in
// effect unreported for up to the poll's 2 s before that.
//
// Lines appended to the managed file are taken as another program's and
// join the original: an in-place writer that paused past the settle or
// the cap appends its later lines to the file that replaced its own, and
// a line appended by hand is kept for Restore, unless the original was a
// symlink: Restore puts the link back, and the appended lines go with
// the managed file. That is the backstop behind the settle, not a
// replacement for it: on its own it would read the truncated file first,
// telling and recording an empty original before the real one. A line
// written while the node rewrites the file is lost only when the
// rewrite can't see it: written in place through a file opened before
// the rewrite read the path again and written after the rename, it
// lands in the file the rename replaced (no read of the path sees a file
// open for writing that has no new byte yet), and so does a write
// between that read and the rename, or any write during a take-back
// past the cap, which doesn't read the path again (RESIDUAL-RISKS.md
// RR5). After a
// rewrite of the node's own in place (a bind mount) fails partway (no
// space, a quota, an I/O error), the file may end anywhere in the node's
// new content: empty, inside the header line, inside the original's
// lines. Until a rewrite succeeds, nothing is taken as appended; a file
// that is a prefix of the failed rewrite (empty included) is the node's
// own, not another program's write: it doesn't settle, isn't reported as
// another program's (the failure itself is, in Problem), and is retried
// on the poll, not on its own change events, so a write that keeps
// failing doesn't spin. The original is then the one the node holds, not
// what is left of it, and so is any file that still parses as managed;
// Restore puts back that original too. A rewrite that failed before its
// rename left the file as it was, and lines appended to it are still
// taken.
//
// Update reads the file under the same lock: over another program's
// write that may still be going on it only records the configuration,
// and the watch applies it with the settled file (a failure then shows
// in Problem, not in Update's error; [Deferred] says it waits). The first take-over, when the node starts, reads
// the file as it is, since nothing it wrote yet tells a write in
// progress from a finished one; the lines a writer appends after it are
// caught by the backstop, but a writer that writes through one open
// file loses what it writes after the take-over (RESIDUAL-RISKS.md RR5).
// Another program's write between the take-over's read and its write
// (a file renamed in, or a write in place) is not overwritten: the
// take-over writes nothing and tells nothing of what it read, and the
// settle of that write begins as the take-over returns, so Problem
// reports [ErrUnprotected] and [Deferred] says it waits from the start;
// the watch settles that write and takes it back, and its servers are told against
// the take-over's read (or, when the node started untold, as its first
// good read). Update over a file changed since its read leaves its
// configuration to the watch the same way ([Deferred] says so).
//
// An empty /etc/resolv.conf can be a valid configuration (the resolver
// then asks the local host), so one that stays empty through the settle
// is the new original: it names no server, keeps the previous upstreams
// ([ErrNoSystemUpstream]), and Restore puts it back empty. That differs
// from resolved's uplink, which is never written empty. While the first
// read is owed, a managed file whose original was a link reads the
// link's target, and there an empty target is no read: the managed file
// keeps an empty original and a missing one alike, so recording it would
// end the retries for good.
//
// # macOS: configd's dynamic store
//
// The resolver configuration lives in configd's dynamic store, per
// network service: State:/Network/Service/<id>/DNS (what DHCP or a VPN
// published) and, where DNS servers were set by hand,
// Setup:/Network/Service/<id>/DNS, which wins over it. The store is
// driven through /usr/sbin/scutil's command language: pure Go, no
// SystemConfiguration framework (cgo).
//
// The resolver is published as a network service of the node's own
// (State:/Network/Service/<thinkpol's fixed id>/DNS): the resolver's
// addresses, an empty supplemental match domain and a search order ahead
// of the services' (100000, configd's default being 200000), which
// configd turns into an additional default resolver, unscoped, asked
// first. The service has no IPv4 or IPv6 entity on purpose: configd
// copies an entity's interface onto the service's resolver, and
// mDNSResponder sends to an interface's resolver bound to that interface
// (IP_BOUND_IF), which can't reach the overlay address, which only the
// utun routes: a resolver published on a physical interface's service
// gets no query at all. What the OS sends to the overlay address comes back out of
// the utun; the router writes it back in (router.Table.ReflectLocal).
//
// Failing closed, every active service's (one with an IPv4 or IPv6
// state) State: DNS key is overridden with the resolver and the search
// domains too, so the services' own resolvers (asked after the node's, or
// for questions scoped to an interface) lead nowhere else. The node's own
// service is published after the overrides and removed before they are
// put back, and every write is read back: a write the store took
// differently is no override. Setup: keys, configd's copy of the network
// preferences, republished from them whenever they change, are never
// written: a service with DNS set by hand keeps it as a fallback, which
// is `dns_not_protected`.
//
// The originals are kept in the store itself
// (State:/Network/thinkpol/DNS), which, like the overrides, lives until
// the machine restarts: a node that crashed puts them back at its next
// start ([RestoreSystem]), and a reboot has the system publish its own
// again. An original scutil can't set back as it was (nested values,
// values with spaces or quotes) is overridden all the same and put back
// by removing its key, so the system publishes its own again (State: at
// the next DHCP renewal or network change, Setup: when the network
// settings are saved again or at reboot): no DNS meanwhile, never a leak.
// A service that goes away or goes inactive gets its original back.
//
// The store is checked whenever configd notifies a change of the
// services' keys or the global IPv4 and IPv6 keys (a long-lived `scutil`
// running `n.watch`; a burst of notifications settles for 100 ms into one
// check), and every 30 s anyway; every 2 s while the store can't be
// watched. What the system published over an override (DHCP renewing, a
// new network, settings edited) is taken as the new original and
// overridden again, and the primary service's servers (set by hand, else
// published, the originals where overridden) become the domestic
// upstream. A failed read of them keeps the last ones (warned once) and
// makes the health say `dns_upstreams_stale`. No primary service
// (offline) empties them; with `dns.upstream` set they aren't read at all.
//
// Supplemental resolvers of other software (another VPN's per-domain DNS
// or its own default, /etc/resolver files) still take the names under
// their domains: that is `dns_not_protected`. iCloud Private Relay and
// encrypted-DNS profiles bypass the system resolver altogether, and
// nothing here sees them.
//
// # Windows
//
// It is one rule of the Name Resolution Policy Table (NRPT) under a registry
// key of thinkpol's own: every name, or in a Supplemental configuration those
// under the space's zones, goes to the resolver's overlay addresses. The DNS
// client's cache is flushed after each change, and the rule is written again
// when a check, every 30 s, doesn't find it as it was. No other program's rule
// is read or changed: one for a domain of its own is more specific, and with
// every name through the node the leak guard refuses what it asks for past the
// tunnel.
//
// The rule is for programs that ask Windows. One that reads the adapters'
// resolvers and asks them itself (nslookup) is refused by the leak guard, and
// gets no answer (RR85). Short names aren't tried under the space's domain:
// Windows has no search list that ends with the rule.
//
// The rule outlives a crash, but not a restart of Windows. Until
// [RestoreSystem] removes it (the next start, or rollback), its names ask an
// address nobody has and fail.
//
// While Group Policy has a rule table of its own, Windows ignores every
// other rule, looked for at each check (RR83): [ErrNamesUnresolved] if
// Supplemental, [ErrUnprotected] if not, though the guard keeps the lookups
// from leaving: they fail.
//
// The system's own resolvers are the DNS servers of the adapters that are up
// and hold a default route, the lowest metric first. They are
// read again when a default route changes and at the check every 30 s.
//
// # Elsewhere
//
// Android has no [SetSystem]: it fails, and [SystemUpstreams] is not known. An app's VPN says
// where the phone asks, and that isn't an address of the node's sockets: there [Options.Net]
// has the server listen on a TCP/IP stack of the node's own (module mobile).
//
// # Reading back
//
// [Inspect] reads, for diagnostics (`thinkpol diag`), the resolvers the
// host uses as it reports them, changing nothing: on Linux /etc/resolv.conf
// (its servers, search domains and options, and whether it is the node's
// rewrite; the original's comment lines aren't read as servers) and,
// while it runs, systemd-resolved's servers and domains per link and
// global, over D-Bus with the caller's context (no system bus socket is
// no resolved, not a failure): the domains as resolved reports them, "~"
// before a routing-only one, and a server address it can't read makes
// the source unreadable. On macOS `scutil --dns` (run like every scutil
// call here, through one runner), configd's resolvers as mDNSResponder
// uses them, scoped ones apart, with their match domains, interface,
// order, flags and reach. A `scutil --dns` line it can't place makes the
// listing unreadable, naming the line. The scutil parser is tested on
// listings a Mac printed (testdata/scutil/recorded-*, sanitized), and on
// built ones for what no device has printed. On Windows the name rules, the
// Group Policy ones and each adapter's servers.
//
// # Protection is checked, never assumed
//
// [System.Problem] says why names may still be resolved outside the
// node's resolver ([ErrUnprotected]), and [Unprotected] reads it: any
// problem the OS adapter reports without naming it counts as unprotected,
// and only a problem whose every part is [ErrUpstreamsStale],
// [ErrNoSystemUpstream] or [ErrNamesUnresolved] doesn't. In
// systemd-resolved, a domain on another link or a global one (search or
// routing, where there are servers to send its names to) beats the TUN's
// `~.` for the names under it, and another `~.` shares every name;
// NetworkManager adds `~.` to the connection with the default route. The
// links are checked at setup and every 5 s. Any such domain, a rewrite of
// resolv.conf that fails, on macOS an override that doesn't hold, a
// service with DNS set by hand or another software's resolver, or a
// failure to point the OS at all (retried by the agent on its retry
// timer) makes the device's health say `dns_not_protected`, and
// `thinkpol connect` returns an error saying so while the tunnel stays
// up.
//
// A problem names its causes, and [Causes] reads them: short texts for a
// person, each one thing to fix, which the status shows beside
// `dns_not_protected` and `connect` after its error. Every cause that
// applies is named, not the first. On macOS: `DNS set by hand on
// "Wi-Fi"` (a service by its name in the network settings, else "a
// network service"), `another resolver takes names under corp.example
// ("Corp VPN")` or `... every name (...)` per source, /etc/resolver
// files as one, `the DNS override on "Wi-Fi" didn't hold`; on Linux:
// `systemd-resolved link eth1 has domain ~example.net` per link (global
// apart), `rewriting /etc/resolv.conf failed`, another program's
// resolv.conf; anywhere, `pointing the system's DNS at the node failed`.
// A cause holds no DNS server's address, only a service name (quoted,
// as Go quotes strings) or a link name, sanitized where they leave the
// service, and match domains (the first three, each cut to 64 bytes, then
// how many more; a reverse zone names a range, not a server); the detail
// for the log may say more
// (on Linux, every domain). A check that fails part way names that
// failure, not what an earlier check found, and a service whose name
// can't be read for a check keeps the name read before. An unprotected
// part that names none adds [CauseUnnamed], beside the named ones. An
// Update that fails is reported beside what the configuration still says
// of itself ([PointingFailedBeside]), so [ErrUpstreamsStale]
// (`dns_upstreams_stale`) may stand beside a failed Update's causes.
//
// # Nothing is logged about a query
//
// Names and answers never reach a log or the disk (docs/design/security.md "Node
// safety"): [Options.Log] gets failures to listen and a change of the first
// upstream, and the resolver keeps figures only: [Server.Counters], and how
// many of the last minute's queries got no answer.
package dns
