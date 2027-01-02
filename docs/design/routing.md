# Routing

What goes where: the rules, the route table, DNS and the lists. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Routing rules and DNS

An ordered list of rules, of which the first that matches decides:

```
domain-suffix:example.org  → direct
geoip:home                 → direct
domain:video.example.net   → chain:far
default                    → chain:near-far
```

- **Actions:** `direct` (around the tunnel, by the device's own network), `chain:<name>` (through the space, out at the chain's last node) and `block`.
- **Matchers:** by address `local`, `cidr:` and `geoip:`; by name `domain:` and `domain-suffix:`; and `default`. Lists of addresses alone are often wrong about sites whose servers are spread over the world, so there are rules by name too.

The space's list is in the signed map, in each device's section, with the chains it names. A device can put its own **split tunnel** over it (`thinkpol split-tunnel`): the space's rules (`space`), everything but the local ranges into the tunnel (`off`), or that with the space's domestic list direct (`domestic-direct`). The member's own rules (`thinkpol address`) go ahead of all.

**Nothing unknown widens what goes direct.**

- Traffic to the space's own networks goes to its nodes, before any rule.
- A split tunnel that the map can't build blocks; it doesn't fall back to the space's rules.
- A rule whose addresses aren't known (a list that isn't there yet, a matcher the node doesn't know) matches nothing and, unless it is a `direct` rule itself, turns off the `direct` rules after it.
- An unknown action, or a chain that can't carry traffic, blocks. So does a destination that no rule matches.
- The exception is a section without rules, or with rules that its node can't read: then only the device's own rules send anything but the space's traffic into the tunnel (RR28).

**Chains in use at the same time end at different exit nodes,** because WireGuard holds one session per exit node, and its packets take one path at a time. The map builder refuses rules that use two chains to the same exit node. Several ways to one exit node are a chain with a group of nodes at a hop.

### On a phone

Android takes a VPN's routes only as it is made, and few of them. So the 500 largest `direct` ranges stay outside the VPN. Every other `direct` destination enters it, and [the app](../../mobile/internal/android/direct.go) opens the connection itself, outside the tunnel: TCP, UDP and pings, by the rules of the moment. There can be 1024 such TCP connections and 512 UDP ports and pings. A `direct` packet of another protocol, or one in fragments, is dropped, never sent through the tunnel.

### Sites by name

A connection has an address and no name, and several sites can share an address. So where a rule by name decides, the device's resolver answers with a **site address** that stands for that site on this device alone. A connection to it says which site it is for, and the first rule that matches the site's name or its real address decides. It works in mode `tunnel` on computers, and on phones. The mechanism is in [`sites`](../../internal/dataplane/sites/doc.go).

- **The addresses** are from 240.0.0.0/5 (on Windows 198.18.0.0/15) and 2001:2::/48. They always go to the tunnel's interface, and one that stands for nothing any more is refused.
- **Into a tunnel** the packets carry the site's real address.
- **On Linux the kernel takes a direct site around the tunnel,** at full speed, by an nftables table of its own. This needs Linux 5.2; on an older one rules by name decide no connection, and a member's own is refused (`names_unsupported`). A strict `rp_filter` drops the answers unless `src_valid_mark` is 1; the status says which `sysctl` to run.
- **On macOS, Windows and phones thinkpol opens a direct site's connections itself,** bound to the physical interface; on computers they come by a second TUN. A ping to such a site doesn't work on a computer.
- **When a rule changes,** open connections to the site end in a reset and are made anew the other way. A program that keeps the real address from before the rule goes by the rules for addresses until it asks again; browsers do that for as long as a page's connection is used.
- **Addresses aren't given out again soon:** not before all others were used and, after a restart, for 15 days (on Windows, whose range is small, 22 minutes). The device remembers up to 4096 sites, in memory only.
- **Not covered:** programs that look names up by themselves (RR3), ICMP errors, and packets in fragments.
- **Exit nodes answer with real addresses:** a site address means something only to the device that made it.

## Route table

Everything enters the TUN but what the rules send direct and the links' own endpoints. On every OS, in mode `tunnel`:

