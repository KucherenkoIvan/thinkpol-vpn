---
id: TP-448
title: "The thinkpol that the admin app brings along says its version"
milestone: M5
area: admin app
stream: administration
repo: thinkpol-admin
size: S
depends_on: [TP-434]
refs: []
owner: ""
branch: ""
---

## Goal
A server set up from the admin app shows which thinkpol it runs, and it is the one with everything of TP-434.

## Notes
- `thinkpol version` of the Linux program that `make build` puts into the app says `dev`. The Makefile asks `go list -m` for the version after it has gone into the module's folder, where thinkpol-vpn is the main module and has none. So since 2026-12-27.
- Set-up doesn't use the version: it asks only that the program runs.
- `go.mod` names a commit from the middle of TP-434's branch, before its last fixes.

## Done when
`thinkpol version` of both Linux programs in the app is the version in `go.mod`, a test or the build itself fails when it isn't, and `go.mod` names thinkpol-vpn's master with TP-434 merged.

## Log
- 2026-12-29 created in backlog, found while building the app after TP-434
