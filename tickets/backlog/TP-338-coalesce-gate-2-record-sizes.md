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
- [ ] the distribution documented in TP-304's or this ticket's Notes and in RR65
- [ ] `reality`'s `coalesce` default is `true`, with TP-337 done; the moved mutation fails TP-304's throughput floor
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): TP-304's design r5 approved. Batching is each transport's own choice, `transports.reality.options.coalesce`, false until this ticket flips it (Q6 (a)). Gate 2's bars as recommended (Q3). The comb stays in RR65 and its trigger lives here (Q8).
- 2026-12-13 (owner): TP-338 runs after the configuration revision, before the Windows work. It depends on TP-310: gate 2 flips `transports.reality.options.coalesce`, a key that exists only in config.json.

## Log
- 2026-12-13 created in backlog (TP-304 design r5, approved by the owner 2026-12-13)
- 2026-12-13 docs: depends on TP-310 (owner, 2026-12-13: the order coalescing, configuration revision, Windows)
- 2026-12-17 from TP-304's review: the start of a transfer after an idle spell is judged too
