# thinkpol-vpn — One rank of nodes

Approved by the owner, 2026-12-27; steps 1 and 2 below are built (TP-395, TP-396). The entry point is [DESIGN.md](../../DESIGN.md).

A node has five switches in the map, set by the space's admin. There is no kind beside them.

| Switch | On means |
|---|---|
| **Ingress** | other nodes may connect to it |
| **Relay** | it passes on other nodes' traffic |
| **Egress** | internet traffic may leave the space from it |
| **LAN** | it reaches the space's nodes and they reach it |
| **Tunnel** | its own internet traffic goes through the space |

They are five equal switches, shown as one list (owner, 2026-12-27). Ingress, relay and egress each also need a yes in the machine's own `config.json`, so no map can turn a member's laptop into an exit node. LAN and tunnel are the modes its member may choose ([glossary](glossary.md#a-members-node)).

## What follows from the switches

- **Names** of nodes go only to nodes with LAN or tunnel on. A node with both off learns ids, so a seized one doesn't tell who is in the space.
- **Rules, chains and exits** go to nodes with tunnel on.
- **A hidden node:** one that relays or lets traffic out, with ingress off, is linked only to nodes with ingress, relay or egress on, and only those learn its address.
- **`p2p` between two nodes that talk to each other** needs no ingress: nothing passes through for others.
- **A node with LAN and tunnel off can run closed off,** in a container or with a worker for each space. `isolation` in its `config.json` says so, not the map ([server agent](server-agent.md)).
- **Who dials:** the node without a public address dials the one with it, and of two with one, the one listed first. By `p2p` between two without, the one with ingress off dials the one with it on, and of two alike a member's machine dials one that runs closed off, else the one listed first dials.

## What can't run yet

The map's builder refuses these with the reason, and a node given such a map runs nothing of it (`isolation_mismatch`):

- **Ingress by `udp`, `reality` or a plugin on a node that doesn't run closed off:** strangers' packets would be read with full rights. It takes the gate (step 3).
- **Egress on a node that doesn't run closed off** (step 4).
- **Relay on a node that doesn't run closed off and has LAN and tunnel off:** nobody uses such a computer, so nothing asks for it. Only the node refuses this one: the builder can't know how it runs.
- **LAN or tunnel on a node that runs closed off:** it only serves.

## Processes

- **Ingress off:** one process. Nothing listens for strangers; the port of a `p2p` link takes only what is sealed with that link's own secret.
- **Ingress by `p2p` alone:** the same. What asks for such a link comes through the space, or sealed by a [meeting place](overlay.md#when-the-spaces-servers-cant-be-reached). What the node relays stays in the process, from link to link: it reaches neither its own programs nor its home network. A `config.json` that refuses ingress refuses relay too on such a node: a `p2p` link between two that talk needs no ingress, and would carry others' traffic.
- **Ingress by a transport with a public port:** a second process, the **gate**. It has a user of its own and no rights on the machine. It reads what strangers send, shows them the camouflage, and passes on only what carries a valid credential. Linux first; elsewhere ingress is by `p2p` alone. A server has it (TP-063, built; [server agent](server-agent.md#server-agent-one-worker-per-space)).

## Steps

1. The kinds go: TP-395, built. Nothing new works yet. The map's format changed, so all nodes of a space are updated together.
2. Any node can be an entry and a relay by `p2p`: TP-396, built. A space whose nodes are all at home needs no way from each to each other: with [STUN and Nostr](overlay.md#when-the-spaces-servers-cant-be-reached) on it needs no server.
3. The gate, on Linux: on a server TP-063, built; on a member's computer TP-413.
4. Any Linux node can be an exit node: when the owner asks for it. Until then egress needs a node that runs closed off.
