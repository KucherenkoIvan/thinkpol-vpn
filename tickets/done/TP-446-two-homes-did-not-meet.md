---
id: TP-446
title: "Two homes always find each other at the public relays"
milestone: M5
area: p2p
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-396, TP-419]
refs: []
owner: agent-tp-446
branch: tp-446-homes-meet
---

## Goal
Two members at home, in a space without a server, reach each other within a minute, every time.

## Notes
- In the first full lab on a Mac, 2026-12-29, `TestAMachineJoinsAtAHomeComputer/the_admin's_own` failed before anyone joined: device-a didn't reach device-c in 4 minutes. Usually it takes about 16 s, and it had never failed in the kept labs of the Linux machine.
- The lab's meeting place heard one address only, about eight times in those 4 minutes. So one of the two never asked, or its packets never got there.
- The second full lab on that Mac passed it.
- Neither was silent: device-a and device-c have one provider, so the meeting place sees one address in a good run too. The visits of the failed run are those of three whole attempts, each asked and answered.
- Between these two homes only the port that device-c's router opens is a way. One question to that router was sent, and when no answer came in 1.2 s the router was left alone for 10 minutes: no attempt in that time could work. With the question dropped in the lab the same visits come in the same order, and the homes never meet. What kept the answer away in the failed run, a lost packet or a busy machine, its output doesn't say.
- The lab's Nostr relay also cut every listening connection at its first ping, after about 45 s, by a write deadline it had left behind. A question that came while the listening node was on its way back was lost.
- About one first attempt in a hundred was lost another way, found on packet captures: a node asked the STUN server three times in 0.9 s, and a router on the way that loses its question for the next one's address holds all three for a second. The answers came just after the node had given up, so the other home never learned its outside address.

## Won't handle
- A router that answers none of the three questions of an attempt: the next attempt, a minute later, asks again, so the homes meet after about a minute and a half.
- A question left at the meeting place while the listening node isn't there: relays keep none, and it is left once. The next attempt is a minute later, then after 2, 4 and so on up to 30 minutes.

## Done when
It is known which of the two was silent and why. If thinkpol was wrong, a test forces it and the fix is in; if the lab was, the lab is put right.

## Log
- 2026-12-29 created in backlog, from the first full lab on a Mac
- 2026-12-29 backlog → in-progress — owner: agent-tp-446, branch: tp-446-homes-meet
- 2026-12-29 in-progress → review — both causes forced in the lab and fixed; 210 starts of three homes in a row met at the first attempt, before the changes of the review (4 of 420 did not without the longer wait for STUN). Not verified: the failed run itself, whose output does not say what kept the router quiet, and a real router
- 2026-12-29 review → done — whole diff read; full lab on the merged tree green on a Mac (2,749 passes)
