---
id: TP-298
title: "`thinkpol service update`: replace the installed binary, wait, roll back"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
needs_human: macos
depends_on: []
refs: [D2, A9]
owner: agent-tp298
branch: tp-298-service-update
---

## Goal
An operator who set up a small mesh (a Mac, a Linux host, a relay) updates each node's installed binary with one command, as root: `thinkpol service update <new binary>`. It checks the new binary runs on this host, keeps the installed one as the previous, installs and restarts, waits until the agent is back in the state it was in, and puts the previous back on its own when it isn't. `thinkpol service update -rollback` swaps back to the previous. Today an update is `<new> service install` over the running service, with no check that the new agent comes up and no way back.

## Scope
1. `thinkpol service update <path>` (root, macOS and Linux):
   - refuses unless a service is installed; runs `<new> version` with a timeout and refuses a binary that doesn't run, is for another platform, or is the installed binary itself (same version and build) unless `-force`;
   - keeps the installed binary as the previous one, at a fixed path beside it, root's, with the installed one's mode, replacing an older previous;
   - installs the new one as `service install` does (the rename; the definition rewritten only if it differs) and restarts the agent;
   - waits, bounded, until the local API answers and the agent is back in its state from before (connected if it was; a server serving with its workers ready); if not, puts the previous binary back, restarts, and exits non-zero saying what failed and that it rolled back.
2. `thinkpol service update -rollback`: puts the previous back the same way, with the same wait, keeping the replaced one as the new previous, so it toggles.
3. `thinkpol status` shows the running agent's version; the update prints old → new.
4. It never touches node.json, the state directory, device.json, the map or keys.
5. Docs: the CLI reference, the runbook's binary update rewritten around the command, docs/design/configuration.md for the new path; a relay in a container is updated by replacing its image (one line).

## Out of scope
- Signed updates over the network, downloading: TP-044.
- Updating a relay's container image: TP-297's section.
- Windows (TP-047).

## Acceptance
- [ ] the refusals: not root, no service installed, a binary that doesn't run, one for another platform, the installed binary itself (unless `-force`), `-rollback` with no previous
- [ ] keep the previous, install, restart, wait, roll back on failure
- [ ] `-rollback` toggles between the installed and the previous binary, with the same wait
- [ ] tests with the service manager and the agent faked: a new binary that won't start, one that starts but never connects, one that works
- [ ] a lab test on Linux under systemd (or Notes say why the lab can't run it)
- [ ] `thinkpol status` shows the agent's version; the update prints old → new
- [ ] docs: the CLI reference, the runbook's binary update, configuration.md's paths
- [ ] `make lint`, `make test` pass
- [ ] device: on a Mac and on a Linux host, an update to a newer build and a `-rollback`, recorded at the owner's next mesh update

## Notes

## Log
- 2026-12-01 filed in backlog
- 2026-12-01 backlog → in-progress — owner: agent-tp298, branch: tp-298-service-update
