// Package host binds what the agent needs of the machine to its route table, firewall,
// interfaces and resolvers (packages routetable, firewall, netcfg and dns), which know
// nothing of the agent: their types, marks and rules stay in here.
//
// [KillSwitch] and [Machine] are the use cases' ports. A data plane runs on a [Network],
// which adapts the rest to the engine's ports and adds what only an adapter means, such as
// the resolver's direct upstreams, which the route table keeps reachable. [Namespace] and
// [Device] are the OS's own functions, from cmd/thinkpol.
//
// # The kill switch
//
// A device's kill switch ([KillSwitch], on package firewall's) is
// kept by the goroutine that runs the node, never by the route table: it
// outlives a disconnect, a stop and a crash. When it is in place and what goes past it is
// package domain's; [KillSwitch.Hold] puts that as [firewall.KillSwitchRules], with what
// only this package knows: the links' mark and, once the tunnel may be used, the TUN, the
// direct destinations and upstreams the route table exempts (routetable.GuardFor of the
// last Want) and the p2p links' addresses.
//
// When: as the node begins, before anything else is done to the host (a crashed or stopped
// run's rules are narrowed to the down shape, or removed if not meant); at every turn of
// the node's loop, before a caller hears back, so the Status it reads then is the kill
// switch after the change; and at every 10 s tick (a
// re-apply checks it is whole, and on Linux renews the direct destinations,
// which expire 30 s after the last one; an apply between ticks can push the
// next re-apply a tick later, so they are renewed, and a change from outside
// repaired, at most about 15 s apart, and a node loop stalled for about 15 s
// lets them expire; a lab node may shorten the tick,
// [Device.KillSwitchReapply], and the
// expiry becomes three ticks, 30 s by default). Only its two toggles return a failure to put it
// (domain.KillSwitchNotEnforcedError; the toggle stays).
//
// The node returning leaves the kill switch that holds, narrowed as without a data plane,
// and warns so whenever rules are in place, an apply that put them
// there but failed ([firewall.ErrKillSwitchInPlace]) included. Only a
// deliberate disconnect with the toggle off (or no crash posture), a start
// that comes up so, a quit, `rollback` or `service uninstall`
// removes it. A start that fails at once serves the local API for
// milliseconds, so there the way out is `sudo thinkpol rollback`: under the host lock, the
// boot's connect choice recorded down, then the agent's start-time cleanup, the kill
// switch with it; the member choosing no tunnel over failing closed. A map that asks a member's machine to serve leaves a
// previous run's kill switch alone; until the node applies it, the
// status says it isn't applied yet (`not_applied`, which the health leaves
// to the start). A failure is logged, retried at the next turn or within 10
// s (a pf skip or flush on macOS, [firewall.ErrKillSwitchOverridden], with the same
// rules asked, only at the first turn at least half that period after the
// attempt, at worst about 15 s later; the stop and a toggle apply at once),
// and in the status (health `kill_switch_not_enforced`,
// or `kill_switch_unsupported` where the OS can't hold it); it never fails a
// connect. A server has none, and removes at its start what a device run on
// the host left: it would refuse the server's traffic.
//
// # What else is on the host
//
// What else a node changes on the host, each owned so that a crashed run's
// is found and undone or taken over at the next start:
//
//   - Locks, recorded nowhere else: the agent's lock, netcfg's
//     owner locks and the local API's lock next to its socket. On Linux
//     they are under /run (/run/thinkpol, /run/thinkpol-api), a tmpfs; on
//     macOS, which has none, under /private/var/db (thinkpol,
//     thinkpol-api), on disk; on Windows under %ProgramData%\thinkpol\run.
//   - Under the service (-service), a device's connect choice for
//     the boot (agent.ConnectRecordFile), next to the agent's lock,
//     stamped with the boot session; `thinkpol rollback` writes it too.
//   - On macOS, records under /private/var/db/thinkpol: netcfg's route
//     records (netcfg/<owner>.routes, next to <owner>.lock), which list
//     the routes it added, the link endpoints' addresses among them, and
//     the leak guard's and the kill switch's pf enable references
//     (pf-guard.token, pf-killswitch.token). They outlive
//     a crash on purpose, and are stamped with the boot session, so a
//     record of an earlier boot owns nothing. A corrupt route record is
//     set aside by its owner at start, as <owner>.routes.corrupt-<boot
//     session>, and removed at its first start in a later boot; another
//     owner's is reported in place, never touched (its owner sets it
//     aside at its next start or, still running, rewrites it at its next
//     change). Health `route_records_corrupt` while a corrupt record is
//     seen and routes no record names are left.
//   - Routes and policy rules (packages routetable and netcfg), and the
//     leak guard: an nftables table on Linux; a pf anchor and an enable
//     reference on macOS; filters of the Windows Filtering Platform, which
//     a restart clears too (package firewall).
//   - A device's kill switch: an nftables table on Linux; a pf anchor and
//     an enable reference (its record pf-killswitch.token, next to the
//     guard's) on macOS; filters of the Windows Filtering Platform
//     (package firewall). It outlives a crash and a stop on purpose.
//   - The OS's resolver configuration (package dns): on Linux
//     systemd-resolved's link for the TUN, or /etc/resolv.conf rewritten
//     with the overlay resolver's addresses and the space's zone, the
//     original kept inside the file and put back when the device
//     disconnects or stops; on macOS overrides in configd's in-memory
//     store, the originals kept there; on Windows a name rule in the
//     registry, for every name, which a restart clears too. In mode
//     lan only a
//     resolver for the space's names: resolved's routing-only domain on
//     the TUN, the node's own service in configd's store, or on Windows a
//     name rule in the registry; nothing else is overridden, and no
//     dns_not_protected is raised.
//   - On Windows, wintun.dll beside the binary, which stays, and while connected a
//     rule in Windows' firewall that lets the space's devices in (package firewall).
//   - On a server, the supervisor's nftables tables and the forwarding it
//     turned on, recorded in /run/thinkpol (package supervisor).
package host
