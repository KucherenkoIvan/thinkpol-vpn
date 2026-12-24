---
id: TP-043
title: "The admin app draws the network, and everything is done on the drawing"
milestone: M4
area: ui
stream: administration
repo: thinkpol-admin
size: L
depends_on: []
refs: [A7, docs/design/control-plane.md#control-plane-the-controller-on-go-kernel]
owner: "agent-canvas"
branch: "tp-043-canvas"
---

## Goal
The admin sees their machines and links on one canvas, switched between Network (the real connections) and Overlay (where traffic goes), and changes both by hand: pull a line, drop a server, open a window. With example data; a real space comes with TP-042.

## Decisions
- (owner, 2026-12-24) The first iteration is built as the approved mock-up has it, in the Windows 95 look (grey bevelled controls, navy title bars, a white canvas). Every colour, border and font stays in one place, so the look can change without the layout.
- (owner) One change of direction at a time from here on: layout, visual style or behaviour, so each can be judged.
- (owner) Labels only, no explaining sentences. Nothing is linked by itself to a new machine. Nothing splits or moves on hover. A link's window is separate from a machine's.
- (owner, 2026-12-24) Health is a tab of its own in the machine's and the link's window, beside Settings. The canvas shows no live numbers and no bars; health appears on it only when something is wrong. Links are never hidden or bundled. `Arrange` stays, and works only when pressed.
- Three colours carry state and nothing else does: grey is live, blue is mine and not published, red is broken. A device that is off is grey.
- The page never decides what is allowed: the Go side answers what a pulled line would do and what is in the way.

## Won't handle
- A real space, real health, publishing: TP-042. Until then the app says that it shows an example.
- Phones and narrow windows below 700 px.
- Space policies, sites, a trace of one packet: later.
- A line let go within the few milliseconds before the app has answered what it would do: nothing happens, pull again.
- A move sent to the app's API without one of its coordinates puts the card at 0 there. The page always sends both.
- Pulling a line without a mouse. Everything else has a key or a button.

## Done when
On the example network of 5 and of 28 machines: add a machine, link it, set where its traffic leaves, undo and redo, see the list of changes, throw them away. All with the mouse, and the same after a restart.

## Log
- 2026-10-10 created in backlog
- 2026-10-13 docs (TP-062): do not start before the panel's authn/authz design exists (blocking note)
- 2026-10-15 backlog → blocked — panel authn/authz design missing (backlog grooming)
- 2026-10-15 docs (backlog grooming, review fixes): Blocked by names who can unblock
- 2026-10-15 docs: depends on TP-086 (frontend stack revisit)
- 2026-11-07 docs: the panel design is TP-186; depends on it
- 2026-12-24 blocked → backlog — rewritten as one feature of the admin app: the owner decided the stack (TP-086), the place and the look of a first iteration. Signing in from other devices is not part of it (TP-186)
- 2026-12-24 docs: health is a tab in the windows; on the canvas only when something is wrong; the owner chose the Windows 95 look
- 2026-12-24 backlog → in-progress — owner: agent-canvas, branch: tp-043-canvas (in thinkpol-admin too)
- 2026-12-24 in-progress → review — both reviews answered; `make lint`, `make test`, `make build` and `make test-page` (the installed Chrome, headless) pass. Not verified: Safari and Firefox, a real trackpad (a fast swipe may zoom instead of move), a screen reader
- 2026-12-24 review → done — merged; the busy links, the first alarm only and a server without an address wait for the owner or TP-042
