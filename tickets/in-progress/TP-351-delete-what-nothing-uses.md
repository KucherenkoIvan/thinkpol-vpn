---
id: TP-351
title: "Delete what nothing uses: old frames, idle settings, the lab's old queue"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [D4, docs/design/path-liveness.md#acks-in-the-frames, docs/design/configuration.md#configjson]
owner: agent-tp-351
branch: tp-351-delete-unused
---

## Goal
The code a person reads before the next tag has no part that exists only for nodes, settings or comparisons that are gone. Fewer lines, same behaviour.

## Decisions
- **Frames and rules for older nodes go.** Every frame between nodes carries its number and acknowledgement from the first one on, and one set of timers judges a link. There is no older node to talk to (no backward compatibility for now: owner, 2026-12-13). All nodes of a space update together.
- **Settings that are read, checked and ignored go:** `links.failover`, `device.defaults.failover`, `skip_when_degraded` of both transports. They were there for TP-325, which is put off (owner, 2026-12-23); it brings back what it needs.
- **The lab's old send queue goes** (`LegacyQueue`, `THINKPOL_LAB_PATH_LEGACY_QUEUE`), with the half of the lab test that compared against it. The queue's own limits stay tested.
- **A new address isn't blamed for the old link's death:** when a move is cancelled because the old link closed, the address it was trying isn't set aside as failed.
- **`device.fail_closed_after_crash` says what it does:** its help names the split tunnel settings it acts on. What it does stays as decided (PRD D4).
- **The outside tools' table says why** nDPI flagged a carrier: for the missing web protocol in its greeting, or for a tunnel it saw inside.

## Won't handle
- A node of a build before this one: its links don't come up. Update every node.
- A `config.json` that still has one of the four settings is refused at start, with the key named.

## Done when
None of these names is left in the code, every lab test passes, and the product has clearly fewer lines than before.

## Log
- 2026-12-23 created in in-progress (from the code tour before the tag) — owner: agent-tp-351, branch: tp-351-delete-unused
