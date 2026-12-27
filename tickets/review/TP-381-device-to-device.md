---
id: TP-381
title: "Two devices of a space reach each other directly"
milestone: M5
area: dataplane, agent, builder, lab
stream: transports
repo: thinkpol-vpn
size: L
depends_on: [TP-378]
refs: [N4, docs/design/overlay.md#p2p-links-hole-punching]
needs_human: macos
owner: agent-device-ways
branch: tp-381-device-to-device
---

## Goal
Two devices behind different routers, with different providers, open a direct way to each other instead of passing everything through a server. Two in the same house find each other there.

## Decisions
- It comes right after the first direct ways (owner, 2026-12-27).
- The space turns it on by listing a link between the two devices; the builder says which end dials.
- The two swap addresses through any machine both still reach. Without a direct way traffic goes through the servers as before.
- A direct way exists only while the two have something to say to each other, so that a phone sleeps.
- A device answers a request for a direct way on its overlay address and nothing else: no lists, no maps. So the service between machines (`blobs`) gets one handler per kind of question, and each node registers the ones it answers.
- Addresses on the machine's own network are allowed for thinkpol's own socket, for this only.

## Won't handle
- Two networks whose routers both pick a new port for every address, with none that opens one when asked: the servers carry the traffic.
- Devices as relays or exits for each other.
- A packet that crosses the notice by which a quiet link ends is lost and sent again.
- Two devices that reach no server of the space don't meet at a meeting place (TP-380): a device never listens at one. The last way is all they have then, and only where the listening device can be reached without having sent anything: in one house, or behind a router that opened a port or lets strangers in.
- Without a server only the traffic of the device that dials opens the link: the other's has no way to it.
- Windows' firewall and the macOS application firewall may refuse the question a device is asked: list that device first, so that it dials, or allow thinkpol there ([windows.md](../../docs/design/windows.md#inbound-the-windows-firewall)).

## Done when
In the lab, two devices behind home routers of two providers talk directly, and through the server again when the way is blocked; two behind one router talk inside the house. A member whose space is LAN only gets the same. With the kill switch on nothing but thinkpol's own packets leaves on the way. Two devices with nothing to say send each other nothing.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress, owner: agent-device-ways, branch: tp-381-device-to-device
- 2026-12-27 in-progress → review. The device listed first dials; the other's traffic wakes it through the server, with no message of its own. A link ends after 3 minutes without traffic, the dialing end closing it. The map says which peers may sleep (`Peer.Sleeps`) rather than which are devices. Reviewed by two: a dial's own question kept a failing link awake, fixed; a device refuses the first address of its networks too; RR105 says the bound of each end. A closed link to another device is left out of the status. In the lab: two homes, one house, and LAN mode, each silent for 45 s once the link ended. Not checked: real Mac, Windows and phone, and their firewalls.
- 2026-12-27 merged with TP-380. A listening device keeps the socket of a closed link for a day, as a server does, but sends nothing to hold its last way open, so a phone rests; the dialing end sends only while there is traffic. After a wake-up it asks through the tunnel first, and takes the last way if that fails. A handshake that has no way out wakes the link too: without a server that is all WireGuard sends once its session is over. No device is looked for at a meeting place. In the lab, in one house: 22 s from the loss of the server until the two reach each other by the last way.
