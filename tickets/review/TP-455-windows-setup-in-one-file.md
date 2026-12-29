---
id: TP-455
title: "On Windows thinkpol is one setup file that says how it went"
milestone: M5
area: desktop/windows
stream: clients
repo: thinkpol-tray
size: M
depends_on: [TP-452]
refs: [docs/design/desktop-client.md#the-desktop-app]
needs_human: windows
owner: agent-windows
branch: tp-455-windows-setup
---

## Goal
Somebody gets one file, opens it, answers Windows' question and has thinkpol, or reads why not. It goes away the way every program does, in Windows' settings.

## What happened
A zip with 210 files went over a messenger. On the other PC "Install" ended with no question from Windows and nothing that said whether it had worked. The app hides Windows' own message (`SEE_MASK_FLAG_NO_UI`) and shows one line for every failure. Removing it took a terminal.

## The cause (settled 2026-12-29 on a clean Windows 11)
Every file unpacked from a downloaded zip has the mark of the web, `thinkpol.exe` too.

| Windows' question (UAC) | `thinkpol.exe` | Install |
|---|---|---|
| on, as a new Windows has it | marked | Windows asks and names the file's origin |
| "Never notify" | marked | no question, nothing installed, "Not installed" again |
| "Never notify" | mark removed | starts at once |

With the question off, Windows wants to show SmartScreen's warning instead. `SEE_MASK_FLAG_NO_UI` forbids that window, so the call ends with `ERROR_CANCELLED`, which the app takes for a "No" and says nothing. Without the flag the warning comes up. Also seen: the text in "Install thinkpol?" is cut off, since the window is smaller than the question.

## Decisions
- Windows asks about the setup file itself, so nothing starts a second marked program behind a hidden window. The app never removes the mark: the member answers Windows' warning.
- One file for x64. Not signed for the MVP (owner, 2026-12-29), so Windows' warning stays.
- It ends with the app open, or with what went wrong in Windows' own words.
- An entry under "Installed apps" removes the service, the app and the firewall's rules, and asks once whether the spaces and keys go too.
- The same file updates an older version.

## Won't handle
- Windows 10, Windows on ARM, updates that come by themselves.
- Smart App Control, where it is on: it runs no unsigned program, and offers no way past.
- An older setup over a newer thinkpol installs the older one.
- An update ends the app of every user who is signed in, and opens it again only for the one who ran the setup. A folder unpacked from an old zip isn't touched; an app that runs from it is ended too.
- The setup run "as administrator" from the menu takes the administrator for the member.
- An update that breaks off leaves files of two versions; the same file again puts them right. A setup that is killed, or a virus scanner that holds a file for longer than five seconds, leaves its folder in the member's `%TEMP%`.
- After a removal stay: the group `thinkpol` and `%ProgramData%\thinkpol`, unless the box was ticked; Wintun's driver, which other programs share; when the app last told a user something (`HKCU\Software\thinkpol`), for users who weren't signed in.
- An app that Windows won't end keeps its folder until the next restart. One that is ended can leave its icon in the taskbar until the mouse is over it.
- A message that nobody closes for five minutes goes; the setup or the app then says only that `thinkpol.exe` ended with 0x4f.
- Two users who run the setup at the same moment in two sessions: one can fail, and the file again puts it right.

## Done when
On a clean Windows 11, with a file from a browser: installed, a join link opens the app, updated by a second file, removed from the settings, and nothing of it is left. With Windows' question refused it says so.

## Notes
- The setup is a small program of our own (thinkpol-tray, `windows/setup`), not an installer tool's (NSIS). It runs as the member, so it knows who they are, can tell a "No" from a failure and opens the app as them, all with the app's code; NSIS would add a tool and a script that runs as an administrator, without the check of every file by its hash.
- Steps for a clean Windows 11, with the file from a browser. In a terminal, `sc.exe query thinkpol`, `Get-NetFirewallRule -DisplayName 'thinkpol*'` and `reg query HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\thinkpol` tell what is there.
  1. Open the setup, let Windows' warning pass and answer "No": it says that thinkpol wasn't installed; no service, no `%ProgramFiles%\thinkpol`, no `thinkpol-setup-*` in `%TEMP%`.
  2. Again with "Yes", and open the file a second time meanwhile: the second says that it is being installed; the first ends with the app open. The service runs, the entry is there, `%TEMP%` is clean.
  3. A join link opens the app; join and connect.
  4. The setup again, with the app open and connected: the app opens again, and the space is still there.
  5. Remove it in the settings: "No" changes nothing (the service runs, the app's settings are there). "Yes" with the box as it is: the app closes, a message says that it is removed, and once that is closed `%ProgramFiles%\thinkpol` is gone, with the service, the entry, the link's key and the firewall's rule; `%ProgramData%\thinkpol` stays.
  6. Install again: the space is there. Remove with the box ticked: `%ProgramData%\thinkpol` and the group are gone too.
  7. 1, 2 and 5 as an ordinary user with another administrator's password: `net localgroup thinkpol` names the user, not the administrator. The same with Windows' question on "Never notify".

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 the cause of the silent Install found on a clean Windows 11: the mark of the web, with Windows' question off and its windows forbidden
- 2026-12-29 backlog → in-progress — owner: agent-windows, branch: tp-455-windows-setup (in thinkpol-tray too)
- 2026-12-29 in-progress → review — built and reviewed; not run on Windows yet: the steps in the Notes are left
- 2026-12-29 merged in both repos; the full lab passed on the merged tree. The Notes' steps ran on a clean Windows 11 (a virtual machine), with the file from Edge, which first says that it isn't commonly downloaded (Keep, then Keep anyway). Pass: 1 to 7, the setup over a service that had no app, an update and a removal by an ordinary user while another user's app ran, and both on "Never notify"; the kill switch was on at a removal, and the internet worked afterwards. Step 5's "No" comes from Windows' settings before our question opens, so nothing of ours is said. Left, in thinkpol-tray: after "Yes" the setup's window goes behind the browser until the app opens. Not checked: a real PC, and a join through a clicked link to its end with these builds
- 2026-12-29 merged in thinkpol-tray: after "Yes" the setup's window comes back above the others, and the removal's question no longer says that an administrator has to allow it. Checked on the clean Windows 11 with the file from Edge: it is in sight 7 s after "Yes", typing stays in Edge, and a click on Edge covers it. Left: a real PC, and a join through a clicked link to its end, both in the next test with two people
