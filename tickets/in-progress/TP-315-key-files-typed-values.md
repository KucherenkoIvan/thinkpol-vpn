---
id: TP-315
title: "Key files: new field names and typed values"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin]
owner: tp-315-impl
branch: tp-315-key-files
---

## Goal
Every key file keygen writes names what each value is, and each value carries a prefix naming its kind, so a key pasted into the wrong line is refused, never used.

## Scope
1. The field names of the note's key-file table and the prefixes `tpnid:` … `tprecpk:` (docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin), for `node.key`, `space.pub`, `<name>.pub`, `space.key` and `recovery.key`.
2. The reader refuses a value whose prefix doesn't match its field, and an old key file, naming the field.

## Out of scope
- Enrollment and the key files' long-term format.

## Acceptance
- [x] keygen writes every file with the new names and typed values; a round-trip test reads each back
- [x] a value with the wrong prefix for its field is refused naming the field; table test over every field
- [x] an old-format key file is refused naming the field; tested
- [x] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: typed key values now (Q8).
- 2026-12-11: no old names read (Q2, Q5).

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-13 backlog → in-progress — owner: tp-315-impl, branch: tp-315-key-files
- 2026-12-13 built: internal/keyfile holds the note's table (names, old names, prefixes) and the typed-value check; devmap's writer and reader and the agent's own reader use it; devmap gains ReadRecoveryKey so every keygen file reads back. Enrollment doesn't exist yet; the lab and the tests that scrape key files (localapi, diag, up, blobs) read the new lines; the device-test harness reads no key files.
- 2026-12-13 an old key file on this build: the node refuses node.key or space.pub at start, at the first renamed field (`node.key:3: map-key is the old name of map-private-key: …`), and the message lists every line to write with its prefix, or `thinkpol dev keygen`; names are checked before values so the old-format diagnosis comes first. Nothing rewrites a file (no migration, per the note). A node keeps starting until its binary is updated; docs/runbook-pre-controller.md ("Updating a binary over SSH") rewrites a node's two files in place, keys and id kept, right before the update.
- 2026-12-13 tests: keyfile TestFieldsAreTheDesignsTable, TestValueTakesOnlyItsOwnKind, TestRenamedNamesTheNewField; devmap TestKeyFilesRoundTrip (recovery.key added), TestKeygenWritesTypedValues, TestKeyFilesRefuseAValueOfAnotherKind (every field of every file × every other prefix and untyped), TestKeyFilesRefuseTheOldFormat; agent TestKeyFilesRefuseAValueOfAnotherKind, TestKeyFilesRefuseTheOldFormat.
- 2026-12-13 mutations, each killed: map private prefix set to the public one; Value strips any known prefix; Value takes an untyped value; agent checks values with names (old file reported at node-id); agent drops the renamed hint; devmap drops the renamed hint; devmap cuts the prefix at the first colon; devmap writes untyped values; <name>.pub written with the private field names; Renamed lists no lines. The lab's localapi scan with the old regexp failed TestLocalAPI ("found only 6 keys") in a full lab; fixed.
- 2026-12-13 checks: Mac go test of keyfile, devmap, agent, cmd/thinkpol exit 0 (the full suite runs as make test on Linux); make lint exit 0; GOOS=linux and GOOS=windows go vet ./... exit 0; make test on Linux exit 0 (299fd3c9); lab-gotest of TestLocalAPI, TestDiagShowsWhatTheHostHolds, TestUpRunsTheM0Space, TestBlobDistribution exit 0 (d376cb65). Full lab at 299fd3c9: TestLocalAPI (fixed in d376cb65) and TestNotSentLowatKeepsThroughput failed, the default stream over budget; the second fails the same way on other branches' full labs on today's master.
- 2026-12-13 full lab at 80d376c9: the default stream passed (TestLocalAPI included); the long stream failed TestNotSentLowatKeepsThroughput and TestLinksUnderTraffic/reality (a link not closed within 16.5s after a blackout), neither touching key files, both also failing other branches' full labs on today's master; default stream over budget (16m43s).
- 2026-12-13 in-progress → review
- 2026-12-13 review → in-progress (review round 1)
