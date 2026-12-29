---
id: TP-451
title: "Opening the app after Quit connects, with Connect at start on"
milestone: M5
area: agent
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-373]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: "agent-start-after-quit"
branch: "tp-451-start-after-quit"
---

## Goal
Somebody with "Connect at start" on quits thinkpol and opens the app again: it connects, as after a restart of the machine. Today the service starts and stays disconnected (seen on a Windows PC, 2026-12-29).

## Decisions
- With the switch on, a start after a `Quit` connects; with it off it doesn't. The app and `tpol start` do the same, on macOS, Linux and Windows (owner, 2026-12-29).
- The kill switch stays off after a `Quit` until the member turns it on, as before.
- A disconnect without a `Quit` stays one: a crash, an update or a switch of spaces after it doesn't connect.
- A quit leaves no record of this boot's connect choice, so the next start asks connect-on-boot, as a boot does. `thinkpol up` drops it as it ends, after the node and the local API: a quit that fails, a `Leave` and a crash before that keep "disconnected".

## Won't handle
- An install or an update of a service that was quit starts it, and that start connects too with the switch on.
- `thinkpol rollback` in the moment a quit's service is still ending: its "disconnected" can be dropped with the record, and the next start goes by the switch.
- A record that can't be removed: the quit works, and the next start stays disconnected.
- Android: its core keeps the record.

## Done when
On Linux in the lab, with connect-on-boot on: `quit`, `start`, and the tunnel is up with no other command; with it off it isn't. After `disconnect` and a killed agent it stays disconnected, with connect-on-boot on too. `desktop-client.md` says it as it is.

## Log
- 2026-12-29 created in backlog, at the owner's yes
- 2026-12-29 backlog → in-progress — owner: agent-start-after-quit, branch: tp-451-start-after-quit
- 2026-12-29 in-progress → review — `TestKillSwitchUnderSystemd/quit` has every line of "Done when", seen failing without the change; both reviews answered. Not checked: macOS and Windows, on real machines
- 2026-12-29 merged to `master`: lint, unit tests and the full lab pass. Stays in review until it was seen on a real Windows PC or a Mac
