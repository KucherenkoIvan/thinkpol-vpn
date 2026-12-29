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
- Owner, 2026-12-28: yes to [step 4 of the design](../../docs/design/nodes.md#steps), built the smaller way: the node makes a network of its own for the exit's traffic alone, as a server without Docker does for a space.
- That network has the rules that a server's has: members get to the internet and to nothing private, neither the home network nor the machine itself.
- What members send out never goes into the machine's own tunnel, whatever mode it is in, and the machine's kill switch lets out that traffic and no more.
- The exit looks names up from that network, around the machine's own tunnel.
- `egress.interface` works as on a server: the members' traffic leaves by it, the machine's own doesn't.
- Egress needs the yes in the machine's `config.json`, as on every node. It ends with the connection, a quit, a switch to another space, and a crash.
- The admin app takes egress, and ingress by a public port, on a node with LAN or tunnel on: in the spec and on the page.

## Settle first
Whether that way holds, before any code: how the one process hands the members' packets to the other network and gets the answers; what Docker's, ufw's and firewalld's own forwarding rules do to them; what is new and what is the supervisor's. A plan of one page to the orchestrator, with the lines expected.

## Won't handle
- macOS and Windows: no exit there.
- More safety than the machine has: the process with rights reads the members' packets, which a closed-off server leaves to a worker.

## Done when
In the lab, a device reaches the internet through a member's Linux machine in mode tunnel with the kill switch on, and through one in mode LAN, by the default route and by an `egress.interface`; names resolve there. It reaches neither that machine's own programs nor its home network. The machine's own traffic takes the way it took before, and nothing of it goes around its tunnel. Turned off or killed, nothing of the exit stays that lets traffic out. The same beside Docker on that machine.

## Log
- 2026-12-28 created in backlog, at the owner's yes
- 2026-12-28 backlog → in-progress — owner: agent-tp434, branch: tp-434-member-exit
