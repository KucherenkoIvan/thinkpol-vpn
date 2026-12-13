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
owner: ""
branch: ""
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
- [ ] a short design section in this ticket, reviewed by the owner before code: how unsent bytes are read on darwin and how good that estimate is; how the wait is woken; the give-up
- [ ] a loopback unit test that the darwin reading tracks a stalled peer
- [ ] the wait never holds a lock a reader or another link needs (test)
- [ ] measured on the owner's Mac on a slow uplink, ABBA against master: tunnel ping under upload and loss at least as good as the experiment's above, upload within 10 % of master's (the owner runs the install, the orchestrator the test)
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): the decision of 2026-12-02 (no Mac-specific workaround then) is reversed after the measurement above.
- Coalescing (TP-304) does not address this: it changes how frames are packed, not where the queue sits.

## Log
- 2026-12-13 created in backlog (owner, 2026-12-13)
