# thinkpol-vpn — Multi-connection links design

A link to an adjacent node carried over several parallel transport connections ("lanes"), so a network that shapes each connection doesn't cap the whole link. **Proposed, not approved:** nothing here is built or ticketed until the owner approves it. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md). Related: [transports](transports.md) ("Transports own traffic shape"), [path liveness](path-liveness.md), [routing](routing.md), [`path`](../../internal/dataplane/path/doc.go), TP-299.

**What changes for the owner, if approved**
1. **Wire:** a `reality` link may show up to N TLS connections to its server at once (default cap 4), opened as traffic needs them and closed when it stops. An idle link shows one, as today.
2. **Invariant reversed:** `path` today keeps a neighbor's traffic on one link ("Packets are never spread across first hops packet by packet"). Within one neighbor's lanes, packets are spread and put back in order at the far end. Spreading across *different* first hops stays forbidden.
3. **Map:** a link gets one credential per lane, and the transport's shaping gets lane fields; the controller sets them only once both ends support them.
4. **Plan change (marked):** this work is in no milestone. Where it goes relative to the queued work is the owner's call. No frozen PRD requirement changes. It serves the Performance requirement (≥ 50 Mbit/s) and stays inside C6.

## Problem and evidence

Today a device has **one** link per adjacent node, so one outer TCP connection carries all of that device's traffic to its relay (`startDial`, `internal/dataplane/path/link.go`: one dial loop per neighbor, kept until it dies). Field measurements, 2026-12-01: a home network to a relay on a remote server, about 75–95 ms round trip.

| What | Result |
|---|---|
| thinkpol, one `reality` link | TCP through it 2–5 Mbit/s at bad times, 80–100 Mbit/s at others. The outer TCP showed cwnd 9–17, ssthresh 4–12 and steady retransmits |
| A many-connection proxy client (REALITY-based, one outer connection per inner one), from the same network to a server at a comparable distance | about 185 Mbit/s in a speed test |
| Plain ssh downloads from the server, direct | 1 connection 17.8 Mbit/s; 4 at once 45.5 total; 8 at once collapsed to 7.3 total after about 40 MB |
| Plain ssh, one download to another host on the same network | once 2.5 Mbit/s |
| Status during a slow run (TP-299) | `path.queue_full` in the thousands: the link's send queue overflowing behind a slow outer TCP |

**Reading (inferred, not proven):** the network shapes per connection, and the shaping changes with time and volume. The ssh rows suggest three things: a cap per connection, a gain from a few connections, and a second throttle that reacts to volume or to connection count. So more connections is not always better. One long-lived connection carrying all of a link's traffic is the worst case.

**Ruled out:**
- TUN segmentation offloads. The TP-299 lab shows no effect, and a field A/B is pending.
- A lab artifact TP-299 found: an RTT that rises under a live connection makes cubic's HyStart leave slow start early, at ssthresh 16. That one is real, and it matters for lanes (a fresh lane starts slow), but it doesn't explain the field.

**Not in scope:**
- the `udp` transport's MTU blackhole (its own ticket);
- `reality` uploads slowed on some networks (TP-299 Notes), though lanes may help there too.

## What any design must respect

- **The path layer can't see inner flows.** WireGuard hands `Bind.Send` sealed messages; the inner 5-tuple is inside them. Only the router sees inner packets, and wireguard-go has no channel to carry a flow label from the router to the Bind.
- **One link per credential.** A `reality` listener keeps one link per short id, and a redial with the same short id supersedes the old link (`transport` doc, "Dialing and listening"). Two peer links sharing a short id are both rejected.
- **Stream links are lossless and ordered.** A `reality` link never drops or reorders, so whatever is spread over lanes can be put back in order exactly. `udp` lanes would lose packets.
- **WireGuard's replay window** is 8128 packets in wireguard-go (`replay.windowSize`). Reordering within it is accepted, but inner TCP pays for any reordering that reaches it: spurious retransmits and cut windows.
- **Transports own traffic shape** (C6). How many connections show, and when they open and close, is wire shape. The transport says what is allowed, and the layers above stay inside that.

## Options

