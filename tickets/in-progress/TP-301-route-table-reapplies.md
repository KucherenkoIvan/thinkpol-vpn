---
id: TP-301
title: "Investigate route-table re-applies on devices"
milestone: M3
area: platform/routes
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/routing.md#route-table]
owner: tp-301-fix
branch: tp-301-route-table-reapplies
---

## Goal
Know why devices re-apply their route table several times a minute, whether each re-apply is harmless, and fix it if it isn't. Investigation first: findings, then a proposed fix.

## Scope
- Read the darwin and linux route-watching and re-apply code. Answer: what triggers a re-apply; whether a re-apply that changes nothing is truly a no-op (no route removed and re-added, no window where packets are lost); whether the counts point to a loop.
- Propose a fix if one is needed.
- Add a counter or log line that names what triggered each re-apply, if there isn't one.
- A lab test that churns unrelated interfaces and routes.

## Out of scope
- The link throughput ceiling: TP-299.

## Acceptance
- [x] the findings in Notes, with file:line for each trigger and for the re-apply path
- [x] each re-apply's trigger shows up in a counter or log line
- [x] a lab test churns unrelated interfaces and routes and asserts that no overlay route is removed and no packet is lost

## Context
Measured on 2026-12-01. Cause unknown.

- A macOS device beside another VPN that has an exit node: `route table: … re-applied 42 times` in 28 minutes.
- A Linux device with no other VPN, on a host that also runs Docker containers that come and go: the count went 183 → 309 → 533 over about 100 minutes, roughly 3–6 a minute.

