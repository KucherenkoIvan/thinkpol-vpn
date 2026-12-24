---
id: TP-205
title: "The kill switch closes its two known gaps"
milestone: M3
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-048]
refs: []
needs_human: macos
owner: agent-tp-205
branch: tp-205-kill-switch-gaps
---

## Goal
On macOS, the kill switch comes back by itself after another program flushes the firewall. On Linux, it reacts at once when a bridge becomes the uplink, not after up to 15 seconds.

## Decisions
- These are leaks, so they are handled fully.

## Won't handle
- Linux: the frames a bridge passes between the change that makes it the uplink and the kernel's message about it (3 to 28 ms in the lab) leave. If a re-apply is running, it finishes first.
- Linux: a bridge whose veth uplink has no default route yet passes what it bridges until the route appears. Nothing tells such an uplink from a container's port before that.
- macOS: from a flush of pf's main ruleset until the next re-apply (at most about 15 s; the IPv6 guard's, about 10 s) nothing is refused. Software that flushes again and again opens this window each time; the status says so, and the hook goes back once per apply.
- macOS: another program's `pass quick` in a main ruleset without the hook stays ahead of the hook, which goes in last, so what it matches leaves. The status says so (RR57).
- Linux: if the kernel refuses to delete a bridge's rule, it goes at the next re-apply. No realistic cause is known.
- Linux: each route added on a host with bridges lists all routes again (coalesced): CPU, no leak.
- macOS: Apple's other lines in /etc/pf.conf (scrub, nat, rdr, dummynet and load anchors) aren't put back, only the one the kill switch and the guard hang under.

## Done when
macOS: after `pfctl -F all` the kill switch is enforced again without a reboot. Linux, in the lab: no packet leaves outside the tunnel when the uplink becomes a bridge.

## Notes
- macOS: one ioctl (DIOCINSERTRULE) adds the hook to the loaded ruleset and changes nothing else in it. Read from [XNU's source](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/net/pf_ioctl.c), never run: no test may touch a real pf. The IPv6 guard uses the same fix, and its reading of pf's skips now fails on a listing without lo0.
- RR12, RR58 and RR61 describe what is left.
- To check on a Mac (en0 the uplink), with a build of 8fb734fd, the "after" build of TP-340's Mac check: it still reads the old file layout, which TP-313 replaced:
  1. `thinkpol kill-switch on`, `thinkpol connect`. `ping -b en0 -c 1 -t 3 example.net` gets no answer.
  2. `sudo pfctl -F all`. For at most about 15 s that ping is answered. Then it isn't, `sudo pfctl -s rules` lists `anchor "com.apple/*" all`, and `thinkpol status` says the kill switch isn't enforced; within another 15 s it says it is.
  3. `echo 'pass out quick on lo0' | sudo pfctl -f -`, wait 15 s: `sudo pfctl -s rules` lists that rule, and the anchor line after it.
  4. Back to normal: `sudo pfctl -f /etc/pf.conf`, `thinkpol kill-switch off` (a reboot resets pf too).

## Log
- 2026-11-12 created in backlog (from TP-048's review)
- 2026-12-22 rewritten as one feature; absorbs TP-209
- 2026-12-22 backlog → in-progress — owner: agent-tp-205, branch: tp-205-kill-switch-gaps
- 2026-12-22 in-progress → review — reviewed by Grok and go-paranoid, every finding answered; the macOS part is not run on a Mac (Notes)
- 2026-12-22 merged into master; stays in review until someone runs the Mac check in Notes
- 2026-12-24 review → done — checked on a real Mac: after `pfctl -F all` the anchor line is back within 30 s, the status says in place, and a ping past the tunnel gets no answer (it does with the switch off). Step 3 of the Notes, another program's own ruleset, wasn't run
