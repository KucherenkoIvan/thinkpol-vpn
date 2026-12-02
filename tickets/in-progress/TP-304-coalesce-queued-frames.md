---
id: TP-304
title: "Write queued frames to a stream transport in one record"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports, docs/design/transports.md#writing-what-is-already-queued, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-tp304"
branch: "tp-304-coalesce"
---

## Goal
A link on a stream transport writes every frame already waiting in its send queue in one write, so a busy link pays one TLS record and one TCP syscall per batch instead of per packet. Today a link's single writer (internal/dataplane/path, `writeLoop`) does one `tls.Write`, and so one record and one `write` syscall, per packet; on a relay that one goroutine saturates a core and caps the whole tunnel. Nothing waits to fill a record: an idle or lightly loaded link writes exactly as today.

## Context
Measured in the lab (2026-12-02, LAN-like, a relay in container mode between two devices, real WireGuard timers):
- The relay's writer toward the receiving device runs at about 100% of one core, 87% of it in the `write` syscall. More CPUs don't help: 2 → 6 CPUs left TCP at 156–197 Mbit/s.
- A branch hack that drained the queued packet frames into one write of up to 16 KB took TCP through the tunnel from about 185 to 613–682 Mbit/s, and UDP offered at 400 Mbit/s from 55–60% loss to 0.0–0.1%. `path.queue_full` fell from about 230k to about 400 per run.
- CPU per Mbit/s fell about 3.4×; the relay's writer dropped to about 63% of a core. Idle overlay ping was unchanged (0.9–1.5 ms). Memory: about 17 KB of write buffer per link.
- The next limits after it are WireGuard's crypto goroutines and the inner TCP, not the path layer.

