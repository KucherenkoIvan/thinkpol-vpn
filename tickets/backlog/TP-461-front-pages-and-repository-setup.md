---
id: TP-461
title: "The five repositories say what they are, and are set up for the public"
milestone: M5
area: repo
stream: verification
repo: thinkpol-vpn
size: M
depends_on: []
refs: []
owner: ""
branch: ""
---

## Goal
Somebody who finds one of the repositories through a search understands in a minute what it is, what it does today and what it doesn't, and how to try it. That goes for thinkpol-vpn, thinkpol-admin, thinkpol-tray, thinkpol-android and go-kernel.

**High priority:** before any other open ticket.

## Decisions
- **A front page promises only what is true today.** First of all the sentence that every connection is disguised: `reality` links are meant to look like ordinary HTTPS, `udp` and `p2p` links have no disguise and can be told to be a VPN. go-kernel's page still says that it is private and needs SSH.
- **The same order on every page:** what it is and for whom, how far it is, what it runs on, how to try it, how it is put together, where the docs are, how to report a problem, the licence.
- **Written for a stranger.** A word of our own is explained at its first use or left out. How the project is run inside isn't part of a front page.
- **Each repository has** a description and topics, a `SECURITY.md` that leads to GitHub's private reports, a short `CONTRIBUTING.md`, and a form for bug reports that says what not to paste: keys, join links, addresses.
- **Settings:** the main branch can't be deleted or force-pushed, alerts for vulnerable dependencies, secret scanning with push protection and private vulnerability reports are on, an unused wiki and project board are off.
- **Agent instructions** in the repositories say what a contributor needs, and nothing of anybody's own setup. Branches of unfinished work aren't published.

## Won't handle
- Files to download: TP-360. Until then a page says that there are none.
- The documentation of the exported packages: TP-462.
- A website, and pages in other languages.

## Done when
A reader who knows nothing of the project answers from each front page alone: what it is for, what it doesn't hide or do, which systems it runs on, how to build and try it, and where to report a hole. Every command on the pages works in a fresh clone.

## Log
- 2026-12-30 created in backlog
