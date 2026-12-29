---
id: TP-434
title: "Any Linux machine can be an exit node"
milestone: M5
area: agent, supervisor, admin app
stream: isolation
repo: thinkpol-vpn
size: L
depends_on: [TP-413, TP-431]
refs: [docs/design/nodes.md#steps, docs/design/server-agent.md#server-agent-one-worker-per-space]
owner: agent-tp434
branch: tp-434-member-exit
---

## Goal
A Linux machine that somebody works on is an exit node too, so a home needs one node and not a second one in a container beside it. The machine's own traffic goes on as before.

## Decisions
- Owner, 2026-12-28: yes to [step 4 of the design](../../docs/design/nodes.md#steps). How it is built is in [nodes.md](../../docs/design/nodes.md#processes), "The outlet": a process of its own without rights ends the members' connections in a network stack of its own and opens ordinary ones, by sockets bound to the uplink or to `egress.interface`. No network namespace, no forwarding, no rule in anybody's chains. The first plan, a network of its own for the exit, is dropped.
- Members get to the internet and to nothing private: what a server's exit refuses, the machine's own addresses, and the networks it is on. `egress.private_prefixes` opens networks.
- What members send out never goes into the machine's own tunnel, whatever mode it is in, and the machine's kill switch lets out that traffic and no more.
- Nodes that run closed off keep their way out through the kernel, as it was.
- At most 2048 TCP connections, 512 of one member; one more is refused. At most 1024 sockets for UDP and ping, 256 of one member; one more takes the place of the longest unused. Buffers of 32 KB each way that double while a connection is too fast for them, all together under 256 MB.
- UDP has one socket for each port that a member sends from, answers come from anyone, and it ends after 2 minutes without a packet.
- Without IPv6 on the way out, a connection by it is refused at once.
- Egress needs the yes in the machine's `config.json`, as on every node, and no other setting. It ends with the connection, a quit, a switch to another space, and a crash.
- The admin app takes egress, and ingress by a public port, on a node with LAN or tunnel on: in the spec and on the page.

## Speed
One TCP connection from device to internet and back, Mbit/s, on one machine in the lab with clean links, 2026-12-29:

| Way | Up | Down |
|---|---|---|
| through a member's machine | 421 | 469 |
| through a server, by its kernel | 377 | 437 |
| the outlet alone, no space in between | 928 | 820 |
| the link alone, no exit | 277 | 306 |

An earlier run gave 444/465 against 455/498 for the server. So the two ways are as fast as each other, and the limit is encryption, twice for each packet. One run each, and the member's machine was linked by `p2p`, the server by `udp`: differences under about a tenth say nothing. The link alone being slower was not looked into.

## Won't handle
- macOS and Windows: no exit there.
- GRE, IPsec without UDP, SCTP; UDP fragments, and datagrams larger than the tunnel's MTU.
- Hops behind the exit in a traceroute, and messages about a smaller MTU on the way.
- Ping where the system forbids ping sockets to ordinary users (`net.ipv4.ping_group_range`): it goes unanswered.
- A kernel before 5.7, or a strict reverse path filter in mode tunnel: the status says that egress is down.
- IPv6 by an `egress.interface` that has an IPv6 address and no IPv6 route: Linux asks for one.
- Links to other nodes by the `egress.interface` of such a machine: only a node that runs closed off has them.
- The kernel's memory for the sockets, which comes on top of the 256 MB.
- More speed for programs that send many small pieces: at most 32 wait for a member's answer at a time, as each takes far more memory than its data.
- A DNS server that the machine's owner runs at its overlay address: on an exit node port 53 there is the exit's resolver, and with `dns` off nobody answers.
- Names over TCP for everybody while one member holds all 64 connections to the resolver. Names over UDP go on.
- Another public IPv6 subnet of the same home, which the machine isn't on: members reach it as the machine does. A home's firewall between its subnets is where that is refused.
- The home router's public address: a member's traffic comes to it from inside the home, and some routers show their login page there. Read in the code, not tried; a server's exit has no such router.
- Orders to an outlet that takes none for a second, as in a flood of packets: it is started again, and connections end.
- A machine that encrypts as fast as it can for a member's download: its own packets wait with the member's, 50 ms at 86 Mbit/s on a busy machine. None were lost.
- The firewall's entry for the outlet's user after a kill stays for up to 30 s. Nothing runs as that user then.

## Done when
In the lab, a device reaches the internet through a member's Linux machine in mode tunnel with the kill switch on, and through one in mode LAN, by the default route and by an `egress.interface`; names resolve there. It reaches neither that machine's own programs nor its home network. The machine's own traffic takes the way it took before, and nothing of it goes around its tunnel. Turned off or killed, nothing of the exit stays that lets traffic out. The same beside Docker on that machine.

## Log
- 2026-12-28 created in backlog, at the owner's yes
- 2026-12-28 backlog → in-progress — owner: agent-tp434, branch: tp-434-member-exit
- 2026-12-29 built as an outlet instead of a network of its own, after a plan and measurements; Decisions, Won't handle and [nodes.md](../../docs/design/nodes.md) changed with it
- 2026-12-29 reviewed once (go-paranoid, Grok), findings answered; fixed: a status read could stop the exit's end for good, connections waiting at the exit's resolver were held without a bound, a refused `egress.dns_upstream` and a missing `egress.interface` weren't said on such a machine
- 2026-12-29 in-progress → review: `make lint`, `make test`, the lab's exit, egress and gate tests and the whole of the supervisor's pass. Not run: the full lab; a real home network, ufw and firewalld (in the lab a table as Docker's that drops what is forwarded)
- 2026-12-29 review → done — full lab green on the merged tree (2,749 passes in 4m46s on a Mac). Diff read whole; one more line in Won't handle, the home router's public address
