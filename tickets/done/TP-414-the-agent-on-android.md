---
id: TP-414
title: "The agent runs on Android"
milestone: later
area: agent, mobile
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-405]
refs: [PRD.md#release-plan, docs/design/overlay.md#node-agent]
owner: agent-android
branch: feat/tp-414-agent-on-android
---

## Goal
A phone runs the same agent as a computer: it joins by a link, takes new maps, and has the modes, exits, transports and defaults the computers have. What the window shows is TP-415.

## Decisions
- The owner, 2026-12-27 and 2026-12-28: React Native for the window, in a process of its own; Android only.
- **Three processes in one app.** The *window* (React Native) shows and asks, and holds no key. The *holder* (Kotlin) keeps Android's VPN open, tells the core about networks and the screen, and shows the notification. The *core* (Go) is the agent. If the core dies, the VPN stays open and the phone's traffic waits until the holder has started it again.
- **The window speaks the local API**, as the desktop app does.
- **Android's side of the agent's ports is adapters of its own.** The TUN comes from the holder as a file descriptor, its routes and what goes around it are Android's to set, names are answered from the TUN's packets, and the MTU is fixed when the TUN is made.
- **No kill switch**: Android has its own ("Block connections without VPN"), which also cuts off the apps that are left out.
- **Idle links are suspended unless the member, `config.json` or the space says otherwise**: a phone runs on a battery. With the screen off the holder keeps the phone awake until they are, a minute at most.
- **Google's push service is left out of the VPN**, so it wakes a phone whose links are suspended (TP-359).
- **The binding is a Go module of its own in this repo** (`mobile/`), so `golang.org/x/mobile` isn't a dependency of thinkpol. The app has a repository of its own.
- A changed network: links are dialed anew at once, and none while there is no network (TP-179).

## Won't handle
- Letting others in, relaying, being an exit. Several spaces.
- The list of apps, plugins as apps: later tickets. The window's screens: TP-415.
- The holder and the core dying at the same moment: everything goes direct for 1 to 11 s, as Android spaces its restarts (RR109). Android's "Block connections without VPN" is the only full remedy.
- Android's "Private DNS" set to a provider's name goes past the space's names.
- Joining while the window is closed: it pauses, and the next opening shows that it still waits for the approval.
- A new version of a split tunnel list in a running tunnel: it's in use from the next Connect, as Android takes new routes only with a new VPN. The first arrival of a second list waits as well.
- A phone removed from the space, or whose first Connect failed for good, while the window is closed: it doesn't connect by itself again, only once the app is opened.
- Traffic in the clear between the phone's start and the agent's, and while the app is updated (RR109).

## Done when
On an emulator, against containers: the app joins by a link and is approved, opens a page through the exit, reaches another machine by name, follows a new map, and is back after its core is killed with nothing sent in the clear meanwhile, and after the whole app is killed. Wi-Fi to mobile data and back costs about a second. The window closed, its process is gone and the tunnel goes on.

## Notes
- The test app of TP-364 showed what the packet path needs on Android; its notes list it.

## Log
- 2026-12-28 created in backlog, at the owner's go
- 2026-12-28 backlog → in-progress — owner: agent-android, branch: feat/tp-414-agent-on-android
- 2026-12-28 seen on an emulator (Android 16) against containers: everything under "Done when". Wi-Fi to mobile data costs 0.25 s and back less than 0.2 s; at rest the links are suspended after some 10 s, and the next packet takes 0.14 s. Not seen: a real phone, a real change of networks, IPv6, days on a battery.
- 2026-12-28 in-progress → review — lint, Linux tests and the race runs of `path` and `mobile` pass. One full lab had two failures, both of `reality`'s gate: `TestAQuietDeviceHasNoLink/reality`, where the gate got no new threads from the OS, and `TestOnlyWhatGoesThroughTheGateSuffersWithIt/supervisor`, whose cause wasn't seen. Alone they passed 3 of 3 and 5 of 5 times.
- 2026-12-28 review → done — merged. A full lab passed on the code merged with TP-036
