---
id: TP-410
title: "The space's defaults in the admin app"
milestone: M4
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-409, TP-038]
refs: [docs/design/configuration.md#defaults-from-the-space]
owner: admin-defaults
branch: tp-410-space-defaults
---

## Goal
The admin sets an option for the whole space in one place, and for one node where that node needs another value.

## Decisions
- [The design](../../docs/design/configuration.md#defaults-from-the-space) is the owner's, 2026-12-27.
- A window *Defaults*, outside the canvas, has one field per option. A node's window has the same options: each shows the space's value until it is changed there, and can go back to it.
- `spec.yaml` has `defaults:` for the space and the same keys for a node. `tpol-admin map build` works out each node's values, so the file alone builds the same map as the app.
- The five switches have defaults too. They fill in a node's switches as it is added, in the set-up window as well, and nothing afterwards.
- What a machine set up over SSH allows follows its switches, not the defaults.
- Before Publish the list of changes names the nodes a changed default reaches.

## Won't handle
- Policies and groups of nodes.
- Saying which members have chosen something else: a node doesn't report its member's choices.
- A machine that is set up over SSH and turns out to be a node of the space already, by its keys: it gets the switches picked in the window, and those may be there from the space's defaults. They show as on before *Set up*, and the list of changes has them before Publish.
- The same value in another spelling, like 30s-60s for 30s-1m: the field keeps what was typed until the window opens again, and leaving it adds an undo step that changes nothing.
- A `defaults:` that somebody wrote into `spec.yaml` with nothing in it: the app refuses to add to it, names the line and changes nothing. With an option in it, or without the block, it works.

## Done when
In a test of the app, a default set in the window reaches the maps of the nodes without a value of their own and no other's. A node set back to the space's value follows it again. A changed default for egress leaves every node's switches as they were.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-28 backlog → in-progress — owner: admin-defaults, branch: tp-410-space-defaults
- 2026-12-28 decided while building it:
  - The space's `defaults:` stand at the top level of `spec.yaml`, the switches' in the same block.
  - *Defaults* opens from the top bar, as *Maps* does. A node has them on a tab of its window. × beside a value takes it away, so the space's holds again.
  - An option that nobody set says "built in": the app doesn't repeat thinkpol's own values.
  - The space has the timings of every built-in transport to set, a node those of its links' transports.
  - The space's timings go only to nodes with a link by that transport. A node's own go into its section as written.
  - Where a neighbour on a link has another timing, both nodes' tabs name the other end and its value. It stops nothing.
  - A changed default for a switch is a line in the list of changes, "for new nodes".
  - In the set-up window a switch that can't run beside those before it (ingress, relay, egress, LAN) isn't picked, and tunnel never is, as ssh would lose the machine.
  - A device that joins by a link gets the switches of its join request, not the space's, and is drawn without the space's while it waits.
  - Before the first map the list of changes doesn't name the space's defaults, and "Take all back" leaves them.
- 2026-12-28 in-progress → review
- 2026-12-28 review → done: merged. Read whole, nothing found. Lint and the Go tests of thinkpol-admin pass again; the page tests are the author's run.
