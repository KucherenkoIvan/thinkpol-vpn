---
id: TP-395
title: "Five switches instead of device and server"
milestone: M5
area: netmap, agent, admin app
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-383, TP-394, TP-398]
refs: [A4, N8, docs/design/nodes.md#what-follows-from-the-switches]
owner: "agent-five-switches"
branch: "tp-395-five-switches"
---

## Goal
A node is no longer a device or a server. Ingress, relay, egress, LAN and tunnel say all there is to say, in the map, the space's file, `config.json`, the commands, the apps and the docs.

## Decisions
- The owner approved [the design](../../docs/design/nodes.md), 2026-12-27. What it says follows from the switches replaces every question for the kind.
- `kind` goes from the map and from `spec.yaml`, `mode: server` from `config.json` and `-mode`. `isolation` says that a node runs closed off and only serves; without it a node runs as a member's machine does today.
- `config.json` allows ingress, relay and egress as it does today, for any node. A new file allows none.
- The status names the nodes a member picks transports for **entry nodes**, not relays.
- What can't run yet is refused where the map is built, with the reason: ingress by `udp` or `reality`, relay or egress on a node that doesn't run closed off, and LAN or tunnel on one that does.
- Nothing old is understood any more: the owner updates all nodes together.

## Won't handle
- Anything a node couldn't do before: TP-396 and TP-063 add that.
- The admin app's pages beyond what the word `kind` forces: they are being redesigned.
- A map made past the space's file that links a member's machine to a closed-off node with ingress, relay and egress all off: `netmap.Build` signs it. The admin app refuses to build it, and the node refuses the link, as the map doesn't mark it as one that needs no ingress.
- A machine that was waiting to join while the admin app was updated: the canvas shows it with tunnel off until it joins. Its section isn't affected.
- What a map may hold that a node can't run is noted in three places of the agent (the state, the map's follower, the status). It could be one.

## Done when
No code asks for a node's kind. A space of the same machines behaves as before in the full lab, with sections that name nobody to a node that only serves. A map that asks for what can't run yet is refused with its reason.

## Notes
- Three repositories change together: thinkpol-vpn, thinkpol-admin, thinkpol-tray. Merge in that order; the lab's tools pin thinkpol-admin, which pins thinkpol-vpn.
- Every question that was asked of the kind, and what answers it now:

| Question | Answered by | Where |
|---|---|---|
| Who learns nodes' names and the space's | LAN or tunnel on | `netmap/names.go`, admin's `devmap/plan.go` |
| Who gets rules, chains, presets and exits | tunnel on | `netmap/rule.go`, `devmap/plan.go`, `device.go`, `edit.go` |
| Which lists a node gets | those its rules name, so with tunnel on; one that runs closed off holds every list of the space, for the others to fetch | the spec's `lists`, `agent/servespace.go` |
| Who may be linked with a node that relays or lets traffic out without ingress | ingress, relay or egress on | `netmap.MayLink` |
| Which inbound links ingress off still takes | the other end has ingress, relay or egress on, or it is `p2p` between two with LAN or tunnel on. The map marks the link (`without_ingress`), so a listener needn't know what the peer is | `netmap.WithoutIngress`, `dataplane/inbound.go` |
| Who has routes, forwards, lets traffic out | relay, relay, egress | `netmap/section.go`, `agent/servespace` |
| Who dials whom | an endpoint first, as before; by `p2p` without one, the end with ingress off, then a member's machine rather than one closed off, then the first listed | `devmap.Links` |
| Whose link may go by the egress interface | LAN and tunnel off | `netmap/section.go`, `devmap/spec.go` |
| Which machine opens listeners, and has places | LAN and tunnel off in the map, `isolation` in `config.json` | `netmap/section.go`, `agent/allowed.go` |
| How the agent runs: supervisor and workers or one process; where lists are kept; the crash trace; connect, kill switch, preferences, joining | `isolation` | `agent.Config.ClosedOff` |
| Whether node and map fit | relay, egress or a listener needs `isolation`, LAN or tunnel refuses it | `agent.isolationMismatch` |
| What a new `config.json` allows | nothing of ingress, relay and egress; `-allow` lists them | `config init` |
| Who is an entry node in the status | a node this one has a link to that doesn't sleep | `agent.entryNodes` |
| Health, `status` and `diag` of a node that serves | `isolation` | `agent/status.go`, `diagnose.go` |
| Whose link sleeps, who picks entry nodes, whether two nodes talk, who has to answer before a map is cut over; in the admin app also the canvas' two rows, *server* and *device* in the texts, which lines are drawn for whom | **no switch says it.** `devmap.Node.RunsClosedOff`: LAN and tunnel off, and ingress, relay, egress or a listener there. So a member's machine whose switches are all off stays a member's | thinkpol-admin's `devmap`, `features/network` |
| Which exits a node may pick in the admin app; who may be one | not one that runs closed off (picking an exit turns tunnel on); egress on | `domain/pull.go`, `edits.go` |

- Compared once: every lab map built by the old builder from the old file and by the new one from the new, with the same keys. After the words that changed, the sections are the same, but that a link by `p2p` between two members' machines now says it needs no ingress, which was implied.
- `lab/devicetest/safety` still says "server" and "device" for its machines: it is frozen, and they are only names there.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-27 backlog → in-progress — owner: agent-five-switches, branch: tp-395-five-switches
- 2026-12-27 reviewed by Grok and go-paranoid: no leak and no change for the same machines; the wording they found is fixed, and so is the error of the admin app after an update, which now says to build a map. The full lab passes; its first run found a test merged from TP-407 that still wrote the old config
- 2026-12-27 not verified: real machines (the owner's nodes, a phone, Windows, the Mac app against a real service)
- 2026-12-27 in-progress → review
- 2026-12-27 review → done — merged. `PRD.md` stays as it was until the owner has seen its new wording
