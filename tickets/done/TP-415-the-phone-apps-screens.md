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
- Scanning a join link's QR code: the phone's own camera reads it, and where it doesn't offer to open the link, it is copied and pasted. A scanner in the app would need the camera's permission and a library.
- Whether the app is the Always-on VPN: Android doesn't tell an app. The row opens Android's settings.
- The answer to a tap may be up to a second older than the status shown: the next status puts it right.
- A page of an entry node that a map dropped comes back if a later map has the node again.
- Codes a phone can't cause today are shown as they are, without dashes: "Config differs".

## Done when
On an emulator every screen shows each state the service can be in, light and dark, and every choice takes effect and survives a restart.

## Log
- 2026-12-28 created in backlog, at the owner's go
- 2026-12-28 starts beside TP-414 instead of after it: the owner wants the app today
- 2026-12-28 backlog → in-progress — owner: agent-window, branch: tp-415-phone-screens; the code is in thinkpol-android's `window/`
- 2026-12-28 the native module's contract and all screens are in `window/`, tested against a stand-in of the agent; not yet seen on an emulator
- 2026-12-28 in-progress → review: thinkpol-android e966c17. Seen on an emulator with the real agent: joining by an opened link, waiting, approval, every choice after a restart of the app, the VPN refused and allowed, light, dark, large text, an agent that hangs. The states that space didn't have were seen with the tests' stand-in. Not seen: a real phone, TalkBack, a space with several transports or devices
- 2026-12-28 review → done, merged (thinkpol-android); a real phone is TP-414's check
