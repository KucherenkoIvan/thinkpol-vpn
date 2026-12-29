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
- In it: what `tpol status`, `tpol diag` and `tpol logs` say, the state of a joining, the version and the system. It works with the service stopped or missing: then it says that.
- No keys, no join link, no secret, no address but the space's own. The names of the space's machines are in it.
- Logs stay in memory only (PRD S2), so a report has what happened since the service started. Say so in it.

## Won't handle
- The last install's outcome: nothing records it, and the installer is TP-455's. On Windows the report has what the system says of the service.
- On macOS and Linux a service that isn't installed reads like one that is stopped: "not running".
- The admin app writes no file where the `thinkpol` command is missing or older. The page says which.
- A file that the desktop doesn't take, as macOS may refuse it, goes to the home folder, and the app shows it there.
- A joining that failed under a service from before this ticket is dated 1970 until the service is updated.
- The name of the site that a server's `reality` listener stands in for may be in that server's report, when the listener can't open. It is no address.
- A `thinkpol` or a file manager that never ends keeps "Save report" waiting: the command itself ends in seconds.

## Done when
On each desktop system: a report from a working space, from a joining that is stuck and from a machine without the service, each a file that somebody else can read, and a test that no key or link gets into one.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-report, branch: tp-456-save-a-report. Repos besides this one: thinkpol-tray and thinkpol-admin, the same branch name
- 2026-12-29 thinkpol-vpn part done: `thinkpol report`, and the group reads the log without debug lines, plugins' lines and addresses. The two apps are not started: with them the ticket passes its limit of 300 product lines, so that is asked first
- 2026-12-29 both apps have "Save report". `thinkpol report -save` writes the file and each app shows it; the desktop app writes a few lines of its own where the command is missing. With the owner's agent agreed: about 580 product lines in the three repos
- 2026-12-29 two reviews. Fixed: another VPN's domains and a certificate's name on macOS got in, the admin app gave the wrong reason on Windows, four documents still said that only root reads the log. Taken out: the clock's word and the machine's name in the file's name. Open, in the installer's files: on Windows a member who isn't an administrator can't be told a stopped service from a missing one, as the query asks for an administrator's rights
- 2026-12-29 checked: reports from a working space and from a joining that failed in the lab, on Linux; without the service on a Mac. Not checked: a real Windows PC, and the first two on a Mac
- 2026-12-29 in-progress → review — branch: tp-456-save-a-report
- 2026-12-29 merged in the three repos; the full lab passed on the merged tree. Stays in review until a report was saved on a real Windows PC and on a Mac
- 2026-12-29 "Save report" in the desktop app's menu on a clean Windows 11: the file is on the desktop and Explorer shows it. As an ordinary user `thinkpol report` tells a running service from a stopped one. Left: a report on a Mac
