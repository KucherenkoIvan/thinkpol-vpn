---
id: TP-373
title: "A member quits and starts the service without root"
milestone: M5
area: agent/service
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [D2, D4, D5, docs/design/desktop-client.md#the-desktop-app]
needs_human: macos
owner: "agent-quit"
branch: "tp-373-quit-and-start"
---

## Goal
Quitting thinkpol ends the service, and opening the app starts it again, on macOS, Linux and Windows, with no password. Today the system starts the service again whenever it ends, and stopping or starting it takes root.

## Decisions
- [The desktop app](../../docs/design/desktop-client.md#the-desktop-app). The call is fixed in `localapi.proto` (`Quit`), and so is the way to start.
- `Quit` turns the member's kill switch off, takes the data plane down, and ends the service with traffic going direct (owner, 2026-12-27). If it can't, the service runs on and says why.
- The system starts the service again after a crash, as today, and not after a `Quit`. After a restart of the machine it runs again and connects only with connect-at-start.
- macOS and Linux: the system holds a small socket for the `thinkpol` group; connecting to it starts the service. `service install` sets it up, `service uninstall` removes it. Windows: the group gets the right to start the service.
- The command line gets the same: `tpol quit`, `tpol start`.

## Won't handle
- A server: its operator uses the system's own tools.
- A `Quit` lost with the caller half-way: the service ends all the same or says it didn't.
- A start in the moment the service is still ending: it can answer "ok" and the service stays down; start again.
- Windows: a member's start in the middle of an install can fail the install; install again.
- An install or an update of a service that was quit starts it.
- A rollback to a version from before the start socket: that binary leaves the socket's files; installing this one again and uninstalling removes them.

## Done when
A member of the group without root quits with the kill switch on: the internet works, nothing of thinkpol is left in the firewall, the routes or DNS, and the service is still down a minute later. `tpol start` has it running, not connected and with the kill switch off, within seconds. A killed agent is still restarted. A user outside the group can do neither.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-quit, branch: tp-373-quit-and-start
- 2026-12-27 built; the labs haven't run yet: `TestKillSwitchUnderSystemd` (its new part `quit`), `TestServiceUnderSystemd`, `TestServiceUninstallAfterAServerCrash`, `TestRollback*`. launchd and Windows are the owner's device steps.
- 2026-12-27 in-progress → review — branch: desktop-lab, joined with TP-371 and TP-372. The lab shows every line of "Done when" on Linux (`TestKillSwitchUnderSystemd/quit`, a killed agent in `TestServiceUnderSystemd`) and found no mistake; the quit is now checked for any firewall table of ours. Not checked: launchd and Windows, the owner's device steps
- 2026-12-27 merged to `master`: lint, unit tests and the full lab pass; stays in review until it was tried on a Mac
