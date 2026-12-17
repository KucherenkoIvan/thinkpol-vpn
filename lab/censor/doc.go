// Package censor is the lab's pluggable censor (PRD C4; docs/design/lab.md
// "Censor lab"): a program in the lab router's container, censord, that
// nftables hands every forwarded packet to through an NFQUEUE, and that
// decides each packet's fate with switchable modules.
//
// # The program
//
// censord runs in the lab router's container. Its nftables table sends
// every forwarded packet, IPv4 and IPv6, whole, to an NFQUEUE, served with
// florianl/go-nfqueue (pure Go); the NFQUEUE glue is in queue_linux.go, and
// the censor never runs anywhere but inside a lab router. The [Engine]
// decides each packet with the modules the test picked in the JSON [Config]
// censord starts with ([Build]: a module name nobody registered is an
// error, since a test asking for a censor that doesn't exist must not
// silently censor less), and writes what it decided to a verdict log the
// tests read (see "The verdict log").
//
// A censor that stops deletes its table, but the conntrack entries of the
// flows it saw stay (its rule's ct match keeps conntrack on), and a
// censord killed leaves its table too: censord -reset ([ClearRouter])
// deletes both, so the next censor in the same router starts from a fresh
// router's state. The censor matrix runs it between the cells of a row,
// which share one lab.
//
// censord binds and sets up its queue before its table goes in, and logs
// "censor ready" after: go-nfqueue sets the queue up with requests on the
// socket queued packets arrive on and takes the next message for each
// request's ack, so a packet queued in between failed the start
// ("mismatched sequence in netlink reply", TP-252). Until it is ready the
// router forwards uncensored, as before censord starts. A cell judged from
// a flow's first byte starts that flow after the line: every censor
// matrix row starts its client in the cell, after censord is ready.
//
// The queue holds 8192 packets and its netlink socket 16 MiB (forced past
// the host's rmem_max: the router's root may), a TCP window or more: an
// unpaced sender's burst waits for the censor instead of being dropped,
// which under load stalled links long enough to be redialed (TP-337).
// censord reads the socket's buffer back and refuses to start with less
// (Linux reads back twice what was set: 32 MiB): without the right to
// force it, setting it falls back to rmem_max without a word.
//
// The engine times each packet when censord reads it ([Flow.Last]), not
// when it crossed: a backlog in the queue gives many packets, and the
// records they end, about one time. wireguard-rhythm measures that lag
// from the senders' TCP timestamps ([Packet.TSval]) and traces it.
//
// # Flows and streams
//
// A [Flow] is one direction of a connection ([FlowKey]); the engine links
// it to the other direction once it sees a reply ([Flow.Reverse]), so a
// module reading a server's hello finds the client's (JA3S, TP-026).
//
// A TCP flow carries a [Stream]: the sender's bytes in order as a Linux
// receiver reads them, reassembled from segments that arrive out of order,
// overlap or repeat, with wrapping sequence numbers. Where copies of the
// same bytes differ, the stream keeps the one Linux keeps: an in-order
// segment's bytes beat any copy waiting out of order, and among those
// waiting Linux's out-of-order queue rules (the copy starting first wins;
// at one offset the first copy, unless a later one reaches further and
// replaces it; neighbours merge, so a copy starting at their joint loses
// to them). A segment's payload Linux discards never enters the stream: a
// bad TCP checksum, data without ACK, data on an RST, data on a SYN (lab
// servers don't enable TCP Fast Open), and a segment starting more than 32
// MiB past the next byte to read, further than any window a lab receiver
// advertises with Linux's default buffers (6 MiB at most). The queue hands packets over with full checksums (without
// NFQA_CFG_F_GSO the kernel completes an offloaded one first), so checking
// them is sound. The verdict log names each reason a flow kept payload out
// once ([EventIgnore]), and the flow's summary counts them.
//
// The stream keeps its first 16 KiB as a prefix (a ClientHello split over
// two segments is one prefix once the second arrives) and, for each
// packet, the bytes it made readable in order ([Stream.Fresh]), past the
// prefix too, so a module can follow a whole stream over time (TLS record
// sizes, say) while the censor keeps only the prefix. Out-of-order bytes
// wait in at most 8 MiB, more than a receiver's window, so a lost packet
// never ends the stream here; past that the farthest are dropped
// ([Stream.Broken]), so junk sent far ahead never displaces the bytes
// next to be read. A UDP flow keeps its first datagram with a good
// checksum instead. That retained payload ([Flow.Payload]) is what active
// modules get to replay. Flows also carry what a flow-level classifier
// times: when the flow started, its latest packet, its packet and byte
// counts.
//
// A flow starts over, everything about it forgotten (stream, verdicts,
// retired modules, tags, a flag not yet applied), when its addresses and ports carry a new
// connection, so a new connection is read and judged from its own first
// byte: TCP once a SYN with a new sequence number is accepted by the
// SYN-ACK acknowledging it, both directions at once (a SYN alone restarts
// nothing, since a receiver with the connection open ignores it, so it
// can't shake off a pinned verdict); UDP after 120 s without a packet in
// either direction, Linux conntrack's timeout for a UDP flow with
// replies, also both directions at once. The old flows' summaries are
// logged then.
//
// # Modules
//
// Modules register from init ([RegisterPassive], [RegisterActive]), like
// cmd/thinkpol's commands, and are passive, active or both:
//
//   - [Passive]: shown packets in config order and returning a [Decision]:
//     accept, drop, reset or throttle, optionally pinned to the flow, and
//     optionally a tag that hands the flow to the active modules as
//     suspect. Reset drops the packet and sends RSTs the censor builds
//     itself, from raw sockets: one to the packet's sender with a sequence
//     number it believes, and, when the packet carries an ACK (the
//     receiver has a connection to break), one to its receiver at the
//     dropped packet's sequence number, the one RST a receiver acts on at
//     once; a reset SYN-ACK's receiver, still in SYN-SENT, gets RST|ACK
//     acknowledging its SYN instead, the only RST it takes. It is TCP's
//     only; on any other protocol the engine drops instead. Throttle is a
//     policer of the connection: a token bucket per direction at the
//     decision's rate (about 14 kbit/s unless the module says otherwise)
//     accepts or drops each packet with payload at once; nothing is held,
//     and a packet without payload always passes. Once a packet of a flow
//     is throttled, its reverse is pinned to the same throttle, so a
//     module that matches one direction (block-ip by destination) slows
//     the replies too. A flow's bucket keeps the rate of the first
//     throttle applied to it.
//   - [Active]: acting on their own (the prober, TP-026). They are fed a
//     snapshot of each new flow the censor sees and of each flow a passive
//     module tags, with its retained payload, and may probe and flag flows
//     ([FlagFunc]); a flag is pinned from the flow's next packet on.
//     Feeding them never makes the queue wait: a snapshot an active module
//     has no room for is counted ([Engine.Unnoticed]), logged
//     ([EventUnnoticed]) and skipped.
//   - both: a module built by [RegisterPassive] that also implements
//     [Active] is run as both, one value, so its passive half can tag what
//     its active half acts on.
//
// Verdicts compose by one rule: only Drop and Reset end the module walk.
// A flow pinned to Drop or Reset is decided before any module looks.
// Otherwise every passive module that hasn't retired from the flow sees
// the packet, in config order: the first Drop or Reset decides it; with
// none, a Throttle does (the flow's pinned one, else the first module's to
// give one); else Accept, the first module's to give a reason for it (an
// exemption, say), so the verdict log names it. A module that pins a verdict retires from the
// flow, whatever the verdict, and the modules after it, and active
// modules' flags, may still block it: a Throttle, pinned or not, never
// keeps a later module from dropping or resetting the flow. A flow's
// pinned verdict only ever gives way to a more severe one (drop and reset
// over throttle), so a flag never lifts a block and an Accept flag changes
// nothing.
//
// New modules join by registering themselves. Two modules prove the
// framework, and are not censors of their own: block-ip decides packets by
// destination (optionally only those with payload, so a handshake completes
// first; the matrix's address blocklist is ip-blocklist), and replay,
// passive and active at once, tags a TCP flow to its destinations once its
// stream holds a whole TLS record and replays the retained bytes to the
// flow's destination from the router.
//
// The blocklists and the VPN fingerprints are what real censors block
// first (docs/design/lab.md "Censor lab"), each pinning its verdict to the
// flows it blocks and retiring from the flows it has judged otherwise:
//
//   - ip-blocklist blocks every packet to or from a listed address or
//     network, either end of a connection, both families (drop by
//     default). A list of any length costs one map lookup per prefix
//     length it uses.
//   - sni-blocklist blocks a TCP connection whose ClientHello asks for a
//     listed name or a name under one (reset by default). It reads the
//     ClientHello from the stream, so one split over segments, out of
//     order, or over TLS records is read whole; its packets pass until
//     it is, and the packet that completes it meets the verdict. A stream
//     that starts otherwise, is joined midstream, or whose ClientHello
//     outgrows the prefix is not judged; a ClientHello without a name
//     passes, and so does ECH's inner name, which it can't read.
//   - wireguard-fingerprint blocks a UDP flow on its first datagram that
//     looks like a WireGuard message, on any port: a type from 1 to 4
//     and three zero bytes, at the type's size (148-byte initiations,
//     92-byte responses, 64-byte cookie replies, transport data of 32
//     bytes or more; drop by default). Transport data alone matches,
//     full-MTU packets the kernel can't pad to 16 bytes included, so a
//     tunnel up before the censor is caught by its next packet. Random
//     bytes match the header about once in a billion datagrams, but
//     structured UDP does not: an iterative DNS query (flags 0x0000) with
//     query ID 0x0400 starts with 04 00 00 00 and is 32 bytes or more,
//     about 1 in 65,536 such queries, and the flow's drop is pinned.
//     thinkpol's udp transport carries WireGuard, but nothing on its
//     wire looks like it (PRD C1, lab TestM0), so it passes.
//   - openvpn-fingerprint blocks an OpenVPN connection, over UDP or TCP
//     (each packet behind its length), on any port, by its handshake's
//     opcodes (Xue et al., USENIX Security 2022): the client's first
//     packet a hard reset (opcode 7, or 10 with tls-crypt-v2), the
//     server's first its answer (8), the client's next a control or ack
//     packet (4, 5 or 11) with its reset's session id, all of key id 0.
//     The client's second packet and the connection after it, both ways,
//     meet the verdict (drop by default). tls-auth and tls-crypt leave
//     these bytes in the clear; a connection past its handshake when the
//     censor started passes, and so does one that strays from the
//     pattern (an obfuscating patch, a static key).
//
// wireguard-rhythm is a censor of its own, one of the M2 gate's checks
// (docs/design/milestones.md): it frames each TCP stream's TLS records, or
// takes each UDP datagram as a record, and blocks a connection, both ways,
// whose application-data records show WireGuard's rhythm. It reads timing
// and recurrence, not sizes: a record of any size takes part, so padding
// (to buckets, to a floor, at random) and a different overhead each way
// don't hide the rhythm by themselves (TP-223; it used to read only
// records of 92 to 404 bytes, and a transport padding every record to 512
// bytes passed it on size alone). Its thresholds are WireGuard's timers as
// wireguard-go defines them, REKEY_AFTER_TIME (120 s), REJECT_AFTER_TIME
// (180 s), REKEY_TIMEOUT (5 s) and KEEPALIVE_TIMEOUT (10 s), and the
// persistent keepalive interval wg(8) suggests (25 s), never what a
// transport was measured to do. Ten numbers are the module's own
// choices, no WireGuard timer: the 2 s an answer has (also how long
// after the records that moved it the record count must read a value off
// its level again to have stepped, and how far apart a run of records
// and the reading on the level before it may be for an answer in flight
// to have hidden a step from that reading), the 1 s an idle
// run's intervals may differ by, the three occurrences (rekeys, or idle
// keepalives once the connection has carried an exchange) it needs, the
// 300 ms of quiet after which it reads the record count, the 10 ms that
// make records one burst, the three records a way a burst may hold, the
// sixteen idle exchanges the steady signal needs, and the 600 bytes,
// 32 KiB and 20 ms of a small record in bulk. Six signals each show the
// rhythm, the steady one no WireGuard timer's but any fixed beat's:
//
//   - rekey: an exchange, a record one way answered within 2 s by one the
//     other way, that stands out: each of its two sizes new to its
//     direction over the rekey period (REKEY_AFTER_TIME) before it, or its
//     first record sent after REKEY_TIMEOUT with no record either way. A
//     record of the size of one sent its way within 2 s before it takes on
//     that one's standing out: WireGuard sends an initiation right after
//     the packet that triggered it, and padded to one size the two are one
//     size. It shows the rhythm when it stands out three times in a row,
//     each from REKEY_AFTER_TIME to REJECT_AFTER_TIME plus 30 s (a
//     persistent keepalive interval and a REKEY_TIMEOUT) after the one
//     before; an exchange answered more than once within 2 s is one
//     occurrence, standing out if any answer does. WireGuard rekeys on the
//     first packet past REKEY_AFTER_TIME when it sends, past
//     REJECT_AFTER_TIME - KEEPALIVE_TIMEOUT - REKEY_TIMEOUT (165 s) when it
//     only receives, so with a 25 s keepalive the gaps run from 120 s to
//     about 190 s, and three rekeys can take up to 7 minutes of a
//     connection, up to about 10 minutes when batched (below). The 30 s
//     of slack assume wg(8)'s persistent keepalive, which thinkpol doesn't
//     run (internal/dataplane/wg): its rekey comes with the first packet
//     of traffic past the deadline, within seconds under steady use, but a
//     tunnel that carries nothing from REKEY_AFTER_TIME until the window
//     has passed (about 90 s) rekeys too late, its chain starts over, and
//     a tunnel used in bursts that far apart is missed by this signal and
//     by the count and burst signals below, which chain rekeys in the same
//     window.
//   - keepalive: an idle run, records of one size each sent after
//     REKEY_TIMEOUT with no record either way (under KEEPALIVE_TIMEOUT, so
//     a passive keepalive follows quiet) and not answered within 2 s, at
//     one steady interval (within 1 s: WireGuard's keepalive timers have no
//     jitter): three of them once the connection has carried an exchange,
//     five without. A record is judged once its 2 s have passed, on the
//     connection's next packet, so a run shows on the record after its
//     third: three idle keepalives and one more. A TLS connection carries
//     an exchange from its first request on, so "five without" is for
//     datagram flows.
//   - count: a WireGuard handshake leaves its initiator one record ahead,
//     the initiation and the keepalive that confirms the new session
//     against the response (the packet that triggered the rekey is
//     answered, or not, as any data). The module counts each direction's
//     records and reads their difference whenever the connection has
//     carried no record for 300 ms. A difference read off the level is
//     a move, and a step once the readings have found it unchanged 2 s
//     or more after the records that took it to that value ended: a
//     request answered later than 300 ms but within 2 s takes the count
//     off the level, or to another value off it, and back, and is no
//     step. Only the latest value counts, not one the move was read at
//     earlier: a late answer can take the count back to an earlier
//     value, and a step confirmed there would be undone by that
//     answer's request (TP-245's review: a rekey's trigger answered
//     1.5 s late, then a ping answered 400 ms late). A move read again
//     on a packet with no record since (a bare TCP acknowledgement, the
//     next record's packet before that record is counted) is read like
//     any reading, so a quiet connection's step is confirmed on the
//     next packet past its 2 s, not at the reading after the next
//     record. A step is timed as a span, from the first record of the
//     run (records with no 300 ms of quiet between them) whose reading
//     found the move to the last record of the run that took the count
//     to the value it stepped to; when the run the reading on the level
//     before it read ended within 2 s before, the span starts with that
//     run, since an answer in flight then can have hidden the step from
//     that reading (a record the other way sent just before the
//     handshake and answered late). The handshake's records lie in the
//     span however busy the connection was around them. The rhythm
//     shows when the difference steps by one amount three times in a
//     row, each step's span ending REKEY_AFTER_TIME or more after the
//     one before began and beginning within the rekey window above
//     after it ended, with no other change in between: under traffic of
//     one record each way per exchange (a ping, the path probes) the
//     count is flat but for the rekeys. WireGuard's rekeys come
//     REKEY_AFTER_TIME and a round trip or more apart (wireguard-go
//     starts the timer when the response arrives), so they always
//     chain, while steps that truly come sooner chain only when they
//     come within the length of their spans of REKEY_AFTER_TIME: under
//     2 s plus the runs around them under the traffic of the tests
//     (steps 119 s apart under a ping every 2 s don't chain). TP-245
//     measured why the span is needed: WireGuard's rekeys under steady
//     use came 120.13 to 120.92 s apart on 13 loaded lab runs (120.3
//     and 120.6 s on the trace below), and the first record of a step's
//     run came up to 0.34 s before the handshake's (a probe and a late
//     ping with no quiet between them and the rekey). Traffic that
//     isn't one for one moves the count: TCP inside the tunnel,
//     segments against fewer, delayed acknowledgements, steps the level
//     by its own amounts, and a rekey under it is missed by this
//     signal.
//   - burst: the same handshake seen whole, as a burst of records each
//     within 10 ms of the one before, either way, with one record more one
//     way than the other and at least one each way (a rekey under a ping:
//     the ping, the initiation and the confirming keepalive against the
//     reply and the response, 3 against 2). It shows the rhythm when a
//     burst of the same counts recurs three times in a row, each
//     REKEY_AFTER_TIME to the rekey window after the one before; one of
//     those counts sooner than REKEY_AFTER_TIME starts the chain over.
//   - steady: idle exchanges at a fixed rhythm
//     (docs/design/path-liveness.md): an exchange whose first record
//     comes after REKEY_TIMEOUT with no record either way and is
//     answered within 2 s by one record the other way, the only one
//     before the next quiet, of the same sizes each way as the exchange
//     before. Sixteen in a row (fifteen intervals, first record to first
//     record) all within 1 s of each other, a band rather than a drift
//     from one to the next, show the rhythm: a pinger, a keepalive PING
//     or a poll at a fixed interval longer than the quiet. Any other
//     record (an unanswered one, a second answer, data) ends the run, and
//     an interval that would spread the band past 1 s keeps the run's
//     longest tail of intervals that it doesn't spread. An exchange is
//     judged once the quiet after it has passed, on the connection's next
//     packet, so the run shows at the seventeenth exchange's first
//     record: about 100 s into a pinger 6 s apart. thinkpol's idle path
//     probes draw their waits: an exchange at the earlier of the two
//     ends' draws, 8 to 24 s on reality, 5 to 14 s on udp. Fifteen such
//     intervals fall in one 1 s band by chance about 2.7·10⁻¹³ of the
//     time on reality and 5.7·10⁻¹⁰ on udp, whose draws crowd the
//     range's bottom (computed; pinned, seeded,
//     TestWGRhythmSteadyDrawnIdle: over 200 idle hours, never flagged).
//     So an idle udp link is flagged about once in 4 million idle hours,
//     a reality one about once in 10¹⁰: a residual of the draws (RR65);
//     the matrix's idle udp cell false-fails about 10⁻⁸ of its runs (its
//     4 minutes hold about sixteen runs of fifteen intervals), its
//     reality cell about 10⁻¹². Sixteen exchanges, not ten, set those
//     figures (owner, 2026-11-22: at most about 10⁻⁷ a run on udp, and
//     the pinger caught within the hold); at ten, udp's cell false-failed
//     about 10⁻⁴ of its runs. Drift between consecutive intervals
//     instead of a band would flag about 200 times as often (about 10⁻⁷
//     per fifteen intervals on udp).
//   - small in bulk (TP-337): a record of at most 600 bytes on the wire
//     (a TLS record's 5-byte header included) with at least 32 KiB of
//     records the same way within 20 ms before it and 32 KiB within 20 ms
//     after: a handshake written in a record of its own inside a bulk
//     transfer, whatever size the transfer's records have. It shows the
//     rhythm when such records recur at the rekey period three times in a
//     row, each REKEY_AFTER_TIME after the one before, within 2 s either
//     way. Those within 2 s of one another are one occurrence; one at any
//     other time starts the chain over, so a connection with other small
//     records in its bulk is missed, and a steady stream of them is never
//     flagged. The 32 KiB count records of any size, so above about
//     13 Mbit/s of small records alone (the acks of a fast transfer
//     inside a tunnel, each in a padded record) every one of them is in
//     bulk. Each is traced, flagged or not, with the size of the record
//     before it the same way (a full record's there says a frame's tail
//     written alone, TP-337's count by cause).
//
// A shorter rekey period (the module's rekey setting) is for a WireGuard
// whose timers run sped up, as the lab's thinkpol runs wireguard-go's
// (lab/README.md, "WireGuard's timers"): REJECT_AFTER_TIME and
// REKEY_TIMEOUT scale with it, so the rekey window but its persistent
// keepalive, the quiet before an idle record, and the 2 s an answer has,
// capped at REKEY_TIMEOUT so a retried initiation never answers. The
// persistent keepalive is a peer's setting, which wireguard-go doesn't
// scale, and the module's own choices are about the network and
// scheduling: they keep real time, the count's 2 s hold and look-back
// too (the time a late answer has, not REKEY_TIMEOUT). Scaled, the module reads traffic the
// same as at real time only when that traffic keeps its order against
// the scaled timers: records come closer together than the quiet (else
// each stands out after quiet and restarts its exchange's chain) and
// further apart than the 300 ms count settle, and each end sends more
// often than KEEPALIVE_TIMEOUT (else wireguard-go adds a passive
// keepalive, a one-way record that steps the count). The lab's rhythm
// cells scale the ping that keeps their tunnels busy so (at a factor of
// 10, every 0.4 s against a 0.5 s quiet and a 1 s KEEPALIVE_TIMEOUT); the
// idle run's 1 s of jitter doesn't scale, so the keepalive signal, unused
// by the cells, is looser at a shorter period.
//
// The rekey signal chains only what stands out, from the latest time it
// stood out, so a steady stream of records (thinkpol's own 2 s path
// probes, a ping, an interactive or TURN stream), whatever its sizes and
// rate, and a request repeated at any interval shorter than 2 minutes
// never show it the rhythm.
// Sizes must be new on their own, not only as a pair: random sizes at a few
// records a second make nearly every pair new, and pairs then chain by
// chance within 5 minutes. Measured, 6 minutes of two-way records of random
// sizes, 100 seeds at each rate: sizes of 92 to 404 bytes, from one
// exchange every 10 s to 50 a second, none flagged at any rate; sizes of 40
// to 1500 bytes, none flagged at one exchange every 10 s, one a second and
// 50 a second, but 8 in 100 at 10 a second, where sizes are new often
// enough to stand out and a pair recurs a rekey period apart by chance: a
// false-positive risk.
//
// The rekey signal's price: an exchange that is neither new nor after
// quiet never stands out, so a handshake pair among records of its sizes
// exchanged steadily is invisible to it while the tunnel carries them.
// With every small record padded to one size (reality's 512-byte floor)
// and records of that size exchanged every 2 s both ways (the path probes
// both ends of a thinkpol link send, internal/dataplane/path), no size is
// ever new and the connection is never quiet: neither the rekey nor the
// keepalive signal can fire, whatever WireGuard does inside. The count and
// burst signals don't read sizes at all, and padding hides sizes, not
// counts. Measured on reality held in use (TP-223; the held connection's
// records are this package's testdata): every record 507 bytes, yet each
// rekey is a burst of three records from the device and two from the
// server within 6 ms, at 120.7, 241.0 and 361.6 s of the connection, and
// the count steps by one there and is flat in between. reality is caught
// by the burst at the third rekey (by the count too: either alone catches
// it), a tell RR65 accepts until cover records go both ways. A transport
// that hides the rhythm from this module needs records that keep both
// counts from showing a rekey: cover records in both directions at random,
// not padding.
//
// The count and burst signals have blind spots and risks of their own.
// The count needs 300 ms of quiet to read a level and the level flat
// between rekeys, and these break its chain: records one way that
// nothing answers (a server push, cover records) between rekeys; an
// answer later than 2 s after the records before the reading that found
// its request in flight (a step, and its answer another); and requests
// answered later than 300 ms that leave a different number in flight
// from one reading to the next, so that the level itself is read with
// some in flight and corrected later by a step of its own. A round trip
// over 300 ms alone breaks nothing: a request every 0.5 s answered after
// 400 ms leaves one in flight at every reading, and the level holds it.
// Random requests at one a second answered 0.3 to 1.9 s later do break
// it: an unanswered record every 150 s beside them is caught by the count
// in none of 20 connections (TestWGRhythmImbalanceBesideTraffic), so a
// rekey under such traffic is missed by this signal too. The burst needs
// a handshake's records within 10 ms of each other at the censor (the
// lab's router; a censor beside the initiator sees the response and its
// confirming keepalive back to back), with nothing else in the burst:
// other records within 10 ms of the handshake's change its counts. With
// both (the reality trace's server records 20 ms later and one record
// from the server every 30 s besides) neither fires, and the tunnel is
// again hidden from the module. Some rekeys break both chains at once: a
// handshake answered later than REKEY_TIMEOUT makes WireGuard send a
// second initiation, so the count steps by two and the burst, if whole,
// holds one record more from the initiator; one such rekey starts both
// chains over, and a 7.5-minute hold then sees too few rekeys after it.
//
// Neither counting rule needs a quiet connection: traffic of one record
// each way between steps leaves the count's chain alone, and a burst of
// one record against one restarts no burst chain. So, flagged by
// design, as false positives: anything that leaves the same imbalance
// from 2 to 3.5 minutes apart, whatever balanced traffic runs beside it
// (a poll whose response takes one record more than its request, a
// one-way heartbeat, on a busy or a quiet connection), and an exchange
// of one record more one way than the other within 10 ms recurring at
// that interval. For the count the range widens by the length of the
// steps' spans (above): an imbalance inside a run of records L long
// with no 300 ms of quiet chains with runs whose starts are from
// 2 minutes - L to 3.5 minutes + L apart, so a 30 s gapless sync with
// one record nothing answers chains every 95 s or every 235 s (pinned,
// TestWGRhythmCountsLongSpans; every 85 s or 250 s it doesn't). Real
// rekeys are never missed for it: the handshake lies in each span. For
// instance MQTT over TLS with PINGREQ and PINGRESP every 60 s and a
// QoS 0 publish nothing answers every 150 s (pinned,
// TestWGRhythmFlagsMQTTKeepalive: flagged by the count at the third
// publish), such a publish every 150 s beside random exchanges at a
// request a second answered within 80 ms (20 of 20 connections flagged
// by the count, TestWGRhythmImbalanceBesideTraffic; answered 0.3 to
// 1.9 s later, none by the count, above), a websocket with ping and
// pong and a presence message one way every 2 to 3.5 minutes, or a long
// poll whose timeout runs from 2 minutes to 210 s (wider for the count,
// by its spans) and whose empty answer takes a record more or fewer
// than its request. The 2 s hold doesn't let such an imbalance chain
// beside random answers 0.3 to 1.9 s late: measured, none of 20 by the
// count (above), where the level is read with requests in flight; nor
// does it add a flag on random traffic below. An accepted risk of the
// lab's detector, which judges transports held in the lab, not users'
// traffic.
//
// Measured on random two-way traffic, every record one size (so no size is
// ever new), 6 minutes a connection, requests of up to 1, 2 or 3 records
// answered by up to 1, 3 or 6 (TestWGRhythmRandomExchanges pins every
// count; seeded, so exact): at 1, 10 and 50 requests a second, none of 60
// connections flagged at each rate, answers 0.2 to 5 ms later (the lab's
// vantage) or 20 to 80 ms later, which bounds the rate under 5% (95%
// confidence). Sparse requests flag. At one request a minute, 8 of 600 at
// the lab's vantage (6 by the rekey signal, identical exchanges after
// quiet chaining 2 to 3.5 minutes apart, 2 by burst) and 6 of 600 with 20
// to 80 ms answers (all rekey); at one every 10 s, 8 of 600 at the lab's
// vantage (all bursts of 2 records against 1 or 1 against 2) and none of
// 600 farther off. So about 1.3% of such 6-minute connections, under 2.4%
// (95% confidence), flag at one request every 10 s to a minute, and the
// risk grows with a connection's length. Answers 0.3 to 1.9 s later (a
// slow path, where the count's 2 s hold runs): 6 of 600 at one request a
// minute (all rekey, the connections that flag above), 3 of 60 at one a
// second (all rekey: identical exchanges after 5 s of quiet), none at one
// every 10 s or at 10 and 50 a second, and none by the count or the
// burst at any rate. Without the burst signal's cap of
// three records a way, 15 more flag, by bursts of 4 to 14 records a way,
// 14 of them at 10 and 50 requests a second. An earlier measurement, sizes of 40 to
// 1500 bytes before the cap: at 10 and 50 requests a second, 1 to 4 in
// 100 flagged by burst, mostly bursts of 6 to 9 records one way, which
// the cap excludes.
//
// The keepalive signal has blind spots of its own: next to other steady
// traffic (those path probes) no record comes after quiet,
// and when both peers send persistent keepalives in step each answers the
// other's within 2 s; in both, the rekey is the only signal. And thinkpol
// sets no persistent keepalive (internal/dataplane/wg): an idle thinkpol
// tunnel carries no WireGuard records but one passive keepalive
// KEEPALIVE_TIMEOUT after the last data it received, and rekeys only when
// traffic resumes (measured, TP-223: held idle 7.5 minutes after one ping,
// udp's device sent one 124-byte datagram 10 s after the reply, and
// WireGuard nothing else; one keepalive is no run, so neither signal can
// fire on an idle thinkpol tunnel). What an idle thinkpol tunnel does
// show is its path probes, the steady signal's to judge (above).
//
// Records are kept by age, not count, so a burst of data around a rekey
// doesn't hide it, and stale exchanges are dropped at most once a rekey
// window, so a record's work is bounded by the sizes seen the other way
// within 2 s, not by the exchanges a connection carried (two-way traffic
// of many random sizes keeps many: over 10,000 at 50 records a second each
// way). Records coalesced or split by the transport: a batching window
// leaves idle keepalives alone in their records, and a length written as a
// record of its own is a record like any other, so both still show. But
// WireGuard sends an initiation right after the packet that triggered it,
// so through a batching window the two share a record. Of batched rekeys
// only a keepalive-triggered one still shows: the record has one size each
// time, but the first handshake had no trigger, so the third of that size
// is the fourth handshake, up to about 10 minutes in. A batched rekey
// triggered by data of another size each time, or sent while the tunnel is
// busy, leaves the pair's sizes changing, and is missed whenever the
// tunnel is in use at the 2-minute mark (the idle keepalives, if any,
// still show). Measured false-positive risks on ordinary TLS, flagged by
// design: an identical request and response, of any sizes, repeated at an
// interval of 2 to 3.5 minutes (HTTP/1.1 or HTTP/2 polling every 2
// minutes), and a server heartbeat, one unanswered record of one size at a
// steady idle interval (a server-sent events comment line), and, by the
// steady signal, keepalive PINGs on an idle gRPC, HTTP/2 or WebSocket
// connection and polling at a fixed interval (HTTP/1.1 every 30 s: flagged
// at the seventeenth poll), anything that exchanges one record each way at a
// fixed beat with nothing between. HTTP/2 browsing with idle PINGs, a gRPC
// stream with keepalive PINGs among its messages and a bulk download
// pass. Flow shape beyond that is not judged. A TCP stream it can't frame
// from its first byte (not TLS, joined midstream, or with bytes it wasn't
// shown because a module before it dropped their packet) is never judged,
// and is tagged once, "wireguard-rhythm: stream not framed", so a pass
// for that reason shows in the verdict log. With its trace setting it writes a JSON line for
// every record it judges ([WGTraceLine]: size, end, whether it followed
// quiet or was new, how often in a row the exchange it answered had stood
// out), so a lab cell can say what a connection showed, flagged or not.
// With traceUpTo it leaves the records with a longer payload (a TLS
// record's length, its header not counted) out, counted in their
// direction's next line, or every 1,000 in a line of their own (size 0):
// a saturated link judges ten thousand records a second. Each line has the
// most a packet of its direction was read late since the line before
// (lagMs), by the sender's TCP timestamps against the least delay the
// direction showed, absent when no packet since had the option; a
// direction whose packets have it and that traced no line for 1 s writes
// a line of no record (size 0) for its lag, and its records left out, at
// its next packet; a censor that falls behind shows there. A flag the steady or keepalive signals raise comes after its
// record's line, so the verdict log, not the trace, has every flag.
//
// # Fully encrypted traffic, the prober and the server hello
//
// Three more of the M2 gate's checks judge what a disguised transport
// looks like: its first bytes, how its server answers strangers, and its
// server's hello. They tell a connection's client from its server by
// [Flow.Initiator]: for TCP the side that sent the SYN, for UDP the
// direction the censor saw first (the server's, for a flow already
// running when the censor started).
//
// fully-encrypted is the Great Firewall's passive detector (Wu et al.,
// USENIX Security 2023), on the first data a connection's client sends:
// over TCP the stream's first bytes as the server reads them (the first
// segment, with what an out-of-order segment joined to it), over UDP the
// first datagram, which Wu et al. didn't see judged and the lab judges
// anyway. It blocks (drop by default, pinned) unless an exemption applies:
// at most 3.4 or at least 4.6 set bits per byte (random bytes average 4);
// the first six bytes printable ASCII; more than half printable; a run of
// more than 20 printable; a TLS record header (handshake or application
// data) or an HTTP method. The server's direction and a connection joined
// midstream are not judged. The Great Firewall blocks only a fraction of
// such connections, to some address ranges; the lab blocks every one. A
// client that sends a first segment an exemption passes (six printable
// bytes, say) and the rest later passes too, as it does past the Great
// Firewall. Once it blocks a connection, it drops every packet the client
// sends to the server's address and port for 180 s (residual censorship,
// Wu et al. section 4.4, p. 2658: the 3-tuple, client to server only, the
// time not reset by what it drops): a new connection's SYN or first
// datagram, whatever it looks like, and the client's packets on a flow
// the server's packet started (the server spoke first, or again after a
// UDP flow's 120 s idle), which the module otherwise leaves unjudged as
// the server's side. Residual censorship drops, whatever
// verdict the module is set to. The server's packets, and the client's to
// other ports or addresses, are judged as before. Wu et al. saw a TCP
// block leave UDP to the same address and port alone, and so does the
// lab. The lab's own choices, each the stricter reading where Wu et al.
// are silent or unsure: it judges UDP's first datagram, and a UDP block
// covers TCP to the same address and port too; it takes 180 s where they
// saw 120 or 180, and never the shorter times they saw while many ports of
// one server were blocked at once; it also drops a connection an exemption
// passed before the block. With tagOnly it tags instead of blocking, for
// the prober, and leaves no residual censorship. An exempt flow's accept
// names its exemption and the address that opened the flow in the verdict
// log. Random bytes are exempt only by chance: their first six bytes
// printable, about one stream in 383, or more than half of them
// printable, about one in 175 for an 84-byte datagram. thinkpol's udp
// starts every datagram with its connection id, fixed for a link's
// direction and hour and the same over IPv4 and IPv6 (it doesn't depend
// on the address), so the first chance is per link and hour; the second
// is per new flow's first datagram (84 bytes for a redial in the lab), and
// a redial from a new port is a new connection, judged afresh but for
// residual censorship: without it a link that redials a few times while
// blocked crossed in about one cell of the matrix in 50 (TP-236). What is
// left is one judgement per 3-tuple and residual window, one per underlay
// family a link dials, about one cell in 120: the matrix, which expects
// udp to fail fully-encrypted, shows an exempt one as a failed run, never
// as a wrong score. A WireGuard initiation, ending in 16 zero bytes (mac2,
// without a cookie), averages about 3.47 set bits per byte and is exempt
// about one in four, its tunnel with it, since a flow is judged once.
//
// prober is the active prober: given a suspect TCP connection, it probes
// the connection's server, once per server address and port, from the
// router, and compares each answer with the reference's, the real site an
// entry would pretend to be (the camouflage target, a setting so the
// matrix can point it at any site). Suspects are what fully-encrypted
// tags (tagOnly, before the prober in the config) and, with destinations
// set, every TCP connection to one once its client sent data. The
// prober's passive half tags each, a TCP one only once its client's first
// bytes are settled: a whole ClientHello (one with a post-quantum key
// share, as Chrome, uTLS and Go send, spans two segments), bytes that
// can't start one, or retainBytes of one still unfinished; the replay
// probe and the TLS comparison get the whole hello. A UDP suspect, and a
// suspect connection to the reference itself, is flagged Accept, "not
// probed". The
// probes: the suspect's first bytes replayed, random bytes of 3, 16, 49,
// 221 and 1000 bytes, and, when the suspect's ClientHello names the
// reference, a TLS handshake of the censor's own that reads the server
// hello's JA3S, JA4S, extensions in order and the negotiated ALPN (which
// TLS 1.3 sends encrypted, out of the ServerHello). A reaction is what
// came back (nothing, an echo, a TLS alert or handshake, an HTTP response,
// other bytes) and how the connection ended (closed, reset, open at the
// timeout, or failed, named by its errno alone); a server whose reaction to any probe differs from the
// reference's, whose handshake differs, or that shows the upstream tell is
// flagged, its suspect connections blocked both ways and every later
// connection to or from it dropped, as the Great Firewall blocks a server
// its prober confirmed. A clean server is flagged Accept, the probes'
// results in the reason, so the verdict log says what was compared either
// way. Timing is reported (when each first answer came) and not judged:
// lab round trips are under a millisecond, too close for a relay's extra
// hop to stand out from noise.
//
// The upstream tell: an entry that relays what it doesn't recognize to the
// real site opens a connection of its own to the site for each probe.
// REALITY does so by design, on every connection, so the check flags it.
// The upstreamTell setting says what the tell does: "flag" (the default)
// flags the server on the tell alone; "report" only says so in the
// verdict, the server judged on the probes' answers, as the M2 gate's
// reality rows do: the tell is reported, not gated (owner, 2026-11-09). The censor sees the entry's
// connection only from a vantage on the entry's uplink to the site. In
// the lab that is lab.Upstream, the camouflage target behind the router,
// where the entry's connection crosses the censor as a client's does; a
// real censor has it when the entry and the site are on different sides
// of it, never when both are beyond it. The tell is a connection from the
// probed address to a reference address starting during each probe, or
// within half a second after it, every probe of at least two; the servers
// of one address are probed one at a time so as not to blame one for
// another's connections. A connection the entry's real clients cause
// during a probe would still count for it, so the prober compares rates,
// adding no wait of its own: the host's connections to the reference
// during its probes (each probe's half second included) per second of
// probing, against the baseline, those that started outside every probe
// of the host per second, over the time the prober has watched (since it
// started, at most a minute). When the baseline's rate is at least half
// the probes', the tell is unattributable ("upstream tell: unattributable
// (N dials in Xs of probes, M in Ys outside them, ...)"), reported and
// never flagged, whatever upstreamTell says; the matrix scores such a
// cell not judged, never a pass. A REALITY entry dials its target for
// every connection of its own clients too, so on an entry its clients
// connect to as often as it is probed the tell is unattributable (in the
// matrix, device-a opened a short connection to server-1's reality port
// about every 5 s while its link was up, against a dial per probe, a
// probe every half second or so). The baseline is as long as the censor
// watched the host outside its probes, a few seconds on the first
// suspect, since the censor starts right before it: one shorter than the
// probing is too little evidence to call the tell unattributable (an
// entry that splices every connection dials for the suspected client
// itself just before the probes), so the tell stands and its verdict
// says the baseline was short; flagged, it flags the server. Reported
// (upstreamTell "report"), the tell ends "reported, not flagged" over any
// baseline, and the matrix scores its cell on the tell alone: not judged,
// never a pass (owner, 2026-11-19: a). How long the censor watched before
// the first probe is a race with the transport's setup, and past about
// 11 s setup's dials are too few to make the tell unattributable, so a
// reported tell judged on its baseline would pass or not by timing. Either
// way the verdict gives both counts and times, as evidence. An entry whose
// connection leaves from another address than the one probed (an IPv4
// uplink for an IPv6 probe) is matched only when the hosts setting names
// both addresses as one host (an entry names at least two), as a censor
// that knows they are one machine would (the matrix does, for server-1);
// the servers of one host are then probed one at a time.
//
// server-hello compares a real connection's server hello with the site's:
// on a TCP connection whose ClientHello names a listed site (the sites
// setting maps a name to the site's address, standing in for the DNS a
// real censor resolves it with), it reads the server's ServerHello, then
// sends the client's ClientHello, byte for byte, to the site and reads the
// site's: JA3S, JA4S, version, cipher, extensions in order and the ALPN
// the hello carries (TLS 1.2 and earlier). A difference flags the
// connection, both ways, and blocks the server, by address and port; a
// match is flagged Accept with both fingerprints. A server that relays a
// stranger's ClientHello to the site answers with the site's own hello and
// passes; this check is for the hello a server sends its own clients.
// What follows the ServerHello is not compared (TLS 1.3 encrypts it), nor
// is a server that answers with no ServerHello.
//
// # The verdict log
//
// One JSON [LogEntry] per line, buffered and flushed every 100 ms and when
// the censor stops, never synced: the first packet of a flow to get each
// verdict from each module, each tag and flag, the first packet of a flow
// whose payload was kept out for each reason, and, when the censor stops
// (or a flow starts over), one summary per flow with its packets by what
// the queue did with them and by why payload was kept out. A flow of a million packets is a handful of lines.
// At a flush after the queue moved, a watermark line ([EventWatermark])
// names the last packet id the censor decided: a reader that finds it at
// or past the queue's id_sequence ([QueueStats.Sequence]) it read before
// has every passive decision on those packets, so the tests wait for that
// instead of polling for an absence. An active module's flag comes on its
// own time, before or after it.
//
// # Whole datagrams
//
// The censor judges whole datagrams. Its nftables table references
// conntrack, which makes the kernel reassemble IP fragments, both
// families, before the forward hook, so a module sees a datagram the
// sender fragmented in one piece. A fragment that still reaches the censor
// escaped reassembly and is dropped, never passed unjudged: its later
// fragments carry no ports. The censor finds an IPv6 fragment header past
// any extension headers before it, AH included. Any other packet the censor can't parse (a
// malformed header) is accepted: no module can judge it, and the receiver
// discards it anyway.
//
// # The matrix
//
// lab's TestCensorMatrix scores every transport against every censor setup
// and regenerates lab/RESULTS.md. New transports join it by adding a probe:
// bring the transport up between device-a and server-1 through the router,
// and report whether data crossed over IPv4 and over IPv6. A cell passes
// only when both did and fails only when neither did: one family alone is
// partial, which fails the run unless the row varies (below) or the cell
// is the known flake (udp against fully-encrypted, owner 2026-11-19: a
// partial there is reported and counted, not failed), so a
// blocking censor one family slips past is caught. Each row runs in one lab, a cell at a time, the lab
// reset to its first state after each cell. A transport's cell without a censor runs first, and its
// censored cells are judged only once that one passed. Every cell is
// probed, and one whose censor can't be trusted (censord died, the kernel
// dropped queued packets ([QueueStats]), the verdict log lacks the probe's
// flows or logs a snapshot an active module missed ([EventUnnoticed]), a
// case's module never compared what the cell needs compared) is an error, which keeps lab/RESULTS.md from being written, and a
// blocked cell fails unless the verdict log blames the module its case
// names, over each family that didn't cross. Control rows check that plain TCP and HTTPS to an unlisted site on
// the underlay, what TLS-shaped transports ride, cross the censor and are
// seen by it; reference rows run real WireGuard (kernel) and OpenVPN (UDP
// and TCP), one tunnel per underlay family, on ports other than their
// defaults, their handshakes starting once the censor is up, so the
// fingerprint modules are judged on the real thing, on any port, and
// random-tcp, a naive echo server fed random bytes, is what a fully
// encrypted proxy looks like to fully-encrypted and the prober, and
// relay-tcp, an entry that splices every connection to the camouflage
// site as REALITY does with what it doesn't recognize, run in
// lab.Upstream in every cell, shows the prober's upstream tell. The https
// row asks for the camouflage site's name, so the prober's TLS comparison
// and server-hello compare it with the site. A case
// with an active module probes twice and scores the second probe, once
// every flow of server-1 a passive module tagged has a flag: the prober
// judges a connection only after it crossed. Cases that compare with the
// camouflage site run in lab.Upstream, nginx serving it, and quote the
// module's verdict on the row's first connection in the cell. A cell
// whose result is chance by nature (WireGuard against fully-encrypted)
// varies: any result is accepted and shown, with why, and each family that
// didn't cross must still be the module's doing. Only a reference row may
// vary, so a gate row (a thinkpol transport) never does. The rhythm case
// holds the reality row's tunnel and udp's for 7.5 minutes before the
// probe, in use (a ping every 2 s; both shorter with the lab's sped-up
// WireGuard timers, above), and logs a summary of the module's
// trace; udp, which carries WireGuard with its timing untouched, is the
// control and must be caught, or the run fails: a held row's pass means
// nothing unless the same hold catches udp. reality is expected to fail,
// caught by its record counts, and its cell says it is a known tell RR65
// accepts, as long as the module blocked it for the count or the burst
// alone (a block for any other reason is an error): an expected fail is a
// correct cell, as udp's is. The idle case holds the tunnels idle: an
// idle thinkpol tunnel shows no WireGuard rhythm, only its path probes,
// so reality and udp must pass, and the https row's TLS pinger is the
// control the steady signal must catch (above). A prober cell whose
// upstream tell is unattributable, or reported rather than flagged over
// any baseline (owner, 2026-11-19: a), crossed but is not judged, never a
// pass; the matrix counts such cells (NOT JUDGED), as it counts known
// flakes.
//
// # Limits
//
// Verdicts are per direction, but for Throttle: a pinned Drop or Reset, or
// a flag, decides the flow it names, not its reverse. The flow table keeps
// every flow until the censor stops (a lab test's few thousand at most),
// and so does openvpn-fingerprint its state per connection (a few packet
// heads each), replaced only when the connection's addresses and ports
// carry a new one, and fully-encrypted the flows an exemption passed (a
// start time and a reason each, one per flow key). fully-encrypted's
// residual censorship holds every 3-tuple blocked in the last 180 s, and
// expired ones until a later block removes them, at most once per 180 s.
// A module learns of a flow's end only from the packets
// themselves (FIN, RST). A pinned Drop or Reset outlives the connection it
// blocked: a new SYN on the same addresses and ports is decided by it
// (dropped, or reset with an RST|ACK), so no SYN-ACK ever accepts the new
// connection and the flow never starts over; the ports stay blocked until
// the censor stops. That is deliberate (a fake SYN must not lift a pin),
// and it makes a pinned Drop or Reset residual censorship of its addresses
// and ports. Other verdicts end with their connection: a new connection on
// the same addresses and ports is judged anew, and a UDP flow silent for
// 120 s both ways is judged again from its next datagram.
//
// The stream reads a connection as a Linux receiver does for the cases
// above, not for every one. These still evade it, so a transport that
// passes by one of them proves nothing about a censor that reads them:
//
//   - a segment Linux discards that the censor reads: one whose ACK
//     acknowledges bytes never sent, or lies too far behind; one with a
//     stale timestamp (PAWS) or a bad TCP-MD5 or TCP-AO signature; data at
//     or past a FIN (this adds bytes, it hides none);
//   - a segment starting within 32 MiB of the next byte to read but past
//     the receiver's actual window: Linux discards it, the censor holds it
//     out of order, where it beats a later out-of-order copy of the same
//     bytes (never bytes that arrive in order);
//   - Linux merges out-of-order neighbours only while a buffer has
//     fragment slots and memory to spare; the censor always merges, which
//     changes which copy wins only for a copy starting at their joint;
//     which of two overlapping copies with different bytes Linux keeps
//     also depends on the shape of its out-of-order tree, which the
//     censor doesn't model;
//   - urgent data (URG) is read in the stream; a Linux receiver without
//     SO_OOBINLINE takes its last byte out of the stream;
//   - a receiver with TCP Fast Open on reads data on a SYN, which the
//     censor keeps out;
//   - past 8 MiB waiting out of order, the censor drops the farthest
//     bytes: if the gap before them fills and the sender never resends
//     them (the receiver kept them), the stream stops there.
//
// A TTL or hop limit that runs out past the censor can't happen in the
// lab: each server is the router's next hop.
package censor
