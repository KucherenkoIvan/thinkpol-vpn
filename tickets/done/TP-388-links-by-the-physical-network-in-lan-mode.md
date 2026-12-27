---
id: TP-388
title: "In LAN mode too, a device's links leave by the physical network"
milestone: M5
area: agent, dataplane/routetable, dataplane/netcfg
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-378]
refs: [D3, docs/design/routing.md#overlay-only-routes]
owner: agent-lan-links
branch: tp-388-links-by-physical-network
---

## Goal
In LAN mode the links follow the system's routes, so beside another VPN with a full tunnel they run inside it. When that VPN gets slow or breaks, the space goes with it, though the network itself is fine: seen on a real device, with several seconds of delay for minutes.

## Decisions
- The links' sockets are bound to the physical network in LAN mode, as in Tunnel mode and as direct ways are in both (owner, 2026-12-27; it replaces "their sockets are neither marked nor bound" of 2026-12-01).
- Everything else stays the system's: names outside the space, other programs' traffic, the other VPN's own packets and routes.
- Where a system needs a route for that (macOS), it is one per endpoint and scoped to the physical interface, so no other program follows it.

## Won't handle
- A network that blocks the servers directly and is only passable through the other VPN: the links stay down there (owner, 2026-12-27).
- Another VPN whose own firewall refuses what doesn't go through it: the same.
- Programs' transports: they dial by themselves.
- A server that only another VPN's own route reaches (a site-to-site VPN, not a full tunnel): no link in LAN mode, as in Tunnel mode on macOS and Windows.
- Linux, whose physical default route is in a table of its own (not main): in LAN mode the links take another VPN's default route in main, or there is none.
- Linux with strict reverse-path filtering (`rp_filter` 1) beside another VPN's policy routes: the kernel drops the replies, so there is no link in LAN mode.
- Windows and Linux: a VPN whose adapter looks like a network card with a gateway (TAP) can't be told from the physical network.
- Two physical networks on a Mac whose default route another VPN has: the links take the interface with the lowest number.
- A link dialled while the machine had no network but the other VPN runs inside it until that link dies.

## Done when
In the lab, a device in LAN mode beside another VPN's full tunnel reaches the space's machines with that VPN's far end dead, and the servers see the device's own address. The other VPN's traffic goes as before, and nothing of the device's other traffic leaves by the physical network. A change of network moves the links, as in Tunnel mode. On macOS and Windows the routes and bindings are checked against fakes, then on the real device at the next mesh update.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress, owner: agent-lan-links, branch: tp-388-links-by-physical-network
- 2026-12-27 in-progress → review. Built with one way to pick the interface, `netcfg.PhysicalRoute`, by the link's destination, so a server on another attached network stays reachable. macOS and Windows use it in Tunnel mode too, where a VPN that has the default route used to take the links; Linux in Tunnel mode keeps the mark alone, with which a link moves to another network without a redial. An IPv6 link never takes another VPN's default route on a network with IPv4 (macOS has IPv6 default routes of its own that lead nowhere). A Mac asking to join holds one scoped route to the server meanwhile. In the lab links moved to another network in 10 to 15 s. Not checked: a real Mac or Windows device; strict reverse-path filtering, which is from the kernel's documented behaviour.
- 2026-12-27 merged; stays in review until it ran on a Mac beside another VPN
- 2026-12-27 on a Mac beside another VPN: the links leave by the Wi-Fi; done
