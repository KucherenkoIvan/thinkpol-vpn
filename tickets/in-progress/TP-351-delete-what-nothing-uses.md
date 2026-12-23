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
- **A new address isn't blamed for the old link's death:** when a move is cancelled because the old link closed, the address it was trying isn't counted as failed: its next wait isn't doubled. It still goes after the others in the dial that follows. Trying it first would undo the quick recovery: a dial still under way when the old link dies mostly hangs, and with nothing carrying it would then cost its whole timeout (measured on a fake clock with that address black-holed: up again after 6.4 s, against under 1 s).
- **`device.fail_closed_after_crash` says what it does:** its help names the split tunnel settings it acts on. What it does stays as decided (PRD D4).
- **The outside tools' table says why** nDPI flagged a carrier: for the missing web protocol in its greeting, or for a tunnel it saw inside.

## Won't handle
- A node of an older build. One from before acks existed: its links don't come up. The build just before this one happens to work, since it switches to the numbered frames at the first one it reads, but nothing tests that. Update every node.
- A new link whose first number falls by chance just behind the one its far end last read on the same `udp` link (once in 4 million redials): until its numbers have passed that one, at most 1024 frames, only its probes prove it.
- A frame written before anything was read acks 0, which the far end takes for an answer if its own numbers happen to be there (once in 4 billion): the link counts as up until its first deadline.
- A `config.json` that still has one of the four settings is refused at start, with the key named.

## Done when
None of these names is left in the code, every lab test passes, and the product has clearly fewer lines than before.

## Notes
- **A link's first seconds.** Both ends probe at once, and the first frame already carries its number; its ack is 0 until something was read. The first answer brings the link up, one round trip after the dial, as before, and the busy and idle rules start with it. Until then the link probes every 2 s whatever else it writes, and closes after the dial timeout (6 s): "no answer within 6s". A lost first probe still costs 2 s.
- **A packet with no room for the 8 bytes** can't be ours: every packet starts in `Bind.Send` or as a path probe with the whole header, over a message of at most `MaxMessageSize`, and a relay forwards it at the size it came. One too long for the next link is refused and counted (`path.too_large`), as before.
- **Sizes.** Only a link's first probe and the packets before the far end's first frame grow, by 8 bytes, to the size every later one had. On `reality` that probe is in a record padded to 512 bytes either way; on `udp` it is a datagram of the size of every later probe. No shaping depended on the old size; `reality`'s record tests and three lab tests knew it and now know one size.
- Frame kind 1 and probe flag bit 0 stay free.

## Log
- 2026-12-23 created in in-progress (from the code tour before the tag) — owner: agent-tp-351, branch: tp-351-delete-unused
