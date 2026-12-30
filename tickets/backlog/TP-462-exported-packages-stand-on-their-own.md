---
id: TP-462
title: "Each exported package is documented as a package of its own"
milestone: M5
area: repo
stream: verification
repo: thinkpol-vpn
size: M
depends_on: []
refs: []
owner: ""
branch: ""
---

## Goal
Somebody who reads one of the exported packages in the Go package registry, or imports it, understands it from its own documentation. That goes for thinkpol-vpn's packages outside `internal/`, its protobuf files, the guide for transports with its example, and go-kernel's packages.

## Decisions
- **Nothing in it leads to what a reader can't open or doesn't know:** no ids of tickets, requirements or risks, no file of the repository by its path, no internal package, no linter, no other program's inner workings.
- **It says** what the package is for, when to use it and when not, what each exported name does, which errors come back, and what is promised: whether it is safe for several goroutines, what stays stable.
- **An example that runs** (`Example…`) for the main use of each package.
- **What nobody outside needs isn't exported.** A name that only this repository uses becomes unexported or moves to `internal/`, unless another of the project's programs imports it.
- **`make lint` holds it:** a small check refuses such references in the documentation of exported packages.

## Won't handle
- Comments inside `internal/`: they may point to the repository's own docs.
- A promise that the API stays as it is before v1.

## Done when
Each package's page in the registry, read alone, answers how to use the package, and its examples pass as tests. `make lint` fails on a new reference to a ticket or a design file in it.

## Log
- 2026-12-30 created in backlog
