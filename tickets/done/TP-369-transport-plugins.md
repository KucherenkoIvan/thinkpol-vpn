---
id: TP-369
title: "Transports as separate programs, on Linux"
milestone: M4
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: L
depends_on: [TP-368]
refs: [C2, docs/design/transports.md#transport-plugins, docs/design/security.md#threat-model]
owner: agent-tp-369
branch: tp-369-transport-programs
---

## Goal
Somebody writes a transport in the language they like, names the program in the config of two Linux machines, and a link runs over it. No new thinkpol build. The contract is short enough to understand in an evening, and there is an example to start from.

## Decisions
- **Separate programs, with `github.com/hashicorp/go-plugin`** (owner, 2026-12-26; MPL-2.0, a new dependency). WebAssembly modules were tried beside them: easier to ship and boxed in by themselves, but slow at encryption, with fewer languages, and most libraries don't work in them. `udp` and `reality` stay compiled in.
- **What a stranger's program does on the machine is for whoever installs it** (owner, 2026-12-26): no hashes, signatures or sandbox of ours. What stays ours: no other program gets around the kill switch because of a plugin, and a plugin can't stop thinkpol or another link.
- **The contract is one `.proto`,** versioned; core refuses a version it doesn't know. A plugin describes itself (name, version, the defaults of TP-368's two timings), opens a link or a listener, and carries packets. Packets go over a gRPC stream, not a socket pair: 1.6 to 2.7 Gbit/s were measured, and every language with gRPC can do it. Many packets go in one message. No mTLS for the same reason: the socket lies in a directory only the plugin's user and root can enter. Settings and keys come over it, never on the command line.
- **A plugin opens its own connections, like any program,** so every library works. It runs as a user of its own, without capabilities, and that user's traffic leaves by the machine's own network: routes and the kill switch let it past by user, the way a server's container mode already tells its worker apart. No other program can use that, and with no plugin running the rule isn't there.
- **Only root can write the program's file and its directory,** or core refuses it: anybody else who could would have the way around the kill switch.
- **One process per transport.** It ends with thinkpol, also when thinkpol is killed hard. A plugin that crashes or hangs is stopped, its links go down, the status says why, and it is started again with growing pauses. What it sends is worth no more than a packet from the internet: queues are bounded and drop.
- **Servers in container mode too:** the supervisor starts the plugin, since the worker can't change users, and it reaches the internet but not the server's private networks.
- Config: `transports.<name>.program`, an absolute path, beside `options`.

## Won't handle
- macOS, Windows, phones: refused with a clear message for now.
- Servers in supervisor mode: refused the same way.
- Listeners on the server's shared public port: a plugin dials, or both ends dial a third party.
- Looking up names for a plugin: thinkpol's resolver may need the very link the plugin carries. It takes addresses from its settings or asks a resolver itself.
- A program that runs while one process fails to connect to it (a space's worker, or thinkpol itself, on a machine out of files or memory): that process has no link over it until the program's next start.
- A program that answers `Describe` but hangs on `Listen`: a server's other listeners, and its map changes, wait up to 5 s each time it is tried again. A shorter wait would shut out slow transports.
- A firewall's own reverse-path check of IPv6 (firewalld has one): it may drop the replies to a program's IPv6 connections. The user turns it off or uses IPv4.
- After thinkpol is killed hard, a program that also ignores the end of its standard input runs on in two cases: its interpreter has file capabilities, or the kill came in the millisecond in which the program was started. systemd ends it with the service; otherwise it is ended by hand.

## Done when
- In the lab two machines talk over the pass-through example, on a bad network, and the transport conformance suite passes against it.
- With the kill switch on, the plugin's connections get out while another user's, and the same user's after thinkpol stopped, don't.
- A plugin that crashes, loops, hangs, floods or grows: its own link goes down, a `reality` link beside it doesn't notice. After thinkpol is killed hard, nothing of the plugin is left running.
- The pass-through exists in Go and in Python, and `docs/writing-a-transport.md` takes a stranger from nothing to a running link. In `docs/design/transports.md` this replaces "Plugins (after the MVP)"; TP-187 keeps only the settings that vary per space.

## Notes
- Sockets that core opens and hands over were tried and dropped: a program can point such a socket at another address, and the kill switch would still let it past. They also were the hardest part of the Python plugin.
- go-plugin's `Kill` waits forever for a frozen program: it needs our own hard kill after 2 s. A pipe held by core lets the program notice that core is gone (gone in 5 ms).
- A program in Go takes 16 to 27 ms to start, 18 MB of memory and 16 MB of disk.

## Log
- 2026-12-26 created and approved (owner)
- 2026-12-26 backlog → in-progress — owner: agent-tp-369, branch: tp-369-transport-programs
- 2026-12-27 in-progress → review: lint, unit tests, both lab tests of programs and the lab runs of firewall, routetable, supervisor and program pass. The lab found nothing in this ticket's code; its tests asked for a destination the rules don't send direct. New: a host's plugin no longer ends the processes of a container's, a machine that asks to join starts no plugins (both reviewers read the first). The pass-through carries 0.4 to 2.3 Gbit/s, by the processor (`BenchmarkPassThrough`)
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass
