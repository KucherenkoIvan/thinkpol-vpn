---
id: TP-340
title: "A Mac stays responsive while it uploads"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/transports.md#transports, RR65]
needs_human: macos
owner: agent-tp-340
branch: tp-340-mac-upload-lag
---

## Goal
On a slow uplink, uploading through the tunnel from a Mac no longer adds hundreds of milliseconds to everything else.

## Decisions
- A writer on macOS holds data back itself, up to the bound Linux already uses (design approved by the owner, 2026-12-13). Before each record it asks the kernel whether the socket is writable under TCP_NOTSENT_LOWAT and, if not, waits for the kernel's notification on a descriptor of its own, 250 ms at most (`reality`'s `unsentGate`). No new diagnostics: the wait's effect shows in the measurement below.
- On every system the bound now follows any drop of its estimate and still grows only by half or more. In the pace model it rests after a drain at 0.33 (one-way) and 0.50 (two-way) of rate × round trip, the rule's own fixed points, from 0.48 and 1.06. A band of 0.8 to 1.5 rested at 0.37 and 0.78 and is no simpler.
- `TestNotSentLowatKeepsThroughput` is replaced by `TestNotSentLowatFollowsTheRate`. Its method and range were wrong, not the product: on a loaded machine both arms got 25–74 Mbit/s, almost always with nothing unsent in the socket, so it compared the CPU each run got.

## Won't handle
- Windows: the kernel has no such bound, so it keeps today's delay.
- A notification that comes late or never: the record goes out after 250 ms, one past the bound each time. That adds up only on a link that sends less than a record in 250 ms: under about 46 kbit/s, or about 0.5 Mbit/s for the few seconds a coalescing link that was fast keeps writing full records. Likewise a link whose peer stopped reading still takes a record every 250 ms, until liveness closes it.
- Raising the bound doesn't wake a writer that waits; the next ack does.
- No descriptor left for the wait: under `auto` the link is made without a bound and the refusal is logged and counted, as when the socket refuses the option; with a fixed size the link isn't made.

## Done when
On the owner's Mac on a slow uplink: tunnel ping during an upload at least as good as the experiment's (140–300 ms median, from 400–1130 ms), upload within 10 % of today's.

## Notes
- Branch `tp-340-darwin-unsent-cap` has the design.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-340-darwin-adaptive-unsent-cap.md`, `git show 6005a763:tickets/backlog/TP-306-unsent-bound-shrinks-after-drain.md`. Where they differ, this ticket wins.

### To run on the owner's Mac, about 15 minutes
On the slow uplink, with nothing else uploading. `<server>` is the overlay address of a Linux server the Mac has a `reality` link to, `<login>` an ssh login there. Run every block in the same terminal, from a checkout of this repo.

1. Build both versions, and keep the installed one.
   ```sh
   git fetch origin && mkdir -p ~/tp340 && cp /usr/local/bin/thinkpol ~/tp340/installed
   git worktree add --detach ~/tp340/src aced9c1a
   make -C ~/tp340/src build && cp ~/tp340/src/bin/thinkpol ~/tp340/before
   git -C ~/tp340/src switch --detach 8fb734fd
   make -C ~/tp340/src build && cp ~/tp340/src/bin/thinkpol ~/tp340/after
   sudo ~/tp340/after config check
   ```
   Expect: two builds, and no complaint about `config.json`. If it names `links.return_after` or `transports.udp.redial`, delete that key from the file (both are gone since TP-322; the installed version runs without them too) and check again.
2. Define one measurement: a 50 s upload through the tunnel with 200 pings beside it.
   ```sh
   SERVER=<server> LOGIN=<login>
   measure() {
     dd if=/dev/zero bs=65536 2>/dev/null | ssh "$LOGIN@$SERVER" 'timeout 50 cat | wc -c' > ~/tp340/$1.bytes &
     sleep 5
     ping -i 0.2 -c 200 "$SERVER" > ~/tp340/$1.ping
     thinkpol status -json > ~/tp340/$1.json
     wait
     echo "$1: upload $(awk '{printf "%.1f", $1*8/50/1e6}' ~/tp340/$1.bytes) Mbit/s," \
       "ping median $(grep -o 'time=[0-9.]*' ~/tp340/$1.ping | cut -d= -f2 | sort -n | awk '{a[NR]=$1} END {print a[int((NR+1)/2)]}') ms," \
       "$(grep -o '[0-9.]*% packet loss' ~/tp340/$1.ping), $(grep -o '"unsent_bound": *"[0-9]*"' ~/tp340/$1.json | tr '\n' ' ')"
   }
   ssh "$LOGIN@$SERVER" true && ping -i 0.2 -c 25 "$SERVER" | tail -2
   ```
   Expect: any ssh question answered now, and the idle round trip, about 110 ms on the uplink measured before.
3. Before the change.
   ```sh
   sudo thinkpol service update -force ~/tp340/before && sleep 15 && measure before1
   ```
   Expect: `update done`, then a median of 400–1130 ms.
4. After the change, twice.
   ```sh
   sudo thinkpol service update ~/tp340/after && sleep 15 && measure after1 && sleep 15 && measure after2
   ```
   Expect: a median of 140–300 ms or less, and `unsent_bound` at 16384 or above.
5. Before the change again.
   ```sh
   sudo thinkpol service update ~/tp340/before && sleep 15 && measure before2
   ```
   Expect: as in step 3. If it differs much from step 3, the uplink changed meanwhile: repeat steps 3 to 5.
6. Put back what was installed (or `~/tp340/after`, to keep the change).
   ```sh
   sudo thinkpol service update ~/tp340/installed
   git worktree remove --force ~/tp340/src
   ```

It passes if both `after` medians are at most 300 ms with no more loss than `before`, and the mean `after` upload is at least 90 % of the mean `before`. Paste the four `measure` lines here.

## Log
- 2026-12-13 created in backlog (owner, 2026-12-13)
- 2026-12-22 rewritten as one feature; absorbs TP-306
- 2026-12-23 backlog → in-progress — owner: agent-tp-340, branch: tp-340-mac-upload-lag
- 2026-12-23 checked on a Mac over loopback before building: the socket stops at the bound and at most a record, leaves out bytes in flight, and wakes the waiting writer in about 0.5 ms (1–2 ms at most); about 1 µs a record
- 2026-12-23 reviewed once (go-paranoid, Grok), findings answered; `make lint`, `make test` and the unsent bound's, send queue's, coalescing's, saturated uplink's and links-under-traffic lab tests pass
- 2026-12-23 in-progress → review — not verified: the delay and upload on a real slow uplink (Notes, "To run on the owner's Mac"); it stays here until that has run
- 2026-12-23 merged to master; the Mac steps now name the two commits they compare
