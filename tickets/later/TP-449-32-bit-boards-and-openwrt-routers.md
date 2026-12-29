---
id: TP-449
title: "32-bit boards and OpenWrt routers"
milestone: later
area: build
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [PRD#non-functional-requirements]
owner: ""
branch: ""
---

## Goal
A Linux node or device runs on a 32-bit board and on a router with OpenWrt.

## Decisions
- Owner, 2026-12-29: 32-bit isn't needed now. We wait for [google/nftables PR 376](https://github.com/google/nftables/pull/376) and come back to this later. No fork and no patched copy of the library until then.

## Why 32-bit doesn't build
- One line of `google/nftables`, in `allocateTransactionID` (`conn.go`): the text of a panic prints `math.MaxUint32`, which Go takes for an `int`, and that overflows on 32-bit. It is a compile error only.
- The check itself never fires for us: it needs 2³² ids in one transaction, and we open a new connection for every operation.
- The line came with PR 307 (March 2025). PR 376 is exactly the fix; it was opened on 2026-11-14 and had no review and no comment on 2026-12-29.
- No older version will do. We pin a commit because v0.3.0 can miss the kernel's refusal of a batch, so a kill switch could look in place with no table behind it (TP-431). That fix, PR 330, is from November 2025, after the bad line.

## Once the library builds
- `internal/dataplane/netcfg/netcfg_test.go`, the row "metric above 32 bits": its constant overflows `int`, so the package's tests don't compile on 32-bit.
- `internal/dataplane/netcfg/rawrule_linux.go`, `FRA_PRIORITY` and `FRA_TABLE`: `int(u32(v))` turns another program's value of 2³¹ or more negative. `internal/dataplane/routetable/split.go` then takes that rule to be ahead of ours, and status says "degraded" when nothing is wrong. Routing isn't touched.
- `make lint` gets a `go vet` for 32-bit arm, or it breaks again unseen.

## What was tried, 2026-12-29
Experiments only, nothing of them is in the tree.
- With the one line fixed, `armv5`, `armv7`, `mips` and `mipsle` build, 30 to 34 MB each.
- OpenWrt 25.12.0 (kernel 6.12) in an emulator, on arm64 and on armv7: a relay with all of its isolation, beside OpenWrt's own firewall, passed traffic.
- What OpenWrt needed: the packages `kmod-tun`, `kmod-veth` and `kmod-nft-connlimit`; `/dev/net/tun` open to the workers; the cgroup controllers turned on; a procd service with a process limit of 8192; the data outside `/var`, which is lost at a restart, and a real `/run`.
- And one change in our code: `addNeighbours` in `internal/agent/supervisor/wire_linux.go` opens its handle for every netlink family, and OpenWrt's kernel lacks some. `unix.NETLINK_ROUTE` alone is enough.
- 64-bit OpenWrt routers don't wait for PR 376: only the list above stands between them and a node.

## Not known
- Big-endian `mips`: the batch test of the `udp` transport failed on emulated s390x and passed on emulated ppc64le. It may be the emulator; only a real router can tell.
- Nothing ran on real hardware, and the firewall tests didn't run on 32-bit at all.

## Log
- 2026-12-29 created in later, waits for PR 376 and the owner's word
