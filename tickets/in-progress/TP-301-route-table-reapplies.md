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
owner: tp-301-impl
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
- [ ] the findings in Notes, with file:line for each trigger and for the re-apply path
- [ ] each re-apply's trigger shows up in a counter or log line
- [ ] a lab test churns unrelated interfaces and routes and asserts that no overlay route is removed and no packet is lost

## Context
Measured on 2026-12-01. Cause unknown.

- A macOS device beside another VPN that has an exit node: `route table: … re-applied 42 times` in 28 minutes.
- A Linux device with no other VPN, on a host that also runs Docker containers that come and go: the count went 183 → 309 → 533 over about 100 minutes, roughly 3–6 a minute.

## Notes
- TP-299 handed this question here (2026-12-01): TP-301 owns the darwin re-apply question.
- **Findings (2026-12-13), from the code.** `route_table.reapplies` counts every re-apply, guard-only ones included; the first Apply of each new Want doesn't count.
  - **The re-apply path.** `Enforcer.watch` (internal/dataplane/routetable/routetable.go:764) calls `reapply` (:928), which calls `apply(ctx, w, again=true)` (:578): one survey of the OS's routing, `LayoutOf`, then `netcfg.Configurator.Apply`, then the guard (`applyGuard`, :695). `reapplyGuard` (:950) puts back the guard alone and counts as a re-apply too (:959).
  - **Triggers.** Five of them:
    1. *A burst of routing events* from `Configurator.Watch`, coalesced over `debounce`, 200 ms from the burst's first event (:461, `settle` :911), then `reapply` (:821).
       - Linux (internal/dataplane/netcfg/watch_linux.go:87): any `RTM_DELLINK`; an `RTM_NEWLINK` with a changed flag (`ifi_change != 0`), on any interface; a rule of ours added or deleted; a deleted route of ours; a main-table unicast route added or deleted whose protocol is the kernel's (on-link routes, every interface's `fe80::/64` included) or that is an unowned default route; a lost-events overflow (`ENOBUFS`, :55).
       - macOS (internal/dataplane/netcfg/kernel_darwin.go:457): any `RTM_IFINFO`, `RTM_NEWADDR` or `RTM_DELADDR`, on any interface; an unscoped, uncloned route added, deleted or changed, except thinkpol's own adds; a scoped route of thinkpol's deleted; an overflow or a message that can't be parsed (:429, :435).
    2. *The backstop*, every minute without an event (`Backstop`, :464).
    3. *The retry*, every `RetryAfter` (5 s, :467) while the routes or the guard fail.
    4. *The check after every Enforce of a new Want* (:570, `startWatching(true)`): the watcher restarts and re-applies once. A new Want comes from the engine (`routeTableWant`, internal/dataplane/routetable.go:211: the links' endpoints, the direct set, the TUN) or from new direct DNS upstreams (`SetDirectUpstreams`, internal/agent/engineports.go:97).
    5. *The guard's own watch* (:795, :805): Linux, an nftables event on the guard's table (internal/dataplane/firewall/guard_linux.go:426); macOS, a 10 s poll of pf that found the guard broken (guard_darwin.go:644). Overlay-only routes run without a guard.
  - **A re-apply that changes nothing writes no routes.** One exception on Linux is not a no-op, and it is correct: rule 5298 (`oif <link> lookup main suppress_prefixlength 0`, `PolicyRouting`, internal/dataplane/routetable/routetable.go) is one rule per family for every link but the TUN and lo. Every interface that comes adds two rules, and every interface that goes removes its two. Those writes touch only that interface's rules, so other traffic sees no gap. They come back as rule events, so each such re-apply brings one more, which finds nothing to do. A Docker container is therefore at least four re-applies: its veth coming and its own rules' events, then the same when it goes. Linux: `Apply` dumps our routes, rules and the addresses, and diffs; a route that matches (`sameRoute`, netcfg_linux.go:295) and a rule that is present (rules_linux.go:99) are left alone. There is no remove-and-add and no gap. The guard is rewritten only when its Exempt changed or a part is missing (guard_linux.go:200). macOS: `reconcileRoutes` skips a route that matches (netcfg_darwin.go:394), and changes one that differs in place with `RTM_CHANGE`. Deleting and re-adding happens only when the kernel refuses the change. The one write a macOS no-op makes is the route record, saved on every Apply (`writeAhead`, netcfg_darwin.go:382): a file, not a route.
  - **No loop.** Our own writes come back as events only in a few cases: on Linux a rule we added or deleted (the 5298 ones above included) or a route we deleted; on macOS a route we deleted or changed in place (route adds are ignored); on Linux a guard rewrite. Each brings one re-apply, which finds everything in place, writes nothing, and so brings no further event. A loop would need a route that never matches its want, which re-applies every 200 ms (about 430,000 a day) and logs `route table applied` each time the count changes. The measured rates are 3–6 a minute.
  - **What the counts point to.** Linux, a host where Docker containers come and go: each container start or stop creates or deletes a veth in the host's namespace (`RTM_NEWLINK`/`RTM_DELLINK`), flips a bridge port's flags, and adds or deletes its kernel `fe80::/64` route in main. Each is a relevant event, so every container brings a re-apply. On top of that come the backstop's 1,440 a day. 15,417 in about 2 days is about 5 a minute: churn, not a loop. macOS: every interface event counts, on any interface (AWDL and low-latency WLAN interfaces going up and down, another VPN's utun, IPv6 temporary addresses rotating), and so does every unscoped route another VPN with an exit node writes. Nothing so far has said which triggers dominate on either device: the trigger counters below are there to say it.
  - **Verdict.** Harmless as far as the code shows: a no-change re-apply is reads only, plus a file write on macOS. The open question is cost: on a device with a country-sized direct set, each re-apply dumps and diffs tens of thousands of routes. Proposed fix, not built here: filter link and address events to the interfaces the route table depends on (the TUN, and the interfaces holding a default route or an on-link network the survey reads), and on Linux drop kernel `fe80::/64` route events. That changes what the watcher sees, so it needs the design's say on which interfaces count; it is a ticket of its own once the counters show the split on real devices.

## Log
- 2026-12-01 created in backlog
- 2026-12-13 backlog → in-progress — owner: tp-301-impl, branch: tp-301-route-table-reapplies
