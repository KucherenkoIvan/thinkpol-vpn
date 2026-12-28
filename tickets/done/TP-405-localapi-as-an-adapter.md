---
id: TP-405
title: "The local API is an adapter, and errors carry their code"
milestone: M5
area: localapi, desktop app
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-386]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: "agent-localapi"
branch: "tp-405-localapi-adapter"
---

## Goal
The socket that the app and the command talk to is one way into the agent's use cases, and an error means the same on both sides without a table that translates it. The phone app will call the same use cases without a socket.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- `localapi` moves to `internal/agent/adapters/localapi` and calls use cases. `localapi.Node` goes: a joining machine has no `Node` that never runs.
- An error's code is the domain error's own, with its details; the two tables in `localapi` go. Errors from packages without the kernel (`join.ErrLink`, `join.ErrNothingAsked`, `netmap.ErrNotNewer`, `rules.ErrSplitTunnelUnavailable`) become the domain's where the use case meets them.
- The sentences people read belong to whoever shows them: the command's in `cmd/thinkpol`, the app's in thinkpol-tray. Both change in this step, branch of the same name.

## Won't handle
- An older app with a newer service, or the other way round: they are updated together.
- A malformed call that no client of ours makes: an unknown mode, or servers to watch that aren't named, asked of a node that runs closed off or a machine in no space. It hears `closed_off` or `no_space`; before, it heard `unknown_mode` or `unknown_node`.
- What the OS calls its resolvers goes out in `dns_not_protected`'s `causes` as it is, but for invalid UTF-8: each client cleans what it shows, as for any string from the service.

## Done when
Every refusal a member can meet reads as before in the command and in the app. The app's tests run against the new codes. `localapi` has no `ports-only` exception.

## Notes
- A refusal goes over the socket as go-kernel sends any domain error: its code in the status's message, its details in the `ErrorInfo`. Four codes carried a detail behind a colon (`start_failed`, `dns_not_protected`, `kill_switch_not_enforced`, `host_not_restored`); the codes are the same without it. What the caller may do and what only a client finds (`service_down`) stay codes of `localapi`: no domain error says them.
- The status and the diagnose snapshot, the servers' news and a map handed in stay `agent`'s, beside the use cases: the status is put together from what the running node, its engine and its workers hold, and as queries they'd need types that only carry that across.
- A code the command or the app doesn't know shows as itself (`refused: <code>`).
- `folder` lost its parsing of a node's keys to `keyfile`, which already had the fields: an adapter doesn't import another.
- `internal/agent/agenttest` is a machine of real use cases on ports in memory; it took the place of five hand-written nodes in the tests of `localapi` and `cmd/thinkpol`.

## Log
- 2026-12-27 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-localapi, branch: tp-405-localapi-adapter
- 2026-12-28 in-progress → review: reviewed by two, their findings answered. Not tried: the app's window and the command on a real Mac or Windows machine; the app's side is its tests, against a stand-in service.
- 2026-12-28 review → done: merged. The full lab ran on d117a42d; lint and the tests of cmd, internal/agent and keyfile passed again before the merge.
