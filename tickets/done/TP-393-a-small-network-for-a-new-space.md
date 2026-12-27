---
id: TP-393
title: "A new space gets a small random network"
milestone: M4
area: devmap
stream: administration
repo: thinkpol-admin
size: S
depends_on: []
refs: [docs/design/overlay.md#ipv6-addressing]
owner: agent-392-393
branch: tp-393-a-small-network
---

## Goal
A space that names no IPv4 network takes all of `100.64.0.0/10`, the range internet providers use inside their own networks. An address of the provider's then counts as one of the space's, so a direct link to a machine behind the same provider is refused, and another VPN's addresses can fall into it. A new space gets a random /24 of that range, as it gets a random IPv6 network already.

## Decisions
- The owner, 2026-12-27: yes. It changes what a new space looks like, no existing one that names its network.
- The /24 follows from the space's id, which is random. It needs no new field in a key file, and the same space always gets the same one.
- Never `100.100.100.0/24`: another VPN's DNS server is there.
- A space with more machines than a /24 holds names a bigger network in its spec, as today.

## Won't handle
- A space that has a map with addresses from the whole range and names no network: it names `100.64.0.0/10` in its spec and builds a map, or its machines get new addresses. Until then every build, and every join link, is refused with that advice.
- A space whose last map has a node with a fixed `ipv4` and names no network: the admin app and the link commands refuse to open it until its spec names one and `tpol-admin map build` ran.
- Two spaces with the same /24, one pair in about 16,000: nothing happens on a server, where each has a network namespace of its own.

## Done when
A new space made by `tpol-admin` has a /24 of its own, two spaces have different ones, a spec's `ipv4` still wins, and the error for a full network says how to get a bigger one.

## Notes
- A node's fixed `ipv4` needs the space's network in the spec, as a fixed `ipv6` does.
- The last address of a network is assigned to nobody: in a /24 it is the broadcast address. A fixed one, or one from an earlier map, may still be it.
- The lab's maps whose addresses the tests know name `100.64.0.0/10`, so that the lab can move to a `tpol-admin` with this.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-392-393, branch: tp-393-a-small-network
- 2026-12-27 in-progress → review — reviewed by go-paranoid and Grok, every finding answered; not run: a join by link in the lab with the new `tpol-admin`, which lab/tools doesn't pin yet
- 2026-12-27 merged; the two-device lab map names its network, the lab builds its maps with the new `tpol-admin`
