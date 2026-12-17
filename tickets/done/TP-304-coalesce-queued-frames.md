---
id: TP-304
title: "Write queued frames to a stream transport in one record"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-320]
refs: [PRD#non-functional-requirements, docs/design/transports.md#transports, docs/design/transports.md#writing-what-is-already-queued, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: "agent-tp304b"
branch: "tp-304-build"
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
- **Design first:** update the rule in docs/design/transports.md (and the reality, transport and path package docs) that refuses batching. That rule exists because a batching window holds packets to fill a record: it adds delay and a timer rhythm a censor can see, and reality never honoured the map's batching window, so it refuses one rather than weaken it. What replaces it here is not a window: only frames already queued are coalesced, nothing waits at the writer, and the map's batching window stays refused.
- The mechanism, its switch, the tests and the gates are as the Notes say (the design, the gates and phase 2's plan below). The research hack's batches of whole frames are not the design.
- udp and other datagram transports keep one datagram per packet.

## Out of scope
- A batching window or any added delay: stays refused.
- A larger overlay MTU on stream-only paths (5× in the same research): a separate decision.
- The outer TCP's unsent buffer: TP-305.

## Acceptance
- [x] the design docs updated: why the batching rule existed and what replaces it (no added delay, only already-queued frames), reviewed by the owner before code lands (approved 2026-12-13)
- [x] a lab throughput test asserts a floor at LAN speed through a relay
- [x] no added latency at low load: a lab ping under light traffic stays the same as master's (accepted by the owner 2026-12-17: the plan's 0.2 ms is missed only with the CPUs left to sleep)
- the gates are their own tickets: TP-337 (the censor matrix with coalescing on) and TP-338 (record sizes against a browser; flips `reality`'s `coalesce` default)
- [x] macOS measured if possible (else noted); Windows unmeasured here, measured in a Windows session after TP-327/328
- [x] every new test is mutation-checked, the mutations listed in the Log
- [x] `make lint` and `make test` pass

## Notes
**Status: built 2026-12-17 (phase 2); the design is r5, 2026-12-13, approved by the owner. What was measured is in docs/design/transports.md "As built" and the Log.**

- **Batching is each transport's own choice (r5, owner, 2026-12-13).** Large records mimic a browser, which suits `reality` and may not suit other transports, so core has no switch: it batches only to a link whose transport implements `BatchWriter` and has batching on in its own options; every other link gets one frame per write. `reality`'s option is `transports.reality.options.coalesce`, `false` until both gates pass; the gate-2 ticket flips it to `true`. The lab sets it in config.json.
- TP-305 changed the same reality write path and is merged; how the two meet is in the design (below), now measured.
- Found by the TP-299 research; the research branch is never merged. Its numbers predate TP-302 and TP-305.

### Measured: record sizes and throughput (2026-12-02)
A throwaway experiment on a scratch branch from master (deleted after). The send queue's lab: device-a uploads over one `reality` link to server-1 (container mode) through the router, iperf3 TCP, 25 s (20 s on the LAN). The router shapes the link with netem at the rate and a 100 ms round trip, or not at all ("LAN"). The new rule: device-a's writer hands each frame on and says whether more wait; the transport writes full records while they do and the rest when they don't. Handshakes and liveness frames went alone, as the first design had it.
- Sizes are on-wire: 5 bytes of header plus the TLS length field, so 16,406 is a full record and 512 the floor. They were counted at device-a's writer, which is exact here: each record is one write of a known size.
- Two runs per cell, arms in ABBA order. "auto" is TP-305's product bound; "kernel" is `-notsent-lowat 0` (`unsent_limit_bytes` 0 after the configuration revision).

| Cell | Arm | Median record (B) | Full records: by count / by bytes | Records per MB | Ping under load | Goodput (Mbit/s) |
|---|---|---|---|---|---|---|
| 2 Mbit/s | on, auto | 4,312–5,742 (4 runs) | 5.3–7.5 % / 16.6–19.8 % | 159–192 | 277–319 ms | 1.7 |
| 2 Mbit/s | on, kernel | 2,882 | 4.0–6.9 % / 16.7–25.6 % | 228–263 | 693–779 ms | 1.4–1.6 |
| 2 Mbit/s | off, auto | 1,452 | 0 % | 703 | 271–275 ms | 1.6 |
| 20 Mbit/s | on, auto | 2,882 | 0.7–0.8 % / 3.5 % | 285–301 | 124–143 ms | 16.6–17.0 |
| 20 Mbit/s | on, kernel | 2,882 | 1.0 % / 4.1 % | 252–253 | 546–557 ms | 15.8 |
| 20 Mbit/s | off, auto | 1,452 | 0 % | 690 | 144–156 ms | 16.4–16.5 |
| 100 Mbit/s | on, auto | 12,892 | 7.2–7.8 % / 9.6–10.4 % | 81–82 | 131–179 ms | 84.0–84.6 |
| 100 Mbit/s | on, kernel | 12,892 | 6.4–6.9 % / 8.4–9.2 % | 80–81 | 134–135 ms | 84.0–84.6 |
| LAN | on, auto | 16,406 | 91.2–91.4 % / 95.3–95.4 % | 64 | 2–3 ms | 872–876 |
| LAN | on, kernel | 16,406 | 91.2 % / 95.4 % | 64 | 2 ms | 871–872 |
| LAN | off, auto | 1,452 | 0 % | 689 | 8 ms | 234–235 |

- **LAN throughput, on against off** (auto bound, ABBA, 3 runs each): on 869.5 / 876.8 / 878.1, off 237.2 / 230.1 / 228.1 Mbit/s, so medians of 876.8 against 230.1 (3.8×). With the kernel's bound: on 872.7, off 236.5. This was a direct device-to-server link with GSO on, not the relay of the research; phase 2's floor is measured through the relay.
- **Full records come only when the writer is behind.** A review expected batches of about 8 KiB under the 16 KiB floor. The real mechanism is different: at path-limited rates the writer keeps up, and each record carries what the inner TCP sent at once. Linux's TCP sends about rate × 1 ms of segments at a time, at least two, so records hold 2 packets at 2–20 Mbit/s and 9 at 100 Mbit/s. The bound barely changes this. On the LAN the writer is the bottleneck, and records are full.
- **The size comb.** Path-limited records sit at 1,452 + 1,430 × (k − 1) bytes, a comb where one record per packet had a single mode at 1,452. Gate 2 judges both against the browser.
- **Slow link.** At 2 Mbit/s, ping under load was 277–319 ms against 271–275 ms off, about 13 % more. A record of k packets makes its first packet wait for the rest at the far end, and a write under the bound can add up to a record of unsent bytes. Hence the record cap below. At 20 Mbit/s there was no change.
- **Why the LAN leaves 9 % partial records** (an explanation from the data, to confirm in phase 2). Per MB the LAN cell wrote 64 records: 58.4 full and 5.6 partial, the partials holding 4.6 % of the bytes, so about 8–9 KB each, half a record on average. That is one partial per about 10.4 full records, or 180 KB. wireguard-go encrypts and hands on packets in batches of up to 128 (`conn.IdealBatchSize`): 128 × 1,430 bytes is 183 KB, 11.2 full records. So the writer, faster than one batch's arrival for a moment, empties the lanes at the end of each batch and writes what is held, a partial of a size spread evenly over a record. That predicts 1 partial in 12.2 records (8.2 %) of mean size half a record; measured, 8.6–8.8 % and about 8–9 KB. Phase 2's throughput lab logs the writer's run length (frames per run) to check it. A relay at its CPU limit should rarely empty its lanes, and so write fewer partials.
- **The floor (open question 4).** Coalesced LAN goodput was the same under the auto bound and the kernel's own (876.8 against 872.7 Mbit/s median): the 16 KiB floor doesn't leave the socket empty at LAN rate.

### Design (phase 1)
The rule is in docs/design/transports.md, "Writing what is already queued". The mechanism is in the transport, reality and path package docs, and RR65 has the residual. In brief:
- **The rule.** A stream link writes the frames already queued as full records while frames still wait, and the rest at once when none do. Nothing waits at the writer. D stays 0, and the map's batching window stays refused. udp keeps one datagram per packet.
- **The record cap (decided in the third review).** Where rate × 5 ms (CoDel's target) reaches a full record's 16,384 bytes of plaintext, from about 26.2 Mbit/s, records are full (16,406 on the wire) and frames straddle. Below, the cap is whole frames: `capFrames = max(1, ⌊rate × 5 ms / maxFrame⌋)`, maxFrame being a full packet's frame (1,430 bytes in the lab), with no straddling. One frame per record below 4.6 Mbit/s, two to 6.9, three to 9.2, eleven from 25.2.
  - Why whole frames: a byte cap with frames straddling, as the second design had, writes records of every size from 2.9 to 16.4 KB whenever the writer falls behind between about 2.3 and 26 Mbit/s, a family of sizes no other load writes and no gate measured. Records of k full-size frames sit on the comb (1,452 + 1,430 × (k − 1)), which gate 2 measures.
  - A frame's wait for the rest of its record stays under 5 ms: (capFrames − 1) × maxFrame / rate.
  - Full records keep straddling: a full record of whole frames would spread over about 14.9–16.4 KB, which a histogram tells apart at once from a server's exact 16,406. The receiver is unchanged, since it never read record boundaries.
  - **The cap lives in `reality` (r4, option (a) of the plugin boundary).** Path hands over frames, `more` and a record-end mark (a call with no frames and `more` false), and learns only whether a write reached the cap. Path keeps no TLS sizes. The rate reaches `reality` in a new `PathView.CurrentRate`, beside `SendRate`; link-health's PathView gains it.
  - **The rate** is the pace estimator's current half window (`rate.cur`), not the 10 s maximum TP-305's bound reads. Chosen over writing the 10 s lag into the docs: after a drop from 26 to 3 Mbit/s, the maximum keeps full records for up to 10 s, a head wait of about 43 ms; the current half window follows within 5 s and a watcher tick, and its errors are toward a smaller cap (a fresh half opens on one sample), which cost records per byte, never wait. The estimator already keeps it; `PathView` only exposes it.
  - **Before a rate,** the cap is one frame: a new link writes as master does until its first rate sample.
- **The invariant.** The writer never blocks in `next()` while the transport holds part of a record. Whether frames still wait (`more`) is computed after `admit()`, since CoDel can drop what was behind a packet and empty the lane. Before the writer blocks for a frame, it has the transport write what it holds. CoDel never drops the last packet waiting, so `admit()` itself never blocks.
- **Padding per record.** The floor, a bucket or random padding applies once per record, and a full record needs none. Random padding never pushes a record past a full one. MinRecord still means that no record is under 512 bytes. A packet alone is still the worst case, so Overhead, MaxPacket and the MTU are unchanged.
- **Latency, stated honestly.** Nothing waits at the writer. The far end reads a frame only when its whole record has arrived, which adds up to (record − frame) / rate: under 5 ms below 26 Mbit/s (nothing at 2 Mbit/s, where a record is one frame), 1.3 ms at 100 Mbit/s and 0.15 ms on the LAN for the head of a full record. The last frame of a record waits nothing extra.
- **Liveness frames follow the handshake rule (the probe rule, decided in the third review).** A probe, reply or close notice gets a record of its own, what is held written first, until the run has written a record of the cap; then it rides.
  - Under sporadic frames and path-limited load it is alone, as on master, so liveness's R and the probe samples of TP-305's minimum see no record wait. Riding, once the writer is behind, it heads its record and waits under 5 ms below 26 Mbit/s, 1.3 ms at 100, 0.15 ms on the LAN.
  - Why not end the record after it (the second design): with the cap, a head's wait is small, and the record it ended was partial; by the experiment's sizes about 40 % of those in bulk would be 600 bytes or less, small-in-bulk events for gate 1's signal.
  - Liveness frames spend no cut token: they are the link's own and can't be shaped by a relayed peer.
  - The pace estimator needs no other change. Its rate counts bytes written. Its minimum comes from frames near a record's end, and every partial record ends in one. A frame is timed from the write of the record that carries its last byte.
- **WireGuard's control lane (decided in review).**
  - A handshake message (initiation, response, cookie reply) gets a record of its own, what is held written first, until the writer's run (frames taken since its lanes were last empty) has written a record of the cap. That covers sporadic single frames, so light load is byte for byte master's and the matrix cell stays deterministic.
  - After that, a handshake rides like a packet, so a saturating stream gains no lone floor-sized record at each rekey.
  - Keepalives and everything else on the lane ride.
- **No forced flush per packet.**
  - A frame is a control frame by its WireGuard type and length (`wgControlFrame`), and on a relay a forwarded peer can shape packets that way.
  - Keepalive-shaped frames ride, so they force nothing. Only a handshake-shaped frame taken while part of a record is held, before the run wrote a record of the cap, ends a record early.
  - Liveness frames are the link's own and never cross a relay; only the adjacent node's probes draw replies.
  - **The budget:** a lone handshake that ends a held record early spends one of the link's cut tokens, one per 100 ms with a burst of two. With none left, it rides. A handshake taken while nothing is held ends nothing and spends no token.
  - Sized against real use: WireGuard sends at most one initiation per peer per 5 s and a response to each, so a relay link carrying 100 peers' rekeys needs about 2 a second. Against a flood, the budget allows at most 10 early records a second, under 0.5 % of a LAN link's records and about 40 kbit/s at 2 Mbit/s.
- **Windows** has no unsent bound: batches form only when the writer falls behind, as on macOS or less often, and RR65's deep-buffer redial applies.
- **TP-305.** On a LAN and on slow links the auto bound sits at its 16 KiB floor, one record. Linux takes a write under the bound and wakes a blocked writer under half of it, so the link holds 8 to about 24 KiB unsent. While the writer waits, frames wait in the lanes under CoDel and the control lane. Measured above: the floor doesn't starve the socket, and the pace estimator is unchanged.
- **The wire by load** (the table in transports.md):
  - Sporadic single frames: one record per frame, as master.
  - Path-limited (2–100 Mbit/s): records follow the inner TCP's bursts up to the cap, a comb of 2–9 packets with 1–8 % full records (measured before the whole-frame cap, which only shortens records below 26 Mbit/s), and 2.4–8.5× fewer records per byte.
  - Writer-limited below 26 Mbit/s (a saturated slow link): records of capFrames whole frames, on the comb.
  - Writer-limited at LAN rate (or a relay at its CPU limit): back-to-back 16,406-byte records, 91 % of records and 95 % of bytes, a partial about once per wireguard-go batch.
  - The reverse direction's inner acks stay a tell (question 7).

### Gate 1: the censor matrix with coalescing on
1. **The matrix as is.** Run `make lab-test` and `make lab-test-rhythm-real` on the branch with `transports.reality.options.coalesce` on in every node's config.json (TP-310), which a server's workers get in their worker config.
   - Pass: every cell has the result master's RESULTS.md has. `reality`'s rhythm cell is still the known tell, blocked by count or by burst only, and the idle cells pass. RESULTS.md is regenerated from a cited run and committed.
   - **The light check.** From the held cells' traces (`THINKPOL_LAB_TRACES`), compare each link's record count with its frame count (the link's packets and control frames out, from its status). They must be equal, one record per frame: the matrix doesn't load the link, and a green matrix alone doesn't prove coalescing safe. (A count of records longer than one frame's would read 0 even when two small frames shared one 512-byte record.)
2. **A new signal in the lab's censor: a small record inside a bulk window.** It is part of wireguard-rhythm, with its own block reason.
   - An event is a record of at most 600 bytes on the wire with at least 32 KiB of records the same way within 20 ms before it and 32 KiB within 20 ms after.
   - It flags when events recur at the rekey period: wgRekeys times, each a rekey period after the last, within wgPairWindow. Every event is traced either way.
   - Unit tests in lab/censor feed it synthetic record streams: a lone 512-byte record every 120 s inside 16,406-byte records flags; the same records with the 512s removed don't; a stream of 1,452-byte records with a 512 at each rekey flags, as master's link does today.
3. **The loaded rhythm check**, new and outside RESULTS.md. Name: lab/coalesce_rhythm_test.go, in the long stream.
   - Setup: `reality` device-a → server-1, held 7.5 minutes (three rekeys) with WireGuard's timers at real time, wireguard-rhythm at its defaults plus the new signal, the trace on.
   - **The load is duty-cycled,** 2 s on and 1 s quiet. The quiet gaps are longer than the module's 300 ms settle, so the count is read between bursts and a rekey in a quiet gap shows as master's would. No ping: a 512-byte record every 2 s would match any period.
   - Two loads: (a) medium, iperf3 at `-b 20M` with netem at 50 Mbit/s and 50 ms; (b) saturating, unshaped (writer-limited, so handshakes ride).
   - Two arms, coalescing on and off (the lab switch), at least 4 runs per arm and load: 16 holds, about 2 h of lab time, 4 at a time in the long stream.
   - **Pass, per rekey (decided in the third review):** the unit is the rekey, not the hold. A rekey is the device's WireGuard handshake, timed from the trace (its initiation record). One counts if it falls in an on phase, at least 300 ms from the phase's edges. It is hit if a small-in-bulk event is traced within 1 s of it. Per load, pooled over the arm's runs, the on arm's share of hit rekeys is at most the off arm's. Judging holds instead would fail by chance: with about 30 % of rekeys in a usable phase, each arm's flagged holds are about Bin(4, 0.3), and a fair on arm loses about a third of the time. 4 runs × 3 rekeys give about 8 counted rekeys per arm; a run with fewer than 2 is repeated.
   - Reported, not judged: each hold's flags and their reasons, and its event count.
   - Expected: under (b) the off arm's lone 512-byte handshake records inside 1,452-byte bulk are hit nearly every time, and the on arm's ride; under (a) both arms mostly write handshakes alone, so both are hit, the on arm no more often (a run that reached its cap of 8 frames lets a handshake ride).

### Gate 2: the record-size histogram against a browser
- **Sizes are on-wire:** 5 + the TLS length field. lab/censor's stream framer stores the length field (`d.size`, header bytes 3–4), so 16,401 there is a full record, 16,406 on the wire. The helper (lab/recordsize) reports on-wire sizes: 16,406 full, 512 the floor.
- **Capture.** Use the router's capture (lab/capture.go) on the device-a ↔ server-1 leg and on the device-a ↔ camouflage-bulk leg for the reference, framed per direction by the helper inside the router, which keeps only the sizes.
  - A run whose capture dropped packets is invalid (`Capture.Complete`).
  - At LAN rate, where tcpdump may not keep up, the tunnel's sizes come from a lab-only per-size counter at the writer (as the experiment did). It is checked against the capture within 1 % in the 20 Mbit/s cells.
- **Report:** bins of <512, 512, 513–1499, 1500–4095, 4096–16405 and 16406, the ten commonest sizes, records per second, records per MB of the loaded direction, the share of floor-sized records, and the **comb share**: records whose on-wire size is exactly 1,452 + 1,430 × (k − 1) for k from 2 to 11 (one packet's record plus a full frame per extra packet), by count, per arm and for the browser and curl. Coarse bins alone would swallow the comb into 1500–4095 and 4096–16405. Judge seconds 5–30 of each 30 s transfer, 3 runs per cell.
- **Each run records the CPU of the nodes that write the tunnel** (the relay's, where a cell has one), so a result reads as writer- or path-limited: on a faster lab host a writer-limited cell can turn path-limited, and its records into the comb.
- **Tunnel cells.** iperf3 TCP through `reality`, download and upload, on and off: LAN unshaped (writer-limited); netem 20 Mbit/s with 50 ms each way (path-limited); netem 5 Mbit/s with 50 ms each way, saturating (writer-limited below a full record: records of the cap's 2 whole frames, so only 1,452 and 2,882 among full-size frames, and nothing between the comb's teeth); LAN at `-b 20M` (medium).
- **The browser reference, reproducible in the lab. It is measured first; no threshold is fixed before it.**
  - Client: headless Chromium in the lab image, pinned by the image's digest and the Debian snapshot date its packages come from. Flags: `--headless=new`, `--no-sandbox` (lab containers are unprivileged), `--remote-debugging-port`, and `--remote-allow-origins=*`, which current Chromium needs before its DevTools `/json` answers. It runs on device-a with the lab CA in its NSS store, so it verifies the site as a browser would, with no certificate flags.
  - Server: the camouflage node's nginx with a second server block for bulk transfers: TLS 1.3 only (a 1.2 record has another wire size), h2, no QUIC listener and no Alt-Svc header, and nginx's default 16k `ssl_buffer_size`. It has a 512 MB file on tmpfs for the download and a PUT location that reads and discards the body for the upload (128 MB from a Blob).
  - Driver: a page from the same nginx whose script runs the fetch() download, then the PUT, then sets `document.title`. The lab polls DevTools' `/json` over plain HTTP for the title, so no new Go dependency is needed.
  - **First check of the reference:** whether Chromium's h2 upload writes full records. One reviewer remembers DATA chunks of about 2.8 KB. If so, the upload direction is judged against what the browser does, not against full records.
  - curl (OpenSSL) is a second, non-browser reference, to show how the server's shape spreads.
- **"Close enough"** (decided in review, with one measured exception: open question 3):
  1. **Loaded direction, saturating: blocks shipping.** In every run, the tunnel's full-record share (on), by records and by bytes, is at least the browser's minus 5 points. A floor of 90 % applies only if the browser clears 90 % itself.
     - Measured above: on the LAN the tunnel reaches 91 % of records and 95 % of bytes. At 20 Mbit/s it reaches about 1 % and 4 %, since its records follow the inner TCP. If the browser's download is mostly full records there, as nginx's should be, the 20 Mbit/s cell fails as written (question 3).
     - **Predicted for the LAN cell:** if the browser's download is about 99 % full records, as a review expects of nginx, the bar is about 94 %. By bytes the tunnel's 95.4 % passes by a point; by records its 91.2 % fails by about 3 points, from one partial per wireguard-go batch (above). Nothing in phase 2 removes those partials without a wait, which stays refused. Proposed instead (question 3): by bytes, the browser's share minus 5 points as written; by records, the browser's minus 10 points, with the partials' size spread reported beside the browser's own partials. If the browser's record share comes in under 96 %, the rule as written passes and stands.
  2. **Medium:** the histograms side by side, with the L1 distance of their bin shares to the browser's; the on arm's distance is at most the off arm's. Documented with the comb's sizes.
  3. **Reverse direction:** against master, coalescing on has no more records per MB of loaded data than off, and no larger a share of floor-sized records. Both are documented against the browser's.
  4. **Sporadic single frames:** gate 1's light check (one record per frame in the held cells).
  5. **The comb:** reported per cell; it triggers question 8's follow-up, not a fail.

### Phase 2 plan
**Files**
- internal/dataplane/transport (transport.go, doc.go): an optional `BatchWriter` on a Link, for example `WriteFrames(fs [][]byte, more bool) (written int, capped bool, err error)`. The cap is the transport's own.
  - It appends fs to what it holds. While `more`, it writes each record as it reaches the cap: a full record with frames straddling, or capFrames whole frames with none. Without `more`, it writes everything.
  - It returns how many frames, the held ones first, are now wholly written, and whether it wrote a record that reached the cap.
  - A call with no frames and `more` false flushes.
  - transporttest gains its conformance: frames round-trip in order, mixed with WritePacket; nothing is held after `more` false; a frame straddling records arrives whole.
- internal/dataplane/transport/reality (link.go, frames.go, doc.go):
  - the record cap from `PathView.CurrentRate` (one frame before a rate), the held buffer (at most a record plus a frame) and records of the cap;
  - per-record padding: the floor, buckets, and random padding capped at a full record;
  - the meter counting per record, with records out in `Diag()["records_out"]`;
  - `FuzzReadPacketAcrossRecords`: random frames, padding and record cuts, so the reader yields the same packets;
  - MinRecord's comment.
- internal/dataplane/path (link.go, pace.go, options, doc.go):
  - the writer: `more` after `admit()`, a flush before any wait, `PathView.CurrentRate` from the pace estimator's current half window, the control-lane rule (its run state from `capped`) for handshakes and liveness frames, the cut budget for handshakes, and a too-long frame refused alone before it joins;
  - `written` once a frame's last byte is written, seqs stamped in order;
  - the pace estimator's minimum round trip in the link's status (`min_rtt`, a `LinkStatus` field numbered after H1's reserved 15–16), for the slow-link lab. TP-304 lands after TP-320 (H1).
- The option: `reality`'s `Configure` validates `coalesce` (bool, default false); path batches only to a link whose transport implements `BatchWriter` and reports batching on. The lab sets it in each node's config.json (TP-310); `WorkerConfig` carries it to server workers with the transport's options, because workers start with an empty environment.
- lab: coalesce_test.go (throughput, latency, slow link), coalesce_interop_test.go, lab/README.md, the Makefile's LAB_LONG_TESTS. Gate 1 and gate 2 files go with their tickets (below).
- docs: drop "owner's design review pending" and add the phase 2 measurements.

**Lab tests (TP-304)**
- **Throughput floor through a relay.** `lab.Upstream().WithConfined(server-1)`: device-a → server-1 (container mode) → device-b over `reality`, no netem.
  - iperf3 TCP for 20 s each way, on against off, ABBA order, 3 runs per arm.
  - Pass: the on arm's median is at least 2× the off arm's in both directions. It is relative because different lab hosts differ; the experiment saw 3.8× on a direct link.
  - Logged: absolute rates, UDP at 400 Mbit/s offered with its loss, `path.queue_full`, the relay's CPU, records per MB, and the writer's run lengths (frames per run, a lab counter), which check the wireguard-go batch explanation of the partial records.
- **Light-load latency the same as master.** Same topology. An overlay ping every 200 ms for 60 s, (a) on an idle link and (b) beside iperf3 at `-b 50M`. ABBA order, 3 runs per arm.
  - Pass: the on arm's median is within the larger of 0.2 ms and 10 % of the off arm's, and its p95 within 25 %.
- **Slow link.** TP-305's 2 Mbit/s cell (`TestNotSentLowatUnderSaturation`) and a 5 Mbit/s saturating cell (same netem round trip), both arms, ABBA, 3 runs each.
  - Pass: in each cell the on arm's median ping under load is at most the off arm's plus 10 %. Measured without the cap at 2 Mbit/s: +13 %; with it, the link writes one frame per record there, as master.
  - At 5 Mbit/s the cap is 2 frames: pass also needs every on record at most two frames, read from the writer's per-size counter (no full-size record but 1,452 and 2,882).
  - It reports, besides ping, the link's round trips from its status each second: liveness's smoothed probe round trip (`rtt`), the pace estimator's minimum (`min_rtt`), and the control counters, which show whether probes ran (a two-way load sends none).
- **Interop with a master-build peer.** The lab builds a second thinkpol from the merge base and runs it on device-b; device-a runs the branch with coalescing on, through server-1. iperf3 both ways for 20 s, and the overlay ping. Pass: no read errors or link drops on either end, and goodput within 10 % of the same cell with both ends on the branch.

**Mutations** (each must fail a named test)
1. The writer waits up to 1 ms to fill a record: a lone frame is no longer written at once (unit test), and the light-load latency check fails.
2. `more` computed before `admit()`: with CoDel dropping the last packets behind the one taken, the writer blocks in `next()` holding part of a record, and the "a tail is written before the writer waits" unit test (a fake clock and a CoDel drop) fails.
3. A handshake rides before its run wrote a record of the cap: the "light-load handshake in a record of its own" unit test fails.
4. A handshake still alone after the run wrote a record of the cap: the "saturating rekey rides" unit test fails.
5. The cut budget removed: the "flood of handshake-shaped frames" unit test sees more than 2 + elapsed/100 ms early records.
6. A liveness frame that spends a cut token: the "liveness under a handshake flood" unit test, where probes stop being alone.
7. Padding per frame instead of per record: reality's record-size unit test (three small frames make one 512-byte record).
8. Random padding past a full record: reality unit test.
9. Something held when `more` is false: the "a frame after a burst leaves at once" test.
10. `written` called before a straddling frame's last byte is written: the pace and liveness timing test.
11. CoDel skipped for drained packets: TP-302's CoDel test, run on batches.
12. Seqs stamped out of order within a record: the frame and ack tests.
13. A frame header split across records misread: the transporttest straddle round-trip and the fuzz test.
14. The record cap ignored (always a full record): the slow-link lab's 5 Mbit/s cell, and a `reality` unit test of the cap at 2 and 5 Mbit/s.
17. A record below a full one that splits a frame (a byte cap): the transporttest "capped records hold whole frames" check and the 5 Mbit/s cell's per-size counter.
18. `CurrentRate` filled from the 10 s maximum: a pace unit test, rate dropping from 30 to 3 Mbit/s on a fake clock, sees `CurrentRate` follow within a half window and a tick, and `reality`'s cap at one or two frames.
19. A full record before the first rate sample: a unit test of a new link's first writes.
20. A liveness frame that rides before the run wrote a record of the cap, or stays alone after: the "probe alone under light load" and "probe rides when behind" unit tests.
21. A token spent when nothing is held: the "handshakes on an idle link" unit test, eleven handshakes in 100 ms each written alone with no token spent.
15. The switch not reaching server workers: the relay throughput test's records per MB on server-1's link stays one record per frame (and the worker config round-trip test).
16. A too-long frame that fails the whole batch: unit test.
(The research's "coalescing off in the product fails the throughput floor" mutation moves to the ticket that flips the default.)

**Risks**
- Path-limited records are a comb, not full records, so gate 2's saturating rule fails at 20 Mbit/s as written (question 3).
- The LAN cell's partial records (one per wireguard-go batch) likely miss the browser-minus-5 bar by records (question 3).
- Straddling frames: any receiver bug desyncs the stream. The reader is unchanged, and the interop lab and fuzz test cover it.
- The switch's plumbing to server workers: a `workerConfigVersion` bump, as TP-312's is; whichever lands second takes the next number.
- TP-310..319 rewrite `platform.go` and the lab start helpers (`-no-config`, TP-311). Rebase the switch onto whichever lands first.
- Lab noise: goodput noise is 8 % or more (TP-305), hence relative floors in ABBA order.
- Container-mode labs (server workers) need a lab host whose kernel has `nft_fib`; Docker Desktop's VM kernel doesn't.
- Chromium in the lab image: its size and its pinning (gate 2).
- macOS and Windows are unmeasured: batches form there only when the writer falls behind (Windows has no unsent bound at all).

**Size and split.** L in all for TP-304 alone, and about 2× an M with the gates; with the calibration so far (estimates ran about 2× optimistic), split it three ways:
- **TP-304** (L): the mechanism (transport, reality, path), the switch through the worker config, the record cap, the control-lane rule, the cut budget, unit tests, the fuzz test, the throughput, latency, slow-link and interop labs. It lands dark.
- **TP-337, gate 1** (M): the censor's small-in-bulk signal with its tests, the loaded rhythm check judged per rekey from the trace, and the matrix run with coalescing on.
- **TP-338, gate 2** (M): lab/recordsize with the comb share, the browser reference, the 5 Mbit/s cell, CPU per run, the comparison, and flipping `reality`'s `coalesce` default to true once both gates pass (with the moved mutation).
- TP-304 grows by the whole-frame cap and its five mutations, still L.

### Decided (owner, 2026-12-13)
1. Control lane and liveness: as built above (alone until the run wrote a unit of the cap, then riding; the cut budget for handshakes only).
2. Straddling only in full records; capped records hold whole frames.
3. Gate 2's bars: the 20 Mbit/s cell judged against master by L1 distance; the LAN cell by bytes at the browser's minus 5 and by records at the browser's minus 10 (as written if the browser's record share is under 96 %).
4. TP-305's floor: no change (settled by measurement).
5. The record cap in whole frames, built now in `reality` from `PathView.CurrentRate`.
6. (a): land dark; batching is the transport's choice, `transports.reality.options.coalesce` (bool), false until gate 2 flips it.
7. The reverse direction's inner acks: a residual row of their own (RR93) and a ticket after M3 (TP-339).
8. The comb stays in RR65, measured by its comb share; no ticket now. The trigger lives in TP-338's acceptance: an on arm's comb share of 50 % or more in any cell while the browser's is under 5 % calls for a follow-up that shapes partial records before the default flips.

## Log
- 2026-12-02 created in backlog (owner gave the go)
- 2026-12-02 backlog → in-progress — owner: agent-tp304, branch: tp-304-coalesce; phase 1, the design only
- 2026-12-02 design written: docs/design/transports.md "Writing what is already queued", the transport, reality and path package docs, RR65; gates, phase 2 and open questions in Notes; no Go code; awaiting the owner's design review
- 2026-12-02 design revised after two reviews (rework; approve with changes): coalescing off in production behind path.Options.Coalesce and a lab switch carried to server workers; control-lane rule, probe rule, cut budget, rate-scaled record cap, latency bound; record sizes and LAN throughput measured on a throwaway branch (deleted); gates and phase 2 replanned, split in three; awaiting the owner's design review
- 2026-12-02 design r3 after the third review (approve with changes): record cap in whole frames below a full record (straddling only in full records), from the pace estimator's current half window, one frame before a rate; liveness frames follow the handshake rule and spend no cut token, nor does a handshake with nothing held; gate 1 judged per rekey from the trace; gate 2 gains the comb share, a 5 Mbit/s saturating cell and CPU per run; the LAN's partial records explained by wireguard-go's 128-packet batches and the blocking cell predicted to miss by records; merged master; awaiting the owner's design review
- 2026-12-13 design r4, refreshed against config-revision, link-health and Windows: the record cap moves into `reality`, fed by a new `PathView.CurrentRate`; records out in `reality`'s `Diag()`, `min_rtt` after H1's fields, depends on TP-320; Windows lines; no fixed `workerConfigVersion`; Q4–Q6 updated; merged master; awaiting the owner's review
- 2026-12-13 design r5, approved by the owner: no core-wide switch; batching only to a transport that implements `BatchWriter` and turns it on in its own options (`transports.reality.options.coalesce`, false until gate 2); core's rules count the transport's unit on the wire; Q1–Q8 decided as recommended, Q6 (a)
- 2026-12-13 design approved 2026-12-13; build waits on TP-320
- 2026-12-13 gate tickets filed: TP-337 (gate 1), TP-338 (gate 2, flips the default); question 7 as RR93 and TP-339
- 2026-12-17 backlog → in-progress — owner: agent-tp304b, branch: tp-304-build; phase 2, the build
- 2026-12-17 built: `transport.BatchWriter` (`Batching`, `WriteFrame(frame, more)`), `PathView.CurrentRate`, reality's option `coalesce` with its record cap, whole-frame records and per-record padding, path's batching writer with the control-lane rule and the cut budget, `min_rtt` in the link's status, the option carried to server workers (worker config version 4), `THINKPOL_LAB_REALITY_COALESCE`; off by default
- 2026-12-17 off is off: a scripted link's record stream (211 records, every kind of frame, sizes and contents before encryption) hashes the same on master and here with coalescing off (TestWithCoalesceOffTheWireIsAsBefore)
- 2026-12-17 decided where the design is silent: the writer hands over one frame a call, not a slice; a frame across two records written in one call is timed from just before that call; a packet the transport refuses as too long is refused alone, with no second try in the older frame format; nothing follows a close notice; run lengths are read from reality's diag (`records_out`, `records_at_cap`, the second only with coalescing on), not from a counter in path; the lab tests that judge rates and times run only under `THINKPOL_LAB_COALESCE=1`, and TestCoalescingReachesEveryWriter, which counts records, runs in every lab run
- 2026-12-17 a real node can't have it turned on unnoticed by the lab variable: it is read only with `THINKPOL_LAB=1`, `thinkpol up` logs a warning when it is set, and a coalescing link shows `records_at_cap` in its diag
- 2026-12-17 TP-310 parses the same option: on merging keep TP-310's options.go and config and add the one assignment to the transport's `coalesce`; the worker config takes the next number; reality's tests configure the option by name, so a merge that leaves it unread fails them
- 2026-12-17 per packet with coalescing off: 23.6 µs per 64 packets against master's 23.0 (one loopback-free connection, a Mac), no allocation on either, nor with coalescing on (BenchmarkWriter, BenchmarkWriterCoalescing, TestWritingFramesAllocatesNothing)
- 2026-12-17 mutations, 57, each failed a named test: the design's 1-14 and 16-21; 15 in the worker config's round trip; and beside them a close notice followed by frames or leaving the link open, a closed transport or an end mark's error ignored, keepalives treated as handshakes, a burst of three cuts, batching with the option off, `min_rtt` missing or not mapped, padding never applied, no room check, the cap from the 10 s maximum, full records from half the rate, WritePacket ahead of what is held, a refused packet that flushes nothing, a straddling frame counted twice, an option dropped, unknown or on by default, an allocation per record, records at the cap not counted, the meter per packet, three changes to the wire with coalescing off, the options not given to reality, to the worker or to the device, the lab variable read outside the lab or with any value
- 2026-12-17 not mutation-checked: the lab tests, and the supervisor handing the options to its workers (a mutant there passes the unit tests; TestCoalescingReachesEveryWriter counts server-1's records and would see one frame a record, as its off arm does)
- 2026-12-17 lab, throughput through a relay (TestCoalescingThroughputFloor, 386 s, 3 runs an arm): pass; one way on 425 / 680 / 689 and off 164 / 189 / 212 Mbit/s, the other on 645 / 676 / 678 and off 170 / 190 / 190: 3.6x both ways; on 67 records per MB, 88 % at the cap, about 88 frames a run, the relay at about 118 % of a CPU; off 700 records per MB, the relay at about 140 %; UDP offered at 400 Mbit/s lost 5.5-17 % on, 55-73 % off
- 2026-12-17 lab, slow link (TestCoalescingOnASlowLink, 569 s, 3 runs an arm): pass; ping under load at 2 Mbit/s 241 ms on and 249 off, at 5 Mbit/s 157 on and 162 off; no record over one packet at 2 Mbit/s or two at 5
- 2026-12-17 lab, an end from before TP-304 (TestCoalescingInterop, 505 s, 3 runs an arm): no read errors, no link lost; to the old end 604 Mbit/s against 603 to this build. From the old end 181 against 597 with both ends coalescing, so the plan's "within 10 % of both ends on the branch" can't hold that way: an old end writes a record per packet whatever the other does. The test compares that way with this build's end with coalescing off, 174
- 2026-12-17 lab, light load (TestCoalescingKeepsLightLoadLatency, 1847 s, 6 runs an arm): idle 1.39 ms on and 1.41 off. Beside a 50 Mbit/s transfer the median is 1.19 ms on and 0.68 off, the 95th percentile 4.5 and 7.0, so the plan's bar (the median within 0.2 ms) fails there, in every run. The cause is CPUs waking, not a wait at the writer: each arm's ping beside the transfer beats its own idle one, and with the CPUs kept from sleeping (a process on each that sleeps 50 µs at a time) it is 0.47 on and 0.46 off, the 95th percentile 1.7 and 3.2, idle 0.67 in both. The test now judges the cells with the CPUs awake and logs the others. The acceptance box stays open: whether that answers it is the owner's call
- 2026-12-17 an earlier run of that lab (3 runs an arm, the awake cells after a transfer) failed its idle awake cell at the 95th percentile, 1.29 ms on against 0.77 off; not seen again in 6 runs an arm with those cells before any transfer
- 2026-12-17 unmeasured: macOS throughput and Windows
- 2026-12-17 make lint, make test (Linux), go test ./... (macOS), go vet for linux and windows: pass; the 34 new unit tests pass under -race, 3 times each. Failing now and then on master alike: TestAReattachedFarEndIsAckedAfresh (14 of 300 here, 11 of 300 there), TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn (9 of 100, 7 of 100; it failed an earlier make test), and only under -race TestARefusedUnsentBoundIsCountedOnceAndLogged (5 of 40, 5 of 40), TestDiagWithoutAnAgentExitsBySysexits and TestAKilledUpdatesChildHoldsTheLock
- 2026-12-17 full lab, first run, coalescing off: default stream 23m38s, long stream 28m45s; failed TestNotSentLowatKeepsThroughput and TestLinksUnderTraffic/reality (both known on master) and TestCoalescingReachesEveryWriter, whose capture lost 276 of 113,410 packets on the busy machine. It now captures only the two senders' packets: 5 of 5 alone, about 47 s each
- 2026-12-17 full lab, second run, the final code, coalescing off: default stream 16m51s, over its 15 minutes as on master, long stream 21m41s; failed only TestNotSentLowatKeepsThroughput (known on master); slowest TestCensorMatrix/plain-tcp, 6m18s
- 2026-12-17 in-progress → review; open: the light-load box (the CPU wake-up above) and the mutation box (the lab tests and the supervisor's hand-over have none)
- 2026-12-17 merged TP-310 and TP-311 (config.json), then TP-341 (late close), a merge commit each. First merge: 13 files in conflict, all this branch's own option plumbing; TP-310's kept, one assignment added, `THINKPOL_LAB_REALITY_COALESCE` and worker config version 4 gone. Merged without a conflict but wrong: `thinkpol up` still read the lab variable, transports.md described it, the new lab test wrote node.json. Second merge: conflicts in path-liveness.md, path/link.go and lab/sendqueue_test.go; merged without a conflict but wrong: path/batch.go never began or ended a write for liveness
- 2026-12-17 review round 1, all ten findings fixed. L1: every `WriteFrame`, the end mark and the calls that only hold included, sits between the begin and the end of a write; a refused frame rolls back alone (TP-341's Notes corrected). L2, L3: `WriteFrame` returns how many frames are still held; two lock sections a call; the cap counted locally. L4: a record stays, in whole frames, within the map's largest bucket. L5, L6, L8, L9: the lab tests' key and bounds, the comments, the hash of the off stream replaced by a check of one frame a record. L7: the idle fallback of the cap in transports.md and in TP-338's acceptance. L10: `livenessFrame`, `closeNotice`
- 2026-12-17 off is off, once more before the hash went: the same 211 records on the merge of TP-311 and TP-341 without this ticket (3 of 3) and on this branch
- 2026-12-17 correction: "no read errors" in the interop line above was not checked, the test read a counter that doesn't exist. It now reads `path.read_failed` and `path.malformed` on both devices, fails if either is missing, and reads the relay's log; the run below is the proof
- 2026-12-17 added `THINKPOL_LAB_COALESCE_ALL=1`: any lab test with coalescing on. Seen to reach the nodes: TestCoalescingReachesEveryWriter fails with it, its default arm writing full records
- 2026-12-17 mutations, 31, each failed a named test: the option not assigned; the supervisor or the worker dropping reality's options or the loss rule; a batch that doesn't begin a write (always, at the end mark, or unless stamped), doesn't end it (always, when refused, or unless stamped), a refused frame that keeps its sequence number or takes the held ones with it, a closed link settling what was held; the one-by-one writer without its begin, its end or the older format's begin; a close notice or liveness frame not recognised; the buckets ignored, without the record's overhead, straddled, an empty record before a long frame, such a record not at the cap, the room of the default padding; never capped; held frames not reported or not flushed; a refused frame joining the record; on by default; the floor lost or batching ignored with it off
- 2026-12-17 not mutation-checked: the lab tests that judge rates and times (light load, slow link and interop changed in this round, throughput didn't). Tried under Docker Desktop, where the lab's container-mode server doesn't start, mutated or not: the kernel refuses its nftables table. The supervisor's hand-over now is, so the mutation box is open for the lab tests alone
- 2026-12-17 non-test Go, proto/gen left out: +662 −98 before this round, +613 −109 after (net 564, then 504)
- 2026-12-17 lab, TestLinksUnderTraffic/reality: 10 of 10 pass with coalescing off and 10 of 10 on. Cut both ways, device-a closes 2.1–3.8 s after its last answer off and 2.1–3.3 s on, server-1 3.7–4.5 s off and 3.8–4.5 s on
- 2026-12-17 lab, throughput through a relay (385 s, 3 runs an arm): pass; one way on 698 / 702 / 703 and off 202 / 212 / 217 Mbit/s, the other on 696 / 700 / 702 and off 202 / 215 / 228: 3.3x both ways; 67 records per MB against 700, 88 % at the cap, about 90 frames a run; UDP offered at 400 Mbit/s lost 1.2–2.9 % on, 52–54 % off
- 2026-12-17 lab, light load (939 s, 3 runs an arm): pass, with each arm's loaded median now also held to its own idle one. CPUs awake: idle 0.66 ms in both, beside 50 Mbit/s 0.47 on and 0.45 off, the 95th percentile 1.8 and 2.5. Left alone: idle 1.38 in both, beside 50 Mbit/s 1.21 on and 0.65 off, the 95th percentile 4.6 and 6.5. Records written in a loaded cell of 30 s: about 13,000–13,500 on, 147,000–148,500 off; in an idle one 154–155 in both. The plan's bar (0.2 ms) still fails in the last cell, so the box stays open for the owner
- 2026-12-17 lab, an end from before TP-304 (509 s, 3 runs an arm, device-b on TP-311's commit): pass; `path.read_failed` and `path.malformed` 0 on both devices in every run, nothing in the relay's log, no link lost; to the old end 684 / 691 / 694 Mbit/s against 700 / 704 / 704 to this build, from it 208 / 222 / 227 against 189 / 210 / 236 from this build with coalescing off
- 2026-12-17 lab, slow link (567 s, 3 runs an arm): pass; ping under load at 2 Mbit/s 220 ms on and 251 off, at 5 Mbit/s 156 on and 165 off; 4,900 to 12,000 records a run, none over one packet at 2 Mbit/s or two at 5
- 2026-12-17 make lint, make test (Linux), go test ./... (macOS), go vet for linux and windows: pass. With -race the transport packages pass and path fails: first run TestARefusedUnsentBoundIsCountedOnceAndLogged, TestAReattachedFarEndIsAckedAfresh (both fail as often without this ticket: 7 and 17 of 40 here, 8 and 13 of 40 there) and TestOversizePacketsAreCounted/datagram; run again, only the first. The last reads the log as soon as the counter moves and the code counts before it logs, a race in the test, not seen again in 40 runs
- 2026-12-17 full lab, coalescing off: the default stream took 18m30s, over its 15 minutes as on master, the long stream 24m30s; failed only TestNotSentLowatKeepsThroughput (known on master); TestLinksUnderTraffic/reality and TestCoalescingReachesEveryWriter pass; slowest reality's package, 6m12.5s, of which 4m6s waiting for a lab slot
- 2026-12-17 mutation, TestCoalescingThroughputFloor (1 run an arm, 146 s): the record cap always one frame. Killed: "coalescing carries 188 Mbit/s against 197, want at least twice" one way, 201 against 221 the other
- 2026-12-17 mutation, TestCoalescingKeepsLightLoadLatency (1 run an arm, 331 s): the batching writer sleeps 2 ms for more frames when none waits. Killed: with the CPUs awake, idle, "ping median 9.19ms and p95 9.81ms, want near 653µs and 758µs", and beside 50 Mbit/s 9.54 and 13.4 ms against 0.455 and 1.79; left alone, 11.2 ms beside the transfer against its idle link's 10.5
- 2026-12-17 mutation, TestCoalescingOnASlowLink (1 run an arm, 208 s): the cap ignores the rate, always full records. Killed: at 2 Mbit/s "643 of the last 735 records are over 1452 bytes, the cap's whole frames: largest 16406" and the median round trip 293 ms against 242, want at most 10 % more; at 5 Mbit/s 724 of the last 2,235 over 2,882 bytes. There the round trip didn't rise (187 ms against 188): at 5 Mbit/s only the record sizes catch it
- 2026-12-17 mutation, TestCoalescingInterop (1 run an arm, 189 s, device-b on TP-311's commit): a change of format only an older build refuses, an empty frame inside a record once in 20,000 records, which this build's reader is made to skip. Killed, in the peer's arm alone: "a link was replaced under the transfers", nine "link closed" lines in the relay's log, "to device-b: 380 Mbit/s with the peer's build, want within 10 % of 681 (this)"
- 2026-12-17 correction: `path.read_failed` and `path.malformed` stayed 0 on both devices under that last mutant, though device-b logged nine malformed frames. On `reality` a malformed frame closes the link, and path counts only failed reads that leave a link open. So those counters are no proof of clean reads there; the test's checks of replaced links, of the relay's log and of the rates are, and they passed in the runs above. The test is unchanged
- 2026-12-17 the light-load box: accepted by the owner 2026-12-17: the plan's 0.2 ms is missed only with the CPUs left to sleep. It no longer waits for the owner, as the lines above say. Both open boxes are ticked; the ticket stays in review
- 2026-12-17 review round 1's delta check: merge; its three nits fixed: the gate is TP-338's in transports.md's `reality` paragraph too, RR65's comb is of full-size packets, and the slow-link lab test sets the option in both arms, so `THINKPOL_LAB_COALESCE_ALL` can't turn its off arm on (rerun with that variable set, 1 run an arm, 212 s: pass; at 5 Mbit/s the off arm's largest record is one packet's, 1,452 bytes, the on arm's two packets', 2,882)
- 2026-12-17 review → done: merged into master on the owner's go; the light-load ping accepted by the owner 2026-12-17; coalescing stays off by default until TP-337 and TP-338 pass. Full lab on the branch, coalescing off: failed only TestNotSentLowatKeepsThroughput (known on master), the default stream 18m30s, over its 15 minutes as on master
