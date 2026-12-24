---
id: TP-364
title: "Does our core run on an Android phone, and what does idling cost it?"
milestone: later
area: dataplane
stream: clients
repo: thinkpol-vpn
size: M
depends_on: []
refs: [R10, docs/design/milestones.md]
owner: ""
branch: ""
---

## Goal
An answer, not a product: a bare test app with one button that runs the data plane inside Android's VPN service, on a real phone, with a map copied by hand (owner, 2026-12-24).

## Decisions
- The code is thrown away: it stays on a branch of its own and isn't merged. What the client needs from the data plane is written down here.
- The first Android client's scope (owner, 2026-12-24): connect, disconnect, status; joining by a link or QR code with the switches overlay and tunnel; the list of apps that use the tunnel (R10); coming back after a restart and a network change. Not in it: being a server or an exit, several spaces, health graphs, an app store, widgets, TV.
- (owner, 2026-12-24) The app list rather than Android's own "Block connections without VPN": with that on, an app left out of the VPN has no network at all. The listed apps can then leak only while thinkpol itself isn't running.

## Won't handle
- Joining by a link, the app list from the space, a restart of the phone.

## Done when
The app connects on a phone, a site opens through the exit, another machine answers, it survives Wi-Fi going away and coming back, and the battery used in some hours of idling is known, against the same hours without it.

## Log
- 2026-12-24 created in later
