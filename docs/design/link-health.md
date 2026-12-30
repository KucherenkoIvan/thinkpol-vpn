# Link health

How a node judges its links and when it moves to another connection. The mechanism is in [`path`](../../internal/dataplane/path/doc.go) "Switching". [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

**Transports judge their own links.** Each link reports `healthy`, `degraded` or `down`, with a short reason (`degraded: loss`), and shows its internals (loss, unsent bytes) in the status. Core acts on the verdict alone and never reads the numbers. Whether a link still answers is core's own judgement ([path liveness](path-liveness.md)), whatever its transport says.

- Core asks the link that it dialled and that carries the traffic, every 2 s; never a link that it accepted.
- `reality` reports `degraded: loss` ([when](path-liveness.md#loss)). `udp` can't see its loss and reports nothing. None of the built-in transports reports `down` (RR75).
- The contract between core and a transport is in [`transport`](../../internal/dataplane/transport/doc.go).

## The endpoint rule and cooldowns

A neighbour can have several endpoints, each an address and a transport, in the map's order. One loop per neighbour, on the end that dials, decides which is used:

| The connection that carries | The loop |
|---|---|
| closed, or `down` | dials the next endpoint in the map's order that isn't cooling down |
| `degraded` | opens a fresh one to the same endpoint, moves the traffic once it was answered, and closes the old one 10 s later. At most 4 times an hour and at least 2 minutes apart (`redial`), and only while the connection still reads `degraded` |
| on a later endpoint | tries the earlier ones of other transports that aren't cooling down, and moves back the same way |

- **An endpoint that failed cools down** for 2 s, doubled for each failure in a row, up to 5 minutes, spread by a quarter. A failure is a dial that failed while another connection carried, or a connection that closed. An endpoint that carried for 5 minutes starts over. So one that lets a connection up and then swallows the traffic can't keep the link swinging. When nothing carries, cooldowns only order the dials and never hold one back.
- **A new connection isn't compared with the old one.** If it is as bad, it stays until the next try (RR73). If it closes within the 10 s, the old one, still open, carries on.
- **A connection that moved on to an endpoint of its own transport stays there** until it dies. Going back can't be done without a break, as a `udp` listener keeps one link per credential.
- **`link_redial_interval_ms` caps how often an endpoint is dialled.** With a large value, a node whose endpoints all had their dial has no link to that neighbour until the first one's time is over. Going back to an earlier endpoint waits as well, or nothing could take over if it died. Replacing a `degraded` connection doesn't wait, nor does a member's refresh.
- **A suspended connection** ([`path`](../../internal/dataplane/path/doc.go) "Suspended links") hasn't failed: the next dial goes to its endpoint.
- **A map that changes the neighbour's endpoints** connects anew, and starts the cooldowns, intervals and counts over.
- **Transports picked by hand** start them over too, but the connection in use carries on if its endpoint is still among those picked: the earlier ones are tried at once, and it moves as in the last row. If it isn't, it closes at once.

## Configuration

The keys, with their defaults and bounds, are in [configuration](configuration.md#configjson): `link_redial_interval_ms` for all links, and under `transports.<name>` the `redial` (per neighbour), `wakeup_limit_seconds`, `idle_check` and the transport's own `options`. The space can have a default for the first and for the two timings; nothing else of it is in the map.

Core checks the file down to each `options` object and hands that, unread, to the transport. A value that it refuses stops the start with exit code 78, naming the key.
