// Package netcfg configures the host side of the overlay: interface
// addresses, MTU, link state, routes (in any table, unicast, throw or
// unreachable, or scoped to an interface on macOS) and policy rules, which
// route-table enforcement of routing rules builds on (package routetable).
// [Configurator] is the port (contract in its doc); [New] returns the
// adapter for this OS, one file per OS. Android never has one: its
// VpnService sets addresses and routes.
//
// Every configurator works for an [Owner] (overlay, supervisor, route
// table, and macOS's direct sites), one live configurator per owner and network namespace, and
// owns what it adds: it never changes or removes anyone else's routes,
// and a route with the identity of someone else's fails with
// [ErrConflict]. [Clear] removes what a dead configurator of an owner
// left (a crash), by taking the owner's place and closing it with nothing
// applied; [ClearWith] runs what else only that place makes safe to touch
// (the route table's leak guard) before closing it, and nothing at all
// when the place can't be taken, since it may be a live owner's.
//
// # Linux
//
// The Linux adapter speaks netlink, can work on another network namespace
// ([NewInNamespace]), tags routes and rules with the owner's route
// protocol ([Owner.RouteProtocol]: 84, 85, 86), and holds an exclusive
// flock per namespace and owner under [LockDir], so routes and rules with
// its protocol that it finds are a dead predecessor's. Rules go in after
// the routes they lead to, and leave before. The adapter reads rules from
// a raw RTM_GETRULE dump, the reader [Inspect] uses, because
// vishvananda/netlink's dump drops a rule's action. A rule with the
// owner's protocol counts as a wanted [Rule] only when its family,
// priority, table, selectors ([Rule] has them) and the invert and
// suppress_prefixlength 0 flags match, and it is a plain lookup: no other
// selector, no partial mark mask, no other action (a rule turned into a
// blackhole is not the owner's lookup). Any other such rule is deleted and
// the wanted one added. A rule dump that spans several reads can repeat or
// skip a rule without the kernel flagging it (dumpRules says how), so the
// adapter takes rule dumps, a few milliseconds apart, until two in a row
// agree, and still decides once per distinct message, never deleting one
// twice. Two dumps can still agree and both be wrong, given changes in
// step with them (RR55). Rules someone keeps changing through all five
// dumps fail Apply, before it changes anything, and Survey; their caller
// retries (route-table enforcement every 5 s). When the check of the rules
// an Apply just added meets such churn it is skipped and the adds stand,
// but only once a check has seen the kernel keep the owner's protocol on
// rules; before that the churn fails the Apply too, since on a kernel that
// drops the protocol unjudged rules would stay, no one's, until reboot.
// Close needs no two dumps that agree: it deletes the owner's rules from
// single dumps until two in a row show none (or, at the last dump, one).
// Each kind Close removes stands alone: whatever happens to the rules, it
// goes on with the routes; a failure to list the owner's routes skips
// only the route deletes, and one to dump the addresses only the addresses
// and interfaces. Every failure is returned. Rules and routes Close
// leaves carry the owner's protocol, so the owner's next configurator (or
// [Clear]) removes them, as after a crash. Addresses carry no protocol and
// the record of what was added and changed lives only in memory: an
// address Close leaves, and an MTU or up state it doesn't restore, stay
// until the interface goes, since a later configurator takes such an
// address as there already, used but not owned, and finds the interface
// as it wants it.
// What was set on an interface is recorded by its index and kernel name,
// under the name the config gives: an Apply that finds the same index
// under that name takes the kernel name afresh (kept when the Apply
// fails), and one that finds it
// under another of the interface's names (the kernel name or an altname)
// moves the record there while the kernel name is the recorded one, so
// the interface counts as leaving the config only when no name it wants
// resolves to it. Found under another name with another kernel name, the
// index may belong to a new interface (macOS reuses a freed index), and
// the record is dropped without restoring anything; so a rename that a
// config naming the interface by another name re-finds keeps what was set
// too. An MTU or up state is restored on the interface at the recorded
// index, and only while it has the recorded kernel name: one the config
// names by an altname is restored like any other, but a rename the
// configurator never re-finds can't be told from a new interface at a
// reused index, and keeps what was set.
// Rules are added and deleted with raw RTM_NEWRULE and RTM_DELRULE
// messages on one socket opened in the namespace at construction. An add's
// undo sends the same message as a delete; a delete sends the dumped
// message back, and its undo adds it again, action and all. The kernel
// deletes the first rule in its list that matches every field a delete
// carries (action, protocol, priority, table, the selectors set) but takes
// a selector the message lacks as any value and ignores the invert flag,
// so an earlier rule of the owner's with the same fields and more
// selectors can go in its place (RR54). A rule keeps its protocol only
// since Linux 4.17: the adapter checks that the rules it added came back
// carrying it, and on an older kernel deletes them and fails with
// errors.ErrUnsupported rather than leave rules it can't tell from anyone
// else's. It also fails when one it added doesn't read back as added (an
// attribute the kernel reports that the reader doesn't know, or the rule
// changed or deleted meanwhile), rather than replace that rule on every
// Apply. A kernel without IPv6 policy rules has none to read. Scoped
// routes are refused (errors.ErrUnsupported): Linux sockets bypass the
// tunnel by their mark instead.
//
// # macOS
//
// The macOS adapter (overlay and route table only) owns routes through a
// routing socket: PF_ROUTE messages for changes, sysctl RIB dumps parsed
// with golang.org/x/net/route, interface ioctls (and ifconfig(8) to remove
// an IPv6 address, whose ioctl's struct size isn't stable across
// releases). macOS has no route metrics, tables, throw routes or policy
// rules, and the OS's default routes stay as they are: a Config with any
// of them, or with a default route, fails with errors.ErrUnsupported.
//
// Each route an owner adds carries RTF_PROTO2 and is listed in its
// owner's record (<owner>.routes) next to the owner's lock (<owner>.lock)
// in [LockDir], /private/var/db/thinkpol/netcfg. Both are needed: other
// software uses the protocol flags too (RTF_PROTO1 is common among VPN
// clients, RTF_PROTO3 is the kernel's mark on cloned routes), so a route
// is an owner's only if it carries the flag and its record names it. The
// directory is opened like the agent's lock, through package trusteddir
// (made if missing; it and every directory above it checked), since the
// record decides which routes are deleted; every record is read and
// written relative to the directory's descriptor. The record is written
// ahead of every change: every route an Apply may add is recorded before
// any is added, so a crash halfway leaves none unrecorded, and it is
// rewritten after each Apply and Close. A record carries the boot session
// it was written in ([trusteddir.BootSession], kern.bootsessionuuid): the
// directory outlives a reboot and the routes don't, so a record of an
// earlier boot owns nothing (the records are void after a reboot, like
// the routes). A corrupt record (no boot line, a line that isn't an
// identity, not a regular file, a symlink) says nothing of which routes
// are its owner's, so it owns nothing: to every other owner its routes
// count as foreign, which none removes or changes. Only its own owner
// moves it, at start and under its lock: renamed
// <owner>.routes.corrupt-<boot session>, so the owner's configurator
// starts (removing an earlier set-aside entry of the other kind, file or
// empty directory, that renameat(2) won't replace); its set-aside
// records of earlier boots are removed then. Another owner's corrupt
// record is left where it is, never touched: its owner sets it aside at
// its next start, or, still running, rewrites it at its next change (its
// own routes it knows from memory, and removes at Close). There is no
// darwin supervisor, so a corrupt supervisor.routes is never set aside:
// it is reported in place until someone removes it or the Mac reboots.
// Only a person makes one on a Mac; the report says where it is, and
// skipping the owner instead would also change what a valid one means
// (its routes from thinkpol's to foreign).
// [Survey.CorruptRecords] reports this boot's corrupt records, set aside
// or in place, each with why it is corrupt and when it was last written,
// for as long as they are there. One whose content proves nothing of its
// boot (no boot line, not a regular file, a symlink) and was last written
// before this boot (kern.boottime) goes unreported (and is set aside if
// its owner starts), since what it named went with that boot: it leaves
// no trace but the file, no log line and no health problem. One whose
// boot line names this boot is reported whatever its mtime.
// [Survey.UnownedRoutes] counts the routes with routeFlag that no record
// names: with a corrupt record, the routes it named. An owner already
// running when its record was corrupted in place still removes its own;
// the rest (a dead owner's, or a set-aside record's: its owner restarted
// owning nothing) stay until reboot or until someone removes them, unless
// they went with their owner's interface (the overlay's go with its
// utun). Any other failure to read a record is an error, not an empty
// record.
//
// A route's identity is its destination and, if scoped (RTF_IFSCOPE,
// route(8)'s -ifscope: only sockets bound to the interface use it), its
// interface, recorded by index; a scoped route never shares an identity
// with an unscoped one. A route of ours that must lead elsewhere (a new
// gateway after a network change) is changed in place (RTM_CHANGE), so
// traffic never falls through to the next route meanwhile; where the
// kernel refuses, it is deleted and added. A point-to-point interface (a
// utun) routes only its peer address, so the adapter routes the networks
// of its addresses into it as their two halves ([ConnectedRoutes]),
// owned like any other route, leaving room for a route of the whole
// network behind them (the route table's reject route, which outlives the
// utun).
//
// [Survey] on macOS reports the interfaces' subnets (the kernel's cloning
// routes for their addresses, [Survey.OnLink]), the unscoped usable
// default routes no owner added ([Survey.Defaults]: the primary service's,
// which macOS keeps unscoped), every other unscoped route no owner added
// that could take traffic ahead of the tunnel ([Survey.Routes]), and the
// identities foreign routes hold ([Survey.Held], [Survey.HeldScoped]),
// which owners' routes must not take. Loopback's routes, reject and
// blackhole routes, the kernel's clones, local and broadcast entries and
// ICMP redirects' host routes are left out of Routes. [DefaultInterface]
// asks the kernel for the default route's interface on each call
// (RTM_GET), for sockets bound to it. [PhysicalRoute], on every OS, is the best
// route to one address by an interface that isn't another VPN's: not a
// point-to-point one, and not one that holds a /1. Of theirs it takes the default
// route alone, where there is no other way, and never IPv6's on a network that has
// IPv4 alone. [Survey.Physical] is the same choice,
// for the scoped routes of the sockets bound to it.
//
// # Windows
//
// The Windows adapter (overlay and route table only) goes through winipcfg,
// one entry at a time, never one of its calls that replace a whole table.
// Its deciding half (winconfig.go) is built and tested on every desktop OS.
// What an owner has is told by the adapter, not a record: thinkpol's is the
// one with the GUID made from its name ([AdapterGUID]), every address on it
// is the overlay's and every route a program added there the route table's.
// The route table's routes on other adapters (direct destinations and
// endpoints, mode `tunnel`), by a gateway each, have a metric no one else
// gives a route (uplinkMetric), and are told by it. So Clear finds a dead
// agent's with no file to read: the adapter goes with its process, and its
// addresses and routes with it, but the routes on the others stay, harmless,
// until the next start, a rollback or a restart of Windows. Nothing else on
// another adapter is changed.
//
// Windows gives every adapter routes for multicast and 255.255.255.255, and
// ours has the lowest metric. So that programs still reach the local network,
// [Config.NoMulticast], for a node that carries no broadcasts, takes them off
// thinkpol's adapters, and an Apply without it puts them back. The one for
// 255.255.255.255 it only gives a metric after the others': Windows takes a
// packet to there for this machine's by that route of its own, and has no call
// to make it again. What is left is RR100.
//
// A Config with policy rules, a scoped or a reject route fails with
// errors.ErrUnsupported: Windows has none of them.
//
// The way out of the machine ([DefaultInterface], [Survey.Defaults]) is the
// default route with a gateway and the lowest metric, on an adapter with a
// carrier and no /1 route. One without a gateway is another VPN's, or a dialled
// connection's (PPPoE), taken when there is no other.
//
// The MTU is set for both families, IPv6's only from 1280, the least it can
// have. Every failure names the Windows call and its error number.
//
// # Reading back
//
// [Inspect] reads, for diagnostics (`thinkpol diag`), the routes and
// rules the owners hold as the kernel reports them, changing nothing and
// whether or not a configurator runs. On Linux that is every table's
// routes and both families' rules carrying an owner's protocol (84 to
// 86), with the kernel's own table numbers, metrics and types; a rule
// with a selector netcfg never sets is shown as far as [HostRule] goes and
// flagged. On macOS it is the routes carrying RTF_PROTO2 that an owner's
// record names, as the routing table holds them, reading the records
// without making LockDir or taking a lock; macOS has no rules. On Windows it
// is the routes programs added to thinkpol's adapter. Where
// netcfg has no adapter, both lists are unreadable.
//
// # Watching
//
// [Configurator.Watch] signals, coalesced, the events that may call for
// an Apply. On Linux (rtnetlink): a link that came, went or changed flags
// (a TUN going down takes its routes along without a word for IPv4), an
// on-link route of the kernel's in main that came or went, a main-table
// default route of no owner that came or went, a route of this owner
// deleted, and a rule with this owner's protocol added or deleted (one
// added beside the owner's own, which the next Apply removes); a rule
// event that can't be read counts, another protocol's rule never does.
// The owner's own rule adds count as well, so an Apply that adds rules
// while a watch runs brings one more, which finds nothing to do (an
// Apply's own deletes did so already). On macOS (the routing socket): an interface or its
// addresses changed, an unscoped route came, went or changed (but for
// thinkpol's own adds), and a scoped route of thinkpol's went; the
// kernel's clones never count. A lost burst (ENOBUFS) signals too.
//
// On Windows (iphlpapi's notifications): an interface or an address changed, a
// route came, went or changed, but for the adds to thinkpol's own adapter; of
// those only Windows' routes for multicast and 255.255.255.255 count.
//
// The adapters count the events they signal for, by kind and before
// coalescing ([EventCounter], [WatchEvents]: links, addresses, routes,
// own routes, rules, lost), so a device can say what drives its owner's
// re-applies; own routes (a route of thinkpol's gone, or changed in place
// on macOS) are the echo of thinkpol's own writes or other software
// removing its routes, which the event doesn't tell apart.
package netcfg
