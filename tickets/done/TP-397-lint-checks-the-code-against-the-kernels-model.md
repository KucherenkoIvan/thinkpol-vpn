---
id: TP-397
title: "Lint checks the code against go-kernel's model"
milestone: M5
area: build, docs
stream: verification
repo: go-kernel, thinkpol-vpn, thinkpol-admin
size: M
depends_on: []
refs: [docs/design/control-plane.md#kernel-usage]
owner: agent-tp-397
branch: tp-397-lint-checks-the-model
---

## Goal
`make lint` says in plain text where the code leaves the layers, ports and kinds of go-kernel's architecture docs, so the clean-up of the agent has a bar and nothing slides back afterwards.

## Decisions
- The owner, 2026-12-27: the classifier is the bar for the agent's new layout, and becomes a tool of go-kernel's that prints what it can't classify and what breaks a rule, for use in lint.
- It lives in go-kernel as `archcheck`, a module of its own, so nobody who uses the kernel gets its dependencies.
- It is a checker and nothing else: no drawing, and nothing that only a drawing needs, such as code excerpts, summaries or labels (the owner, 2026-12-27).
- The checker itself has the kernel's layout and passes its own check, without an exception, before it is merged into go-kernel (the owner, 2026-12-27).
- Every rule names the sentence of go-kernel's docs it comes from. A rule without one goes.
- One line for each finding: file, line, rule, what. Findings end it with an error.
- A repository lists its exceptions in one file, each with a reason: packages held only to the rules on ports and adapters (the packet path, the code that starts processes), and single packages outside `shared/domain` that its domain may import. An exception nothing needs any more is a finding too.
- One finding is let through by a comment at its line, with the rule and a reason, like `ts-ignore` (the owner, 2026-12-27).
- An adapter that makes a domain error is a finding: an adapter has error types of its own (the owner, 2026-12-27).
- A query that works on an aggregate is a finding everywhere, in the admin app too (the owner, 2026-12-27); TP-398 changes that app, and the check is pinned there after it.
- The agent's packages stand in that file until their step of the clean-up is merged (TP-384 to TP-386); each step takes its own out.

## Won't handle
- Drawing the boards: that tool stays where it is.
- Rust, and the admin app's page.
- A value of the domain with an unexported `id` is taken for an entity, and an adapter that makes a domain error only to read its code for one that makes an error. Both are rare, and a comment lets them through.
- What the checker can't see stands in go-kernel's `docs/guides/archcheck.md`: mostly a domain error or an aggregate's state that goes through a helper function.

## Done when
The checker and go-kernel's template service pass without an exception, `make lint` runs the check in both repositories, and a broken rule of each sort fails it.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 in progress: branch tp-397-lint-checks-the-model here, krn-007-archcheck in go-kernel
- 2026-12-27 to review: go-kernel archcheck/v0.1.0 is released and pinned here; the admin app gets the pin after TP-398
- 2026-12-27 review → done. Merged in go-kernel (58af055), here and in the admin app; the checker passes its own check without an exception.
