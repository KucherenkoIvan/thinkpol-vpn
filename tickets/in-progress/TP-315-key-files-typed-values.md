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
- [ ] keygen writes every file with the new names and typed values; a round-trip test reads each back
- [ ] a value with the wrong prefix for its field is refused naming the field; table test over every field
- [ ] an old-format key file is refused naming the field; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: typed key values now (Q8).
- 2026-12-11: no old names read (Q2, Q5).

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-13 backlog → in-progress — owner: tp-315-impl, branch: tp-315-key-files
