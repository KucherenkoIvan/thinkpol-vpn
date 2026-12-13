---
id: TP-340
title: "An adaptive unsent cap on macOS: reality's writer holds frames back itself"
milestone: M3
area: dataplane/transport
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports, RR65]
owner: "agent-tp340"
branch: "tp-340-darwin-unsent-cap"
---

## Goal
On macOS a reality link keeps only TP-305's adaptive bound of data unsent in its outer TCP socket, as it does on Linux, so a packet queued behind an upload waits in path's lanes (where TP-302's lanes and CoDel act) and not in the kernel's send buffer. It extends TP-305's done mechanism to darwin: macOS accepts TCP_NOTSENT_LOWAT, but a Go writer writes until EAGAIN, so the option bounds nothing there (TP-305's Notes, round 3) and status shows `unsent_bound 0`.

## Context
Measured on a Mac, experiment build, not merged (2026-12-13), on a slow, bloated uplink (about 5–10 Mbit/s up, about 110 ms):
- On master, while uploading through the tunnel, ping through the tunnel rose to a median of 400–1130 ms with 16–47 % loss; the tunnel added 70–785 ms over a direct ping taken at the same time.
- A throwaway experiment capped the socket's unsent bytes at a fixed 64 KiB in our own code: unsent read from TCP_CONNECTION_INFO as the send buffer's bytes less min(cwnd, the peer's window), polled every 1 ms, giving up after 200 ms. It cut ping to a median of 140–300 ms with 0–11 % loss, the tunnel adding 33–129 ms; but upload fell from about 8 to about 5 Mbit/s, and 32 KiB was worse.

## Scope
- On darwin, reality's writer holds frames back in path's lanes while the socket's unsent bytes exceed TP-305's adaptive bound: the same rate × min RTT rule and the same `notsent_lowat` semantics (`auto`, 0 for the kernel's behaviour, or bytes), so the Mac reports a real `unsent_bound`.
- The wait is woken by write readiness or the next ack-driven event, not by polling; no lock is held while waiting; a liveness give-up ends the wait.
- Other OSes unchanged.

## Out of scope
- Coalescing (TP-304): it changes how frames are packed, not where the queue sits.
- Windows (sets nothing today; notsent_other.go).

## Acceptance
- [x] a short design section in this ticket, reviewed by the owner before code: how unsent bytes are read on darwin and how good that estimate is; how the wait is woken; the give-up
- [ ] a loopback unit test that the darwin reading tracks a stalled peer
- [ ] the wait never holds a lock a reader or another link needs (test)
- [ ] measured on the owner's Mac on a slow uplink, ABBA against master: tunnel ping under upload and loss at least as good as the experiment's above, upload within 10 % of master's (the owner runs the install, the orchestrator the test)
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): the decision of 2026-12-02 (no Mac-specific workaround then) is reversed after the measurement above.
- Coalescing (TP-304) does not address this: it changes how frames are packed, not where the queue sits.

### Design (r1, 2026-12-13; approved by the owner 2026-12-13)
**In short.** The kernel already knows the unsent bytes exactly and already signals when they fall under TCP_NOTSENT_LOWAT; only a Go write ignores it. So reality's writer asks the socket, before each record, whether it is writable, and if not waits for the kernel's write notification in Go's netpoller. No number is estimated in the write path and nothing polls.

**1. Reading the unsent bytes.**
- What macOS exposes (netinet/tcp.h, getsockopt(2), tcp(4)): `tcp_connection_info` has `tcpi_snd_sbbytes` ("bytes in send socket buffer, including in-flight data"), `tcpi_snd_cwnd`, `tcpi_snd_wnd`, `tcpi_txbytes`, `tcpi_txretransmitbytes`, and nothing like `snd_nxt`, `snd_una` or an unacked count. `SO_NWRITE` is "bytes currently in send socket buffer" in the header but "not yet sent by the protocol" in getsockopt(2) (A0-3). The private `TCP_INFO` with an unacked count isn't in the SDK or x/sys: not used.
- The experiment's estimate, `sbbytes − min(cwnd, peer window)`, is exact only when the flight equals that minimum. It reads too high when the flight is larger than the window it is compared with: in loss recovery cwnd drops to about half while the old flight is still out (and SACKed bytes stay in the buffer until the cumulative ack), after a timeout cwnd is one segment. On this uplink a flight of 140–300 KB (110 ms plus the modem's queue at 140–300 ms ping) cut in half gives an error of 70–150 KB, more than the cap. It reads too low when cwnd and the window are above the flight (slow start, an app-limited moment), which costs delay but not throughput.
- **Chosen: the kernel's own check.** tcp(4): with TCP_NOTSENT_LOWAT set, "kevent, poll and select will generate a write notification when the unsent data falls below" it. The gate is `poll(POLLOUT)` with a zero timeout on the link's socket: writable means unsent is under the bound (and the buffer has room). The bound stays one setsockopt (TP-305's `SetTCPNotSentLowat`). The links set TCP_NODELAY, as Go does by default; without it the kernel may report writable early, with under one segment unsent (A0-1).

**2. The bound.** TP-305's rule as is: `NotSentFor`, a quarter of `SendRate × MinRTT`, 16 KiB to 4 MiB, the same `notsent_lowat` `auto` | 0 | bytes. Two differences from Linux, no darwin factor:
- Linux stops a write at the bound and wakes the writer at half of it, so the socket holds b/2 to b. The darwin gate checks once per record, so the socket holds b to b plus one record. On this path (8 Mbit/s, 110 ms): the bound climbs to 27 KB and rests near a third of the product, 37 KB; one record is 4.3 KB (TP-304's cap, 3 frames), so at most about 41 KB, 41 ms at the rate, against the experiment's 64 KiB fixed (65 ms) plus its error. At 2 Mbit/s: the 16 KiB floor plus one 1.4 KB frame, 70 ms.
- Halving the option to imitate Linux's wake-at-half was weighed and rejected: it saves about b/4 (7–9 ms here) and halves the refill margin.
- The refill margin: when the gate opens the socket still holds b, which is MinRTT/4 to /3 at the rate (27 ms or more here). The writer refills within one poll and one TLS write, plus a wake lag of at most one ack interval (about 3 ms here). So the socket never runs dry, which is what keeps throughput.

**3. The wake, without polling.**
- `gate()` runs in reality's writer before each record's `tls.Write`, with `wmu` held. First it polls once (via `RawConn.Control`): writable means write now, and that is the common path, one extra syscall per record. Not writable means it waits in `RawConn.Write(f)`, where `f` re-polls and returns true once writable. Between calls, Go's netpoller parks the goroutine on its edge-triggered EVFILT_WRITE, which fires on the kernel's write notification: an ack that frees the buffer with unsent under the bound. So the wake comes on the next ack-driven event; a stale earlier event only costs one more poll.
- The wait runs on a **second descriptor of the same socket**: a `dup` made into a `net.Conn` with `net.FileConn` when the link is made, owned by the gate. `RawConn.Write` holds its fd's write lock while it waits, and on the TLS connection's own descriptor that would hold back TLS's other writes (close_notify, a KeyUpdate reply from the reader goroutine). On the dup it holds nothing anyone else takes. The dup's write deadline is the gate's alone. Cost: one more descriptor per link. If the dup fails, or the connection isn't a socket, the gate is off and the link reports its bound as 0.
- Linux and Windows are unchanged: `gate_darwin.go` and a no-op elsewhere.

**4. Give-up and liveness.**
- The wait ends when the gate opens; when the link closes (`close()` closes the dup first, which wakes the waiter with `ErrClosed`, then writes close_notify as today); or on the **give-up**. The give-up is the dup's write deadline, now + 250 ms. Then the record is written anyway and `unsent_giveups` counts it.
- Why 250 ms. A wait the kernel's check justifies is one record at the rate plus an ack interval: under 5 ms + 46 ms for one frame at 0.25 Mbit/s, plus at most a peer's delayed-ack timer (≤ 200 ms) when one segment is out. 250 ms is above that and under liveness's answer window (1 s) and the suspect horizon (S + R). So a missed wake costs one late record, not a stalled link. On a stalled path waiting longer changes nothing: a frame written into the buffer wouldn't leave either.
- While the gate waits, frames wait in path's lanes, as on Linux while the kernel holds a write: probes and replies first, WireGuard handshakes next (TP-302's control lane), packets under CoDel. When the gate opens they go in that order, so a probe or handshake waits at most one gate wait, then b plus one record in the socket. Path stamps and times a frame before `WritePacket`, so the pace estimator's round trip includes the gate's wait, as it includes Linux's blocked write. The rule's fixed point is unchanged.
- **Locks.** No lock is held while waiting except `wmu` (taken only by this link's writer) and the dup's fd lock. Not held: `rmu`, TLS's locks or the TCP connection's own fd, path's `lmu` (released before `WritePacket`), or any other link's. `ObservePath` re-sets the option through `l.tcp`'s `Control` meanwhile, and the next poll uses the new bound.

**5. TP-304 and Diag.**
- With coalescing, `WriteFrames` gates before each record it writes, so the overshoot is one record of the cap (≤ rate × 5 ms below 26 Mbit/s, one full 16,406-byte record above). Frames that arrive while it waits stay in the lanes and fill the next record up to the cap. The invariant "never block in `next()` while a record is held" is untouched: the gate blocks in the transport, not in `next()`.
- Without coalescing, the gate runs once per `WritePacket` unit.
- Diag (TP-320's `reality` keys): `unsent_bound` is now a bound the Mac enforces. New keys, on darwin only: `unsent_waits` (records that waited) and `unsent_giveups`. Core reads none of them.

**6. Measurement and tests.**
- **The acceptance run**, as the ticket states it: the owner's Mac, slow uplink, ABBA against master. Bars: tunnel ping under upload and loss at least as good as the experiment's (median 140–300 ms, loss 0–11 %), upload within 10 % of master's. Each run also records `unsent_bound`, `unsent_waits` and `unsent_giveups` (give-ups near 0 in a steady upload; many means the wake is wrong).
- **Unit tests, darwin, loopback:**
  - the gate tracks a stalled peer: the reader stops; once its window closes nothing is in flight, so `sbbytes` is the unsent bytes. It must hold at most bound + one record, well under the send buffer, and the next write must go within 50 ms of the reader resuming.
  - the wait holds no lock others need: with the writer parked, the same link reads a frame, `ObservePath` returns, another link writes, and `Close` ends the wait with the peer reading a clean close_notify within 100 ms.
  - the give-up: a peer stalled for good lets one record through after about 250 ms and counts it.
  - with TP-304 on: at most one record of the cap over the bound.
  - Mutations to name in the Log: gate always open, the option not set, the poll's answer ignored, the wait on `l.tcp`'s own descriptor, no give-up, the dup not closed in `close()`.
- **Implementer's A0 checks before building on them** (on a Mac; nothing touches the host network):
  - A0-1: the poll and kevent notification honour the bound under load (tcp(4) says "falls below": check < against ≤) and TCP_NODELAY is set on dialled, accepted and handed-over sockets.
  - A0-2: Go's netpoller wakes a `RawConn.Write` wait on a dup'd descriptor when the reader resumes, in under 5 ms on loopback.
  - A0-3: `SO_NWRITE` against `tcpi_snd_sbbytes`, both read during the device run with data in flight. If `SO_NWRITE` is unsent only, it becomes a numeric `unsent` diag key; the gate doesn't depend on it.
  - A0-4: why the Mac's status shows `unsent_bound 0` on master (the code sets and reports the bound on darwin); settle it before the ABBA run.
  - A0-5: CPU of the extra poll per record, loopback upload against `-notsent-lowat 0`.
- **Docs the build updates:** transports.md (the macOS batching line), configuration.md (`notsent_lowat`), link-health.md (`reality`'s diag keys), and the reality package doc together with `SetTCPNotSentLowat`'s comment.

**Why the experiment lost about 40 % of the upload (inferred: cwnd wasn't traced).**
- **The estimate.** In recovery it counted part of the flight as unsent, so the writer stopped while the socket had little or nothing new to send. That idled the path until acks shrank the buffer or the 200 ms give-up. It made an unsent cap act partly as an in-flight cap, like TP-302's SO_SNDBUF stand-in. That is also why 32 KiB was worse: the same error ate more of a smaller cap.
- **Not the cap's size.** An exact 16 KiB unsent bound lost no goodput at 2–20 Mbit/s and 100 ms on Linux (TP-305), and auto would set 27–37 KB here.
- **Polling.** 1 ms sleeps are about 1 KB at the rate: a minor throughput cost, but a getsockopt per waiting link every millisecond, and macOS may stretch short sleeps (not measured).
- **How the design avoids all three.** The kernel's exact check replaces the estimate, so recovery can't starve the socket. The bound scales with the path. A notification replaces the sleeps.

## Log
- 2026-12-13 created in backlog (owner, 2026-12-13)
- 2026-12-13 backlog → in-progress — owner: agent-tp340, branch: tp-340-darwin-unsent-cap; the design only
- 2026-12-13 design r1 written (Notes, Design): the kernel's own TCP_NOTSENT_LOWAT check polled per record, waits on a dup'd descriptor in Go's netpoller, 250 ms give-up, TP-305's rule as is; no Go code; awaiting the owner's review
- 2026-12-13 design r1 approved by the owner; build after TP-304 merges
