---
id: TP-380
title: "Nodes find each other when the space's servers can't be reached"
milestone: M5
area: dataplane, agent, builder, lab
stream: transports
repo: thinkpol-vpn
size: L
depends_on: [TP-377, TP-378]
refs: [N4, docs/design/overlay.md#p2p-links-hole-punching]
owner: agent-find-each-other
branch: tp-380-find-each-other
---

## Goal
With the space's public server blocked or down, a device away from home still finds the server at home, behind its ordinary router, and opens a p2p link to it. A space can also have no public server at all.

## Decisions
- Two ways, in this order: the addresses both ends remember from the last time, then public Nostr relays as a meeting place (owner, 2026-12-27).
- Public STUN tells a node its address when none of the space's servers answers (owner, 2026-12-27). Both are off unless the space turns them on; nothing else may come to need them.
- Learning one's own address, and bringing a request to the far end, are two ports, each with adapters: the space's servers and STUN for the first; the tunnel and a meeting place for the second. Another one later changes neither the way itself nor each other (owner, 2026-12-27).
- A note is for one node, sealed with keys both have from the map, fresh for minutes, under a name that changes daily and that outsiders can't work out. It is signed with a throwaway key and marked as not to be stored.
- A server listens while a node it has a `p2p` link with isn't connected. A device never listens, it asks, and only when it has lost everything.
- `github.com/btcsuite/btcd/btcec/v2` (ISC) for the relays' signatures.
- The map holds the relays' and STUN servers' addresses, as it does for links: no node asks DNS for them past the tunnel.

## Won't handle
- Joining a space whose servers can't be reached.
- A relay's or STUN server's address that changed since the map was made: the others are used.
- Networks that block UDP between homes, whitelists among them.
- A node that reaches none of the three Nostr relays the other one listens at, or whose clock is more than 5 minutes off: they don't meet until the network or the clock changes.
- Notes jammed by whoever fills the Nostr relays with others of the same name, or runs them (RR104).
- An idle node connected by other ways keeps the server listening: nothing tells it from one that is gone.
- More than 64 KiB of remembered links: they aren't kept past a restart.
- A Nostr relay's or STUN server's address that a link dials by the egress interface: it isn't asked.

## Done when
In the lab, with the public server gone: a device that moved behind another router reaches the server at home and what is behind it, through a meeting place, within half a minute; with the meeting place gone too, one that didn't move does so by the remembered addresses. With the kill switch on nothing but thinkpol's own packets gets out on the way. A relay that loses, repeats, delays or makes up notes changes nothing but the time it takes. With both turned off no packet goes to anybody outside the space.

## Log
- 2026-12-27 created in in-progress, owner: agent-find-each-other, branch: tp-380-find-each-other