**(a) N lanes, packets striped across them.**
- *Gain:* one big flow (a download, a speed test's single stream) gets the sum of the lanes.
- *Cost:* lanes deliver at different speeds, so packets arrive out of order. Unshaped lanes differ little. A lane policed to 2 Mbit/s beside one at 20 Mbit/s reorders by hundreds of milliseconds, and inner TCP collapses.
- *Verdict:* usable only with **resequencing** at the far end (option a′ below).

**(a′) Striping with a bundle sequence number and a resequencer.** The recommended mechanism. Each frame sent on a bundle carries a per-bundle sequence number, inside the seal, next to the per-link seq and ack. The receiving end of the hop releases frames in bundle order. Each lane is FIFO, so a missing number is known lost once every live lane has delivered a later number, or once a hold time H runs out. This is multilink PPP's and MPTCP's data-sequence idea, kept hop-local: a relay resequences what it receives before forwarding, and nothing changes end to end.
- *Cost:* 4 bytes per packet on bundled links, so the TUN MTU is 4 lower; a reorder buffer per bundle; and head-of-line blocking across lanes, bounded by H.
- *A scheduler that keeps lanes even:* join the shortest queue. Each lane's socket keeps little unsent data (`TCP_NOTSENT_LOWAT`, on Linux and macOS; Windows has an ideal-send-backlog query instead), so backpressure reaches the lane's queue in the path layer and a slow lane takes fewer packets. Without that, the kernel's send buffers (megabytes, autotuned) hide each lane's speed, and the reordering comes back.

**(b) Inner flows hashed by 5-tuple to one of N lanes.**
- *Gain:* order kept per flow, with no resequencer.
- *Cost:* one big flow is still capped at one lane, which is the reported case.
- *Infeasible as stated:* the Bind can't see the 5-tuple (above). The ways around it are all worse:
  - patch wireguard-go to carry a label (a fork to maintain);
  - match the router's read order to WireGuard's counters (fragile: keepalives and handshakes interleave);
  - run N WireGuard sessions per exit, one per lane: N keys per device in the map, and N× the rekey rhythm RR65 already flags.
- *Verdict:* rejected.

**(c) Adaptive N.** Not a mechanism of its own: a policy on top of (a′).
- *Grow* by one lane when the bundle's send queue stays above half full for a drawn 1–3 s, or `queue_full` counts, while no lane's goodput rose. *Shrink* to one lane after idle (the idle draw, below).
- *The download problem:* only the dialer (the device) can open lanes, but downloads are the server's sending direction. So the listening end asks for lanes with a "pressure" flag in its control frames, and the dialer acts on it. Growth past what helps is the ssh 8-connection collapse, so grow only while the total goodput rises, and keep the map's cap.
- *Cost:* both ends' support, and a little control traffic.
- *Verdict:* phase 2.

**(d) Rotating lanes: a fresh connection after X MB or Y minutes.**
- *Gain:* escapes shaping keyed on volume or age, which the ssh collapse after about 40 MB suggests.
- *Make-before-break:* open the replacement, move scheduling to it, drain the old lane, then close it. X and Y are drawn per lane from the transport's ranges, never fixed.
- *Cost:* each rotation is a REALITY handshake and a target dial at the server (RR31's upstream tell, once per rotation), and the new lane's slow start (the TP-299 HyStart effect).
- *Failover:* a lane opened to replace another dials the endpoints from the first one in the list, so a bundle that fell back to a lower-priority endpoint returns to the primary when that works again. Today `startDial` never returns while the fallback link lives.
- *Verdict:* phase 2. Rotation is worth it only if the field shows volume- or age-keyed shaping.

**(e) Other ideas, cheaper or complementary.**
- **e1. Server-side congestion control per socket.** Ask for BBR on the server's `reality` sockets with `setsockopt TCP_CONGESTION`. That carries the download direction. Cubic against a policer (steady loss, small ssthresh, as measured) is the worst case for cubic, and BBR keeps more of its rate under a policer. It needs no sysctl change: use BBR when the kernel offers it, else stay on cubic. *Cheapest to test; try it first* (experiment E2).
- **e2. `TCP_NOTSENT_LOWAT` on the single link,** without lanes. It shortens the send-buffer queue under the path layer, which also eases RR65's "deep send buffers" case (a probe stuck behind seconds of data). A part of (a′) that pays on its own.
- **e3. Lanes across the server's addresses** (IPv4 and IPv6, or several ports), if the shaping is keyed per destination address. Allowed by the design (lanes of one bundle may use different endpoints of the same transport), and decided by the field.
- **e4. A QUIC-style transport,** one UDP flow with its own congestion control. Out of scope: UDP is throttled first under whitelists, and `udp` is the baseline.

## Effects on every axis

**Disguise.**
- *What browsers show:* about 6 connections per host on HTTP/1.1, 1 per origin on HTTP/2, more at times (credentialed and anonymous pools, WebSockets, a replacement after GOAWAY). A censor can't see which ALPN was chosen, because TLS 1.3 encrypts it. It sees N Chrome hellos, offering h2, to one name from one client. A long bulk transfer on 2–4 connections looks like a download or a page load, or like the many-connection clients already common on these networks. Many long busy connections to one server is a known proxy shape, though.
- *Rules:*
  - Idle shows one connection, like today.
  - Lanes open only under load, each after a short drawn gap (50–500 ms), never all together.
  - Lanes close by drawn idle times, never together.
  - Rotation volumes and ages are drawn.
  - N is capped at 4 by default, never above 6.
- *Sibling probes:* a suspect lane's second probe goes to its siblings, which now include the other lanes, so probes leave on several connections at once. That is already in path-liveness's table ("ties the links") and now counts per lane. The lab should judge it.
- *A new censor-lab module:* "connections per client→server pair over time". It needs a decision on what is flagged: a browser-like or a proxy-like count.

**WireGuard.**
- One session over the bundle, unchanged. Keys, rekeys and the session's rhythm all stay as they are.
- The resequencer delivers in order, so WireGuard and inner TCP see reordering only for a packet that arrives after its gap was released (after H). The reorder buffer is capped far under the 8128-packet replay window (256 packets per bundle), so a late packet is still accepted.
- Handshake messages are sequenced like data. Cookie replies never move a choice (as today).

**Path liveness and failover.**
- *Each lane is a link:* its own seq, ack, busy and idle rules, as built (TP-080). A dead lane is found within the busy bound (2.0–4.5 s), and its gap is released at H, long before that.
- *Idle lanes close* instead of probing, so idle rhythm stays one link's.
- *Neighbor state:* `neighbor.pick` becomes "the bundle's scheduler" while the bundle has more than one up lane. Leader and follower stay as they are for which bundle is used: a neighbor has one bundle per direction of dialing.
- *Failover to another first hop* happens only when every lane of the bundle is down, as for a single link today.
- *Endpoint return:* new lanes dial from the first endpoint (above), which fixes the "never returns to the first transport" gap.

**Memory and CPU on a small relay.**
- *Per lane:* a TCP socket, a TLS session, two goroutines, a timer and a queue. Queued packets hold pooled 8 KB buffers, so the bundle shares one queue budget (256 packets, as today), not 256 per lane: about 2 MB worst case per bundle, as today per link. The resequencer adds at most 256 buffers per bundle.
- *Kernel:* `TCP_NOTSENT_LOWAT` keeps send-side kernel memory small. Receive buffers grow per lane.
- *Rough total:* 20 devices × 4 lanes = 80 connections, tens of MB at worst on a 1 GB server. To be measured (E4).
- *CPU:* crypto costs per byte, not per lane. Each lane open costs a handshake (X25519 and an Ed25519 signature) plus a target dial, so rotation draws are bounded. Each short id's replay share (1024 hellos per 5 minutes) is far above what lanes and rotation use.

**Fairness between links.**
- A device on 4 lanes takes up to 4 TCP shares at a shared bottleneck, against one-lane devices and other users. Every thinkpol device gets the same policy, and adaptive N grows only while the device's own goodput rises.
- Fair share between spaces (N7, M4) is enforced per space on the node, not by TCP's fairness, so lanes don't weaken it.
- Within a bundle, the scheduler is per bundle. Inner flows share the bundle as they share one link today.

**The map and the controller.**
- *Lane credentials:* a link lists up to N lane credentials (8-byte short ids on `reality`). Each lane is its own credential, so "one link per credential" and the replay share per short id hold unchanged. The transports' wire format doesn't change: no lane index is added to the hello's seal.
  - *Rejected:* a lane index in the seal's reserved byte. It changes what the listener and REALITY's own check read, and it breaks the one-link-per-credential contract.
- *Lane fields in `transport.Shaping`:* max lanes, the opening gap, the idle-close range, and the rotation volume and age ranges. They follow its rules: per end, refused rather than weakened. `udp` refuses them in v1.
- *A bundle flag* says which links carry bundle sequence numbers. Both ends must agree on it, so it lives on the link, not per end.
- *Rollout:* as for shaping today, the controller sets lanes on a link only once both ends' nodes reported supporting them. Until then the link stays single, so old nodes never see bundled frames.
- *The MTU budget* takes off the 4 bytes whenever the bundle flag is set, even while one lane is up, so the MTU never changes under a running link.

**`udp`.** v1: no.
- `udp` lanes are lossy, so resequencing needs timeouts on every loss.
- `udp` has no backpressure, so the scheduler has nothing to balance on.
- Per-flow UDP policing (per 5-tuple) is plausible but unmeasured.
- The credential scheme works for `udp` unchanged (each lane a source port). If the field shows per-flow UDP policing, phase 3 can stripe `udp` lanes without resequencing and lean on WireGuard's window: same path, little reordering.

## Recommendation

**Build (a′) with fixed lanes from the map first; add adaptive N and rotation only if the field asks.** Before any of that, run the experiments below. E1 and E2 decide whether to build at all.

**Main risks:**
- *Head-of-line blocking across lanes* when one lane stalls: bounded by H (about 2× the lanes' RTT spread, clamped to 50–500 ms). Measure it.
- *The connection-count tell,* and the second throttle the ssh 8-connection run hit: hence the default cap of 4 and growth only under load.
- *A shaper keyed on something other than the connection* (per destination address, per client, total volume): lanes then gain nothing. E1 tells this apart.
- *Effort:* a new frame kind, a resequencer and a scheduler in the hottest code path.

## Experiments before building

**E1. Field: is the shaping per connection?** The decisive one. Run on the device's network, interleaved, at least three rounds, at a bad time of day and at a good one:
1. A many-connection proxy client against a server at the same network distance, with its multiplexing **on** (every inner connection in one outer connection, thinkpol's shape) and then **off**.
2. thinkpol's link, measured the same way.
3. Each run moves at least 200 MB, single stream and 4 streams, so a volume trigger shows.
4. Throughout, record per outer connection: `ss -tin` every second (cwnd, ssthresh, retransmits, delivery rate), bytes so far, and the path counters (`queue_full`).

*Reading:*
- Multiplexed is as slow as thinkpol, and unmultiplexed fast: per-connection shaping is confirmed, and lanes will help.
- Multiplexed is fast too: the problem is thinkpol's own (queue, scheduling, cubic). Look at e1 and e2 first, not lanes.
- Rate falls with bytes or age on every connection: rotation (d) is worth it.

**E2. Server-side BBR and `TCP_NOTSENT_LOWAT` on one link.** A lab-only switch, then the same A/B in the field (download only). Measures how much the cheap ideas recover without lanes.

**E3. Lab rig: a shaper per connection.**
- *Where:* the router of a device ↔ relay lab, 50 ms each way, delay applied before the agents start (TP-299's lesson).
- *The shaper:* every TCP flow policed to a rate (5 Mbit/s), falling to a lower rate (1 Mbit/s) once the flow has carried a volume (40 MB). Optionally a cap on the client's total once it opens more than K flows.
- *Built on:* the censor engine's per-flow token bucket (`lab/censor`, Throttle) with a volume trigger, or on nft meters and conntrack byte counts on the router if the userspace queue can't keep up at 100 Mbit/s.
- *Validation:* first with plain TCP (iperf3 `-P 1`, `-P 4`): the rig must reproduce the field's ssh rows in shape before it judges thinkpol.
- *Then a prototype bundle* (fixed N = 1, 2, 4), each against a single link: one inner stream and four, up and down, plus a blackhole of one lane (H and failover).
- *Pass:* N = 4 at least 3× N = 1 for a single inner stream under the per-flow police, with inner TCP retransmits no worse than N = 1 unshaped.

**E4. Cost on the relay.** 20 simulated devices × 4 lanes against one container-mode relay limited to 1 vCPU and 1 GB: RSS, CPU per Mbit/s, kernel socket memory, against 20 single links.

**E5. Disguise.** The matrix rerun with lanes on, with the new connection-count module and `wireguard-rhythm`: no cell may get worse except the new module, whose verdict the owner sets.

## Size and phases

The sizes are rough, and this project's estimates have run about 2× optimistic, so read them with that buffer.

| Phase | Contents | Size |
|---|---|---|
| 0 | E1 field protocol; E2 (a lab-only socket-option switch); E3 rig with its plain-TCP validation | S–M, about 3–5 days |
| 1 (v1) | Map: lane credentials, shaping lane fields, the bundle flag, the controller's capability gate. `reality`: per-lane `TCP_NOTSENT_LOWAT`. Path: bundled frame kind (4-byte bundle seq), resequencer with H, shortest-queue scheduler, one shared queue budget. Lanes: fixed max from the map, opened under load with drawn gaps, closed on idle draws. Status: per-lane rows. Lab: E3 and E4 as tests, a dead lane, lanes vs old node. Docs: `path` doc, path-liveness, transports | L: 2–3 tickets of M, about 2–3 weeks |
| 2 | Adaptive N with the listening end's pressure flag; rotation by drawn volume and age; return to the primary endpoint through new lanes; the censor module for connection count | M–L |
| 3 | `udp` lanes, only if the field shows per-flow UDP policing | M |

**Not in v1:**
- adaptive N and rotation;
- `udp`;
- lanes across different transports in one bundle: a lossy lane breaks the resequencer's rule;
- lanes on server-to-server links: those stay on single `udp` links in the MVP.

## Open questions for the owner

1. Approve resequenced striping (a′) as the mechanism, with (b) rejected?
2. Lane policy lives in `transport.Shaping` (the transport decides what shows on the wire) and the mechanism lives in the path layer: agreed?
3. Default cap 4, hard cap 6?
4. Where it goes in the plan (marked plan change): before or after the queued work, and whether E1 and E2 run now?
