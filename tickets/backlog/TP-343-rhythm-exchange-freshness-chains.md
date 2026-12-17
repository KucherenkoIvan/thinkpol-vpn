---
id: TP-343
title: "wireguard-rhythm: the exchange signal's freshness chains record to record"
milestone: M3
area: lab/censor
stream: verification
repo: thinkpol-vpn
size: S
depends_on: []
refs: [RR65]
owner: ""
branch: ""
---

## Goal
The exchange signal calls a record fresh when its size wasn't seen within the rekey period, and an exchange stands out when it pairs fresh records (or follows quiet). A record of the same size within the pair window of the one before inherits that one's `fresh` and `afterQuiet` (lab/censor/modules_wgrhythm.go, `record`, "A record of this size just before ... keeps that one's"), and the next inherits it from that one, with no limit. Under load a size that recurs every 2 s or less stays fresh for as long as it recurs, so the signal stops meaning "WireGuard's handshake pair, new sizes at the rekey period" and becomes "any rare size recurring at 120–210 s". Bound the inheritance so the signal judges what its doc says.

## Scope
- The inheritance: once only (a trigger padded to its initiation's size, the case the code names), or within the pair window of the first record of the run, not of the latest.
- Unit tests: a size recurring every second for minutes is fresh once; the padded trigger case still passes as today.
- Rerun `make lab-test-rhythm-real` and the censor matrix: every cell keeps master's result, or the moved cell is explained.

## Out of scope
- Coalescing's own size diversity (a partial record of several frames flushed before a lone handshake): TP-338's Notes.

## Acceptance
- [ ] a record inherits freshness from at most the record that opened its run, as the doc says; the doc says what it does
- [ ] the unit tests above, mutation-checked, the mutations listed in the Log
- [ ] `make lab-test-rhythm-real` and `make lab-test`: every cell keeps master's result, or the Log says which moved and why
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-17 from TP-337's review round 1: in TP-337's loaded check (real timers, 16 holds of 7.5 minutes), one of four 20 Mbit/s holds with `reality`'s coalescing on was cut by this signal at 349 s, "records of 507 and 5327 bytes exchanged 3 times, the last 2m12s apart": a 507-byte record from the server paired with a 5,327-byte record from the device (a few frames flushed before a lone handshake). In the check's rerun after review, one more 20 Mbit/s hold with coalescing on was cut the same way at 289 s: records of 507 and 7,289 bytes exchanged 3 times, the last 2m27s apart. No hold with coalescing off was cut in either run. In review round 2's run (20 Mbit/s only, 4 holds an arm) two holds were cut: one with coalescing on at 422.4 s (records of 507 and 5,647 bytes, 3 times, the last 3m23s apart) and, the first with it off, one at 342.4 s (records of 507 and 765 bytes, 3 times, the last 2m40s apart): the signal cuts a record per packet too. Not changed in TP-337: a fix there would move master's cells under the gate that measures them.

## Log
- 2026-12-17 created in backlog (TP-337 review round 1, P6)
