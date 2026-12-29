---
id: TP-447
title: "The app shows the sites looked up lately, and a tap makes a rule"
milestone: M5
area: thinkpol-android
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-424]
refs: [R4]
owner: ""
branch: ""
---

## Goal
A member finds out which names a page or an app really uses, and sends one of them direct or into the tunnel with a tap.

## Decisions
- Owner, 2026-12-29: after the MVP. The picture comes first and needs their yes.
- The list stays in the phone's memory and holds the last minutes only.

## Notes
- Where it comes from: a rule for `ya.ru` seemed to do nothing on `ya.ru/internet`. That page is `yandex.ru`, and it asks `ipv4-internet.yandex.net` for the address, which nobody can guess.

## Log
- 2026-12-29 created in later
