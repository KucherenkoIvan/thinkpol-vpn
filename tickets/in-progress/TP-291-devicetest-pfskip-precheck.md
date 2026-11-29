---
id: TP-291
title: "Device harness: pf-skip pre-check refuses every stock Mac, and a refused step reads as recorded"
milestone: M2
area: lab/devicetest
stream: verification
repo: thinkpol-vpn
size: M
depends_on: []
refs: []
needs_human: macos
owner: "agent-tp-291"
branch: "tp-291-devicetest-pfskip"
---

## Goal
The device-test harness (lab/devicetest, TP-082) loads `set skip on <if>` plus /etc/pf.conf into pf's main ruleset for the TP-096 and TP-143 plans. Before it loads, the safety core checks that every rule in the live main ruleset is one /etc/pf.conf loads back, comparing the baseline's `pfctl -s rules` and `-s nat` with `pfctl -n -v -f /etc/pf.conf`. On a stock Mac that check can never pass: `pfctl -n -v` prints a wildcard anchor without its name (`scrub-anchor "/*" all fragment reassemble`, `anchor "/*" all`), while the live ruleset lists it with the name (`scrub-anchor "com.apple/*" all fragment reassemble`, `anchor "com.apple/*" all`). In a device run on a Mac (2026-11-29) every skip load was refused, the owner continued past each refusal, and the run still ended `recorded: 2 of 2 steps, selftest ok, restore CLEAN` (TP-143: `3 of 3 steps`). The restore was clean because nothing changed; the checks never ran, and the summary read as a pass. Separately, a yes prompt answered with something other than yes (the owner's sudo password, typed early) was written verbatim into the run's notes and transcript. When this is done, the pre-check passes on a stock Mac and still refuses what would make the undo wrong, a step whose change wasn't made is never counted as recorded, and a yes/continue prompt records only the choice it took.

## Scope
- The pf-skip pre-check in the safety core (lab/devicetest/safety): put the anchor names back into what `pfctl -n` prints, strictly, from pf.conf's own text; FROZEN updated as its doc requires.
- The user side's step accounting, final line and run.json (lab/devicetest).
- Yes/continue prompts record only the choice (lab/devicetest/evidence and its callers).
- Test fixtures: the recorded stock listings, sanitized.

## Out of scope
- Plan changes (lab/devicetest/plans): a frozen-core ticket carries none (safety doc.go, "Frozen").
- Product code.
- The device run itself: the owner runs TP-096 and TP-143 again at the next sitting.

## Acceptance
- [ ] (a) The pre-check passes on the recorded stock-Mac listings (a test over the recorded fixture) and still refuses, each with a test: a live main-ruleset rule that /etc/pf.conf doesn't load (including a rule inside another software's anchor name, e.g. `anchor "other.vendor/*"` live while pf.conf has only com.apple's: printing drops the name, so a plain "strip the anchor name" fix would wrongly pass it); a live skip already present; an empty baseline. The design choice is named in Notes.
- [ ] (b) A step whose change was refused, failed or passed over is never counted as recorded or done. The final line and run.json say how many steps made their change, how many were refused or failed, and the restore verdict separately, in words no one can read as "the check passed". Tests cover all-refused, mixed and all-changed runs.
- [ ] (c) A yes/continue prompt records only which choice it took (`yes`, `continue`, `not yes`, `enter`), never the typed text. Free-text note prompts keep their text. Tested with a typed answer that isn't yes.
- [ ] (d) The safety core's FROZEN hashes are updated the way lab/devicetest/safety/frozen.go and its doc require, and Notes list exactly which frozen files changed and why (one fresh review round plus a cross-family reviewer).
- [ ] (e) `make lint` and `make test` green; darwin-only tests pass on a Mac; each new test mutation-checked.

## Notes
- Recorded on a Mac (2026-11-29): `pfctl -n -v -f /etc/pf.conf` on the stock pf.conf printed `scrub-anchor "/*" all fragment reassemble`, `nat-anchor "/*" all`, `rdr-anchor "/*" all`, `anchor "/*" all`, `dummynet-anchor "/*" all`, `anchor "/*" all`, `anchor "/*" all`; the live main ruleset listed `scrub-anchor "com.apple/*" all fragment reassemble` and `anchor "com.apple/*" all`, the nat rules `nat-anchor "com.apple/*" all` and `rdr-anchor "com.apple/*" all`.

## Log
- 2026-11-29 created in backlog (found in a device run on a Mac)
- 2026-11-29 backlog → in-progress — owner: agent-tp-291, branch: tp-291-devicetest-pfskip