## Scope
- **Design first:** update the rule in docs/design/transports.md (and the reality and transport package docs) that refuses batching. That rule exists because a batching window holds packets to fill a record: it adds delay and a timer rhythm a censor can see, and reality never honoured the map's batching window, so it refuses one rather than weaken it. What replaces it here is not a window: only frames already queued are coalesced, nothing waits to fill a record, and the map's batching window stays refused. Say how padding applies (per record, not per packet unit) and how the MinRecord floor and RR65 read afterwards.
- path: the writer drains frames already queued (after the lanes' order from TP-302: probes, the WireGuard control lane, packets) into one batch up to a byte cap (16 KB, one full record); each frame is stamped and counted as today.
- reality: a batch write that appends a unit per frame and does one `tls.Write`. The receiver's wire format is unchanged, so old and new ends interoperate.
- udp and other datagram transports keep one datagram per packet.

## Out of scope
- A batching window or any added delay: stays refused.
- A larger overlay MTU on stream-only paths (5× in the same research): a separate decision.
- The outer TCP's unsent buffer: TP-305.

## Acceptance
- [ ] the design docs updated: why the batching rule existed and what replaces it (no added delay, only already-queued frames), reviewed by the owner before code lands
- [ ] a lab throughput test asserts a floor at LAN speed through a relay
- [ ] no added latency at low load: a lab ping under light traffic stays the same as master's
- [ ] **gate:** the censor-lab matrix runs green with coalescing on
- [ ] **gate:** a record-size histogram under load is compared against browser bulk transfers, and the distribution is documented in Notes
- [ ] macOS measured if possible (else noted)
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes
**Status: phase 1 (the design) done, awaiting the owner's design review. No code lands before it.**

- **Shipping is blocked until both gates pass** (censor matrix, record-size histogram).
- TP-305 changed the same reality write path and is merged; how the two meet is in the design (below).
- Found by the TP-299 research; the research branch is never merged. Its numbers predate TP-302 and TP-305: one tail-drop queue and the kernel's own unsent bound.

### Design (phase 1)
The rule is in docs/design/transports.md, "Writing what is already queued". The mechanism is in the transport, reality and path package docs, and RR65 has the residual. In brief:
- **The rule.** A stream link writes the frames already queued as full records while the backlog lasts, and the rest at once when it ends. Nothing waits to fill a record, D stays 0, and the map's batching window stays refused. udp keeps one datagram per packet.
- **Full records, frames straddling.** A write is one record (16,384 bytes of plaintext, 16,406 on the wire), as Go's TLS writes each record with its own `write` anyway. A frame that doesn't fit continues in the next record. The receiver is unchanged, since it never read record boundaries.
  - This differs from the ticket's first sketch and the research hack, which batched whole frames up to 16 KB. Whole-frame batches give record sizes spread over about 14.9–16.4 KB, which a histogram tells apart at once from a server's exact 16,406.
- **Padding per record.** The floor, a bucket or random padding applies once per record, and a full record needs none. Random padding never pushes a record past a full one. MinRecord still means that no record is under 512 bytes. A packet alone is still the worst case, so Overhead, MaxPacket and the MTU are unchanged.
- **WireGuard's control lane keeps records of its own (decided).** Handshake messages, cookie replies and keepalives are written alone, and what the writer took before one is flushed first. Liveness frames ride with the batch, and a close notice ends its record.
  - Why not let them ride: a light-load rekey riding with its trigger packet is a race, so the count and burst signals would show at some rekeys and not others. That makes the matrix's `reality` rhythm cell, a gate row, a matter of chance, and it hides nothing we can promise.
  - Kept apart, light-load rekeys are byte for byte master's and RR65 reads as accepted. The cost is a record and a write more per handshake message.
- **TP-305.**
  - On a LAN the auto bound sits at its 16 KiB floor, which is one record. Linux takes a write under the bound and wakes a blocked writer under half of it, so the link holds 8 to about 24 KiB unsent, against 8–16 KiB and a packet before.
  - The bound is what forms the batches: while the writer waits for the socket, frames wait in the lanes, under CoDel and the control lane.
  - Risk 1: at LAN rates the floor may leave the socket empty, since the writer has about 100 µs at 670 Mbit/s to refill it. Risk 2: at 2 Mbit/s a packet may wait up to about 30 ms more under saturation.
  - The pace estimator is unchanged: it times a frame from the write of the record that carries the frame's last byte.
- **The wire by load** (the table in transports.md):
  - Light: one record per frame, as master.
  - Medium: inner TCP flights coalesce, so records range from 512 bytes to 16 KB with no change in timing.
  - Saturating: back-to-back 16,406-byte records in the loaded direction. The reverse direction still carries the inner acks as records, a tell that was there before TP-304 and that coalescing narrows only when that writer falls behind.

### Gate 1: the censor matrix with coalescing on
1. **The matrix as is.** Run `make lab-test` and `make lab-test-rhythm-real` on the branch with coalescing on (the product default once built).
   - Pass: every cell gets its result in the committed RESULTS.md. `reality`'s rhythm cell is still the known tell, blocked by count or by burst only, and the idle cells pass.
   - RESULTS.md is regenerated from a cited run and committed.
   - Keep the held cells' traces (`THINKPOL_LAB_TRACES`). From them, count the records longer than one frame's record. The expected count is 0, which shows that the matrix doesn't load the link: a green matrix alone doesn't prove that coalescing is safe.
2. **A loaded rhythm check**, new and outside RESULTS.md. Name: lab/coalesce_rhythm_test.go, in the long stream.
   - Setup: `reality` device-a → server-1, held 7.5 minutes with WireGuard's timers at real time, wireguard-rhythm at its default settings, the trace on.
   - Two loads: (a) medium, iperf3 at `-b 20M` plus the cell's ping every 2 s; (b) a saturating upload plus the ping.
   - Two arms: coalescing on and off (the lab-only switch below). Two runs per arm and load, which makes 8 holds, about an hour of lab time.
   - Pass: the on arm is flagged in no hold where the off arm of the same load passed, and every flag names only reasons the off arm also showed.
   - The traces' record sizes go into these Notes: how many records were coalesced and how many full, per load.

### Gate 2: the record-size histogram against a browser
- **Capture.** Use the router's capture (lab/capture.go) on the device-a ↔ server-1 leg, and the device-a ↔ camouflage leg for the reference.
  - Frame the TLS records per direction with lab/censor's stream framer, turned into a small lab helper (lab/recordsize).
  - Report bins of <512, 512, 513–1499, 1500–4095, 4096–16405 and 16406 exactly, the ten commonest sizes, records per second, and records per MB of the loaded direction.
  - Judge seconds 5–30 of each 30 s transfer. Three runs per cell.
- **Tunnel cells.** iperf3 TCP through `reality`, download and upload, with coalescing on and off, under three conditions:
  - LAN, unshaped (saturating);
  - netem at 20 Mbit/s with 50 ms each way (a slow path, saturated);
  - LAN at `-b 20M` (medium).
- **Browser reference, reproducible in the lab.**
  - Client: headless Chromium (Debian's `chromium` package, the version pinned in the lab image, `--headless=new`, `--no-sandbox` since lab containers are unprivileged). It runs on device-a, with the lab CA in its NSS store so that it verifies the site as a browser would, with no certificate flags.
  - Server: the camouflage node's nginx (lab/camouflage.nginx.conf, plus two locations): a 512 MB file on tmpfs for the download, and a PUT location that reads the body and discards it for the upload (128 MB from a Blob). TLS 1.3, h2, and nginx's default 16 KB `ssl_buffer_size`. This is also the site `reality` imitates in the lab, which is the comparison a censor would make.
  - Driver: a page served by the same nginx, whose script runs the fetch() download, then the PUT, then sets `document.title`. The lab starts Chromium with `--remote-debugging-port` and polls the DevTools `/json` endpoint over plain HTTP for the title, so no new Go dependency is needed.
  - Paths: the same three netem settings as the tunnel cells.
  - curl (OpenSSL) is a second, non-browser reference, to show how the server's shape spreads.
- **"Close enough"** (proposed, owner to confirm):
  1. Loaded direction, saturating (LAN and 20 Mbit/s): in both the tunnel (coalescing on) and the browser, records of exactly 16,406 bytes are at least 90% of the loaded direction's records and at least 95% of its bytes. The tunnel's share of records under 1,500 bytes in that direction is at most the browser's plus 5 points. **This one blocks shipping.**
  2. Medium: the histograms side by side, with the L1 distance of their bin shares. Documented, not judged, since a browser's app-limited transfer at that rate isn't one reference.
  3. Reverse direction: documented against the browser (records per MB, bins). It is judged only against master: coalescing on has no more records per MB of loaded data than off.
  4. Light: gate 1's held-cell traces show no record longer than one frame's, the same as master.

### Phase 2 plan
**Files**
- internal/dataplane/transport (transport.go, doc.go): an optional `BatchWriter` on a Link. One shape it could take: `WriteFrames(fs [][]byte, more bool) (written int, err error)`.
  - It appends fs after any tail it holds and writes full records. With `more` it keeps a partial record's bytes, less than one record, for the next call. Without it, it writes everything.
  - It returns how many of fs are wholly on the wire.
  - A call with no frames and `more` false flushes the tail.
  - transporttest gains its conformance: frames round-trip in order, mixed with WritePacket, and nothing is held after `more` false.
- internal/dataplane/transport/reality (link.go, frames.go):
  - the pending buffer (at most one record plus one frame) and full-record writes;
  - per-record padding: the floor, buckets, and random padding capped at a full record;
  - the meter counting per record;
  - MinRecord's comment.
- internal/dataplane/path (link.go, doc.go):
  - writeLoop's batch: a non-blocking `next`, about 16 KiB a batch, CoDel per packet taken, and a stop before a WireGuard control frame (flush, then that frame alone) or after a close notice;
  - a seq stamped on each frame, with `written` called once the frame is wholly written;
  - a too-long frame refused alone before it joins;
  - the counters, per frame.
- `path.Options.NoCoalesce`: the lab's off arm, set from a `THINKPOL_LAB_*` variable in lab nodes only, as LegacyQueue is. It must also reach a server's workers, which LegacyQueue doesn't, because the relay is the node under test.
- pace.go: only frames wholly written are timed. Check its tests.
- lab: coalesce_test.go (throughput and latency), coalesce_rhythm_test.go (gate 1), recordsize (gate 2), the browser in the lab image, nginx's bulk locations, lab/README.md, and the Makefile's LAB_LONG_TESTS.
- docs: drop "owner's design review pending" and fill in the measured numbers.

**Lab tests**
- **Throughput floor through a relay.** `lab.Upstream().WithConfined(server-1)`: device-a → server-1 (container mode) → device-b over `reality`, no netem.
  - iperf3 TCP for 20 s each way, coalescing on against off, ABBA order, 3 runs per arm.
  - Pass: the on arm's median is at least 2× the off arm's in both directions (the research saw 3.6×; relative, because the Mac's and the remote's labs differ).
  - Logged: absolute rates, UDP at 400 Mbit/s offered with its loss, `path.queue_full`, and the relay's CPU.
  - Also run once with `notsent_lowat 0` against auto, which is TP-305's floor question.
- **Light-load latency the same as master.** Same topology. An overlay ping every 200 ms for 60 s, (a) on an idle link and (b) beside iperf3 at `-b 50M`. ABBA order, 3 runs per arm.
  - Pass: the on arm's median is within the larger of 0.2 ms and 10% of the off arm's, and its p95 within 25%.
- **Slow-link wait.** TP-305's 2 Mbit/s cell (`TestNotSentLowatUnderSaturation`) with both arms.
  - Pass: the on arm's median round trip under load is at most the off arm's plus 15%.

**Mutations** (each must fail a named test)
1. The writer waits up to 1 ms to fill a batch: a lone frame is no longer written at once (unit test), and the light-load latency check fails.
2. A WireGuard control frame joins a batch: the "handshake in a record of its own" unit test fails.
3. Frames follow a close notice in its batch: unit test.
4. Padding per frame instead of per record: reality's record-size unit test (three small frames make one 512-byte record).
5. Random padding past a full record: reality unit test.
6. A tail held when `more` is false: the "a frame after a burst leaves at once" test.
7. `written` called before a straddling frame's last byte is written: the pace or liveness timing test.
8. CoDel skipped for drained packets: TP-302's CoDel test, run on batches.
9. Seqs stamped out of order within a batch: the frame and ack tests.
10. A frame header split across records misread: the transporttest straddle round-trip.
11. Coalescing off in the product: the throughput floor.
12. A too-long frame that fails the whole batch: unit test.

**Risks**
- TP-305's 16 KiB floor may leave the socket empty at LAN rate, so throughput falls below the research's numbers (measured above; open question 4).
- About 30 ms more of a packet's wait at 2 Mbit/s under saturation (open question 5).
- Straddling frames: any receiver bug desyncs the stream. The reader is unchanged, but it needs testing against a peer that writes one record per packet.
- Plumbing NoCoalesce to a server's workers.
- Lab noise: goodput noise is 8% or more (TP-305), hence relative floors in ABBA order.
- The full lab runs on the Mac while the remote can't run it.
- Chromium in the lab image: its size and its pinning.
- macOS is unmeasured: batches form there only when the writer falls behind.

**Size: L in all, likely to run about 2× an M. Split it in two:**
- TP-304 keeps the mechanism, unit tests, the throughput, latency and slow-link labs, and gate 1. Size L.
- A new ticket takes gate 2: the record-size tool, the browser reference and the comparison. Size M.
- Shipping waits for both.

### Open questions for the owner (each with a recommendation)
1. **Control lane:** do WireGuard handshake messages and keepalives keep records of their own? *Recommend yes,* as decided above. It keeps the gate deterministic and RR65 as accepted, at a negligible cost.
2. **Full records with frames straddling**, rather than whole-frame batches up to 16 KB? *Recommend straddling.* Only exact full records look like a server's bulk response. The reader is unchanged, and interop needs a test.
3. **The histogram's "close enough"** (the four criteria above, with only the first blocking)? *Recommend as written.* The reverse direction's ack records were there before and get a row of their own (question 7).
4. **TP-305's floor:** if coalesced LAN throughput under auto is below 90% of `notsent_lowat 0`'s, raise `NotSentAutoMin` to two records (32 KiB)? *Recommend pre-approving it,* with TP-305's 2 Mbit/s cell run again.
5. **Slow links:** if the 2 Mbit/s cell's median rises more than 15%, cap a batch by the link's rate (rate × CoDel's 5 ms target, at least one frame)? *Recommend building the fixed cap first* and adding this only on a measured regression.
6. **Split and landing:** split as above, and land TP-304 dark? That means coalescing is off in production and on only through the lab switch until gate 2 passes, and the gate ticket flips the default. *Recommend yes.* The alternative is a branch held open against a moving master until both gates pass.
7. **The reverse direction's inner acks as records** (a TCP-in-TCP tell, there before TP-304; now noted in RR65's text): give it a residual row and a ticket of its own after M3? *Recommend yes,* filed by the board op.


## Log
- 2026-12-02 created in backlog (owner gave the go)
- 2026-12-02 backlog → in-progress — owner: agent-tp304, branch: tp-304-coalesce; phase 1, the design only
- 2026-12-02 design written: docs/design/transports.md "Writing what is already queued", the transport, reality and path package docs, RR65; gates, phase 2 and open questions in Notes; no Go code; awaiting the owner's design review
