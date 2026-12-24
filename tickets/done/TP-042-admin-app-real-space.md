---
id: TP-042
title: "The admin app opens a real space, edits it and publishes"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-043, TP-361]
refs: [A1, A5, A6, A7, docs/design/control-plane.md#control-plane-the-controller-on-go-kernel]
owner: agent-admin
branch: tp-042-real-space
---

## Goal
"Edit, press Publish, done" (owner). The app opens the folder a space lives in, shows it, and Publish builds the next map and hands it to the thinkpol on the same machine, from where it spreads by itself.

## Decisions
- (owner, 2026-12-24) thinkpol's API is the contract: the app gives the map to the installed thinkpol through the local API. That call checks it like a map from another machine, and it can be tried by hand.
- Opening a space writes nothing. The spec is the draft: an edit changes its lines at once, and only those it is about, so comments, order and what the canvas doesn't show stay. The live map is what was last built. The app's own file holds the cards' places, undo and the devices that wait to join.
- The spec may be edited by hand while the app runs. That text wins: the edit that met it is refused once, and Undo starts anew.
- Before Publish the app shows what changes, which links reconnect, and who would be cut off. A map that cuts a machine off is refused, as the builder does.
- After it, each machine shows which map it runs. One that is off takes it when it returns.
- Every published map is kept, and an earlier one can be brought back as unpublished changes.
- One app per folder: a second one says so and stops.
- "No exit" is the device's `tunnel: false`. Devices whose exit is removed fall back to the space's default rule.
- A device without any path, which "Publish anyway" allows, sends nothing outside that the rules lead through the space.
- Changing a device's exit keeps its link to the old server, by `chains:` in the spec. Without that the map would leave the link out, as the device has no other use for it.
- A new device's link and its approval each publish a map with only that change, so Undo ends there.
- A rename moves the public key file, never a private one.

## Won't handle
- Creating a new space or adding a server: their own designs come first.
- What the servers see of each other: the app shows only what the thinkpol on its machine knows.
- Signing in from another device: TP-186.
- A line of the spec that stands for several paths, where an edit fits only some of them: refused with the line's number.
- A link that the spec has and the live map leaves out, as the device doesn't use that exit: drawn as any other, without health.
- What the canvas has no picture for (lists, presets, other rules): counted as one change, "other settings", and edited by hand.
- A comment written by hand since the last map goes with "Take all back", which brings that map's text; Undo brings the comment back.
- A folder whose map was never built is refused, and an empty `tpol-admin.db` stays in it.

## Done when
In the lab: a space of two servers and three devices is opened, a chain is changed on the canvas, Publish is pressed, and every machine runs the new map.

## Notes
- Whatever shows a country list also shows its source and the attribution its licence asks for (`lists.Format.Attribution`).

## Log
- 2026-10-10 created in backlog
- 2026-10-10 notes from TP-016 review: list provenance and attribution in the panel
- 2026-10-13 docs (TP-062): do not start before the panel's authn/authz design exists (blocking note)
- 2026-10-15 backlog → blocked — panel authn/authz design missing (backlog grooming)
- 2026-10-15 docs (backlog grooming, review fixes): Blocked by names who can unblock
- 2026-10-15 docs: depends on TP-086 (frontend stack revisit)
- 2026-11-07 docs: the panel design is TP-186; depends on it
- 2026-12-24 blocked → backlog — rewritten as one feature: the panel is the admin app, and it answers only on the machine it runs on, so it no longer waits for TP-186
- 2026-12-25 backlog → in-progress — owner: agent-admin, branch: tp-042-real-space
- 2026-12-25 in-progress → review — thinkpol-admin e62d7e3. `TestTheAdminAppPublishes` passes in the lab: an exit changed and published through the app's API reaches all five machines, and a sixth joins by a link made on the canvas. Not tried: a real space on a real network, and the page in a browser other than Chrome
- 2026-12-25 review → done: reviewed by go-paranoid and Grok, each finding answered; the full lab passes (5m21s). Removing the server behind the default exit writes `default -> direct`: the list of changes says so for each device before Publish
- 2026-12-25 after the merge, fixed in thinkpol-admin: once the exit of the machine the app runs on had moved, the app lost sight of the old server and refused join links through it. Its path to that server now stays in the map. Reviewed by go-paranoid and Grok
- 2026-12-25 opened with a copy of a real space, fixed in thinkpol-admin: rules by single name, by address and by list are drawn too, as the spec writes them; a new site goes in front of the rules that cover it, or it would have gone out past the space; steep links no longer run behind other cards. Reviewed by go-paranoid and Grok, findings fixed
