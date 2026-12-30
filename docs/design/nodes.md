# Nodes and their switches

What a machine in a space may be asked to do. There are no kinds of node, only five switches that the admin sets for each in the map. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

| Switch | On means |
|---|---|
| **Ingress** | other nodes may connect to it |
| **Relay** | it passes on other nodes' traffic |
| **Egress** | internet traffic may leave the space from it |
| **LAN** | it reaches the space's nodes and they reach it |
| **Tunnel** | its own internet traffic goes through the space |

Ingress, relay and egress each also need a yes in the machine's own `config.json`, so no map can turn a member's laptop into an exit. LAN and tunnel are the modes its member may choose ([glossary](glossary.md#a-members-node)).

## What follows from the switches

- **Names** of nodes go only to nodes with LAN or tunnel on. A node with both off learns ids, so somebody who takes it doesn't learn who is in the space.
- **Rules, chains and exits** go to nodes with tunnel on.
- **A hidden node:** one that relays or lets traffic out, with ingress off, is linked only to nodes with ingress, relay or egress on, and only those learn its address.
- **A member's exit gives nothing else.** A node whose traffic leaves through a member's machine needn't talk to that machine. The map gives it the way there and tells the machine that it comes only for the exit. Between the two then pass only what thinkpol's nodes ask each other (TCP port 4717 inside the space) and lookups at the exit's resolver. The admin can let them talk as well.
- **`p2p` between two nodes that talk to each other** needs no ingress: nothing passes through for others.
- **A node with LAN and tunnel off can run closed off,** in a container or with a separate process and network for its space. `isolation` in its `config.json` says so, not the map ([server agent](server-agent.md)).
- **Who dials:** the node without a public address dials the one with it, and of two with one, the one listed first. By `p2p` between two without, the one with ingress off dials the one with it on. If they are alike, a member's machine dials one that runs closed off, else the one listed first dials.

## What can't run

The map's builder refuses these and says why. A node given such a map runs nothing of it (`isolation_mismatch`):

- **LAN or tunnel on a node that runs closed off:** it only serves.
- **Relay, egress, or ingress by `udp`, `reality` or a plugin, on a node that doesn't run closed off and has LAN and tunnel off.** Only the node refuses this one, as the builder can't know how it runs.

A member's machine that isn't Linux leaves out egress and `udp` and `reality` listeners, and runs the rest (`linux_only`).

## Processes

- **Ingress off:** one process. Nothing listens for strangers; the port of a `p2p` link takes only what is encrypted with that link's own secret.
- **Ingress by `p2p` alone:** the same. What asks for such a link comes through the space, or sealed by a [meeting place](overlay.md#when-the-spaces-servers-cant-be-reached). What the node relays stays in the process and reaches neither its own programs nor its home network. A `config.json` that refuses ingress refuses relay too on such a node.
- **Ingress by a transport with a public port:** a second process, the **gate**, on Linux only. It has a user of its own and no rights on the machine. It reads what strangers send, shows them the camouflage, and passes on only what carries a valid secret. A [server](server-agent.md#server-agent-one-worker-per-space) has it, and so has a member's machine, where:
  - **it runs only while there is something to listen for:** the map has such a listener, `config.json` allows ingress, and the node is connected;
  - **the firewall confines its user** to answers to what came in, the sites it imitates, and UDP from its own ports, around the tunnel and never into it. These rules are there before the gate starts and until it has ended;
  - **the member's own traffic never waits for it.** A gate that hangs or ends costs only those who come in;
  - **in mode `lan`** it listens on the interface of the default route alone, as another VPN may have the machine's traffic then;
  - **the machine's own firewall is its owner's.** Where one closes the port, nobody comes in, and thinkpol doesn't open it. A strict reverse path filter (`rp_filter` 1) keeps the listeners closed in mode `tunnel`; the log names the setting.
- **Egress** leaves by the default route's interface or by `egress.interface`, in a way that depends on how the node runs:

  | The node runs | Its members' internet traffic |
  |---|---|
  | in a container | the container's kernel forwards it, with NAT |
  | closed off on its own host | the kernel forwards it out of the space's own namespace, with NAT ([server agent](server-agent.md#server-agent-one-worker-per-space)) |
  | on a machine that somebody works on | a third process, the **outlet**, ends the connections and opens its own |

- **The outlet** (Linux only) has a user of its own and no rights on the machine, as the gate has.
  - **Nothing is forwarded,** so it needs no rule in the chains of Docker, ufw or firewalld.
  - **It reaches what a server's members reach:** the internet, but neither the machine itself nor the networks it is on. `egress.private_prefixes` opens networks, never the machine (RR115).
  - **It looks names up** itself, at `egress.dns_upstream` or public resolvers.
  - **It runs only while the node is connected** and both the map and `config.json` allow egress. Without an interface to leave by the status says so, and members are refused at once.
