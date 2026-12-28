---
id: TP-415
title: "The phone app's screens"
milestone: later
area: the Android app
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-405]
refs: [PRD.md#release-plan]
owner: "agent-window"
branch: "tp-415-phone-screens"
---

## Goal
The app shows what the desktop app's window shows, in Android's own style: joining, waiting for approval with the code, the space with its switch, mode, exit, split tunnel, the links with their transports, and Android's Always-on VPN.

## Decisions
- The owner, 2026-12-28, on a drawing of four screens. Labels only, no explaining sentences. What can't be picked is shown greyed out.
- Everything shown and changed goes through the local API.
- A join link is opened, pasted or scanned.
- Built at the same time as TP-414: the screens are a folder of their own in the app's repository, and one small native module carries the local API's calls and streams.

## Won't handle
- The list of apps, until the map has it.

## Done when
On an emulator every screen shows each state the service can be in, light and dark, and every choice takes effect and survives a restart.

## Log
- 2026-12-28 created in backlog, at the owner's go
- 2026-12-28 starts beside TP-414 instead of after it: the owner wants the app today
- 2026-12-28 backlog → in-progress — owner: agent-window, branch: tp-415-phone-screens; the code is in thinkpol-android's `window/`
- 2026-12-28 the native module's contract and all screens are in `window/`, tested against a stand-in of the agent; not yet seen on an emulator
