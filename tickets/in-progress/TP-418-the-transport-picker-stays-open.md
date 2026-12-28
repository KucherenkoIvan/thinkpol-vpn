---
id: TP-418
title: "The transport picker stays open while its member picks"
milestone: M5
area: tray app
stream: clients
repo: thinkpol-tray
size: S
depends_on: []
refs: [docs/design/glossary.md#a-members-node]
owner: "agent-tp-418"
branch: "tp-418-picker"
---

## Goal
Several transports of a connection are picked in one go. Today the picker closes after each click and has to be opened again for the next one.

## Decisions
- Found by the owner, 2026-12-28.
- What the button opens has the same rows as today (*Automatic*, the transports with their place in the order, *Off*) and stays open until a click elsewhere, Esc, or the button again.
- Each click takes effect at once, as today, and the rows show it without closing.

## Won't handle
- Dragging transports into another order.

## Done when
Three transports are picked in an order of the member's own with the picker opened once, by mouse and by keyboard.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-418, branch: tp-418-picker (the same name in thinkpol-tray)
