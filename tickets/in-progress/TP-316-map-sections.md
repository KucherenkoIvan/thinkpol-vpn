---
id: TP-316
title: "Map sections: new fields, relay explicit, min_reader 2"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin]
owner: tp-316-impl
branch: tp-316-map-sections
---

## Goal
The map's node section carries the r6 fields in one change: a server is a section with `node.server`, roles one to one with `config.json`, addresses with their length, and relaying explicit.

## Scope
1. The note's "Map changes" table (docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin): `kind` dropped (server = `node.server` present, `peer_kind` the same), `address_v4`/`address_v6` with the network's length, `node.server { ingress, relay, egress, listeners }`, `Section.dns`, the renames on the same numbers, old numbers `reserved`.
2. `relay`: a new spec key beside `ingress` and `egress`; the builder refuses a path through a server whose spec lacks `relay: true`; the reader refuses a section with routes but no `relay`.
3. Sections marked `min_reader` 2; `Body.format` stays 1.
4. Builder and reader in one change.

## Out of scope
- Applying the roles against `config.json`: TP-312.
- Which chains a device gets: TP-317.

## Acceptance
- [x] the builder writes only the new fields; a test decodes a built section and finds none of the reserved numbers — `TestBuiltSectionsWriteNoReservedFields` (internal/netmap/section_test.go: walks each opened section's wire bytes; no node field 2–10, no section 14, no inbound 2; addresses 11/12 always, `server` (13) exactly on servers, its roles as set, `dns` (15) exactly when named)
- [x] a section with routes and no `relay` is refused by the reader; a path through a server without `relay: true` fails the plan; tested — `TestRoutesNeedRelay` (reader: a server's section with its relay removed, a device's with routes; Build refuses both); devmap `TestRelayIsExplicit` (`s1 has relay off, so no path goes through it`; with relay on, its section has the role and the routes) and spec cases "path through a server without relay", "relay not a boolean", "device with relay"
- [x] the address check: the reader refuses a masked network that isn't an overlay network, and an address that is its network's own; an address outside its network can't be written on the wire (the network is the address masked), and Build refuses one in its contents; tested — `TestReaderChecksOverlayAddresses` (IPv4 outside CGNAT or wider than it, IPv6 outside ULA or not a /48, the families swapped, IPv4-mapped, missing, a length above 32, a /32 network, the network's own address in IPv4, CGNAT and IPv6; Build's contents with an address outside the network given) and the canonical-form cases in `TestSectionFromProtoIsStrict`
- [x] an older reader refuses a `min_reader` 2 section; tested — `TestBuiltSectionsAreReader2` (every built section is marked 2 on the wire and opens as 2; a reader refuses a section needing a newer reader: `TestOpenChecksOnlyWellFormedness` "newer reader needed"); and this reader refuses a reader-1 section — `TestReaderRefusesReaderOneSections` (the reader-1 layout, and this layout marked 1: `ErrUnsupportedFormat`, "reader-1 builder")
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: one change, no two-step map rollout (Q2, Q5).
- 2026-12-11: relaying is explicit, no longer implied for a server (r6).
- 2026-12-13: **deploying is a cutover, per node: stop it, replace its binary and its `map.bin` together, start it.** Every section is `min_reader` 2 and this reader reads no reader-1 section (`MinSectionReader` 2), so neither side reads the other's maps: an old node refuses a new map and keeps its last one (revocations included), and a new node won't start on an old `map.bin` (`map.bin: map version N: netmap: unsupported map format: section from a reader-1 builder; this node reads 2; the map and this binary are from releases that can't read each other's maps: stop the node, replace the binary and the map together, start it`). Until every node has moved, old and new nodes don't share a map. (Replaces the earlier "devices and servers update first" note, which couldn't work: an updated node refuses its stored map.)
- 2026-12-13: the Go types keep their names (`NodeSettings.Kind`, `IPv4`/`IPv4Network`, `Name`, `Section.SpaceName`, `Inbound`, `Rules`, `Presets`); only the wire changed. `Kind` is derived from `node.server` presence, an address and its masked network from `address_v4`/`address_v6`, the names from `Section.dns`. New: `NodeSettings.AllowRelay`. `InboundLink.peer_kind` became `peer_server` (an empty message, present for a server), field 8; field 2 reserved.
- 2026-12-13: the reader now checks the node's overlay addresses (was builder-only): a masked network that isn't an overlay network is refused, and so is an address outside the network the builder was given. The agent doesn't act on `AllowRelay` yet; applying the roles is TP-312.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-13 backlog → in-progress — owner: tp-316-impl, branch: tp-316-map-sections
- 2026-12-13 built: proto (new NodeSettings 11–13, ServerSettings with Ingress/Relay/Egress markers, Section.dns 15, InboundLink.peer_server 8; renames inbound_allowlist, routing_rules, device_presets on their numbers; reserved node 2–10, section 14, inbound 2), netmap (`SectionReader` 2, reader address and relay checks, `NodeSettings.AllowRelay`), devmap (`relay:` key, path check, inspect prints relay), lab map specs `relay: true` on their relays (dns, egress, fallback, ingress, m0, reality), goldens regenerated
- 2026-12-13 mutations, each killed: reader drops routes-need-relay (TestRoutesNeedRelay); reader drops the address check, and its containment part (TestReaderChecksOverlayAddresses); SectionReader 1, Open compares with the const not the node's reader (TestOlderReaderRefusesSections); builder also writes field 14, server settings for devices, relay never written (TestBuiltSectionsWriteOnlyNewFields, TestRoutesNeedRelay); builder lets a device relay (TestRoutesNeedRelay); spec path check ignores relay, relay key not read (spec cases, TestRelayIsExplicit); Plan doesn't copy relay (TestRelayIsExplicit)
- 2026-12-13 on the Mac at e5e65648: `go test` of netmap, devmap, agent, dataplane, cmd pass (one `dataplane/path` timing flake, `TestAReattachedFarEndIsAckedAfresh`, passes 5/5 alone; the package doesn't import netmap); `GOOS=linux go vet ./...` 0, `GOOS=windows go vet ./...` 0, `make proto-check` 0; `make lint` exits 2 only in govulncheck (GO-2026-7052, GO-2026-7051: golang.org/x/net 0.61 and go1.26.11's net/http, fixed in x/net 0.64 and go1.26.12), on master's dependencies too; gofmt, golangci-lint (darwin, linux, windows: 0 issues), the Android build, no-cgo and buf breaking pass
- 2026-12-13 `make test` on the remote Linux machine at e5e65648: exit 2 on two timing tests, neither in the map: `TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn` (dataplane/path, passes on rerun) and `TestARulePresetWhoseLayoutFailsIsRetried` (agent: two retry warnings instead of one under load; fails 3 of 40 on origin/master f7811557 too, 0 of 40 on this branch in the same run)
- 2026-12-13 not for the live mesh: maps from this branch are reader 2, refused by every deployed node until it updates (Notes)
- 2026-12-13 the first full lab at e5e65648 failed before any test ran: the lab image didn't build, its pinned nginx and openvpn gone from Debian (apt exit 100). Took TP-320's re-pin (cherry-pick -x), then merged origin/master at e7dc6421 (go1.26.12, x/net v0.64.0, the same re-pin)
- 2026-12-13 on the Mac at fcb53934 (the merge): `go test` of netmap, devmap and cmd/thinkpol 0; `make lint` 0 (govulncheck clean after the toolchain move); `GOOS=linux go vet ./...` 0; `GOOS=windows go vet ./...` 0; `make proto-check` 0
- 2026-12-13 `make test` on the remote Linux machine: 0 at dfa90ae7; at fcb53934 exit 2 on one `internal/dataplane/path` timing test (`TestTheStatusShowsTheUnsentBound`, then `TestATryOnALinkOlderThanTheShadowBoundIsJudged` on a package rerun; each passes alone, 10 of 10). The package and its dependencies are byte-identical to master and don't import netmap: master's flakes under the machine's load, not this change
- 2026-12-13 full `make lab-test` on the remote Linux machine at fcb53934: exit 2 (and over its 15 min budget under the machine's load: 18m58s), three failures. (1) `internal/dataplane` `TestAnApplyNeverRaisesTheOverlayMTU` panics at engine_mtu_test.go:93 (`Status().Neighbors[0]` read before the link is listed); it reproduces in a lab node on origin/master e7dc6421 the same way, and its sections are built by hand, never through Build or Open: a master bug, out of scope, for the board. (2) the long stream's `TestNotSentLowatKeepsThroughput`: goodput between 20 and 80 Mbit/s across its rounds under load, with traffic flowing. (3) `TestCensorMatrix/udp_lab_2/fully-encrypted`: the camouflage nginx didn't start in that lab, and data didn't cross; the same cell passed in lab 1. The lab package ran uncached and nothing else in it failed: the lab tests on the relay-marked specs (m0, ingress, egress, dns, reality, fallback, blobs, routetable) build their maps and pass
- 2026-12-13 a long-stream rerun at fcb53934 (`make lab-test-long` with LAB_LONG_TESTS narrowed to TestCensorMatrix and TestNotSentLowatKeepsThroughput): exit 0, 3 tests in the camouflage pool; the quiet output doesn't name them, so it isn't counted as a pass of either
- 2026-12-13 box 5 stays open: `go test`, `make lint` and both vets pass on the Mac, but neither `make test` nor `make lab-test` was fully green on the remote at fcb53934; every failure is in code byte-identical to master or reproduces on master (above). Moved to review on the brief's instruction, for the reviewers and the owner to judge
- 2026-12-13 in-progress → review
- 2026-12-13 review → in-progress — review round 1 fixes
