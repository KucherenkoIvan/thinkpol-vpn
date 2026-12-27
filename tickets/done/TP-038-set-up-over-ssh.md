---
id: TP-038
title: "A machine is set up over SSH from the admin app"
milestone: M4
area: admin app
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-395]
refs: [A4, S2, docs/design/control-plane.md#a-machine-set-up-over-ssh]
owner: agent-ssh
branch: tp-038-set-up-over-ssh
---

## Goal
An admin with a rented machine gets a working node without a page of commands: drag it in, give its SSH address and a site, press Set up. The same button repairs it later.

## Decisions
- The design is [A machine set up over SSH](../../docs/design/control-plane.md#a-machine-set-up-over-ssh) (owner, 2026-12-27).
- A machine the computer's `ssh` doesn't know yet: the app shows its key's fingerprint, and the admin accepts it, as `ssh` itself asks.
- The app builds the Linux binaries from the version of thinkpol-vpn it pins, for x86-64 and arm64.
- What thinkpol can already do on the machine is used, not written again: installing the service, making keys, writing and checking `config.json`, judging whether a site fits `reality`. Where a command is missing for that, thinkpol gets it, on a branch of the same name.
- Ingress, relay, egress, LAN and tunnel are one list of five switches in the set-up window, all off at first (owner, 2026-12-27). Address, port and site show only with ingress on. A switch that can't run beside the ones picked yet is greyed out. Of the first three `config.json` allows what is picked and nothing more. Turning one on later in the app changes the machine over SSH and the draft together.
- Before its first map nothing of the node listens.
- A clock that no program keeps right gets the system's own time sync turned on.
- What was given (address, port, site) stays in the app's database, not in the space's spec.

## Won't handle
- What the design leaves out of the first version.
- A machine behind a firewall of its provider: the app can't open it. The window says that the port isn't reached.
- A machine that has its public address on its provider's side only (1:1 NAT): it is refused as one without a public address.
- Tunnel: the machine's answers to the admin's `ssh` would go through the space. The window greys it out.
- An older thinkpol on the machine: it is refused, to be updated there.
- `Include` in the admin's `ssh` settings: `ssh` follows it, but the hosts in such a file aren't offered.
- A server that is to share its network instead, or the other way round: `config.json` is its owner's file, so Set up refuses until its mode is changed there.

## Done when
In the lab, a bare machine with an SSH server becomes a node that a device reaches the internet through, from the app alone. Run again it changes nothing; cut off at any step, the second run finishes. Nothing of thinkpol's log is on its disk.

## Notes
- The supervisor turns forwarding on by itself and puts it back. A container runtime's or ufw's `FORWARD` drop still wins over it: worth a line in the window.
- A server's lists can be put in `space/seeds/` before the map that names them.
- RR32 and RR40 close with this.

## Log
- 2026-10-10 created in backlog
- 2026-10-11 docs (TP-011 review): notes on a shared key-file codec, node.key written on the node, first boot
- 2026-10-12 docs (TP-013 review): notes from the ingress and egress settings
- 2026-10-12 docs (TP-017): notes from blob distribution
- 2026-10-12 docs (TP-014 review): notes from egress on Linux
- 2026-10-13 docs (TP-062): note: camouflage target chosen per node; update key pinned at provisioning
- 2026-10-15 docs (independent review 2026-10-15): chrony/NTP in scope; pointer to TP-074
- 2026-10-15 docs (backlog grooming): split note
- 2026-10-18 notes: provisioning sets the node's ceiling (TP-111)
- 2026-11-07 notes: the node ceiling is TP-183 now (split from TP-111, owner's MVP cut)
- 2026-12-27 rewritten to the design the owner approved; the start of a space is TP-408
- 2026-12-27 backlog → in-progress — owner: agent-ssh, branch: tp-038-set-up-over-ssh (the same in thinkpol-admin)
- 2026-12-28 built; `lab/setup_test.go` is the "Done when": the connection breaks once during each command that goes over SSH. RR32 and RR40 are closed
- 2026-12-28 in-progress → review
- 2026-12-28 merged; PRD S2 keeps its old wording until the owner has seen the new one
