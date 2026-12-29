---
id: TP-450
title: "A site whose rule is changed goes the new way on the next reload"
milestone: M5
area: dataplane
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-440]
refs: [docs/design/routing.md#dns]
owner: agent-site-rule
branch: tp-450-site-rule-at-once
---

## Goal
Somebody opens a site in the phone's browser, sets it to direct, tunnel or block in the app, and reloads: it goes the new way. Until now it went on as before "no matter what I pick" (owner, 2026-12-29, with the app list on; one site that the space sends direct by its address, and one that it doesn't). Only a change of the preset was seen at once.

## What it was
A page that is opened before its site has a rule by name uses the site's real address. A changed rule ends neither Chrome's connection to it nor Chrome's memory of the name, which lasts 60 s though the answer says 0. A site that had a rule from the start has a site address, and there every change was right at once. The app list, HTTPS records and the rules themselves have no part in it.

Chrome forgets both when a VPN has no network under it any more, or has one again. It looks only while one of its windows is visible, and on its return compares the network with what it saw last. So a state that is taken back at once is lost on it: the rule is changed in this app's window, with Chrome out of sight.

## What is done
The engine says when a rule by name is another one than before: the device's own, the space's or a preset's. It says so once, when the resolver has it and the route table was given it, and not for a changed address rule or a start. A list that arrives counts only where a `direct` rule by name behind it had to wait for it. On a phone the app then has Android change that state. It is another one than when the window last came or went, however many changes there were in it, for a new site is direct first and then what the member picks: two changes, which would cancel each other out. With the screen off nothing is done.

## Won't handle
- HTTP/3 in use. Chrome 133 stays on the old connection (more than 14 s of reloads, right after some 32 s without use). Chromium 162 went the new way after the first change; later ones weren't read.
- The phone locked between the change and the return to the browser: the screen going off ends the state, and Chrome finds the network as it left it. A page was still going the old way after 48 s of reloads. The same goes for a map that changes a rule by name with the screen off, and for two such maps before Chrome is opened again.
- Two visits to the app with a change in each, and no look at Chrome between them: the second takes the state back to what Chrome saw last, and the page goes on the old way. So does a change where Chrome last saw the unusual state and the screen has been off since. Nobody tells the app whether Chrome was in sight. Another change helps.
- Until the screen goes off after a change, or the next one, the VPN counts as metered and not as Wi-Fi for every app in it. What waits for Wi-Fi (backups, updates, large downloads) waits until then. With Data Saver on, or background data off for an app, such an app has no network in the background until then (measured with Data Saver).
- A page that loads at the very moment of a change can fail with `ERR_NETWORK_CHANGED`. The next reload is right.
- Computers. No call there reaches one browser alone: another state of the network would be the whole computer's, and what goes `direct` by its address never passes thinkpol. As far as Chrome's source tells, a name is kept for 60 s and an open HTTP/2 connection for as long as the page uses it. Closing the browser, or a rule that is there before the page is opened, helps at once.
- A browser that looks names up by a service of its own ("Secure DNS" with a provider chosen): it never asks the device.

## Done when
On the emulator, the way a member does it: a page open in Chrome before its site has a rule, the home screen, the app, another choice for the site, the home screen, Chrome, reload. Direct, tunnel, block and no rule each show on the first reload, for pages by HTTP/1.1 and HTTP/2, also by way of the recents. For a site that the VPN leaves outside by its address and for one it doesn't, with the app list and without it. By HTTP/3 once the page has been unused for about half a minute.

A connection of another app, to another address, lives through all of it, and nothing leaves in the clear. The state ends with the screen, with a new VPN, and with the death of the holder or the core.

## Log
- 2026-12-29 created in backlog, from the owner's report
- 2026-12-29 backlog → in-progress — seen in Chrome on the emulator, and the cause is known
- 2026-12-29 measured on an Android 16 emulator, Chrome 133 and Chromium 162: right on the first reload in every case above. Eight changes cost a call-like UDP flow 0 of 1000 packets; six changes let 0 of 9696 packets out in the clear (a disconnect, as the control, 614 of 10321). The link stays up, and the phone shows nothing
- 2026-12-29 tried and dropped: the state for a moment only (lost on Chrome in the background), and a new VPN (Chrome notices it, but 151 of 33622 packets left in the clear and another app's connection ended)
- 2026-12-29 docs changed: routing.md, overlay.md, TP-440's line on what a browser keeps
- 2026-12-29 in-progress → review — both reviews are answered: the state is also taken as the window opens, for a map may have changed it since; RR29 says what stays; what else they found is under "Won't handle"
- 2026-12-29 merged to `master`, the app's part to its `main`: lint and unit tests pass. In the full lab two tests of other parts failed, on a Mac that was saving power (`TestNodesMeetWithoutTheirServers`, `TestARefreshAsksEveryLinkNow`); both passed three times of three alone, on the same tree. Stays in review until it was seen on a real phone
