---
id: TP-338
title: "Coalescing gate 2: record sizes against a browser, then reality's coalesce on"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-337, TP-310]
refs: [RR65, docs/design/transports.md#writing-what-is-already-queued]
owner: ""
branch: ""
---

## Goal
Measure the tunnel's record sizes with coalescing on against a browser's bulk transfers in the lab and, once both gates pass, flip `transports.reality.options.coalesce` to `true` by default. TP-304's Notes, "Gate 2", is the design; this ticket builds and runs it.

## Scope
- lab/recordsize: on-wire sizes per direction, the bins, the commonest sizes, records per second and per MB, the floor share and the comb share (Gate 2).
- The browser reference: pinned headless Chromium against the camouflage node's bulk nginx block; curl as a second reference. Measured first; no threshold fixed before it.
- The tunnel cells: LAN unshaped, 20 Mbit/s path-limited, 5 Mbit/s saturating, LAN at `-b 20M`; both arms, 3 runs each, the writers' CPU per run.
- Flip `reality`'s `coalesce` default to `true` (docs and config tables too), with the moved mutation: coalescing off fails TP-304's throughput floor.

## Out of scope
- Shaping partial records (padding to buckets): only if the comb trigger below fires, in its own ticket.

## Acceptance
- [ ] the browser reference measured first, its h2 upload's record shape checked (full records or not)
- [ ] the loaded direction, saturating: per run, the tunnel's full-record share by bytes is at least the browser's minus 5 points, and by records the browser's minus 10 (as written, minus 5, if the browser's record share is under 96 %); the partials' sizes reported against the browser's
- [ ] the 20 Mbit/s path-limited cell judged against master: the on arm's L1 distance to the browser's bin shares is at most the off arm's
- [ ] medium: the histograms side by side; the on arm's L1 distance is at most the off arm's
- [ ] reverse direction: on has no more records per MB of loaded data and no larger floor share than off; both documented against the browser's
- [ ] seconds 0 to 2 of a transfer that follows 10 s of idle judged too, beside the browser's: the record cap falls back to one frame after any idle spell, not only on a new link
- [ ] the 5 Mbit/s cell writes only 1,452 and 2,882 among full-size records
- [ ] the LAN sizes from the writer's counter agree with the capture within 1 % in the 20 Mbit/s cells; a run with an incomplete capture is invalid
- [ ] the comb trigger: if in any cell the on arm's comb share is 50 % or more while the browser's is under 5 %, a follow-up ticket that shapes partial records is filed and lands before the flip
- [ ] PROPOSED (TP-337's review, for the owner to approve or drop): the loaded direction, records of 600 bytes or less on the wire inside bulk (32 KiB the same way within 20 ms either side), per MB of load, saturating and at 20 Mbit/s: the on arm's at most the browser's and at most the off arm's
- [ ] PROPOSED (Grok on TP-337, for the owner; not taken in TP-337 because it would change the pass rule after the results): saturating, the on arm's count of small records in bulk to the server a hold is at most the off arm's
- [ ] PROPOSED (Grok on TP-337, for the owner, as above): a hold cut by a censor signal that cut no hold of the off arm fails its load
- [ ] the distribution documented in TP-304's or this ticket's Notes and in RR65
- [ ] `reality`'s `coalesce` default is `true`, with TP-337 done; the moved mutation fails TP-304's throughput floor
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): TP-304's design r5 approved. Batching is each transport's own choice, `transports.reality.options.coalesce`, false until this ticket flips it (Q6 (a)). Gate 2's bars as recommended (Q3). The comb stays in RR65 and its trigger lives here (Q8).
- 2026-12-13 (owner): TP-338 runs after the configuration revision, before the Windows work. It depends on TP-310: gate 2 flips `transports.reality.options.coalesce`, a key that exists only in config.json.

- 2026-12-17 (TP-337's review round 1, a proposal for the owner, nothing built): **the tail written alone.** With records full (`recordCap` 0, the map not padding to buckets) a record ends inside a frame and the frame's tail waits for the next (coalesce.go, `WriteFrame`, the `straddle` case). When the frame that fills a record is the last one queued (`more` false), the full record is written and the tail at once after it, alone, padded to the 512-byte floor (`flushLocked`); a tail written later, when a lone handshake cuts the run (path/batch.go, `writeBatched`), is the same. A tail is any part of a frame of up to 1,434 bytes, so about 40 % of them are 600 bytes or less on the wire. In TP-337's loaded check, saturating, coalescing on: 2,446–4,249 small records in bulk to the server a hold, of them 2,226–4,018 (91–95 %) right after a full record, 1.0–1.3 per MB of load; the rest 0.07–0.10 per MB (frames written alone as the lanes emptied: 0–6 a hold within 100 ms of a handshake message, 0–2 of a keepalive; no liveness frame was written under load, so `behind` cleared on empty lanes added none); with coalescing off 0.16–0.19 per MB and no tails. At 20 Mbit/s 0.02–0.04 per MB on (tails 0.01–0.02) against 0.04–0.10 off. Candidates: (a) when the frame that fills a record is the last queued, write what is held as two records of half each (each over 8 KiB) instead of a full record and a tail: the same two records and headers on the wire, up to 490 bytes less padding, no added wait, since both go in the same call; it leaves the rarer tail a cut writes later, and it moves the partials' sizes, which this ticket's histogram judges against the browser's. (b) Pad a tail written alone to one full packet's record (1,474 bytes on the wire, what a record per packet writes) instead of the floor: up to about 960 bytes a tail, about 1.2 KB per MB (0.1 %) at TP-337's rate, no added wait, and it covers the cut's tails too; it leaves a packet-sized record inside the bulk, which the browser comparison judges. (a) and (b) together cover both.
- 2026-12-17 (TP-337's review round 1, P6, a question for this ticket): coalescing's size diversity and the exchange signal. Two of eight 20 Mbit/s holds with coalescing on were cut by the exchange signal, records of 507 (from the server) and 5,327, then 7,289, bytes (from the device) three times about 2 minutes apart; none with it off. Review round 2's 20 Mbit/s run cut one hold of each arm: on 507 against 5,647 bytes, off 507 against 765 (the last 2m40s apart), so a record per packet is cut too, if more rarely; the cut's new sizes remain coalescing's own. The device's record is a partial of several frames, written when a lone handshake ends the run (`writeBatched`'s cut), a size a record per packet never writes; the signal's freshness chaining (TP-343) is the censor's half. The question here: should the cut that writes a handshake alone leave the held frames for the next record rather than flush them as a record of a new size beside it?

## Log
- 2026-12-13 created in backlog (TP-304 design r5, approved by the owner 2026-12-13)
- 2026-12-13 docs: depends on TP-310 (owner, 2026-12-13: the order coalescing, configuration revision, Windows)
- 2026-12-17 from TP-304's review: the start of a transfer after an idle spell is judged too
- 2026-12-17 docs: TP-337's review round 1 adds three proposed acceptance boxes (small records in bulk per MB; Grok's two rule changes) and two Notes (the tail written alone with candidate fixes; the partial records beside a lone handshake), all for the owner to approve
