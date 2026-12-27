---
id: TP-389
title: "A p2p link takes the way that both ends keep open"
milestone: M5
area: transport
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-378]
refs: [docs/design/overlay.md#p2p-links-hole-punching]
owner: "orchestrator"
branch: "tp-389-the-way-that-stays-open"
---

## Goal
Between two customers of one operator a p2p link opened at once and died after 15 seconds, again and again. The far end has two addresses there: an outside one, which our servers see, and one in the operator's network, which its packets come from. The operator's NAT turns packets for the outside one around, so the first question was answered by it and the link went there. Nothing the far end sends goes out by that port, so the NAT forgets it.

## Decisions
- A way is one whose answer comes from the address that was asked. An answer from another one has that one asked too.
- If none answers from where it was asked within a second, the other way is taken: better a link for a while than none.

## Won't handle
- A link by the second-best way still dies when the NAT forgets the port, and is dialed again.

- One answer from elsewhere and then none at all, or the first one in the last second of an attempt: no link, where there was one before. The next attempt comes a minute later.

## Done when
In a simulated operator's network whose NAT turns packets around and forgets a port in 15 seconds, a link still carries packets after a minute; and the link between two real homes behind one operator holds.

## Log
- 2026-12-27 found on the first p2p link between two real homes; a test with plain sockets showed the outside address silent after 14 s and the inside one open for all 40
- 2026-12-27 reviewed by two, no defect found: a sentence of the design corrected, a check added to a test; the two orderings under "Won't handle" not worth their code. How long a Mac takes to allow an address is to be seen on the device: more than half a second would bring the second-best way back
- 2026-12-27 merged; stays in review until the link between the two homes held
- 2026-12-27 on a Mac beside another VPN the link home held for as long as it was watched, idle and under load, at 6 ms; done