## Notes
- TP-299 handed this question here (2026-12-01): TP-301 owns the darwin re-apply question.
- **Findings (2026-12-13), from the code** (line numbers as of the branch's head). `route_table.reapplies` counts every re-apply, guard-only ones included; the first Apply of each new Want doesn't count.
  - **The re-apply path.** `Enforcer.watch` (internal/dataplane/routetable/routetable.go:834) calls `reapply` (:1005), which calls `apply(ctx, w, trigger)` (:638): one survey of the OS's routing, `LayoutOf`, then `netcfg.Configurator.Apply`, then the guard (`applyGuard`, :760). `reapplyGuard` (:1027) puts back the guard alone and counts as a re-apply too (:1036).
  - **Triggers.** Five of them:
    1. *A burst of routing events* from `Configurator.Watch`, coalesced over `debounce`, 200 ms from the burst's first event (:520, `settle` :987), then `reapply` (:896).
       - Linux (internal/dataplane/netcfg/watch_linux.go:95): any `RTM_DELLINK`; an `RTM_NEWLINK` with a changed flag (`ifi_change != 0`), on any interface; a rule of ours added or deleted; a deleted route of ours; a main-table unicast route added or deleted whose protocol is the kernel's (on-link routes, every interface's `fe80::/64` included) or that is an unowned default route; a lost-events overflow (`ENOBUFS`, :55).
       - macOS (internal/dataplane/netcfg/kernel_darwin.go:477): any `RTM_IFINFO`, `RTM_NEWADDR` or `RTM_DELADDR`, on any interface; an unscoped, uncloned route added, deleted or changed, except thinkpol's own adds; a scoped route of thinkpol's deleted; an overflow or a read that can't be parsed (:435, `tally` :453).
    2. *The backstop*, every minute without an event (`Backstop`, :523).
    3. *The retry*, every `RetryAfter` (5 s, :526) while the routes or the guard fail.
    4. *The check after every Enforce of a new Want* (:629, `startWatching(true)`): the watcher restarts and re-applies once. A new Want comes from the engine (`routeTableWant`, internal/dataplane/routetable.go:235: the links' endpoints, the direct set, the TUN) or from new direct DNS upstreams (`SetDirectUpstreams`, internal/agent/engineports.go:97).
    5. *The guard's own watch* (:865, :872, :876; a re-subscription after a failure counts here too): Linux, an nftables event on the guard's table (internal/dataplane/firewall/guard_linux.go:426); macOS, a 10 s poll of pf that found the guard broken (guard_darwin.go:644). Overlay-only routes run without a guard.
  - **A re-apply that changes nothing writes no routes.** One exception on Linux is not a no-op, and it is correct: rule 5298 (`oif <link> lookup main suppress_prefixlength 0`, `PolicyRouting`, internal/dataplane/routetable/routetable.go:234) is one rule per family for every link but the TUN and lo. Every interface that comes adds two rules, and every interface that goes removes its two. Those writes touch only that interface's rules, so other traffic sees no gap. They come back as rule events, so each such re-apply brings one more, which finds nothing to do. A Docker container is therefore up to four re-applies: its veth coming and its own rules' events, then the same when it goes, fewer when bursts coalesce (the churn lab saw about 2.5 per link). Linux: `Apply` dumps our routes, rules and the addresses, and diffs; a route that matches (`sameRoute`, netcfg_linux.go:297) and a rule that is present (rules_linux.go:99) are left alone. There is no remove-and-add and no gap. The guard is rewritten only when its Exempt changed or a part is missing (guard_linux.go:200). macOS: `reconcileRoutes` skips a route that matches (netcfg_darwin.go:396), and changes one that differs in place with `RTM_CHANGE`. Deleting and re-adding happens only when the kernel refuses the change. The one write a macOS no-op makes is the route record, saved on every Apply (`writeAhead`, netcfg_darwin.go:326): a file, not a route.
  - **No loop of thinkpol's own.** Our own writes come back as events only in a few cases: on Linux a rule we added or deleted (the 5298 ones above included) or a route we deleted; on macOS a route we deleted or changed in place (route adds are ignored); on Linux a guard rewrite. Each brings one re-apply, which finds everything in place, writes nothing, and so brings no further event. A loop would need a route that never matches its want, which re-applies every 200 ms (about 430,000 a day) and logs `route table applied` each time the count changes. The measured rates are 3–6 a minute. Not ruled out: a ping-pong on macOS with other software that writes the same unscoped route (each change of the other's is an event, each of ours an `RTM_CHANGE` the other may answer). The counters tell the two apart: `events.own_routes` counts the echoes of our own route writes, `events.routes` other software's.
  - **What the counts point to.** Linux, a host where Docker containers come and go: each container start or stop creates or deletes a veth in the host's namespace (`RTM_NEWLINK`/`RTM_DELLINK`), flips a bridge port's flags, and adds or deletes its kernel `fe80::/64` route in main. Each is a relevant event, so every container brings a re-apply. On top of that come the backstop's 1,440 a day. The 15,417 re-applies in about 2 days seen in a Linux test device's status are about 5 a minute: churn, not a loop. macOS: every interface event counts, on any interface (AWDL and low-latency WLAN interfaces going up and down, another VPN's utun, IPv6 temporary addresses rotating), and so does every unscoped route another VPN with an exit node writes. Nothing so far has said which triggers dominate on either device: the trigger counters below are there to say it.
  - **Verdict.** Harmless as far as the code shows: a no-change re-apply is reads only, plus a file write on macOS. The open question is cost: on a device with a country-sized direct set, each re-apply dumps and diffs tens of thousands of routes.
  - **Proposed fix, not built here** (a ticket of its own once the counters show the split on real devices). Weigh the OS-independent options first, each of which bounds the cost without the watcher knowing which interfaces matter:
    1. *A minimum gap between Change re-applies*, 1–2 s: a burst of container churn costs one dump per gap instead of one per burst, and any loop, ours or a ping-pong with other software, is held to that rate. Cost: a real change (a new gateway) is put in place up to the gap later.
    2. *No re-apply on the echo of our own writes*: the Enforcer knows what its Apply just wrote, so a rule or route event matching it within the Apply's window needs no check. On Linux that drops the 5298 rules' echo (about half the churn's re-applies); on macOS our own `RTM_CHANGE`/`RTM_DELETE`. Cost: telling an echo from someone else's write of the same rule.
    3. *Keep the 5298 rules incrementally*: add or delete one link's two rules on its own `RTM_NEWLINK`/`RTM_DELLINK`, without a survey and a whole Apply.
    An event filter is the OS-specific alternative, and it must not break rule 5298 (one oif rule per link per family for every link but the TUN and lo, routetable.go:205/232–235, put in place by the re-apply on `RTM_NEWLINK` since TP-057, before a new link's first route can be added). Linux: keep `RTM_NEWLINK` for an ifindex the last survey lacked and every `RTM_DELLINK`; drop flag-only `RTM_NEWLINK`s outside the dependency set (the TUN, and the interfaces holding a default route or an on-link network the survey reads), and kernel `fe80::/64` route events. macOS: filter `RTM_IFINFO`/`RTM_NEWADDR`/`RTM_DELADDR` to the dependency set; route events stay, and `RulesAhead` (another's host routes over our addresses) then lags by up to the backstop. Which interfaces count is a design call.

- **The counters (2026-12-13).** `thinkpol status` (and `status -json`, which diag carries) now shows `route_table.reapplies.{change,backstop,retry,resume,guard}`, whose sum is `route_table.reapplies`, and `route_table.events.{links,addresses,routes,own_routes,rules,lost}`, the routing events netcfg's Linux and macOS watchers signalled for, counted before coalescing (`own_routes`: a route of thinkpol's gone, or on macOS changed in place, mostly the echo of our own writes; `routes`: other software's or the kernel's). The names are one list in internal/agent/localapi (routetablecounters.go), which the counters, the text status and the lab read. The text status shows the split on the route table's line, plus a `routing events seen:` line. A re-apply that changes the number of routes logs `route table applied … trigger=<trigger>`. Reading them needs no root (the status socket). On a device, the split says which trigger dominates; the proposed fix waits for that.
CHURN_LAB_NOTE
## Log
- 2026-12-01 created in backlog
- 2026-12-13 backlog → in-progress — owner: tp-301-impl, branch: tp-301-route-table-reapplies
- 2026-12-13 findings in Notes (triggers, no-op, no loop; rule 5298 follows every link); proposed event filter not built: it needs a design call on which interfaces count, and the trigger counters' split from real devices first
- 2026-12-13 built: netcfg counts watch events by kind (watchevents.go; watch_linux.go eventOf; kernel_darwin.go eventOf), routetable counts re-applies by trigger (Status.ReappliesBy, Status.Events), the engine and the status carry them (route_table.reapplies.*, route_table.events.*), the route table's status line shows them; lab/routechurn_test.go churns 20 veth pairs with addresses and routes beside an enforced route table
- 2026-12-13 tests: TestStatusSaysWhatTriggeredEachReapply, TestRoutingEventKinds (macOS), TestLinkAndRouteEventKinds and TestRelevantRuleEvents (Linux, kinds), TestWatchTallyCountsByKind, TestRouteTableCountsReachTheEngine (extended), TestEveryCounterHasAName (now walks nested counters), TestTheRouteTableLineSaysWhatTriggeredItsReapplies, lab TestUnrelatedChurnLeavesTheRouteTableAlone
- 2026-12-13 mutations, each killed: apply counts every trigger as change; the retry wait not marked retrying; the guard's re-apply uncounted; the resume check counted as change; Status without the configurator's events; macOS address messages as links; any scoped delete as an event; the tally's rules counted as routes; the status line showing zero counters; the events line dropped; events.lost reading rules; the engine copying retry into resume; Linux NEWLINK without a flag change counted; Linux routes outside main counted; Linux DELLINK as a route; lab: sameRoute always false (every re-apply deletes and re-adds; the table after the churn differs), lab: the Linux watcher counting no events (events.routes +0)
- 2026-12-13 lab/Dockerfile re-pinned openvpn deb12u3 and nginx deb12u12 (the old pins no longer built); master's toolchain re-pin then brought the same lines, merged without conflict
- 2026-12-13 checks on 89134b83 (master merged at e7dc6421): Mac go test of netcfg, routetable, dataplane, agent, agent/localapi ok; make lint ok; GOOS=linux and GOOS=windows go vet ok; remote make test ok on its second run (first run: TestAnApplyNeverRaisesTheOverlayMTU panicked, a flake from master that also fails 1 in 30 runs alone, internal/dataplane/engine_mtu_test.go:93 reads Neighbors[0] before it exists); lab TestUnrelatedChurnLeavesTheRouteTableAlone passed (twice; counts in Notes)
- 2026-12-13 full make lab-test on 89134b83: default stream PASS (TestUnrelatedChurnLeavesTheRouteTableAlone included), 26m8s, over its 15 min budget; long stream FAIL in TestNotSentLowatKeepsThroughput (TP-305's unsent bound measured 40–92 KiB, wanted 128–640 KiB, with goodput about 15 Mbit/s at 100 Mbit/s on a shared machine): reality's send path, not touched here
- 2026-12-13 not verified: the counters on a real macOS or Linux device (device-only), so which trigger dominates there is still open
- 2026-12-13 in-progress → review
- 2026-12-13 review → in-progress — owner: tp-301-fix, branch: tp-301-route-table-reapplies (review r1 fixes)
