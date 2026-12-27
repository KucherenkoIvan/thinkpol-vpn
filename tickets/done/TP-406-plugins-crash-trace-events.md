---
id: TP-406
title: "Plugins and the crash trace reach the system through ports"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-404]
refs: [docs/design/overlay.md#node-agent]
owner: "agent-core"
branch: "tp-406-plugins-and-crash-trace"
---

## Goal
The rules for installing a plugin and for keeping a crash trace can be tested without files. Today `plugins.go` and `crashtrace*.go` reach files and system calls in 19 places.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- What a plugin must answer before it is installed, and that a server keeps no trace, are rules of the agent. The files and system calls are `adapters/plugins` and `adapters/crashtrace`, a port each.
- `events.go` and `Node.Subscribe` have only tests as listeners: the domain's events (TP-384) replace them, or they go.

## Won't handle
- `TestServeSpace` asks the resolver until it answers, up to 10 s: nothing tells when a worker's resolver runs, and a hook for a test alone isn't worth it.

## Done when
Both sets of rules have tests without files, and installing, removing and a plugin's crash behave as before in the lab.

## Log
- 2026-12-27 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-core, branch: tp-406-plugins-and-crash-trace, cut from TP-404, which it depends on, before that was merged
- 2026-12-28 built. The rules are `domain` (`Plugin.InstalledAs`, `KeepsCrashTrace`, `LastRunOf`) and the use cases `PluginCommands` and `CrashTraceCommands`; the files are `adapters/plugins` and `adapters/crashtrace`. A plugin's file is copied, the copy is tried and the same copy is moved into place, under one lock; `program.Run` still checks the file and its folders right before each start. The crash trace is changed only through stderr's own descriptor, or after a check in the same call that the name is still that file.
- 2026-12-28 node events are gone: nothing listened. The domain's are logged as before, and the status says the rest.
- 2026-12-28 `logic-reaches-host` ended for the whole agent: what asks the interfaces is netcfg's, Windows' elevation winhost's, placing the binary there the service's. Left with a reason at the line: p2p's two sockets (TP-386) and the worker, whose start is all system calls. The two new adapters import `adapters/folder`, with a reason: it alone makes and checks the data directory.
- 2026-12-28 the edit of `config.json` stays in `internal/agent` as the adapter of `ports.PluginConfig`: it is checked by the same parser that a start uses.
- 2026-12-28 review, one round, two reviewers: no break found in what the product does. Fixed: a machine that a join leaves closed off drops its trace at once, before anything else can fail (it was open before this ticket); the drop is decided in one place, so the second one in `Node.KeepLastRun` went; tests for the order "emptied, then detached", another name of the trace, and a trace that can't be removed.
- 2026-12-28 the warning to install the service anew, which docs/design/api-overview.md named, never came at an ordinary start, since `up` has dropped the trace before the node looks: the code and the sentence are gone.
- 2026-12-28 in-progress → review — lint, unit tests and the full lab pass on the last commit that changes code. The first full lab lost `TestNodesMeetWithoutTheirServers` by its limit of 30 s; alone it takes 22 s, and the next full lab passed. Not verified: Windows, which was only built and linted (detaching stderr, placing the binary, the elevation check), and the second reading of the settings after a join, which has no test through a whole start.
- 2026-12-28 review → done — merged into `master`; the merged code is what the author's last full lab ran on (7m21s)
