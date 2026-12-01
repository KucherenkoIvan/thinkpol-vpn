# thinkpol-vpn — Routing design

Routing: the rule list, the route table, DNS and the lists. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Routing rules and DNS

An ordered rule list; first match wins:

```
domain-suffix:example.ru  → direct
geoip:ru                  → direct
geosite:youtube           → chain:de
default                   → chain:ru-nl
```

Actions: `direct`, `chain:<name>`, `block`. Matchers by address (`local`, `cidr:`, `geoip:`), by name (`domain:`, `domain-suffix:`, `geosite:`, enforced by DNS and, later, userspace mode), and `default`. GeoIP alone misroutes CDNs (foreign services on domestic IPs and vice versa), so the rule format supports domains from day one even though enforcement comes later.

The space's default list lives in the signed map, in each device's section, with the chains it names and what the presets are built from (a domestic list and a chain). Each device can override it locally (the "what goes through the tunnel" switch): a base, the space's rules or a preset (**everything**, **all but domestic**), with the device's own rules ahead of it.

**Nothing unknown widens what goes direct.** The space's overlay networks are decided by peers, before any rule. A preset the map can't build fails closed, never back to the space's rules. A rule whose addresses aren't known (a list not fetched yet, a matcher the node doesn't know) matches nothing and, unless it was a `direct` rule itself, turns off the `direct` rules after it; an unknown action, or a chain that can't carry traffic, blocks; a destination no rule matches is blocked. The exception: a section without rules, or with rules its node can't read, routes nothing outside the overlay into the tunnel (RR28).

**Chains in use at the same time end at different exits.** WireGuard holds one session per exit and the path layer sends each exit's packets along one path at a time, so two chains to the same exit can't both carry traffic: they are alternatives, which a hop group expresses better. The map builder rejects a rule set that uses two chains ending at the same exit.

Two ways to enforce the same rules:

| Mode | How | Matches |
|---|---|---|
| **Route table** (first) | Install `direct` IP ranges as OS routes to the physical gateway, everything else into TUN | IP only (`geoip`, `cidr`); domain rules are skipped with a warning |
| **Userspace** (later) | Everything enters TUN; a userspace TCP/IP stack opens each connection itself, `direct` or tunneled | IP, domain (DNS interception, SNI), per app |

## Route table

What route-table mode guarantees on every OS:

- **Only the rules decide what bypasses the tunnel**: the direct destinations and the links' own endpoints. No route another party adds (DHCP classless routes, TunnelVision; a public subnet declared on-link, LocalNet; another VPN's) takes tunnelled traffic around the tunnel. A local network is trusted only where it lies inside the local ranges *and* the rules send it direct; hosts on a public on-link LAN go through the tunnel. macOS, which has no policy routing, can only shadow foreign routes, after a debounce (about 5 s while the routes fail, more while retries keep failing), and never a host route (RR22, RR23); a dead owner's routes that a corrupt route record named stay until reboot (RR53).
- **The links bypass the tunnel by their sockets**, and their endpoints are routed around it too, so a link never loops into its own tunnel, and nothing names the gateway where the OS lets us avoid it: roaming needs no change.
- **What the TUN can't take is refused**, not sent around the tunnel: IPv6 when the overlay doesn't carry it, and the overlay's own networks always. While the TUN is down IPv6 stays refused, but IPv4 follows the physical default route for a debounce first, about 5 s while the routes fail, more while retries keep failing (RR19), and after a crash until the next start (RR18).
- **Direct shrinks before the router changes and grows after**, so a rule change never sends a tunnelled destination direct; a failed shrink falls back to nothing direct; if that fails too, the old routes stay and IPv4 to the dropped destinations goes direct until an Apply works (RR14). The IPv6 leak guard is never wider than the routes in place nor than the rules: while an Apply fails it exempts only what both the old and the new Want exempt (direct set, endpoints and DNS upstreams), so where it is enforced the device's own IPv6 to dropped destinations is refused, and added ones wait for their routes. On Linux, IPv6 the device forwards follows the old routes (the guard hooks only the device's own output); on macOS pf probably refuses it too, unverified (TP-096).
- **Everything installed is ours by mark and record**, so a restart after a crash takes it over, a stop removes it, and nothing of other software is touched.
- **Sockets the routing table can't hold** (bound to an interface, or routed by their source address) are the firewall's: the IPv6 leak guard confines them while connected; IPv4's are confined only while the kill switch is in place (on, or the crash posture), and leave by the physical interface otherwise (RR21).
- **The table is kept in place**: re-applied on every change of links, addresses or routes and periodically; health says when it isn't enforced.

These hold for the default, a node's `routes` `"all"`. A device whose `routes` is `"overlay"` gives them up for everything outside the overlay, below.

### Overlay-only routes

