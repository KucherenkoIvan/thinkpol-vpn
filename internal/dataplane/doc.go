// Package dataplane is the engine: [Engine] runs one space's data plane in
// process (router, rules, wg, path and transport under it), configured by
// one [Engine.Apply] per map. Its subpackages (tun, router, rules, wg,
// path, transport, netcfg, nsthread, firewall, egress, ipstack, dns, blobs) are
// plain ports and adapters with no DDD aggregates.
//
// OS specifics are per-OS files inside each subpackage. Everything here is
// pure Go, and everything but tun, egress and firewall builds for Android.
//
// # Engine and agent
//
// The engine is in-process wiring only. It owns the ports it drives,
// holding only what it means: the overlay interface's configuration
// ([InterfaceConfigurator]), the route table's want and status
// ([RouteTable]) and what the resolver serves ([Resolver]). netcfg,
// routetable and dns know nothing of them; the agent adapts them and does
// everything else around the engine (package agent; docs/design/overlay.md "Node agent").
// So the engine's own files (this directory's, tests aside, which
// may drive real adapters) import none of dataplane/netcfg,
// dataplane/routetable, dataplane/dns and dataplane/tun, and nothing here
// imports the agent; depguard enforces both.
//
// # The last Apply's steps
//
// Each Apply records its steps as they end ([Engine.LastApply], for `thinkpol
// diag`): the section read ("section"), the rules compiled ("rules"), with
// a route table the direct routes taken out first ("route_table_shrink"),
// the revocations ("removals"), the overlay interface ("interface", where
// the engine has one), the WireGuard devices ("devices"), the router's table
// ("router") and the route table's final set ("route_table"), each with its
// time from the end of the one before, failed or not, and the step the
// Apply failed at, as Status.LastApplyError. A section that can't run here
// ends after its revocations. Re-compiling the rules outside an Apply
// (SetRules) records nothing.
//
// # Machines that ask to join
//
// A place in the section ([netmap.Place]) becomes an inbound credential whose
// identity says so (transport.Identity.Place), in the same table as the links',
// so a supervisor passes such a connection on and a wrong or ended secret gets the
// camouflage like anyone's. It has no link budget and no route. The path layer
// takes nothing but a join request from it (package path, "Machines that ask to join");
// the engine keeps the first request at each place in memory ([Engine.Waiting]) and
// answers from the section alone: by the place, or, when a map has made the place's
// id a peer too, by whether the peer has the asking machine's key. That answer has
// the peer's own secret for the same transport, sealed to its key: who has the
// link can read what passes at the place. A map that changes a place's answer
// makes the engine close the machine's connection, and the machine asks again.
//
// The place is over once the peer tells the version of a map it runs, which the
// engine that only fetches the first map doesn't. The engine then answers nobody there and
// drops the place's secret ([Engine.DropExpired]). It remembers so in memory: after a
// restart the place counts until the peer's next probe.
//
// [AskToJoin] is the machine's end; package jointest has a server for its tests.
//
// # The overlay's MTU
//
// Each link's budget ([LinkBudgets]) is what it leaves after the
// transport, the path header and WireGuard, on the network MTU under it.
// For a datagram transport that is the map's for the link, else the
// transport's default (transport.LinkMTUDefaulter: 1460 for udp), else
// [DefaultLinkMTU], and no more than the transport's own cap
// (transport.SendMTULimiter: udp's max_send_mtu); a stream transport (reality), whose packets TCP
// segments to fit the path, is always budgeted on [DefaultLinkMTU], so a
// link MTU never lowers it. A link MTU is in IPv6 terms, the largest IPv6 packet the network carries:
// links are budgeted as IPv6 whatever their endpoint's family, so the two
// ends agree (1280 for unshaped udp, 1370 for reality), and an IPv4 path
// MTU, as a ping measures it, is 20 less than the link MTU that fits it.
// No link MTU below [MinLinkMTU] is accepted. The engine runs the overlay
// at the smallest budget of the links that carry traffic (each adjacent
// node's active link), starting from [LinkBudgets.Initial] (the
// links' first endpoints and the links it accepts): a smaller budget
// applies as soon as traffic moves to its link, a larger one only once it
// has held for [EngineConfig.MTURaiseHold], and with no link carrying
// traffic the MTU stays. An Apply never raises it; a change applies the
// last section that applied whole again at the new MTU ([StepMTU] in
// logs, not an Apply), retried with a backoff if it fails. A relay drops
// and counts the packets too long for its next link
// (path.Counters.TooLarge), as a link does what its transport refuses. A
// link that leaves less than [MinOverlayMTU] is skipped rather than
// holding the node back. Where the MTU is below IPv6's minimum of 1280
// ([MinIPv6MTU]), the overlay carries IPv4 only and the node's status
// says so (Status.IPv6Off).
//
// A relay drops what is too long for its next link without a word back, and
// a node can't see the links beyond its own. So the map names the smallest
// budget of the servers' links further on the node's paths
// (netmap.NodeSettings.MaxOverlayMTU), and the overlay never runs above it.
// Devices' links further on aren't counted: a relayed non-TCP packet above
// the smaller MTU of two devices is lost (RESIDUAL-RISKS.md RR72).
//
// # The overlay interface after a link event
//
// Linux drops a TUN's IPv6 addresses when its link goes down, and
// something may change its MTU meanwhile. So the engine re-applies the
// TUN's addresses and MTU whenever its link comes up again (the TUN's own
// link events, debounced), not only with the next map, which may be far
// off; a link that is down is left down, and a failed re-apply is retried
// while the link stays up. Status.InterfaceReapplies counts them.
//
//archcheck:ports-only the packet path is plain ports and adapters (docs/design/control-plane.md, "Kernel usage")
package dataplane