- **Only the rules decide what bypasses the tunnel.** No route that another party adds (a DHCP server, a public subnet declared local, another VPN) takes tunnelled traffic around it. A local network is trusted only where it lies inside the private ranges *and* the rules send it direct. macOS and Windows can only take such a route back after a moment, and not one to a single address (RR22, RR23, RR53).
- **Allowing the local network is such a rule,** ahead of all others: the private subnets that the device is on go direct, and every other private range goes where the rules say (RR27). A subnet that overlaps the space's networks or isn't wholly private is left out, so a hostile network can take neither public addresses nor the space's. On Windows what is sent to multicast groups and 255.255.255.255 then goes out at home too, whatever the group; the firewall refuses some (RR100). In a space with [broadcasts](overlay.md#broadcasts) on it enters the TUN instead, on Linux too, and the node sends it out at home itself.
- **The links bypass the tunnel by their sockets,** so a link never loops into its own tunnel, and a change of network needs no change of routes where the system allows it.
- **What the TUN can't take is refused,** not sent around it: IPv6 when the space doesn't carry it, and the space's own networks always. If the TUN disappears, IPv4 can go direct for a moment (RR19), and after a crash until the next start (RR18).
- **Direct shrinks before the router changes and grows after,** so a change of rules never sends a tunnelled destination direct. What happens if the system refuses to take a direct route back is RR14.
- **Everything installed is marked or recorded as thinkpol's,** so a restart after a crash takes it over, a stop removes it, and nothing of other software is touched.
- **What routes can't hold is the firewall's:** programs that bind to an interface or an address. The [leak guard](security.md#ipv6) holds their IPv6 while connected, the [kill switch](security.md#kill-switch) also their IPv4 (RR21).
- **The table is kept in place:** laid again on every change of links, addresses or routes and now and then. The status says when it isn't enforced.

The mechanism is in [`routetable`](../../internal/dataplane/routetable/doc.go).

### Mode `lan`

A device can use a space for its nodes alone, beside another VPN that has its full tunnel.

- **Only the other nodes' addresses go into the TUN,** one route each, never the space's whole network. So another VPN whose range overlaps the space's keeps its other addresses. With [broadcasts](overlay.md#broadcasts) on, the TUN has the space's whole IPv4 network after all (RR121), and what goes to everybody or a group enters it. While the TUN is down the nodes' addresses are refused on Linux and macOS; when they aren't is RR69.
- **The links leave by the physical network,** so another VPN that is slow or dead doesn't take the space along. Only without such a way is another VPN's default route taken. On Linux, a link to an address of the computer itself isn't bound to an interface, so that a server in a container there can't be reached through a published port.
- **Everything else is the system's routing,** another VPN's included. The map's rules, chains and the split tunnel do nothing here, and there is no kill switch and no leak guard.
- **To this mode and back while connected** the data plane goes down and comes up again. The kill switch, whatever its setting, holds in between.
- **DNS:** the system asks the node's resolver for the space's names alone (under `<space>.tpol.internal` and `<space>.thinkpol.internal`). On Linux that needs systemd-resolved; without it nothing is set, and the space's names resolve only by asking the node's resolver itself.
- **Status:** `overlay_routes_ahead` (macOS, Windows) names a node's address that another program's route has taken. On Linux `policy_rules_ahead` counts other programs' routing rules that come before thinkpol's; the space can work all the same.

## DNS

**DNS is routing.** A resolver on the node's own address in the space answers for the space's names, sends names that go `direct` to the device's own resolver, and everything else through the tunnel to a resolver at the exit node. So a site doesn't answer with servers near the wrong end, and names don't leak but in [the listed cases](../../RESIDUAL-RISKS.md#dns).

The space's names are `<device>.<space>.tpol.internal`, or `thinkpol` for `tpol` ([names and the short command](../runbook-by-hand.md#names-and-the-short-command)). `.internal` is reserved for private use, so a space's name can't hide a real domain.

- **A name goes where its rule sends it.** The rule picks only who is asked. Where the connection then goes is decided by the rules for addresses, unless the answer is a [site address](#sites-by-name). A question for the tunnel leaves through the tunnel or not at all.
- **Names stay inside the space.** They are in devices' sections only, so a server holds no member's name. Nothing under `.internal`, and no reverse name of the space, is ever passed on, nor are a client's EDNS options.
- **Answers never cross routes.** They are kept per route and forgotten on every change of the map or the rules.
- **Upstreams.** An exit node asks public resolvers, Quad9 and then Cloudflare, or those in its `config.json`. It doesn't ask its host's: those often sit on private addresses, which an exit node doesn't let members reach. A device whose own resolvers are unknown says so (`dns_no_upstream`, `dns_upstreams_stale`).
- **A silent upstream costs one wait.** Upstreams are asked one after another, never two at once, which would show both every name. One that stays silent is asked last from then on. If most questions of the last minute got no answer, the status says `dns_no_answer`.
- **The system resolves through the node while it is connected,** and gets its own settings back when the device disconnects, stops or starts again after a crash. Where that can't be done, the status and `thinkpol connect` say so (RR2).
- **Nothing is logged about a question:** no names or answers, in any log or on disk. The resolver only counts.

The mechanism is in [`dns`](../../internal/dataplane/dns/doc.go).

## Lists

The addresses behind a `geoip:` rule are a list that the admin loads into the space from a file they have downloaded. A map names each list by its hash, and nodes pass the lists on to each other inside WireGuard; no node fetches one from outside. A node uses a list only once it matches the hash, and keeps the one in use until its successor is verified. A server gives out only lists that a signed map of its space has named. The hashes can be seen by whoever has a map file (RR45).
