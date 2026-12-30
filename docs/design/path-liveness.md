# Path liveness

How a node tells that a link to a neighbour works. The mechanism is in [`path`](../../internal/dataplane/path/doc.go) "Liveness". [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

- **Only an acknowledgement proves a link.** A packet that arrives shows that the neighbour reaches this node, not that this node reaches the neighbour.
- **A busy link isn't checked:** packets both ways carry acknowledgements. A dead one is found 2.0 to 4.5 s after the last of them.
- **An idle link is checked now and then,** after a wait drawn at random. A dead one is found within 26 s on `reality` and 16 s on `udp`.

The numbers here are the defaults. A transport's `idle_check` and `wakeup_limit_seconds` change them ([configuration](configuration.md#configjson)).

## Acks in the frames

```
packet:       kind=6 | hop limit | destination [8] | source [8] | seq [4] | ack [4] | WireGuard message
probe, reply: kind=2, 3 | flags | token [8] | seq [4] | ack [4] | map version [8]      flags: bit 1 closing, bit 2 with it: suspended
```

Each frame on a link has a number (seq) and the newest number read from the other end (ack), both inside the transport's encryption. They belong to the link, start at random and wrap around (RFC 1982). A relay writes its own.

- **An answer** is a frame whose ack is newer than any before, or covers the latest frame this end wrote.
- **Some frames expect no answer:** replies, close notices and WireGuard's keepalives.
- **A new link at the other end** may land on the one still open here, after a restart or a new dial. Its numbers start afresh, so a seq more than 1024 behind the newest is taken as a new start and acknowledged from then on.
- **The map version** in probes and replies is how neighbours notice a [new map](control-plane.md#the-signed-map). It is there always, so a new map changes no frame's size. A busy link sends one probe after a new map.
- **A new link** probes at once and then every 2 s until its first answer, and closes after 6 s without one.

## Busy links

| Term | Rule |
|---|---|
| P | when the latest answer came. A frame written at least S after both P and the frame before it opens a burst, and moves P to itself |
| S | the wait before silence counts, drawn at each answer from 0.5 to 1.5 s |
| R | the time an answer may take: the smoothed round trip plus four deviations, between 250 ms and 1 s |
| T | the time a probe may take: 1 s + R + the transport's wakeup limit, and the shaping delay of both ends if there is one |
| Suspect | no answer within R of a frame written at least S after P, or within S + R of a burst's first frame |
| Probing | a suspect link probes at once and, without an answer, again after T/2, then to its siblings too |
| Dead | no answer within T of being suspect. The link closes and sends a close notice; the end that dialled it dials again |

So **a link that dies under traffic is found within S + R + T of its last answer: 2.0 to 4.5 s**, at any end still sending, whichever direction broke.

- **Bursts.** The last frame of an exchange, such as a TCP acknowledgement, leaves soon after an answer, so it starts no clock and the link goes idle. The first frame after a pause allows for a slow response.
- **Sparse sender.** With a frame every X s, the next frame opens the burst: a dead link is found X + 2.0 to 4.5 s after the last answer.
- **One-way streams.** The sender gets no packets back that would carry an ack, so it probes every 0.75 to 2.5 s.
- **Held writer.** On a dead stream the send buffer fills, one write hangs, and nothing after it is written. So a write in progress counts as a frame written when it began. A `reality` link whose TCP stalls for longer than S + R + T is therefore closed and dialled again.
- **Deep send buffers.** Late answers are no silence as long as they keep coming. But a one-way upload whose send buffer holds more than about 2 s of data delays the probe past T, and a working link is closed (RR65). On Linux and macOS the unsent bytes are bounded (`unsent_limit_bytes`) and a probe goes ahead of every queued packet, so this takes a bound that is off or very large. Windows has no such bound.
- **Receive-only end.** An end that only receives learns of the break from the other's close notice. On `reality` the notice can be stuck behind the stalled stream. Then a frame on another link of the same neighbour makes this one suspect, or the idle rule finds it. The sender has moved on by then.
- **Which of several links carries.** Between two neighbours the one with the lower id leads and stays on a link while it is up; the other sends where the leader's latest packet came from.

## Idle and double failure

Each end probes after no answer for a wait that is drawn anew each time: **8 to 24 s on `reality`, 5 to 14 s on `udp`**. The probe covers the other end's latest frame and the reply covers this end's, so one exchange serves both: one per 13 s on average on `reality`, 8 s on `udp`. A dead idle link is found within the longest wait plus T, 26 s or 16 s. `udp` waits less because a NAT forgets a silent connection.

A link that is [suspended](../../internal/dataplane/path/doc.go) ("Suspended links") isn't checked: it is closed until the next packet.

**Siblings.** A suspect link's second probe also goes to the neighbour's other links, and to the next hop in line for each destination that this one carries. So if both the link and its replacement are dead, that is known within 5.5 s.

**A refresh**, a member asking how things are, sends one probe on every link that is up, at most every 2 s.

## Loss

Liveness closes a link that went silent. A `reality` link that keeps losing packets never goes silent: TCP sends them again, and the link crawls. On some paths this happens to some connections for as long as they live, while a new one beside them is fast. So **silence closes and dials again; loss replaces the connection** ([how](link-health.md#the-endpoint-rule-and-cooldowns)). `reality` judges its own links and reports `degraded: loss`.

| Term | Rule |
|---|---|
| Counters | the TCP connection's bytes sent and sent again, as the system counts them: `TCP_INFO` on Linux (from 4.6), `TCP_CONNECTION_INFO` on macOS, `SIO_TCP_INFO` on Windows. `udp` has none and is never judged |
| Sample | every 2 s, on the link that this node dialled and that carries the traffic |
| Window | 512 KiB sent; one that takes over a minute starts over |
| Lossy | 4 % or more sent again (`loss_threshold_percent`) in two windows in a row, until a window under it |

Bytes are counted, not packets, as a download's many small acknowledgements would hide the loss. The threshold lies above what an upload that fills a slow line causes itself, up to about 2 %.

**The dial.** On such a path a connection's first packet may never be answered, and the system's retries share its fate. So `reality` gives a TCP connect 2 s (`connect_timeout`) and then tries a new one, within the dial's 6 s.

## What shows from outside

An observer on the path sees none of the above as such, but the packets have times and sizes. Waits are drawn at random so that no fixed beat marks a link. What still shows is RR65 (the exchange on an idle link, WireGuard's rhythm), RR71 (a device that keeps trying a blocked address) and RR73 (a lossy connection being replaced).
