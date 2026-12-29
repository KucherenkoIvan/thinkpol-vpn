# Tickets

A kanban board in plain files. **A ticket's status is the directory it sits in**, never a field inside the file, so the two can't disagree.

```
tickets/
  backlog/       not started (ready once every dependency is in done/)
  in-progress/   being built and reviewed, has an owner and a branch
  blocked/       can't move until something outside the ticket happens (usually a decision)
  review/        built, reviewed and answered; waiting to be merged
  later/         not on the way to v1.0.0; starts only when the owner says so
  done/          reviewed and merged into the `master` branch
```

`python3 tickets/board.py` prints the board (`--all` also lists `later/` and `done/`), the tickets that need a human, and the tickets that are ready to start. `--next-id` prints the next free TP id, counting ids that exist only on local or remote branches (`--next-id KRN` does the same for the separate KRN series); `--check` validates frontmatter and dependencies; `--waves` groups unfinished tickets by what can run in parallel; `--streams` groups open tickets by stream, then milestone. How features are planned, built and merged is in [ORCHESTRATION.md](ORCHESTRATION.md).

## Ticket files

`<ID>-<slug>.md`, e.g. `TP-005-udp-transport.md`. Ids are never reused or renumbered. `TP-` tickets are work in this repo; `KRN-` tickets are work in go-kernel that this project needs.

```markdown
---
id: TP-005
title: Transport port and udp transport
milestone: M0
area: dataplane/transport
stream: transports       # core | isolation | transports | administration | clients | verification
repo: thinkpol-vpn        # or go-kernel
size: M                   # S | M | L | epic
depends_on: [TP-001]
refs: [C1, C6]            # PRD requirement ids (or RR rows), and DESIGN.md#anchor
                          # or docs/design/<file>.md#anchor sections
needs_human: macos        # optional: decision | macos | windows | person
owner: ""                 # set when moved to in-progress
branch: ""                # set when moved to in-progress
---

## Goal          one paragraph: what exists when this is done, and why
## Decisions     what the owner decided, or a pointer to the design file that says it
## Won't handle  cases left out on purpose, and what happens in each
## Done when     what someone will see working, in a few lines
## Notes         pointers and gotchas, if any
## Log           append-only, one dated line per move
```

**One feature, one ticket.** A ticket is a whole feature that works on its own, built by one agent, and small enough to fit in that agent's context. Tickets filed before 2026-12-22 have Scope and Acceptance sections instead; whoever plans one rewrites it in this form first.

**Sizes.** `S`: a small change. `M`: an ordinary feature. `L`: about as much as fits in one agent's context. `epic`: more than that; split it first (see below).

**`stream`** says which development stream the ticket belongs to: a lens on the one board, not a separate plan. `core`: the node runtime (agent, data plane, paths, health, kill switch, config, per-OS network code, the local API's server side, the CLI's code). `isolation`: what keeps spaces, strangers and members' traffic away from each other and from the machine (the supervisor and its workers, the gate, the exit, nodes in containers). `transports`: transports and anti-censorship on the wire. `administration`: controller, map and its schema, signing, spaces, invites, grants, provisioning, hosting, the admin panel, key rotation. `clients`: what a member uses (tray, the CLI's surface, installers' user side). `verification`: the labs, device-test kit, CI, test hygiene, release pipeline, measurements. One stream per ticket: where most of the work lands. `--check` rejects other values and requires `stream` on every ticket, `done/` included.

**`needs_human`** (optional) marks a ticket that can't be finished by agents alone. `board.py` lists such unfinished tickets in a separate NEEDS HUMAN section and marks them with `!` in `--waves`; `--check` rejects other values.

| Value | What the author has to do |
|---|---|
| `decision` | Pick between options (e.g. a library or framework). Agents prepare a short comparison with a recommendation; the author picks. |
| `macos` | Run something on a real Mac (`sudo`, a real network). |
| `windows` | Run something on a real Windows machine or VM. |
| `person` | Something only a real person can do (e.g. a hand-off test with a non-technical member). |

For `macos`, `windows` and `person`, the policy is: agents build and test everything they can in the lab, then hand the author a short checklist of what is left to run by hand. The results go into `## Notes`. A `needs_human` ticket is not `blocked`: it stays in its normal column, and the field only says that a human is needed somewhere along the way.

## Moving a ticket

Always `git mv`, and append a line to `## Log` in the same commit:

```
- 2026-10-10 backlog → in-progress — owner: agent-transport, branch: tp-005-udp-transport
```

| From → to | Allowed when |
|---|---|
| backlog → in-progress | every `depends_on` ticket is in `done/`; `owner` and `branch` are set |
| in-progress → review | the feature does what "Done when" says; the review's findings are answered; `make lint`, `make test` and the lab checks it needs pass; the Log says what couldn't be verified |
| review → done | the branch is merged into `master` |
| review → in-progress | the change needs more work; the Log says why |
| any → blocked | a `## Blocked by` section says exactly what is missing and who can provide it |
| blocked → previous column | the blocker is resolved; the resolution is written into `## Notes` |

Waiting for a dependency is **not** blocked: such tickets stay in `backlog/` and simply aren't ready yet.

## Branches

One branch per ticket, named `<id-lowercase>-<slug>` (e.g. `tp-005-udp-transport`), cut from `master` and merged back into `master`. `KRN-` tickets branch from go-kernel's `master` and follow go-kernel's own rules (docs completeness, tagged releases); the ticket here records the released tag in `## Notes`.

## Splitting an epic

Create the children with new ids and `split_from: <epic id>` in their frontmatter, move the epic's dependents to depend on the right children, then `git rm` the epic. The children's notes carry anything worth keeping from it.

## Source of truth

Tickets implement [PRD.md](../PRD.md) and the design files ([DESIGN.md](../DESIGN.md) and `docs/design/*.md`), with [RESIDUAL-RISKS.md](../RESIDUAL-RISKS.md) and the package docs' links. If a ticket and the docs disagree, the docs win; if the docs are wrong, fix them in the same branch and say so in the ticket's log.
