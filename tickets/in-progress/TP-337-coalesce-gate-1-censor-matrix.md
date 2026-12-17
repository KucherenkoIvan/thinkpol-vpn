---
id: TP-337
title: "Coalescing gate 1: the censor matrix and the small-in-bulk signal"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-304]
refs: [RR65, docs/design/transports.md#writing-what-is-already-queued]
owner: "agent-tp337"
branch: "tp-337-coalesce-gate-1"
---

## Goal
Show that `reality` with coalescing on (`transports.reality.options.coalesce`, TP-304) shows a censor nothing master doesn't: the matrix as is, a new censor signal for a small record inside a bulk window, and a loaded rhythm check judged per rekey. TP-304's Notes, "Gate 1", is the design; this ticket builds and runs it.

## Scope
- The matrix and its light check with coalescing on (TP-304's Notes, Gate 1, step 1).
- lab/censor: the small-in-bulk signal in wireguard-rhythm with its own block reason, and its unit tests (Gate 1, step 2).
- lab/coalesce_rhythm_test.go, the loaded rhythm check, in the long stream (Gate 1, step 3).

## Out of scope
- The record-size histogram against a browser and flipping the default: TP-338.

## Acceptance
- [ ] `make lab-test` and `make lab-test-rhythm-real` with `reality`'s option `coalesce` on in every node's config.json give every cell master's result; `reality`'s rhythm cell is still the known tell (by count or burst only), the idle cells pass; RESULTS.md regenerated from a cited run and committed
- [ ] the light check: in the held cells, each link's record count equals its frame count (one record per frame)
- [ ] the small-in-bulk signal: an event is a record of at most 600 bytes on the wire with 32 KiB of records the same way within 20 ms before and after; it flags when events recur at the rekey period (wgRekeys times within wgPairWindow); every event is traced
- [ ] its unit tests: a lone 512-byte record every 120 s inside 16,406-byte records flags; the same without the 512s doesn't; 1,452-byte records with a 512 at each rekey flags
- [ ] the loaded rhythm check: `reality` device-a → server-1 held 7.5 minutes with real WireGuard timers, duty-cycled load (2 s on, 1 s quiet), loads (a) `-b 20M` under netem 50 Mbit/s and 50 ms and (b) unshaped, arms on and off, at least 4 runs per arm and load
- [ ] pass per rekey: per load, pooled over runs, the on arm's share of hit rekeys (a small-in-bulk event within 1 s of a counted rekey) is at most the off arm's; a run with fewer than 2 counted rekeys is repeated; each hold's flags, reasons and event count reported
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): TP-304's design r5 approved. Batching is each transport's own choice; `reality`'s `coalesce` stays false until both gates pass (Q6 (a)). Gate 1 is judged per rekey from the trace, not per hold (Q1 as built).

## Log
- 2026-12-13 created in backlog (TP-304 design r5, approved by the owner 2026-12-13)
- 2026-12-17 backlog → in-progress — owner: agent-tp337, branch: tp-337-coalesce-gate-1, cut from TP-304's branch before its merge (owner's go)
