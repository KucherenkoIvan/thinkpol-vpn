# thinkpol-vpn — One rank of nodes

Approved by the owner, 2026-12-27; all four steps below are built. The entry point is [DESIGN.md](../../DESIGN.md).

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
- **A member's exit gives nothing else:** a node whose traffic, or some sites', goes out through a member's machine needn't talk to it. The map gives it the way there and tells the machine that it only comes for the exit. Between it and the machine's own overlay addresses then pass, both ways, only what thinkpol's nodes ask each other (TCP 4717, while thinkpol itself listens there) and names for the exit's own resolver. The admin turns a talk between the two on and off beside it, and the next map carries that. A server's worker has no programs to reach, so its peers are never marked so.
- **`p2p` between two nodes that talk to each other** needs no ingress: nothing passes through for others.
- **A node with LAN and tunnel off can run closed off,** in a container or with a worker for each space. `isolation` in its `config.json` says so, not the map ([server agent](server-agent.md)).
- **Who dials:** the node without a public address dials the one with it, and of two with one, the one listed first. By `p2p` between two without, the one with ingress off dials the one with it on, and of two alike a member's machine dials one that runs closed off, else the one listed first dials.

## What can't run yet

The map's builder refuses these with the reason, and a node given such a map runs nothing of it (`isolation_mismatch`):

- **Relay, egress, or ingress by `udp`, `reality` or a plugin, on a node that doesn't run closed off and has LAN and tunnel off:** nobody uses such a computer, so nothing asks for it. Only the node refuses this one: the builder can't know how it runs.
- **LAN or tunnel on a node that runs closed off:** it only serves.

A member's machine that isn't Linux leaves out egress and the map's `udp` and `reality` listeners, and runs the rest (`linux_only`).

## Processes

- **Ingress off:** one process. Nothing listens for strangers; the port of a `p2p` link takes only what is sealed with that link's own secret.
- **Ingress by `p2p` alone:** the same. What asks for such a link comes through the space, or sealed by a [meeting place](overlay.md#when-the-spaces-servers-cant-be-reached). What the node relays stays in the process, from link to link: it reaches neither its own programs nor its home network. A `config.json` that refuses ingress refuses relay too on such a node: a `p2p` link between two that talk needs no ingress, and would carry others' traffic.
- **Ingress by a transport with a public port:** a second process, the **gate**. It has a user of its own and no rights on the machine. It reads what strangers send, shows them the camouflage, and passes on only what carries a valid credential. Linux only; elsewhere ingress is by `p2p` alone. A server has it (TP-063, built; [server agent](server-agent.md#server-agent-one-worker-per-space)), and so has a member's machine (TP-413, built), in one process with the links instead of a worker:
  - **It runs only while there is something to listen for:** the map has such a listener, `config.json` allows ingress, and the connection is on. Off, a quit, leaving the space and a crash all end it, and its sockets with it.
  - **Its user is confined by the firewall** to answers to what came in, its sites, and UDP from its own ports, all around the tunnel and past the kill switch, and never into the tunnel. These rules are there before the gate starts and until it has ended. The kill switch's own rules don't change. A plugin's program runs beside the gate, as on any device.
  - **The member's own traffic never waits for it:** what the gate doesn't take at once is lost, as on a network. A gate that hangs or ends costs only those who come in.
  - **In mode LAN** it listens on the interface of the default route alone: another VPN may have the machine's traffic then. With Wi-Fi and a cable that is one of the two, and the log says which.
  - **The machine's own firewall is its owner's:** where one (ufw, firewalld) closes the port, nobody comes in, and thinkpol doesn't open it. A strict reverse path filter (`rp_filter` 1) keeps the listeners closed in mode tunnel; the log names the setting.
- **Egress** leaves another way for each way a node runs, always by the default route's interface or by `egress.interface`:

  | The node runs | Its members' internet traffic |
  |---|---|
  | in a container | the container's kernel forwards it, with NAT |
  | with a worker for each space | the kernel forwards it out of the space's own namespace, with NAT ([server agent](server-agent.md#server-agent-one-worker-per-space)) |
  | on a machine that somebody works on | a third process, the **outlet**, ends the connections and opens its own |

- **The outlet** (TP-434, Linux only) has a user of its own and no rights on the machine, as the gate:
  - **Nothing is forwarded,** so it needs no rule in the chains of Docker, ufw or firewalld, and the machine's own traffic goes as before.
  - **It reaches what a server's members reach,** and neither the machine itself nor the networks it is on, a home's public IPv6 included. `egress.private_prefixes` opens networks, never the machine.
  - **The firewall lets its user out** around the tunnel and past the kill switch. In mode LAN there is nothing to pass.
  - **It asks the exit's names** itself, at `egress.dns_upstream` or public resolvers, by the members' way.
  - **It runs only while the node is connected** and both the map and `config.json` allow egress. Without an interface to leave by the status says so, and members are refused at once.

## Steps

1. The kinds go: TP-395, built. Nothing new works yet. The map's format changed, so all nodes of a space are updated together.
2. Any node can be an entry and a relay by `p2p`: TP-396, built. A space whose nodes are all at home needs no way from each to each other: with [STUN and Nostr](overlay.md#when-the-spaces-servers-cant-be-reached) on it needs no server.
3. The gate, on Linux: on a server TP-063, on a member's computer TP-413, both built.
4. Any Linux node can be an exit node: TP-434 (owner, 2026-12-28), built.
