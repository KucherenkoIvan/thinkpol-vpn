// Package path is the path layer (docs/design/overlay.md "Data plane"): a WireGuard
// conn.Bind that gives WireGuard one stable endpoint per peer and picks
// between the peer's candidate paths underneath, and the relay that moves
// other nodes' packets along. It opens no socket (a lint rule holds it to
// that); everything travels over transport links to adjacent nodes. What it
// decides (when a link is dead or quiet, which endpoint is dialed next, which hop a
// packet takes) is in the package decide, apart from the locks, timers and sending.
//
// # Destination routing
//
// Relays, chains and device-to-device traffic are one mechanism: packets
// are routed by destination node id. A [Node] is one node's path layer. It
// dials the adjacent nodes its [Table] says to, some only while there is something
// to say ("The state of a neighbor"), and takes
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
// # Machines that ask to join
//
// A link whose identity is a place (transport.Identity.Place) belongs to a
// machine that isn't in the space yet, a stranger with a secret. The node keeps
// it apart from its neighbors, so nothing that goes through those (routes,
// source checks, [Node.Neighbors]) sees it. It carries liveness and join frames
// alone: anything else closes it, as does an ask that [Options.OnAsk] refuses or
// the ninth on one connection. Its probes tell map version 0, and the version it
// tells is ignored. To an observer it is an idle link: an ask and its answer
// have lengths a packet has.
//
// The asking end ([Options.Ask]) asks once on each connection. Over udp an ask
// or its answer may be lost: with none after 5 s it goes again behind the link's
// next frame, an idle link's probe at the latest, so nothing has a timer of its
// own. Over p2p, whose timing tells news at once, the link's one timer sends it again
// after 1 s, and then twice as long each time. An ask goes again too when the far end's
// link is a new one: a server that restarted has forgotten the request.
//
// A machine that is done closes its links ([Node.AskLast]): over p2p it tells the far end,
// so that the way is free for the node it becomes, and one whose member stopped sends a last
// ask first, over any transport, which withdraws its request.
//
// When an answer changes, the server closes the connection with a notice
// ([Node.HangUp]); the machine dials again, as for any lost link, and asks. Where a new
// connection takes seconds, over p2p, the new answer goes ahead of the notice.
// Join frames are answered on a neighbor's link too: the machine may still ask
// when the map already has it as a node.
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
// coalescing on in its own options (reality's coalesce, on by default;
// docs/design/transports.md "Writing what is already queued"), the writer
// hands the transport each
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
// trip under load (0.73–0.79 s against 1.58–1.68 s with a tail-drop queue)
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
// or a half, of rate × the path's round trip. Climbing from the floor it
// stops within a step below that (TestPaceAfterIdleUnderAOneWayUpload,
// TestPaceClimbsBackFromBelowCapacity); after the path's round trip falls
// it follows every drop down to it (TestPaceAfterAQueueDrains). The drain
// assumption: the minimum is the path's own round trip only if some sample
// in the last 5–10 s came while the bottleneck's queue was short. A
// standing queue that never drains is part of the path's round trip as far
// as this layer can see, and the bound follows it, up to the same share of
// the rate times the path with its queue, never by its own bytes
// (TestPaceUnderAGrowingQueue); a frame waiting past the answer
// window doesn't count, so past it only probes measure the path.
//
// Each relay's map section holds a forwarding table ([Table.Routes]): per
// destination, the adjacent next hops, several where a chain lists several
// nodes, and a next hop may be the destination itself. A
// sender knows only its candidate first hops per peer ([Peer]): adjacent
// nodes, or the peer itself for a direct link. Each relay knows only its
// next hops toward either end. Device-to-device through a relay is a first
// hop whose route delivers to the other device; a chain ru-entry → nl-exit
// is the exit node peer reached with ru-entry as its first hop, whose route leads
// to nl-exit. First hops and next hops come in priority order.
//
// # Liveness
//
// Links don't report liveness: a datagram link whose far end died just goes
// quiet. docs/design/path-liveness.md sets out the rules and their bounds;
// decide.Liveness is them. Every frame carries a per-link seq and the newest
// seq read from the far end (its ack), serial numbers inside the seal
// (frame.go). An answer is a frame whose ack is newer than any before or
// covers the latest frame written: proof that the far end reads this end.
// Received traffic alone proves only that the far end reaches this one.
// A seq more than a reorder window (1024) behind the newest read is a new
// link at the far end (a udp redial or restart lands on this end's open
// link) and is acked from then on. One further than 65536 either way tells this end
// that the neighbor may have restarted without the link going down here
// ([Options.OnUp]).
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
// frames it finished. S is drawn
// per answer from [Options.Burst], its top shrunk by D, both ends' shaping
// delay; R is the probes' smoothed round trip plus four deviations, clamped
// to [Options.Response]. Under two-way
// traffic acks keep coming and no probe goes. A link past its deadline is
// suspect: it probes at once, ahead of queued packets and through
// transport.WriteControl, and if no answer came by T/2 again, to its
// siblings too (its neighbor's other links, and the next up candidate of
// every peer and route on its neighbor), which turn suspect themselves.
// With no answer within T = 2·[Options.ControlHold] + D + W + R it closes,
// sending a close notice the far end obeys, and the dialing end opens
// another ("Switching").
// So a link dying under traffic is found within S + R + T of its last
// answer, 2.0–4.5 s unshaped. Packets moving to another of a neighbor's
// links, or a peer's to another first hop, make a link silent for R
// suspect at once.
//
// Idle: a link without an answer for I, drawn per wait from its
// transport's range ([LinkOptions]: by default 8–24 s on reality, 5–14 s on udp;
// [Node.SetLinks] changes it while links are up),
// turns suspect: one exchange per drawn wait, a dead idle link found
// within I + T. A link is up from its first answer until it closes.
// [Counters] counts liveness's own frames, probes, replies and close
// notices, written and read (ControlSent, ControlReceived), so that busy
// links sending none shows from outside (the lab checks it).
//
// Probes and replies carry the version of the map the node runs
// ([Node.SetVersion]; [Options.OnVersion] hears the far end's), always, so
// their size never changes. On an idle link a new version goes with the next
// exchange. On a busy one, which sends no probes, packets stop putting off the
// wait I that is standing, so one probe goes at its end; if it is lost, another
// after the next wait. Over p2p a probe tells it at once: there may be no server that
// everybody hears it from.
//
// Each link draws S, I and its first seq from a generator of its own
// (math/rand/v2's ChaCha8), seeded once from crypto/rand when the link is
// made; [Options.Rand] replaces them all, for tests.
//
// D is this end's shaping delay (transport.Shaping.MaxDelay), from the
// dial config or, on an accepted link, the link itself, doubled: the far
// end's isn't known here and is taken to be the same. Today's transports
// refuse delay shaping, so it is 0 on them. W is the transport's wakeup limit
// ([LinkOptions]), 0 by default.
//
// A link never answered probes every 2 s, whatever else it writes, and
// closes after [Options.DialTimeout] (6 s by default) and the wakeup limit.
// A probe's token counts the link's probes,
// and a reply counts by its token only if it answers a probe still
// awaited. Its round trip is an
// upper bound: a transport that shapes may hold each probe and each reply
// up to transport.MaxControlHold, which T leaves room for. Latency
// comparisons belong on traffic nobody holds, such as WireGuard's
// handshake round trip.
//
// # Switching
//
// One loop per dialed neighbor (dial.go; the decisions are decide.Endpoints and
// docs/design/link-health.md) holds the link that carries its traffic:
//
//   - The link closed, or its transport reports it down ([transport.Link]
//     Health): the loop dials the next endpoint in the map's order,
//     whatever its transport, passing over those that failed lately. With
//     nothing carrying it goes around all of them, with a backoff
//     ([Options.RedialMin] to [Options.RedialMax]).
//   - Its transport reports it degraded: a fresh link to the same endpoint
//     replaces it, within [LossRedial]'s limits. The two aren't compared.
//   - It is on a later endpoint: the earlier ones of other transports are
//     tried, and the first that answers takes over.
//   - An endpoint fails when its dial does while another link carries, or
//     when the link on it closes. It is then left alone for 2 s, doubled
//     per failure in a row up to 5 minutes; carrying for 5 minutes ends
//     the row.
//   - With [Options.RedialInterval] an endpoint is dialed at most once in that
//     time, whatever became of its last dial: once each had its own, there is
//     no link to the neighbor until the first one's time is over. Going back
//     waits for the endpoint in use too. Replacing a degraded link, or one
//     whose credential ends, doesn't wait.
//
// The map may give an endpoint a previous credential with an end
// ([Endpoint.PreviousUntil]), for a far end still on the map before. A dial
// tries it right after the current one, at the same endpoint. Where the current
// one met silence, which is mostly a blocked path, it is tried only once every
// other endpoint failed too. A minute before the end a link on it is replaced
// like a degraded one, but by the current credential only, and closed if that
// isn't answered.
//
// Replacing a degraded link and going back are make before break: both ends
// send on the new link once it was answered, the old one stays open and
// reading for 10 s (and W), and if the new one closes in that time the old one carries
// on. A follower that dialed the new link sends there until the leader's packets follow; the
// leader follows a link it accepted once the follower's packets come on it,
// if that link is newer or its own is suspect. The neighbor counts as up
// from the old link's first answer on.
//
// Another endpoint of the link's own transport is never tried beside it, since
// they may share the far end's listener and the link's credential: a stream
// listener keeps a credential's two newest links, for the replacement of a
// degraded one, and a datagram listener one. So a link that moved on to an
// endpoint of the same transport stays there until it closes.
//
// Only the dialing end judges a link this way. [LinkStatus] has the verdict
// last read while the link carried the traffic. The waits and counts belong
// to the loop: a map change of the neighbor's endpoints starts them over, with a
// new link. So do transports picked by hand ([Node.TryPreferred]), whether or
// not the order changes, but there the new loop takes over the link and tries
// the earlier endpoints at once. A link whose endpoint is no longer listed closes.
//
// # The state of a neighbor
//
// The links to a neighbor and the loop that dials it report each change, and the node
// keeps what it comes to as one [State], which [Node.Neighbors] hands out:
//
//	state       what is so                              what ends it
//	NeverUsed   a link on demand, and no traffic yet    traffic, or a refresh: Connecting
//	Connecting  the first dial, or the first one after  an answer: Up
//	            a suspension                            a failure: Down
//	                                                    given up, as the network went:
//	                                                    Suspended if it was, or Down
//	Up          a link was answered                     no traffic: Suspended
//	                                                    the last link closed: Down
//	Suspended   closed for want of traffic              traffic, or a refresh: Connecting
//	Down        a link or a dial failed, or there is no an answer: Up
//	            network for the first dial; dialed      after another network, if no dial
//	            again and again, or at the next traffic failed yet: Connecting or NeverUsed
//
// A link that comes up, from either end, ends every other state. New endpoints in the map
// start a neighbor over, at NeverUsed or Connecting. So do transports picked by hand if there
// is no link, unless there is nothing to say: then it stays what it was. The end that only
// accepts knows Up, Suspended and Down. What sends packets goes by the links
// themselves, never by the state.
//
// # Suspended links
//
// A link that suspends ([Link.Suspends]) is there only while there is something to say:
// one to a machine that may sleep (a link on demand), any link of a machine that has it
// so, or one that the map says it of. Its loop waits for traffic with a peer behind the neighbor, either way: a
// WireGuard message with a packet in it, or a handshake. Traffic with a peer counts for
// the links to all its first hops, so the second entry node's stays warm too.
//
// After 3 minutes without traffic the dialing end suspends the link: nothing more goes
// into it, and a goodbye follows what is queued. The far end answers with another
// and closes, and that closes this end. A goodbye without an answer goes again after 0.6 s,
// or a round trip's time if that is longer, and after 2 s this end closes alone. Without the
// answer it couldn't tell a lost goodbye from a closed datagram link, where another one opens
// a link. That still happens when the answer is lost: the link reads the goodbye and closes
// too, and the neighbor stays Suspended. An answer may also reach the next link, which took
// over the last one's at the far end: a link that isn't being suspended ignores a goodbye.
//
// While the machine rests ([Node.Rest]) it takes 16 s, just over the 15.3 s after which the
// last of WireGuard's timers has fired; a link woken sooner after its suspension than it had
// been kept is then kept twice as long, up to the 3 minutes. A node with all links suspended
// runs no timer and sends nothing.
//
// A link's transport may refuse (transport.Suspender). The link then stays as it is, checks
// and all, and the loop's next check, 2 s later, asks again. If it breaks meanwhile it is
// dialed again, as if there had been traffic. A machine that rests waits no
// longer for it than for any other link ([Node.Rest]'s caller has the limit). A transport
// that agreed is told, at both ends, that this is a suspension.
//
// The next packet, or handshake, wakes the loops of all its peer's first hops and waits in
// the [Bind] for the first link that comes up, for as long as the longest of these dials may
// take: its limit, and [Options.DialTimeout] for the link to be answered. A handshake goes
// by every link that comes up until the peer is heard, since the first may lead to a
// server with no way to the peer; a probe with it shows the relays the way back. A woken
// loop starts at the endpoint that carried last, once its [Options.RedialInterval] is over. Two kinds of traffic don't wait: what
// another hop's link can carry, and nothing at all for a dial that asks the far end
// through the tunnel (transport.SlowDialer): it starts once a server's link is up and there is a
// packet, or once no server's comes.
//
// With the last of a peer's links its WireGuard session ends ([Bind.OnSessionEnd]), as the
// far end may have dropped its own by the time there is something to say. So packets wait
// in WireGuard for the new handshake, and the Bind holds little more than that.
//
// A machine that slept with a link open finds the wall clock ahead of the monotonic one.
// It closes such links, whatever their transports say, and ends their sessions, and the next
// packet dials at once.
//
// Suspended is no failure: no redial, no other hop, no cooldown for the endpoint, and both
// ends say so. The accepting end can't open the link,
// so nothing reaches the machine until it speaks.
//
// # A refresh
//
// [Node.Refresh] asks how every link is now, for a member who looks. A link that is up sends
// one probe, as a frame like any other: the link isn't suspect before the answer is late.
// The reply's own round trip is shown until the next one, not the smoothed one. A dialed
// neighbor without a link is dialed at once, whatever its wait or its
// [Options.RedialInterval], at its first endpoint, or in a row of refreshes at the one after
// the last; if that fails, the waits go on as after any other dial. A dial under way will
// do. A suspended link wakes as for a packet, at the endpoint that carried last. A dial that
// asks through the tunnel comes after the others, which may bring the link it asks by; what
// its transport doesn't try again yet, it doesn't try for a refresh either. The
// refresh is over when each has answered, closed or failed, after 10 s at the latest; until
// 2 s later another one sends nothing.
//
// # Another network
//
// [Node.Moved] says that the machine changed networks. What it dialed is closed and dialed
// anew at once, at the endpoint in use, with earlier failures forgotten; only
// [Options.RedialInterval] still holds. Without a network nothing is dialed. A link that
// was accepted is the far end's to dial, and suspended ones stay suspended.
//
// # Paths
//
// A [Bind] serves one WireGuard device. Its endpoints are peers' node ids;
// every batch WireGuard sends goes through one of the peer's first hops.
// WireGuard's session is with the peer, not with the first hop, so
// switching first hops (entry nodes of a chain) keeps the exit node and the
// connections open through it. Traffic to an adjacent node stays on one of
// its links: the lower node id keeps its link while it is up, the higher
// sends where the lower's latest packet came from (else where its latest
// answer came from). Packets are never spread across first hops packet by
// packet: they would arrive out of order, which TCP handles badly.
//
// One rule picks among a peer's first hops and among a relay's next hops
// (decide.Hop): stay on the current one while it works; else take the first
// that works; go back to an earlier one once its link has been up for
// [Options.HoldDown] (20 s by default) and nothing says the destination is out
// of reach through it. A hop works while its link is up and it hasn't failed
// further on. If all have, the one that failed longest ago is used.
//
// Both ends of a pair choose, so one of them leads (the lower node id, or the
// device on a list with [Peer.Fastest]) and
// the other follows: on the next packet it sends, it takes the first hop
// the leader's latest authenticated packet came through, if that hop works
// at its end too, and never returns to its primary on its own. The leader
// takes the follower's hop only once its own has brought nothing for 2 s: the
// follower may be the only one that sees the break. A Bind
// learns that hop from WireGuard: the endpoints handed up with received
// packets name the first hop they came through, and WireGuard adopts an
// endpoint only from a packet it authenticated. Only a hop that is one of
// the peer's first hops counts, and only for [Options.FollowFor]. Cookie
// replies, which WireGuard sends before authenticating anything, neither
// move a choice nor count.
//
// # Breaks further on
//
// Links show only the next node dying. What breaks behind it an end finds with
// probes through to its peer, carried like packets and as large as a WireGuard
// keepalive (frame.go). Only traffic starts one: a packet that nothing answered
// for 2 to 3 s, sent when the peer hadn't been heard for 0.5 s (sooner, it may
// be the answer itself, a TCP ACK). Up to four probes go about 1 s apart, and
// only when none is answered does the hop fail and the traffic move: a peer
// that only receives answers the probe and nothing moves. An idle path, or one
// whose traffic is answered, is never probed; neither is a peer with no relay
// to go through.
//
// A relay sends no such probes. One with no way on to the destination, by its
// own links, answers the probe so (msgNoWay); the relay before it takes that
// next hop for failed and sends the probe on through its next, or passes the
// word back, and the end moves at once.
//
// An end that moves probes through the new hop right away. A probe tells every
// relay it passes which way its sender uses now: the relay sends what goes back
// to that node the same way, since it can't see which of the node's links work.
//
// A hop that failed further on comes back after one probe through it was
// answered, or, for the end that follows, once the leader uses it. (With all of
// them failed, hearing the peer through one will do.) That probe goes 20 to
// 40 s after the failure and then as often, with the traffic: a relay sends
// its own in the name of the packet's source and keeps the answer.
//
// WireGuard doesn't cover these messages, so they are taken only from a
// neighbor that is a hop toward their source; a probe from any other gets no
// more than the word that there is no way on. A relay of a path can thus move
// its traffic onto another path of the map or keep it, as it can by dropping
// packets; it can't add a path.
//
// # The fastest entry node
//
// With [Peer.Fastest] the device measures the whole round trip to the peer
// through each first hop that works, with probes like those above, and puts the
// fastest first in the list ([Peer.Follow] and [Route.Follow] are for the peer
// and the relays). It does so with the first traffic after a link to one of them
// came up: after connecting, and after a network change, which breaks the links.
// Five probes about 0.4 s apart go through each, the shortest trip counts, and
// another hop must win by 20 ms and by a fifth. Then nothing is measured until
// the next link comes up. Everything else is as above: the hold-down, too, once
// the fastest died and is back, but not while the link in use is as new.
//
// On such a list the device leads whatever the ids, or the exit node would pull it
// back. A relay that several of the hops share has no order of its own either: it
// keeps to the hop the device's latest probe came through, and the device sends
// one as it starts. A probe that only
// measures names its first hop, so relays don't take it for a switch and the
// answer comes back the way the probe went. So the exit node learns the entry's id
// even with relays in between, not its address.
//
// # MTU
//
// [MessageBudget] is the largest WireGuard message a link carries under a
// transport's shaping: transport.MaxPacket less [HeaderSize], never more
// than [MaxMessageSize]. The layers above take WireGuard's own overhead off
// it for the TUN's MTU.
package path
