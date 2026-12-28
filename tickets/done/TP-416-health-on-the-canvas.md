---
id: TP-416
title: "The canvas shows what is wrong with any machine"
milestone: M4
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-041]
refs: [A8]
owner: claude
branch: tp-416-canvas
---

## Goal
A broken link between two servers, or a server nobody hears from, shows on the canvas, wherever the admin is.

## Decisions
- Owner, 2026-12-24: on the canvas only what is wrong, no bars and no numbers; everything else in a machine's Health tab.
- Owner, 2026-12-28: wrong is a broken link between two servers, a server nobody hears from, and a problem a server reports. A phone or a laptop that is offline isn't; it shows in its Health tab.
- The Health tab of any machine lists its links: transport, delay, speed, since when up or down, why it failed last; below them what the machine reports, and what happened in the last minutes.
- "Nobody hears from it" is told apart from "this app can't reach it" by the other servers' reports.

## Won't handle
- A button that reads a machine's log: later.
- The admin's computer and the servers may get a smaller MTU, as they are peers now and a path over several links has the smallest of theirs.
- A space from before has no telemetry until its next map; Publish without a change says that there is nothing to publish.
- A link that was down for less than half a minute may be missing from the last minutes: a server writes its record 5 to 30 s after a change. The link's row says since when it is up.
- A map built by hand (`tpol-admin map build`) in a folder that the app never published from: this computer hears only the servers it has a path to. The app's next map adds the others.
- A member's machine that lets others in and isn't a peer of this computer: its Health tab has the servers' word on it, not its own. A path would open it to the admin's computer.
- A server that no other server is linked to and this app has no path to: its Health tab knows nothing, and the canvas doesn't mark it.
- A server that has one other server next to it, over which this app reaches it: when that link is cut, "nobody hears it" stands on it too, as only its phones could say otherwise.
- A server whose clock is set back: its older word stands until it is asked again and again, as with a Health tab open.

## Done when
In the app on the lab's space, a cut link between two servers turns wrong on the canvas and right again after it heals, and a machine's Health tab shows its links from the other machines' reports.

## Log
- 2026-12-28 created in backlog, at the owner's yes to the design
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-416-canvas (here and in thinkpol-admin)
- 2026-12-28 reviewed by two models. Fixed: a worker's restart that is over kept a server wrong, a member's machine that is off was wrong on its link with this computer, the last minutes missed the first event after a quiet time
- 2026-12-28 in-progress → review
- 2026-12-28 review → done, with thinkpol-admin's branch of the same name
