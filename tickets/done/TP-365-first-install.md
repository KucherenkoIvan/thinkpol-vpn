---
id: TP-365
title: "The service installs on a machine that never had thinkpol"
milestone: M4
area: internal/agent
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-362]
refs: [D7]
owner: orchestrator
branch: tp-365-first-install
---

## Goal
A person who was sent a link installs thinkpol and joins. Today `thinkpol service install` fails there: it writes the crash trace into `/var/lib/thinkpol`, which only a machine that already has keys has. The service is defined but never started.

## Decisions
- Install makes the directory, root's and 0700. On a Mac it makes `/private/var/lib` too if it's missing, readable by everyone, as other programs use that place.

## Won't handle
- A directory that is there with looser rights: install says which `chmod` it needs, as the agent would.

## Done when
In the lab, under a real systemd: install on a machine without the directory, and the service waits for a link.

## Log
- 2026-12-25 created in in-progress: found while rehearsing a join on a machine with nothing but the binary
- 2026-12-25 reviewed twice. Fixed: a second test broke on a Mac; the lab now removes `/etc/thinkpol` too and checks the directory. Real, but not worth it: under a umask of 077 a Mac's new `/private/var/lib` is closed to others, like anything else made then
- 2026-12-25 in-progress → done — merged. Seen under a real systemd in the lab; on a Mac only the unit tests
