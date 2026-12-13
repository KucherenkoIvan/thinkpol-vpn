---
id: TP-320
title: "link health H1: links report health and diagnostics"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/link-health.md#health-and-cores-reactions, docs/design/link-health.md#the-plugin-interface, docs/design/link-health.md#status-and-diagnostics]
owner: "tp-320-impl"
branch: "tp-320-link-health-h1"
---

## Goal
Links get `Health()` (`healthy`, `degraded`, `down`, with a short reason) and `Diag()`. `reality` keeps its own loss windows and reports `degraded: loss` (absolute rule only); path's redial starts on `degraded`, while path keeps its meter, its `ResendReader` and the trial judge for now. Status gains `health`, `health_reason` and `diag` (`resent_share`, `unsent_bound`). `Health()` is pulled on dialed links only. See the note's plugin interface, health and status sections.

No behaviour change: defaults equal today's behaviour. Until TP-310 lands, `reality` takes today's `redial_loss_threshold` from the agent; after it, its `options` (note, Tickets).

## Acceptance
- [ ] TP-303's unit tests and labs pass unchanged, TestALossyConnectionMovesToACleanOne and TestUniformLossDoesNotChurn included
- [ ] `reality`'s loss windows are tested inside the plugin: it reports `degraded: loss` past the absolute threshold and `healthy` below it
- [ ] status shows `health`, `health_reason` and `diag` (`resent_share`, `unsent_bound`) for a dialed link; `Health()` is never pulled on an accepted link; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner): redial without the judge is accepted, with no `unknown` health state; H1 still keeps the judge, H3b removes it.
- Accepted risk it starts: RR75 (core trusts a plugin's `down`; the built-in transports report no `down` yet).

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
- 2026-12-13 backlog → in-progress — owner: tp-320-impl, branch: tp-320-link-health-h1
- 2026-12-13 built: `transport.Link` gains `Health() Report` and `Diag() map[string]string` (transport/transport.go, health.go: `Health` healthy/degraded/down, `Report{Health, Reason}`, `ReasonLoss`); `transport.LossWindows` is the absolute loss rule (512 KiB windows, a minute's age, two in a row at or over the threshold → `degraded: loss`, a window under it clears). `reality` keeps its own windows, fed by the very counter reads path's meter takes (`link.Resends`), with `reality.Options.LossThreshold` from the node's `redial_loss_threshold` (agent `TransportOptions.LossThreshold`, device and worker) until TP-310; its `Diag` shows `resent_share` and `unsent_bound`. memory and udp report healthy and no diag
- 2026-12-13 path: hold pulls the held (dialed) link's `Health()` every loss-sample tick (`watchHeld`; never an accepted link or a candidate), closes a held link reported `down` (RR75 added), and starts a try only when the meter's run says so (it still sets the waits and the judge's baseline) and the transport reports `degraded`; the meter, `ResendReader` and the judge stay. Since both rest on the same reads they agree on a steady link; they can differ only where the meter starts over (a new link held, a hand-back) and the windows don't. `LinkStatus` gains `Health`, `HealthPulled`, `Diag`; path's own resent share and unsent bound are gone from it
- 2026-12-13 status: `Link` fields 15–16 `reserved` (with their names), `health` (enum `LinkHealth`) 18, `health_reason` 19, `diag` 20 (17 left free for TP-304's `min_rtt`); `schema_version` 3; text shows `degraded: loss` after the flags and `; key=value` diagnostics. Readers moved: lab status parsing (nodestatus, redial, sendqueue, diag's schema version), localapi convert/render and its doc, api-overview-reference, configuration, path-liveness, link-health ("only H1 is built")
- 2026-12-13 TP-303's tests unchanged but their fixture: the fake lossy link now judges its own windows like reality (`transport.LossWindows`, the rule's window) and `redialsOf` reads its share from `Diag`; TP-305's `TestTheStatusShowsTheUnsentBound` lost its status check (the bound is reality's diag, tested there) and became `TestARefusedUnsentBoundIsCountedOnceAndLogged`
- 2026-12-13 new tests: transport `TestLossWindowsDegradeOnTwoLossyWindowsInARow`, `…StartOverOnAStaleWindowOrCountersThatWentBack`, `…Defaults`; reality `TestALinkReportsLossPastItsThreshold`, `TestALinksDiagShowsItsUnsentBound`; path `TestALossyLinkItsTransportCallsHealthyIsNotRedialed`, `TestHealthIsPulledOnDialedLinksAlone`, `TestALinkItsTransportReportsDownIsClosed`; agent `TestTransportsTakeTheLossThreshold` and the threshold in `TestTransportsMarkSocketsPerMode`; localapi `TestRedialsHealthAndDiagReachStatusAndCLI`
- 2026-12-13 mutations, each killed: `>=` → `>` at the threshold; a run of one; no clear on a clean window; no window age; no counters-went-back restart; default window 256 KiB, threshold 3 %, run 1; reality's `Resends` not feeding the windows; the threshold not taken (link and `New`); `ObservePath` not updating the diag's bound; no `resent_share` in diag; redial without `degraded`; status pulling an accepted link's health; status without diag; status without health; `down` ignored; agent dropping the threshold (registry, node, worker); convert dropping health or diag; render dropping diag or the reason
- 2026-12-13 found: Debian replaced the lab image's pins (nginx 1.22.1-9+deb12u11 → deb12u12, openvpn 2.6.14-0+deb12u2 → deb12u3), so no lab image built (apt exit 100), master included; re-pinned in this branch as its own commit (same upstream versions: no re-scoring, as lab/Dockerfile says)
- 2026-12-13 found: `make vulncheck` (part of `make lint`) fails on the Mac on master too: GO-2026-7051 and GO-2026-7052 in net/http, fixed in go1.26.12; golangci-lint, vet, the Android build and nocgo are clean
- 2026-12-13 restart after a pause (same owner): kept the earlier Log; added path `TestTheTransportsLossWindowsAgreeWithTheMeter`: on 200 random read sequences (sizes, shares at and around the threshold, pauses past the window's age, counters that went back) reality's windows and the meter judge the same windows at the same share, and `degraded` equals the meter's run starting a try. Mutations of `transport.LossWindows`, each killed: `>=` → `>`; no age restart; no counters-went-back restart; no clear on a clean window; half the window. The run length is one constant both use (equivalent here; `…Defaults` kills it)