A device can join a space for its overlay alone, beside another VPN that keeps its full tunnel (an exit node: split defaults through its own interface; its own subnet inside 100.64.0.0/10), with the node setting `routes` `"overlay"` (owner, 2026-12-01: an explicit opt-in, option A; what `direct` means doesn't change; TP-296). Without it a device with no rules still lays the split routes over every address, and on macOS they outrank the other VPN's: about half of IPv4 would leave through the physical gateway around it, and global IPv6 would be refused.

- **Only the other nodes' addresses go into the TUN**, never the space's network: each node's IPv4 /32 and IPv6 /128 the map gives (a node added or removed by a map update adds or removes its routes), and the TUN's own addresses are host routes, so nothing routes the network into it. Another VPN's subnet inside the space's network (a mesh VPN's /16 inside 100.64.0.0/10) keeps its traffic, the addresses next to a node's included.
  - Linux: rule 5299 alone, an unconditional lookup of the tunnel's table, which holds a route into the TUN per node address with an unreachable route behind each (IPv6 ones only unreachable while the TUN doesn't carry IPv6). A lookup that finds no node address goes on to main; no rule 5298, 5300 or 5301. A dead TUN or a crash leaves the unreachable routes: node addresses are dropped, never sent elsewhere.
  - macOS: one host route per node address, into the utun, or a reject route while the utun is down or doesn't carry the family. A host route outranks every foreign route around it, so nothing is shadowed. The kernel holds one route per destination, so the reject can't sit behind the utun's route: the route table changes one into the other as the utun goes down and comes back, and a crash takes the utun's routes along, leaving the node addresses to the OS's routing (another VPN's exit) until the next start lays them again (RR68). A foreign route that holds a node address itself can't be outranked or taken: it is left in place and reported, `overlay_routes_ahead` (down).
- **Everything else is the OS's routing**, another VPN's included: the links to other nodes (their sockets are neither marked nor bound to the physical interface), DNS upstreams' queries, and whatever the rules would have sent anywhere. The map's rules, chains and the rule preset route nothing (status `routes: overlay only`; the preset's and the exits' problems aren't raised), and the start logs it once. A hostile network can steer that traffic (TunnelVision): it was never the space's to protect (RR68).
- **No kill switch, no IPv6 leak guard.** A kill switch would refuse everything outside the overlay: the node's own `kill_switch` true is refused with `"overlay"` (exit 78), turning it on is refused (`kill_switch_overlay_routes`), and the device file's stored "on" reads on but not enforced (`overlay_routes`, health `kill_switch_not_enforced`, degraded: a member asked for it and it isn't there; turning it off clears it). The crash posture holds nothing, and a crashed run's kill switch is removed at the start. The route table runs without the IPv6 guard, and a crashed run's guard is removed at the start: IPv6 is meant to go around the tunnel.
- **Health.** `route_table_not_enforced` keeps its meaning for the node addresses' routes (the TUN down: they are dropped). `policy_rules_ahead` counts, on Linux, the foreign rules ahead of rule 5299: another VPN's rules there (wg-quick's, for one) take a node address before the tunnel's lookup does, and while they do the overlay isn't protected (a dead TUN's unreachable routes are never reached); on macOS nothing. `exit_no_handshake` and the `rule_preset_*` problems aren't raised.
- **DNS.** `dns: true` stays allowed, and the default: the node's resolver answers the overlay's names, and resolves every other name direct, whatever the space's rules or preset say (they route nothing here, so a name they send to an exit or block would only fail). Its upstreams' sockets aren't bound to the physical interface. Another VPN that points the OS at its own resolver competes for it; `dns_not_protected` says when the node lost, and overlay names then don't resolve. `dns: false` leaves the OS's resolver to the other VPN, and overlay nodes are reached by address.

## DNS

**DNS is routing.** A resolver on the node's overlay address answers overlay names (`<device>.<space>.internal`; `.internal` is reserved for private use, so a space name can never shadow a real domain), sends `direct` names to a domestic upstream, and everything else through the tunnel to a resolver at the exit. So GeoIP isn't fed CDN answers from the wrong country, and names don't leak, but for the rows whose Breaks column names R4.

- **A name goes where its rule sends it**: the device's effective rule list read by name, with the same fail-closed rules as the route table. A name's rule picks only the upstream; the answer's addresses are routed by the address rules like any other. A tunnel-bound query leaves through the tunnel or not at all. A `direct` name aliased into a tunnel-bound one tells the domestic upstream its target (RR1).
- **Names stay inside the space.** Overlay names are in devices' sections only, so a server holds no member names, and a device names exactly the peers it has now. Nothing under `.internal` and no reverse name of the overlay is ever forwarded; forwarded queries carry none of the client's EDNS options.
- **Answers never cross routes**: they are cached per route and the cache is flushed on every map or rule change, so a direct upstream's answer is never served for a name that goes through the tunnel.
- **Upstreams.** An exit asks public resolvers, not the host's: on most clouds the host's sit on private or link-local addresses, which the worker's egress refuses, and widening it would open the provider's network, metadata services included, to every space. An upstream the egress refuses is reported, never silently dropped. A device whose resolver has no direct upstream to ask (none configured, none read from the OS), or whose OS names no DNS server now while the resolver keeps asking the previous ones, says so in health, `dns_no_upstream`, as well as in the log; not while the OS's resolvers are unknown (`dns_upstreams_stale` says that).
- **The OS resolves through the node while it is connected**, and gets its own configuration back when the device disconnects, stops or restarts after a crash. Where the OS can't be made to, it is never assumed: health and `thinkpol connect` say so while the tunnel stays up (RR2).
- **Nothing is logged about a query**: no names or answers in any log or on disk; the resolver keeps counters only.

## Lists

GeoIP lists are blobs the map references by content hash: one list per blob in a canonical encoding, so the same addresses always give the same hash. They are built from files the operator downloads (no third-party data lives in the repo) and travel between peers inside WireGuard: nodes never fetch from outside the network. A node uses a blob only once it matches the map, and replaces a list in use only once its successor is verified. Servers serve only blobs a signed map of their space listed, so they are no oracle beyond that set; the hashes themselves are visible to every holder of the envelope (RR45).
