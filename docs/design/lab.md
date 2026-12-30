# The lab and device tests

How thinkpol is tested where a unit test can't reach. How to run the lab is in [lab/README.md](../../lab/README.md). [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## The lab

Devices, servers, an "internet" target and a website for `reality` to imitate, each a set of Linux namespaces inside one Docker container, joined by a router. The links delay, lose and limit unless a test says why not. The router captures what crosses, so a test can look at what an observer on the path would see.

- **Links and paths:** what happens when a link, a hop or a direction dies, under traffic and idle.
- **What bypasses the tunnel:** routes, DNS, the IPv6 guard and the kill switch on Linux, also after a crash.
- **Isolation:** two spaces share an entry node, and every attempt to reach from one into the other fails.
- **Strangers:** whatever a non-member sends a `reality` server, the answer is the website's; anything else fails the run.

`make lab-dpi` has public tools for reading traffic, and a real browser without a tunnel beside it, look at each transport. A pass says no more than that what anybody can download doesn't recognise it.

What the lab can't show: other systems than Linux, a real network, and how a filter in the real world behaves.

## Device testing

What only a real Mac can show (its routing socket, its resolver, pf) is tested with [`devicetest`](../../lab/devicetest/doc.go), a tool in this repository.

- **It records and doesn't judge.** A run saves evidence: what root reads, a capture, snapshots, `thinkpol diag`, times. A judgement that recurs becomes a Go test over a recorded fixture, or a field of `diag`.
- **It calls the product's own readers,** so the two can't drift apart.
- **Only a small core runs as root** ([lab/devicetest/safety](../../lab/devicetest/safety/doc.go)), as a binary of its own. Each change to the Mac has its undo written to a journal first, a second process restores everything if the first one dies, and a run stays open until the Mac is as it was. A test pins the core by its hash, so no change to it goes unnoticed.
- **Plans are data,** and do only what they list.
- **A broken recorder is caught before any change:** the capture has to see a marker first.
- **Evidence stays outside every git checkout.**
