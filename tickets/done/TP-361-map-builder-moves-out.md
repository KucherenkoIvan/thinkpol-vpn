---
id: TP-361
title: "The map builder moves into the admin app"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-vpn
size: L
depends_on: []
refs: [A1, docs/design/control-plane.md#control-plane-the-controller-on-go-kernel]
owner: agent-tp-361
branch: tp-361-map-builder-moves-out
---

## Goal
Maps are made by `tpol-admin`, the program that holds the signing key. `thinkpol` is only the service and the commands that talk to it, "without extra unneeded features" (owner).

## Decisions
- (owner, 2026-12-24) The builder leaves the `thinkpol` binary for the admin app's repository, and the lab makes its maps with the admin app's command at a pinned version.
- **Stays in thinkpol,** in packages other repositories can import: the map format (`netmap`), key files (`keyfile`), lists (`lists`), and the check of a `udp` or `reality` setting, which both sides need. Both sides must read the same thing, so there is one copy.
- **Moves to thinkpol-admin,** with its tests: `devmap`, and `dev map build|rotate|inspect|spec`, `dev keygen space` and `dev lists build` as commands of `tpol-admin`.
- **A machine's own keys** (`dev keygen node`) stay in thinkpol: they must never leave the machine. `dev netns` becomes a lab tool.
- The lab's pin of `tpol-admin` lives in a small module of its own, so thinkpol's `go.mod` doesn't get the app's dependencies.

## Won't handle
- The old commands: they are gone, without a hint where they went. Whoever needs them uses v0.4.0.
- A change to the map format now touches two repositories: format first, then the builder, then the lab's pin.
- `make test` needs the network once after the lab's pin moves: it builds the pinned `tpol-admin`.
- thinkpol-admin's tests keep a copy of `lab/maps/m0.yaml`. The two may drift apart: each only has to be a map that builds.

## Done when
`thinkpol help` has no `dev map` command, `tpol-admin map build` makes the map a node runs, and the full lab passes with maps made that way.

## Notes
- Order: the packages become importable and reach `master` first, alone, because other work waits for them; then the builder in thinkpol-admin; then the lab and the removal here.
- Goes with it: `internal/features` and `internal/shared`, which only describe the controller that was planned here; the runbook's commands.

## Log
- 2026-12-24 created in backlog (owner: "we should take out map builder of main thinkpol binary and move it to the builder code")
- 2026-12-24 backlog → in-progress — owner: agent-tp-361, branch: tp-361-map-builder-moves-out
- 2026-12-24 decided while building: `dev keygen node` is `thinkpol keygen`, the group had nothing else left; `dev netns` is `labctl netns`. `keyfile` also writes key files, so the two programs have one writer.
- 2026-12-24 `cmd/thinkpol`'s tests now run in the full lab too, as root in a node: they take the lab's `tpol-admin` there.
- 2026-12-24 in-progress → review — both reviews answered; lint, unit tests and the full lab pass with maps made by `tpol-admin map build`. To merge: thinkpol-admin's branch first, without squashing, because the lab pins its commit. Not verified: a real network.
- 2026-12-24 review → done — merged in both repositories, thinkpol-admin first
