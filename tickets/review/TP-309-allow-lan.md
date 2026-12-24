---
id: TP-309
title: "Allow-LAN reaches the local network, with the kill switch on or off"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/configuration.md#preferencespb]
needs_human: macos
owner: agent-tp-309
branch: tp-309-allow-lan
---

## Goal
With allow-LAN on, a member reaches a printer or a NAS on the network they are on, whether or not the kill switch is on.

## Decisions
- Only the private subnets the device is really on go direct, and they follow it as it roams (owner, 2026-12-06).
- DNS to the LAN while the tunnel is down stays refused (owner, 2026-11-12).

## Won't handle
- Public addresses on the local network: they go through the tunnel.
- A private network behind the router that the device isn't on itself: it goes where the rules say, and the kill switch refuses it.
- Names only the router knows (a printer's): connected, DNS goes through the tunnel; use the address.
- Link-local IPv4 (169.254.x.x) and multicast while connected: they go where the rules say, unless the app picks the interface itself, as mDNS responders do. The kill switch lets them out.
- `thinkpol allow-lan` exits 0 when only the routes couldn't be laid out: the status it prints says so, and the agent tries again.
- A network that hands out a huge private subnet gets all of it, but the space's own networks (RR27).
- For about 200 ms after the device changes networks (up to about 15 s for the kill switch while disconnected), the old subnet still goes direct, to the new network (RR27).

## Done when
In the lab: a device reaches a host on its own LAN with the kill switch on and off, and another private range still goes through the tunnel.

## Notes
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-309-allow-lan-own-lan.md`. Where they differ, this ticket wins.

- To check on a Mac (about five minutes), with thinkpol installed as the service, connected, split tunnel `space`, in a space whose rules send everything through a chain. `<lan-host>` is the address of a printer or a NAS on your Wi-Fi, not the router, which macOS always reaches directly:

  1. Without allow-LAN the LAN is in the tunnel: the route names a `utun` interface.
     ```sh
     thinkpol allow-lan off; route -n get <lan-host> | grep interface
     ```
  2. With it the route names the Wi-Fi's interface (`en0`), the host answers, and the status names your subnet (`allow-LAN on for …`).
     ```sh
     thinkpol allow-lan on; route -n get <lan-host> | grep interface; ping -c 2 <lan-host>; thinkpol status | grep 'kill switch'
     ```
  3. Another private range is still in the tunnel (`utun`). Take 10.99.99.1 if your Wi-Fi isn't on 10.x.
     ```sh
     route -n get 10.99.99.1 | grep interface
     ```
  4. The kill switch on, connected and then not: the host answers both times, and the last command fails at once.
     ```sh
     thinkpol kill-switch on; ping -c 2 <lan-host>; thinkpol disconnect; ping -c 2 <lan-host>; curl -m 5 https://example.net
     ```
  5. Join another Wi-Fi (a phone's hotspot) and connect: the status names the new subnet within a few seconds. Then put your settings back.
     ```sh
     thinkpol connect; thinkpol status | grep 'kill switch'; thinkpol kill-switch off; thinkpol allow-lan off
     ```

## Log
- 2026-12-06 created in backlog (owner decision: allow-LAN works with the kill switch off)
- 2026-12-22 rewritten as one feature
- 2026-12-23 backlog → in-progress — owner: agent-tp-309, branch: tp-309-allow-lan
- 2026-12-23 in-progress → review — in the lab: the device reaches its own network with the kill switch on and off and after moving to another one, another private range and a public on-link subnet stay in the tunnel. make lint, make test and every lab test pass (the full lab run went over its time budget on a busy machine). Not verified: a real Mac (steps in Notes); macOS routes and pf only on their fakes
- 2026-12-23 merged; stays in review until the Mac check in Notes is done
- 2026-12-24 on a real Mac: the local network answers with the kill switch on, off, and while disconnected, and the status names the subnet. Not shown: step 1, a local device going through the tunnel without allow-LAN; it was tried with the router's address, which macOS always reaches directly. Steps 3 and 5 not run
