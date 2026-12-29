---
id: TP-456
title: "A report to send when something doesn't work"
milestone: M5
area: clients
stream: clients
repo: thinkpol-tray
size: M
depends_on: [TP-453]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: "agent-report"
branch: "tp-456-save-a-report"
---

## Goal
When something doesn't work, a member presses "Save report" and has one file to send to whoever helps them. In the test with another person there was no way to get at the other PC's log but commands typed into a terminal, and one of those failed.

## Decisions
- "Save report" is in the menu of the desktop app and of the admin app. It puts one file on the desktop and shows it there. It sends nothing.
- In it: what `tpol status`, `tpol diag` and `tpol logs` say, the state of a joining, the version, the system, and the last install's outcome. It works with the service stopped or missing: then it says that.
- No keys, no join link, no secret, no address but the space's own. The names of the space's machines are in it.
- Logs stay in memory only (PRD S2), so a report has what happened since the service started. Say so in it.

## Done when
On each desktop system: a report from a working space, from a joining that is stuck and from a machine without the service, each a file that somebody else can read, and a test that no key or link gets into one.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-report, branch: tp-456-save-a-report. Repos besides this one: thinkpol-tray and thinkpol-admin, the same branch name
- 2026-12-29 thinkpol-vpn part done: `thinkpol report`, and the group reads the log without debug lines, plugins' lines and addresses. The two apps are not started: with them the ticket passes its limit of 300 product lines, so that is asked first
