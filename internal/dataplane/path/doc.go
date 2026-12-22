// Package path is the path layer (docs/design/overlay.md "Data plane"): a WireGuard
// conn.Bind that gives WireGuard one stable endpoint per peer and picks
// between the peer's candidate paths underneath, and the relay that moves
// other nodes' packets along. It opens no socket (a lint rule holds it to
// that); everything travels over transport links to adjacent nodes.
//
// # Destination routing
//
// Relays, chains and device-to-device traffic are one mechanism: packets
// are routed by destination node id. A [Node] is one node's path layer. It
// keeps a link to every adjacent node its [Table] says to dial and takes
// the links adjacent nodes open to it ([Node.Serve]). Each WireGuard
// message travels in a packet frame with a header of [HeaderSize] bytes:
// destination node id, source node id, a hop limit, and the link's seq
// and ack (see frame.go for the layout; a relay writes its own seq and
// ack). The header sits inside the transport's seal, so none of it
// shows on the wire. A node receiving a packet:
//
//   - addressed to itself, hands it to the [Bind] that has the source as a
//     peer, or drops it;
//   - addressed to another node, forwards it along its [Route] for the
//     destination with one hop less (capped at its own hop limit), never to
//     the neighbor it came from, if it knows the source (a route to it, or
//     an adjacent node); anything else is dropped.
//
// A relay never decrypts what it forwards: it moves opaque WireGuard
// packets, and only to the destinations its section lists. The source id
// tells the destination which peer (and so which WireGuard device) a
// packet is for, and gives WireGuard an endpoint it can answer. Relays drop
// packets from sources they don't know; they already see those ids as the
// destinations of the replies. The source check is loose because the maps
// need not route both ways alike yet: a reply may come back through
// another hop than the one it was sent to. Once the map builder makes
// routes symmetric, it can become a strict reverse-path check.
//
// A sender starts a packet with [Options.HopLimit] hops ([DefaultHopLimit],
// 8), every relay caps what a packet keeps at its own limit and takes one
// off, and none forwards a packet that would arrive with none left. So a
// routing loop the maps contain ends after at most HopLimit-1 relays.
//
// # Send queue
//
// One writer per link writes its frames in three lanes: probes, replies
// and close notices first (liveness's own, up to maxProbes+1); then the
// WireGuard control lane: handshake messages (initiation, response,
// cookie reply) and keepalives (data messages of keepaliveSize bytes,
// which no IP packet is), told by their type and length, the node's own
// and relayed alike, up to wgControlLane, but a packet after every
// wgControlBurst of them while packets wait, since anything can be shaped
// like one; then packets, up to [Options.QueueLen]. A full lane drops what
// comes next: [Counters] QueueFull (probes and packets; the local API's
// path.queue_full, with a Bind's full receive queue) and
// WGControlQueueFull (path.wg_control_queue_full); each link's own are on
// its [LinkStatus].
//
// The packet lane runs CoDel (RFC 8289) at dequeue: once packets have
// waited more than 5 ms for 100 ms, it drops the packet at the head, and
// the next ones sooner (100 ms / √count) until a packet waited less, or
// is the last one waiting; QueueExpired (path.queue_expired) counts them.
// The wait runs from send to the writer taking the packet, so a transport
// that holds the writer (Jitter, BatchWindow) counts as queue. A queue
// that only tail-drops holds QueueLen packets before its first drop: 1.4 s
// at 2 Mbit/s, which inner TCP sees as delay and then as a burst of
// losses.
//
// To a link whose transport implements transport.BatchWriter and has
// coalescing on in its own options (reality's coalesce, off until TP-338's
// record-size gate passes; docs/design/transports.md "Writing what is
// already queued"), the writer hands the transport each
// frame it takes, in the lanes' order, and says whether frames still wait
// in the lanes; a call with no frames and none waiting ends the record
// there. Record sizes are the transport's: path keeps none. It hands the
// transport the pace estimator's current half window's rate
// (transport.PathView.CurrentRate) for a record cap, and learns only
// whether a write reached that cap. The transport writes records of its
// cap while frames wait and the rest at once when they don't.
// Whether frames still wait is read after CoDel took the frame, since admit
// can empty the packet lane, and the writer never waits for a frame while
// the transport holds part of a record: it has the transport write it
// first. Nothing waits at the writer. A WireGuard handshake message
// (initiation, response, cookie reply) or a liveness frame (probe, reply,
// close notice) gets a record of its own, what the writer took before it
// written first, until the writer's run (the frames taken since its lanes
// were last empty) has written a record of the cap; after that it rides
// like a packet. Keepalives ride. A lone handshake that ends a record early
// spends one of the link's cut tokens, one per 100 ms with a burst of two
// (with none left, it rides); one taken while nothing is held, and every
// liveness frame, spend none: a relayed peer can shape handshakes, never
// liveness frames. Each frame is stamped with its seq and counted as before, and
// counts as written once the record that carries its last byte is written:
// liveness and the pace estimator time it from that write. A frame the
// transport refuses as too long is refused alone, before it joins. A udp
// link's unit is a datagram, one per frame, and what is held goes out in one call.
//
// What the lanes can't reach is the outer TCP's own send buffer below the
// writer (a reality link's unsent bytes): under a saturating upload at
// 2–20 Mbit/s the lab measured 0.1–1.2 MB unsent with the kernel's own
// bound, 0.4–0.8 s at the rate, whatever the link queue. So reality
// bounds it (TCP_NOTSENT_LOWAT, its unsent_limit_bytes: the reality
// package doc), and the packets that would have waited there wait in
// these lanes instead: with it, at 2 Mbit/s and a 100 ms round trip,
// handshakes complete about 0.3 s after falling due rather than 7 s, and
// the median round trip under load is 243–267 ms rather than 729–764 (3
// runs each, TP-305); CoDel drops about half as many packets as before
// and the WireGuard control lane never fills. At 100 Mbit/s and 100 ms
// the default bound and the control arm (the same build with the bound
// off, the kernel's own) measured within noise: medians of 77.8 against
// 78.4 Mbit/s with the order balanced (16 runs each) and 78.3 against
// 76.6 (6 each); pooled with two labs that ran the bound first every
// time, 76.4 against 78.6 (25 each, −2.8 %, single runs 61–82). Off
// (unsent_limit_bytes 0), at 2 Mbit/s the lanes still halve the median round
// trip under load (0.73–0.79 s against 1.58–1.68 s with the legacy queue)
// and cut the inner TCP's retransmits to a third, but handshakes wait
// behind the outer buffer; at 5 Mbit/s goodput was about 8% lower (one
// run per cell).
//
// The bound's default size is the link's own (reality.NotSentFor), from
// what this layer measures of it (pace.go) and hands its transport as a
// transport.PathView on the node's watcher tick, every half second:
//   - the rate: the highest rate the writer wrote at in the window (two
//     half windows of 5 s), from the link's bytes out, sampled with the
//     clock on each tick at least 250 ms after the last, except over an
//     interval in which the transport changed its bound (the socket took
//     a raise up at once, which isn't the rate the link carries). Beside
//     it goes the current half window's own (CurrentRate), which follows
//     a drop within a half window and a tick and reads 0 on a link idle
//     that long: what a batching transport caps its units by;
//   - the round trip: the shortest in the window, from probes (the far end
//     replies at once) and from one frame at a time that expects an answer
//     (liveness's rule: no replies, no keepalives), timed from its write
//     to the first ack that covers it, if that came within the answer
//     window's top (Options.Response.Max). A later ack is the far end
//     having had nothing to write: on an idle link the reply to a probe
//     waits for the far end's next probe, 8–24 s.
//
// A long silence turns the window's halves rather than emptying them, so
// one late sample never discards a better one before it. The minimum, not
// liveness's smoothed round trip: under load that includes the queues, the
// bound's own among them, and a bound sized from it would grow the delay
// it is sized from. With the minimum the bound's own part can't run away:
// a sample includes at most the bound's bytes at the rate (bound ÷ rate),
// and under a two-way load the far end's bound too, which its acks wait
// behind. With the bound a quarter of rate × minimum, the minimum settles
// at no more than 4/3 of the path's own round trip under a one-way load
// and twice it under a two-way one, so the bound's fixed point is a third,
// or a half, of rate × the path's round trip. The transport's step keeps a
// bound within a step of that: climbing from the floor it stops a step
// past a quarter (TestPaceAfterIdleUnderAOneWayUpload,
// TestPaceClimbsBackFromBelowCapacity); after the path's round trip falls
// it may stay up to 0.6 (one-way) or 1.5 (two-way) of rate × round trip,
// and no higher (TestPaceAfterAQueueDrainsUnderATwoWayLoad). The drain
// assumption: the minimum is the path's own round trip only if some sample
// in the last 5–10 s came while the bottleneck's queue was short. A
// standing queue that never drains is part of the path's round trip as far
// as this layer can see, and the bound follows it, up to 0.6 (one-way) or
// 1.5 (two-way) of the rate times the path with its queue, never by its
// own bytes (TestPaceUnderAGrowingQueue); a frame waiting past the answer
// window doesn't count, so past it only probes measure the path.
//
// [Options.LegacyQueue] is the lab's baseline only: one tail-drop queue
// for every packet frame, no WireGuard control lane, no CoDel, as before
// this queue; production never sets it.
//
// Each relay's map section holds a forwarding table ([Table.Routes]): per
// destination, the adjacent next hops, several for a hop group in the
// middle of a chain, and a next hop may be the destination itself. A
// sender knows only its candidate first hops per peer ([Peer]): adjacent
// nodes, or the peer itself for a direct link. Each relay knows only its
// next hops, so no node holds a whole path. Device-to-device through a
// relay is a first hop whose route delivers to the other device; a chain
// ru-entry → nl-exit is the exit peer reached with ru-entry as its first
// hop, whose route leads to nl-exit. First hops and next hops come in
// priority order, the order [Failover] follows.
//
// # Liveness
//
// Links don't report liveness: a datagram link whose far end died just goes
// quiet. docs/design/path-liveness.md sets out the rules and their bounds;
// liveness.go is them. Every frame carries a per-link seq and the newest
// seq read from the far end (its ack), serial numbers inside the seal
// (frame.go). An answer is a frame whose ack is newer than any before or
// covers the latest frame written: proof that the far end reads this end.
// Received traffic alone proves only that the far end reaches this one.
// A seq more than a reorder window (1024) behind the newest read, or a V1
// probe flagging acks on a link that reads seqs already, is a new link at
// the far end (a udp redial or restart lands on this end's open link) and
// is acked from then on.
//
// Busy: a frame that expects an answer (any but replies, close notices
// and WireGuard keepalives, told by length) written S after both the
// latest answer and the previous such frame opens a burst, due an answer
// within S + R; one written S after the latest answer within a burst is
// due one within R. A write the transport holds (a stream whose send buffer
// is full, behind a blackhole) counts as a frame written when it began, or S
// after the latest answer if it began sooner: the frames queued behind it
// are never written, so nothing else would start the clock. The invariant
// this rests on: the writer says so (beginWriteLocked) before every
// transport call that can block, one that only flushes frames taken earlier
// included, and again once that call returned (endWriteLocked), however many
// frames it finished and whether or not they carry seq and ack. S is drawn
// per answer from [Options.Burst], its top shrunk by D, both ends' shaping
// delay; R is the probes' smoothed round trip plus four deviations, clamped
// to [Options.Response]. Under two-way
// traffic acks keep coming and no probe goes. A link past its deadline is
// suspect: it probes at once, ahead of queued packets and through
// transport.WriteControl, and if no answer came by T/2 again, to its
// siblings too (its neighbor's other links, and the next up candidate of
// every peer and route on its neighbor), which turn suspect themselves.
// With no answer within T = 2·[Options.ControlHold] + D + R it closes,
// sending a close notice the far end obeys, and a dialed link is redialed
// through its endpoints in priority order with a backoff
// ([Options.RedialMin], [Options.RedialMax]). A dialed link up on a
// fallback endpoint dials the earlier endpoints of other transports in the
// background (prefer.go), a round after each wait in
// [Options.PreferRetry], spread ±25 %; endpoints of its own transport
// aren't dialed beside it, since they may share the far end's listener
// and the link's credential, and a listener keeps at most two links per
// credential (a stream listener; a datagram one, one), the second slot
// left to loss-driven redial (Loss). The first whose link stays up for
// [Options.PreferProof] takes the traffic, make before break: both ends send on it while the
// fallback is still open (a follower that dialed it sends there until the
// leader's packets follow, and the leader follows a link it accepted once
// the follower's packets come on it, if that link is newer or its own is
// suspect), and the fallback stays open, idle but probed, while the move
// is young (10·PreferProof, at most 30 s), then closes with a close
// notice: for that window the node holds two links to the neighbor. If
// the new link dies young, the fallback takes the traffic back, and the
// move is a strike: the next return waits PreferRetry.Max, doubled for
// each further strike in a row (up to 16·PreferRetry.Max), so a censor
// that passes probes and kills bulk traffic can't make a link swing
// between the two (RESIDUAL-RISKS.md RR71 says what the attempts show);
// one that dies young with the fallback gone is replaced through the
// fallback's endpoint. If the fallback dies while a link is on probation,
// that link takes over at once; while a background dial still waits for
// an answer, that dial is given up, so the link is redialed no later than
// without one. The neighbor counts as up from the fallback's first answer
// on.
// So a link dying under traffic is found within S + R + T of its last
// answer, 2.0–4.5 s unshaped. Packets moving to another of a neighbor's
// links, or a peer's to another first hop, make a link silent for R
// suspect at once.
//
// Idle: a link without an answer for I, drawn per wait from its
// transport's range ([Options.Idle]: 8–24 s on reality, 5–14 s on udp),
// turns suspect: one exchange per drawn wait, a dead idle link found
// within I + T. A link is up from its first answer until it closes.
// [Counters] counts liveness's own frames, probes, replies and close
// notices, written and read (ControlSent, ControlReceived), so that busy
// links sending none shows from outside (the lab checks it).
//
// Each link draws S, I and its first seq from a generator of its own
// (math/rand/v2's ChaCha8), seeded once from crypto/rand when the link is
// made; [Options.Rand] replaces them all, for tests.
//
// D is this end's shaping delay (transport.Shaping.MaxDelay), from the
// dial config or, on an accepted link, the link itself, doubled: the far
// end's isn't known here and is taken to be the same. Today's transports
// refuse delay shaping, so D is 0 on them.
//
// Older nodes read neither acks nor frames with seq and ack (V1 nodes,
// V1 frames): a link writes V1 frames, every probe flagging that this end
// reads acks, and keeps the V1 rule (a probe every 2 s while unanswered
// that long, closed 6 s after its last answer) until the far end sends a
// probe with that flag or a frame with seq and ack. Replies don't count:
// V1 nodes copy flags back. A relay writes its own seq and ack; a V1
// node's packet with no room for them goes on as V1, neither counting nor
// answering.
//
// A link never answered closes after [Options.DialTimeout] (6 s by
// default). [Node.Neighbors] lists a dialed node that never gave a link as
// down once a dial attempt has failed (as with no route) or DialTimeout has
// passed since the dial started, whichever comes first, so a dial that
// never succeeds reads like a link that died; a first dial still waiting
// for an answer isn't listed before that. The deadline counts from the
// latest dial start: a map change of the node's endpoints restarts the
// dial, and the clock. A probe's token counts the link's probes (a V1
// probe's first four bytes are the link's first seq less one instead),
// and a reply counts by its token only if it answers a probe still
// awaited. Its round trip is an
// upper bound: a transport that shapes may hold each probe and each reply
// up to transport.MaxControlHold, which T leaves room for. Latency
// comparisons belong on traffic nobody holds, such as WireGuard's
// handshake round trip.
//
// # Loss
//
// Liveness closes a link that went silent; a link that works but keeps
// losing packets under it is replaced, never closed (redial.go,
// docs/design/path-liveness.md "Loss"). A dialed link whose transport
// reads its outer connection's resend counters ([transport.ResendReader]:
// reality, on Linux and macOS) is read every 2 s while it sends data
// (its probes and replies don't count), and its bytes sent are cut into
// windows of 512 KiB, each judged by its resent share; a window that
// takes over a minute starts over. Two windows in a row resending the
// threshold or more ([LossRedial], default 4 %), with the link's transport
// reporting it degraded (below), make the dial loop try a
// fresh connection to the same endpoint: it must come up and stay up for
// [Options.PreferProof], then the traffic is handed over to it as on a
// return to a preferred endpoint (handOver, one machine for both, here
// with a judge): both ends send on it, the old link open and idle beside
// it. Its first window, slow start, is skipped; if the mean of its next
// two is under the threshold and at most half the baseline (the mean of
// the two windows that started the try), it carries on and the old link
// is retired; otherwise the old link takes the traffic back and the
// candidate is retired. Either way the loser stays open, reading, until
// the far end's packets come on the winner and twice its round trip has
// passed (or keepFallback), and what is queued on it has gone out, so
// nothing either end sent on it is lost; a candidate judged better that
// closes before then, or as keepFallback runs out, hands the traffic
// back, the try no better. A
// candidate not judged within 2 minutes (too little traffic) carries on.
// The next try waits [LossRedial.MinWait] (default 2 minutes) after a
// judged better candidate, doubled for each try in a row whose candidate
// was no better (judged so, never up, closed, or unjudged), and an hour
// once three in a row were, each wait spread ±25 %; at most
// [LossRedial.MaxPerHour] (default 4) tries start in any hour. A try
// whose old link closed first learned nothing and is in none of the
// counters, but it dialed: it counts toward the hour's cap and waits as
// the last try did. The waits never pass the hour's, however long
// [LossRedial.MinWait]. The waits live as long as
// the dial loop: a restart or a table change that redials starts them
// over. [LossRedial.Off] measures and shows the share, and never tries. A
// try stops a return's background dials (a candidate they had up closes
// without a strike), which start over once it ends. [NeighborStatus]
// counts a dial loop's tries and where the traffic went ([RedialCounts]);
// a link's share is its transport's to show (reality's Diag). Each try logs one
// line once it ends: the old link's baseline, and the candidate's mean
// when it was judged. The accepting end retires a neighbor's accepted
// links of a transport but one, the one it sends on if that is open
// (else the newest), once the newest of them has been up past a try's
// length (shadowAfter): a stream listener keeps a credential's two newest
// links for these tries, and what outlives one is a credential holder's
// link beside the far end's own. Only the newest's age counts, so a try
// on a link older than that bound is judged like any other. Datagram
// links have no counters: what they lose is never resent, and only
// liveness judges them.
//
// # Health
//
// A link's transport judges it too ([transport.Link] Health:
// docs/design/link-health.md): healthy, degraded or down, with a short
// reason. The dial loop pulls the verdict of the link it holds every
// 2 s, and nothing else's: the accepting end acts through liveness and
// the shadow rule above, and a dial loop's candidates are judged by
// their trial. No pull happens while a hand-over or a try runs (up to
// keepFallback, 30 s, or a trial, 2 minutes): a down then waits for its
// end. A held link its transport reports down is closed, and the dial
// loop counts that as a failed dial: the next endpoint, after a backoff,
// so a transport that reports every link down isn't redialed at once,
// forever.
//
// A try needs the transport to report the link degraded besides the
// meter above, until TP-323 drops the meter. reality's verdict is its
// own loss windows (reality.LossWindows), with the node's threshold and
// the meter's numbers, cut from the very reads the meter takes: each link
// has one meter for its life, and only its meter's reads read its
// counters, so both see the same windows at the same shares. What
// differs is the run: hold starts the meter's run over whenever it takes
// a link on (a new one held, a hand-back, a candidate kept), while the
// transport's lossy windows in a row go on, so a link that reads degraded
// may wait for the run, at most two windows, before a try; the run also
// sets the waits and the judge's baseline. The two clocks (the node's,
// the transport's) are read a moment apart, so a window that completes
// exactly at its age may start over in one and be judged in the other.
// [LinkStatus] has the verdict as last pulled while the link carried the
// traffic (none on a link never asked, nor once the traffic moved off
// it) and the transport's diagnostics ([transport.Link] Diag), read for
// each status.
//
// # Paths
//
// A [Bind] serves one WireGuard device. Its endpoints are peers' node ids;
// for every batch WireGuard sends, the peer's [Selector] picks one of its
// candidate first hops ([Choice], [Candidate]), by default [Failover].
// WireGuard's session is with the peer, not with the first hop, so
// switching first hops (entries of a chain) keeps the exit and the
// connections open through it. Traffic to an adjacent node stays on one of
// its links: the lower node id keeps its link while it is up, the higher
// sends where the lower's latest packet came from (else where its latest
// answer came from). Packets are never spread across first hops packet by
// packet: they would arrive out of order, which TCP handles badly.
//
// [Failover] follows the priority order with hysteresis: it stays on the
// current hop while that is up, and a hop earlier in the order takes over
// only once it has been up for [Failover.HoldDown] (20 s by default), so a
// flapping primary doesn't pull traffic back and forth. Failover follows
// links only: a node notices its own first or next hop failing, and
// switches once the link is closed (above). A
// path that breaks further on goes unnoticed until end-to-end probes of
// each path come with hop groups (TP-031).
//
// Both ends of a pair choose, so one of them leads (the lower node id) and
// the other follows: on the next packet it sends, it takes the first hop
// the leader's latest authenticated packet came through, if that hop is up
// at its end too, and never returns to its primary on its own. A Bind
// learns that hop from WireGuard: the endpoints handed up with received
// packets name the first hop they came through, and WireGuard adopts an
// endpoint only from a packet it authenticated. Only a hop that is one of
// the peer's first hops counts, and only for [Options.FollowFor]. Cookie
// replies, which WireGuard sends before authenticating anything, neither
// move a choice nor count. Relays in the middle keep one next hop per
// destination and fail over on their own links with the same selector,
// without following.
//
// # Hop groups
//
// Not yet (TP-031): a chain hop that is a group (ru-entries) with a
// selection policy: failover (priority order), lowest-latency, or spread
// (each device sticks to one member, and devices are spread over the
// members). At the start of a chain the group becomes the device's
// candidate first hops, one per member; in the middle, a relay's next hops
// toward the exit. The path layer is to score the members (handshake
// success, loss, latency) and switch with hysteresis. Today the map can
// already list several first or next hops, and [Failover], the only
// [Selector], judges them on link liveness alone.
//
// # MTU
//
// [MessageBudget] is the largest WireGuard message a link carries under a
// transport's shaping: transport.MaxPacket less [HeaderSize], never more
// than [MaxMessageSize]. The layers above take WireGuard's own overhead off
// it for the TUN's MTU.
package path
