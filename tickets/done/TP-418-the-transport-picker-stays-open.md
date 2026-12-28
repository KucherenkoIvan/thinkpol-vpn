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
- Swapping the only transport of the only entry node that is on by taking the old one out first: none left is *Off*, and that disconnects, as before. Ticking the new one first avoids it.
- Another app that comes to the front closes the picker, as it does a menu. What was picked stays.

## Done when
Three transports are picked in an order of the member's own with the picker opened once, by mouse and by keyboard.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-418, branch: tp-418-picker (the same name in thinkpol-tray)
- 2026-12-28 checked in the app against the stand-in: three transports picked with the picker opened once, by mouse, by keyboard and through the accessibility API; it stays open when a click is refused and closes when the page is replaced or the window closes. Not checked: VoiceOver's speech itself, and macOS older than 26
- 2026-12-28 in-progress → review — reviewed by Grok and Claude, findings answered; lint and tests pass
- 2026-12-28 review → done, merged (thinkpol-tray)
