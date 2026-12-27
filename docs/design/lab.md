# thinkpol-vpn — Censor lab design

How the disguise is judged, and how what the lab can't show is tested on real devices. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Censor lab

The test suite: devices, servers, an "internet" target and a real site for camouflage, each a set of Linux namespaces inside one Docker container, joined by a router. The links delay, lose and limit unless a test says why not. The router is where a censor would sit: it captures what crosses.

The lab has no censor of its own (owner, 2026-12-22): one we write tests our own guesses. Three checks judge the disguise instead:

- **Tools we didn't write.** nDPI, with its heuristics for obfuscated traffic, and OpenGFW read captures of a real browser's traffic, carried by each transport. Either one taking `reality` for a tunnel fails the run, and so does one that misses what it is known to catch (plain WireGuard; for nDPI, a plain TLS tunnel too), since its silence would say nothing.
- **A real browser beside it.** The same pages loaded by the same Chrome without a tunnel: the sizes, rate and timing of our records next to the browser's own. There is no pass mark; a person reads it.
- **A stranger's probes.** Whatever a non-member sends a `reality` server, it answers as the camouflage site does; anything else fails the run. That holds for connections the server hands to a worker too: a stranger's never reach one, and a worker takes as many ChangeCipherSpec records as the listener itself.

`make lab-dpi` prints the first two ([lab/README.md](../../lab/README.md), "Outside tools").

**What it proves is little.** These tools are not a real censor: they are public, look at one connection at a time, and name what their authors met. nDPI always notices that a plain TLS tunnel's hello names no web protocol, which `reality`'s does, but finds the TLS inside it only in some runs; OpenGFW never did, so its word on `reality` says little. A pass says that `reality` isn't caught by what anyone can download, not that it can't be caught, and the browser's table shows plain differences no tool here looks for (RR65, RR93). A real censored network is tried by hand before a release, with the owner's yes each time.

The lab also checks two things that aren't about the disguise:
- **Isolation:** two spaces share an entry node, and every attempt to reach across fails.
- **Seizure:** a snapshot of a node's disk and memory is searched for member IPs, names and destinations.

## Device testing

What the lab can't show (macOS's routing socket, mDNSResponder, pf, sudo) is shown on a real Mac by `devicetest` ([lab/devicetest](../../lab/devicetest/doc.go)), a Go tool in this repository run only by the owner. Its predecessor was a private bash kit of about 12k lines that ran the checks, judged them and restored the Mac; its bugs cost whole device runs (a guard that voided every capture, decodes to empty text that made checks unable to fail), and its tests were stubs that couldn't reproduce root, routing or setuid behaviour.

Decisions:

- **Record, don't judge.** A run saves evidence (root reads, a capture, snapshots, `thinkpol diag`, timestamps) and never decides PASS or FAIL; an agent judges the evidence afterwards, and a judgement that recurs becomes a Go test over a recorded fixture or a `diag` field.
- **Go, in this repository**, against Python or keeping bash. Go calls the product's own readers (firewall's pf readers, trusteddir, netcfg's default-route lookup, the lab's pcap reader) where Python or bash would re-parse what the product writes and drift from it, as the kit's copy of the route-record format did. Its safety machinery gets real tests: real processes, kill -9 and fsync on any machine, real root in lab nodes; bash's stubs gave false greens. A static binary runs under sudo with no interpreter to set up. Python would be quicker for one-off steps; a plan is data, so it needs neither.
- **A frozen safety core** ([lab/devicetest/safety](../../lab/devicetest/safety/doc.go)) is the only root code, in a binary of its own that links no plan: typed changes, each with its undo synced to a journal before it is made, a dead-man process, and a restore that compares the Mac with its baseline and keeps a run pending until it is clean, or, in a later boot, until nothing of the run's can be left (RESET-BY-REBOOT) or the owner closes it by name (FORGOTTEN); neither is ever CLEAN. It is pinned by a hash test; changing it takes its own ticket and the owner's approval.
- **Plans are data,** one per ticket, and do only what they list; a ticket's plan is never bigger than its change.
- **A broken recorder is caught before any change:** the capture must see a marker, miss a filtered one and decode through the evidence path within 10 s.
- **Private stays private:** evidence lives outside every git checkout (`~/thinkpol-evidence/`, never pruned), and what names a server will come from a private file, read only by plans that need it.
- **One terminal,** every line timestamped; physical steps are asked for there.
- **Reboot tests print a recovery sheet;** the harness installs nothing that acts at boot.

Migration: the old kit runs the end-of-phase device run as it is, and is retired right after it. Then the harness gains its exit-server driver (a container on the owner's server, everything naming it in the private file), then one plan per M2 ticket as each reaches its device run, then the end-of-phase checklist as a plan. The kit's judging code, stub tests and two-terminal sessions are not ported.
