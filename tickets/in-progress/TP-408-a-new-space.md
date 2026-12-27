---
id: TP-408
title: "A space begins in the admin app"
milestone: M4
area: admin app, localapi
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-038, TP-385]
refs: [A1, A11, docs/design/control-plane.md#a-new-space]
owner: agent-new-space
branch: tp-408-new-space
---

## Goal
Someone with an empty folder and a rented machine gets a working network without leaving the canvas. Today a space starts with a file written by hand and key files copied around.

## Decisions
- The design is [A new space](../../docs/design/control-plane.md#a-new-space) (owner, 2026-12-27).
- The two calls of the local API are refused on a machine that is in a space already, as joining is.
- The computer the app runs on takes its mode and the kill switch as a machine that joins by a link does.
- Nothing the admin did is lost when the app closes half way: it opens again where it was. The recovery key is the exception: it is made anew until it was saved or printed.
- Branches of the same name here and in thinkpol-admin.

## Won't handle
- An existing space's admin app moving to another computer: TP-036.

## Done when
In the lab, from an empty folder and one bare machine to a device whose internet traffic leaves by that machine, with the app and nothing else. The recovery key is in no file the app keeps.

## Log
- 2026-12-27 created in backlog: the first half of the design the owner approved, split from TP-038
- 2026-12-28 backlog → in-progress (owner: agent-new-space, branch: tp-408-new-space, the same in thinkpol-admin)
