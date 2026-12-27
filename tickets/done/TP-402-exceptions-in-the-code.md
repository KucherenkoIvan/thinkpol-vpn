---
id: TP-402
title: "archcheck's exceptions live in the code"
milestone: M5
area: tooling
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-397]
refs: [docs/design/control-plane.md#kernel-usage]
owner: agent-claude
branch: tp-402-exceptions-in-the-code
---

## Goal
`make lint` checks the code against go-kernel's architecture docs. What a repository excuses for whole packages stands in a file of its own, `.archcheck`, away from the code it is about. It moves into the code (owner, 2026-12-27: "documenting in code would be easier").

## Decisions
- An exception is a comment above the `package` clause of the package it is about, with its reason: `//archcheck:ports-only`, `//archcheck:domain-may-import`, or `//archcheck:ignore <rule>`. At a single place it stays the comment it is.
- Any number of packages may be open to the domain, each with its reason (owner, same day).
- The file and its reader go. go-kernel's docs say in one sentence each: more packages for the domain, a single feature outside `internal/features/`, an adapter's errors are its own (owner, same day).
- The change is in go-kernel (`archcheck/v0.2.0`); this repository and thinkpol-admin pin it and move their lines.

## Won't handle
- Reading an old `.archcheck`: no other repository has one.

## Done when
The file is gone in both repositories, `make lint` passes, and an exception taken out brings its finding back.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 in progress: branch tp-402-exceptions-in-the-code here and in thinkpol-admin, krn-008-exceptions-in-the-code in go-kernel
- 2026-12-27 to review: the 17 lines of the two files stand in the code, and each one taken out brings back what it did before; `make lint` needs the tag `archcheck/v0.2.0` on the merge in go-kernel
- 2026-12-27 review → done — merged to master
