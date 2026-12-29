---
id: TP-460
title: "Small things that a full join on Windows showed"
milestone: M5
area: clients
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-453, TP-455, TP-459]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-tp-460
branch: tp-460-small-things
---

## Goal
A clean Windows 11 joined two spaces from the setup file on, one with a server and one of two computers alone. Everything went through, and these were wrong or misleading on the way.

In the desktop app (thinkpol-tray):
1. While a machine waits for approval, "Until" has no day on Windows: ", 7:07 PM". Windows refuses the "month and day" format (`GetDateFormatEx` with `DATE_MONTHDAY` answers 1004, in every language); the short date works.
2. The same page says "Reaching the server…" also where the space has none.
3. The setup's window goes behind another window when it updates thinkpol while the app's own window is the active one.
4. The README doesn't say that the build needs Rust 1.101 (`trim-paths`): 1.100 stops with an error about a feature.

In the admin app (thinkpol-admin):
5. The header says "1 online" in a space of two computers that are connected to each other: only a node whose map is known counts, and a device that lets nobody in never says which map it has.
6. Right after the first Publish of a new space the header says "EOF", then "Not sent" with a button to send, for about two seconds, though everything goes well: thinkpol on this computer changes to the new space and its API is away for that time.
7. A line that is dropped between two cards makes no link and says nothing for 10 seconds when thinkpol on this computer isn't in the space. Then it says that thinkpol runs another space, also where it is in none.
8. The thinkpol that the admin app puts on servers says "dev" as its version: the Makefile asks for the version from inside the module's own folder, where Go has none to tell.

In both the desktop and the phone's app, and in the terminal:
9. A machine that an admin removed isn't told so: it only sees that nobody answers. Whoever sends it a new join link to that space gets it no further: the form says "Already in a space", but not which one nor what to do. Leaving first and opening the link again works, and nobody finds it. The app asks "Leave NAME?" there, and on a yes leaves and joins with what is in the form; the service still refuses, and never leaves by itself. `thinkpol join` names the space and the command to leave it.

Seen when the first nine were tried on Windows:

10. The question to leave for a link was cut off after 100 characters, and said that coming back takes a link, which the member had just opened.
11. `thinkpol join` named the active space by its id.
12. "Connect at start" was off after joining anew: leaving the last space forgets what the member chose for the machine. The join request carries it over.
13. "No server answers" where the space has none.
14. From TP-456, once in the full lab: a report from a service that hangs sometimes had the raw "DeadlineExceeded: stream terminated by RST_STREAM" instead of "doesn't answer", when the service ended the call just before the report's own time was up.

## Won't handle
- The canvas and its menus: they get a walk-through of their own.
- Joining a space anew takes the kill switch off until the machine has joined, as every Leave does; the question says so.
- The app can't tell that a link was used before, and the question doesn't say it: the machine is then out of the space until the admin sends another link.
- On Windows the desktop app's window closed while the machine leaves: it doesn't join by itself then, and the link has to be opened again.
- A thinkpol that stays away after the first Publish: the admin app says so after a minute, the time a map has to arrive, not at once.
- Two spaces of one name: the `thinkpol leave NAME` that `thinkpol join` advises is refused, and says to use the id.
- `thinkpol leave` and then `thinkpol join` in the terminal: leaving the last space forgets "Connect at start" and the local network, as it always did, and they are to be set again. Only the apps carry them over.

## Done when
Each of the fourteen is right, the first on a real Windows. The admin app's own build puts a thinkpol on a server that says the version `go.mod` names.

## Log
- 2026-12-30 created in backlog, from two rehearsals of a friend's join
- 2026-12-30 backlog → in-progress — owner: agent-tp-460, branch: tp-460-small-things (also in thinkpol-tray, thinkpol-admin and thinkpol-android)
- 2026-12-30 in-progress → review — one review by two reviewers, answered: a link refused for its transport is refused before the question to leave; the question says that a used link won't do; a link at rest counts as online
- 2026-12-30 second round, points 10 to 13, from trying the first nine on Windows; still in review. Reviewed by two: the choices are stored as soon as the link is taken, so a link that comes to nothing, or a restart while the machine waits, doesn't lose them
- 2026-12-30 point 14: a report goes by each answer's error, no longer by the clock
- 2026-12-30 review → done — merged. Seen on a clean Windows with the merged build: the setup window stays on top, a new link to the active space leaves and joins it anew with "Connect at start" as before, the whole question, the name in the terminal, the words without a server; in the admin app two computers online after seven idle minutes, a first Publish without an error, a refused line, the version of the thinkpol for servers. Not seen on a device: the phone, and a new link to a space that is not the active one, which only tests cover
