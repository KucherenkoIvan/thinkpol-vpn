---
id: TP-359
title: "Suspended links: an idle link closes and comes back with the first packet"
milestone: M5
area: dataplane/path, agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-396]
refs: [N2, RR65, RR95, docs/design/path-liveness.md#idle-and-double-failure, docs/design/overlay.md#p2p-links-hole-punching]
owner: agent-suspended
branch: tp-359-suspended-links
---

## Goal
A machine that has nothing to say has no link. A phone sleeps within seconds of its screen going off: today the far end gets no answers, takes the link for dead and closes it, the phone dials again and again, and what its apps send in between is dropped (measured over an evening: no link for 18 of 54 minutes with the screen off, 233 s at a stretch). An idle `reality` link of a computer sends one equal-size record each way every 13 s for hours, which no website does.

After this, such a link is **suspended**: it says goodbye and closes, nobody looks for it, and the first packet dials and waits for it.

## Decisions
- The owner, 2026-12-24 (the request) and 2026-12-28 ("build it").
- **It grows out of "Links on demand"** ([`path`](../../internal/dataplane/path/doc.go)), which direct links between two machines without ingress are already. Here the dialing end decides for itself, for all its links, whoever the far end is.
- **Quiet for 3 minutes suspends a link**, the time links on demand have already, **16 s while the machine rests** (a phone with its screen off: whoever runs the agent says so); WireGuard's own timers fire up to 15.3 s after the last packet and would wake it again. At rest, a link woken sooner after its suspension than it had been kept gets twice the time, up to 3 minutes, so that a machine that sends often doesn't dial each time. Traffic is a WireGuard message with a packet in it, for any peer behind the neighbor.
- **The first packet dials all first hops of its peer at once and waits**, in a short queue, until one is up or the dials have failed. WireGuard's own retries are 5 s apart, too long for a page. The peer's WireGuard session ends with its links, so the packets themselves wait in WireGuard for the new handshake and none is sealed for a session that the far end has forgotten. That costs a round trip.
- **The accepting end closes the connection** when it gets the notice, as a site does; the dialing end waits for that a moment.
- **Suspended isn't dead:** no failover, no redial, no health problem at either end. The status says `suspended`.
- **Nothing runs while all links are suspended:** no ticker of `path`, no check, no dial. The monotonic clock stands still while a phone sleeps, so a link or a session may be older than it looks: on waking, what is too old is dropped. A machine that slept with a link open dials anew at once, without waiting for a failure.
- **A node that runs closed off or has ingress, relay or egress on never suspends its links by itself.**
- **An option per link, set by the admin in the map** (owner, 2026-12-28: "computers may suspend their links too. whether a given link could be suspended should be an option per link."): `suspend: true` or `false` in the spec's `links`, and `Link.suspend` in the map. It goes ahead of the node's setting and of links on demand; left out, those decide. A link between two nodes that each run closed off or have ingress, relay or egress on never suspends: the builder refuses it, and a node ignores it.
- `suspend_idle_links` in `config.json`, which the space's defaults can preset: off by default on computers, on in Android's composition.

## Won't handle
- **A machine whose links are suspended can't be reached** until it sends something. It learns of a new map then, too.
- **An answer that comes after more than 3 minutes of silence** (a slow report, a long poll, a message pushed over a connection of the app's own) waits until the machine sends something; an app that only listens doesn't get it before.
- Test dials while suspended: each is one more handshake for a censor to count, and its answer is old by the time it is needed.
- **Within `link_redial_interval_ms` a suspended link stays away,** as any link does whose endpoints all had their dial: the setting caps the dials, whoever asks for one.
- **A packet that comes in the very moment** in which the member picks a transport or changes `suspend_idle_links` may not wake the link: the next one does, WireGuard's own after 5 s. So may one in the nanoseconds in which the node notices that the machine slept, and a handshake that ends just as the session does.
- Lists that a new set of settings or a new map asks for are fetched once at once, which opens a suspended link; only the tries after that wait for one.
- Replacing a busy link after a maximum age. Cover records: TP-237.

## Done when
- In the lab, over `reality` and `udp`: an idle device's links close, a capture shows nothing after that, and a page asked for then arrives with the dial's round trips on top and no packet lost. It works with the session expired, with the first of two entry nodes dead, and through a chain.
- The far end's status and health say nothing is wrong.
- A test with a fake clock shows that a node with all links suspended wakes for nothing.

## Notes
- An idle link's checks go on until it is suspended.
- New connections are what this year's reports say a censor counts (more than three TLS handshakes at nearly the same moment to one server name), so a machine that wakes often mustn't dial much more than today.

## Log
- 2026-12-24 created in later, at the owner's request
- 2026-12-28 later → backlog: the owner's go, with the Android client; rewritten
- 2026-12-28 backlog → in-progress — owner: agent-suspended, branch: tp-359-suspended-links; the orchestrator's numbers: 3 minutes awake and 16 s at rest instead of 75 s and 10 s
- 2026-12-28 the orchestrator's three questions:
  - The wall clock set back changes nothing: only a jump forward counts as sleep, each way has its test.
  - Set forward, it costs a busy link one ordinary dial. The packets after it wait for the new link; only what was in flight is lost (`TestAClockSetForwardStopsABusyLinkForADial`).
  - `endSession` can't be waited for by a `Send`: it runs on a dial loop's goroutine, which holds no lock of the path layer then, and `Send` takes neither the device's lock nor waits for a dial loop. Both reviewers followed every lock, with a Configure and a Close at the same time: no deadlock.
- 2026-12-28 reviewed once by two reviewers, findings answered. Fixed:
  - A packet sent in the instant in which its link was suspended after all, and wasn't, was dropped: `Send` looked at the link twice. It looks once now. No test reaches it; with the instant made longer by hand the old code loses the packet and the new one doesn't.
  - A suspension didn't end the count of failed dials before it, so the first dials after a wake-up came slower than they should; and it went past `link_redial_interval_ms`.
  - The admin app called a suspended link down, with an alarm. An entry of the spec with `by_egress_interface` and `suspend` but no transports would have lost the first with the second: refused.
  - A link by p2p in use was suspended at once when the map stopped saying that it stays open.
  - A link closed because the machine slept could be taken back by its suspension in the same instant.
  - One word for two things: `waitingRoom` and `asks` got other names in `path`.
- 2026-12-28 findings not followed: `Rest` has no caller yet (TP-414 brings it); "idle" on the page is of the time without traffic, not of the link; a node that relays doesn't see relayed traffic as use, but the builder lets no path go through a relay without ingress, and one with it keeps its links; the engine looks each link up again to say whether it suspends, which costs less than carrying the setting through the three callers of `PathConfigFrom`
- 2026-12-28 in-progress → review — make lint, make test and the full lab pass on 74844965, the race detector on every changed package but `netmap` after the reviews (it didn't change since). The full lab before that failed in `TestM0` alone: under load the server's worker needed 8 s to start, longer than the devices' first dial, so they used its second address; the test starts the server first now. Not verified: a real phone
- 2026-12-28 review → done, merged
