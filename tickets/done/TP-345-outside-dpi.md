---
id: TP-345
title: "The lab judges the disguise with tools we didn't write"
milestone: M3
area: lab
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/lab.md#censor-lab]
owner: agent-verification
branch: tp-345-outside-dpi
---

## Goal
Outside traffic-inspection tools (nDPI and OpenGFW are the candidates) and a recorded real browser say whether our traffic stands out, in place of the censor we wrote ourselves.

## Decisions
- The home-made censor goes. Only the check that a stranger probing a server sees a normal website stays (owner, 2026-12-22).
- A real censored network is tried by hand before a release, with the owner's yes each time.

## Won't handle
- Censors nobody has built a public tool for.
- Running only some of `TestOutsideTools`' labs (`RUN=TestOutsideTools/labs/udp`): the controls that didn't run aren't missed. `make lab-dpi` and `make lab-test` run them all.
- A machine so loaded that the router's capture drops packets: the test fails and says so.

## Done when
One command shows, for each transport, what each outside tool calls it, and how its sizes and timing compare with the browser's. The old censor modules are gone from the tree.

## Notes
- Both tools run in the lab, offline over a capture, and recognise plain WireGuard. OpenGFW's repository is gone; its last release (v0.4.1) still comes from the Go module proxy.
- Seen fail: with `reality`'s rows measured through a plain TLS tunnel instead, nDPI called it "Obfuscated Traffic" in 3 loads of 6, and always "TLS (probably) Not Carrying HTTPS" (it says so of any TLS hello without ALPN); OpenGFW's TLS-in-TLS analyzer read every one and never said yes. nDPI said neither of `reality` itself in 12 loads. With another TLS server in the site's place, 11 of the 13 probes failed.
- ChangeCipherSpec records (TP-257): the listener and a worker both take 32 and close at the 33rd, so there was nothing to fix; `TestAWorkerTakesAsManyChangeCipherSpecsAsTheListener` holds them together. A stranger's connection never reaches a worker: it is joined to the site.
- Went with the old censor, and nothing checks it in the lab now: the WireGuard rhythm of `reality` in use (RR65), that a server doesn't dial the camouflage site again after its start-up checks (TP-230), and how the server's hello to a member differs from the site's (RR31).
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-032-censor-whitelist-ja3-throttle.md`, `git show 6005a763:tickets/backlog/TP-343-rhythm-exchange-freshness-chains.md`, `git show 6005a763:tickets/backlog/TP-257-reality-handoff-ccs-tolerance.md`. Where they differ, this ticket wins.
- Once in about 450 page loads Chrome never finished the page, on the browser's own direct connection; the cause is unknown. Since then the test prints Chrome's network errors when a page doesn't load.

## Log
- 2026-12-22 created in backlog; absorbs TP-032, TP-343, TP-257
- 2026-12-22 backlog → in-progress — owner: agent-verification, branch: tp-345-outside-dpi
- 2026-12-23 in-progress → review — on 01cb8852 lint and unit tests pass, and all of `make lab-test` but `TestNotSentLowatKeepsThroughput` (it failed the same way without this branch on a busy machine; TP-340 has removed it since) and the 15-minute budget (39 minutes, on the shared machine). PRD.md's C4 and first success criterion still describe the old censor: the owner's to reword.
- 2026-12-23 review → done — merged to master
