---
id: TP-350
title: "`tpol`: names that say thinkpol, and a short command"
milestone: M3
area: dataplane/dns
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [N3, docs/design/routing.md#dns]
needs_human: windows
owner: agent-tp-350
branch: tp-350-tpol
---

## Goal
A machine's name says which program it belongs to: `mac.home.tpol.internal` instead of `mac.home.internal`. And `tpol status` works wherever `thinkpol status` does.

## Decisions
- The zone is `<space>.tpol.internal` on every OS (owner, 2026-12-23: the old names could be any program's), and `<space>.thinkpol.internal` leads to the same machines (owner, 2026-12-23: the machine and the space identify it, the rest is a label). `tpol` is the main one: what is shown, what a reverse lookup answers, and the search domain. It stays under `.internal`, which is reserved for private use, so it can never hide a real domain. The words are one list in the code, not a setting.
- `thinkpol service install` puts `tpol` beside the binary and `service uninstall` takes it away: a link to `thinkpol` on macOS and Linux, a `tpol.cmd` on Windows. A `tpol` that isn't ours is left alone, and install says so.
- On Windows neither name can be typed from an ordinary folder today, so install also adds thinkpol's folder to the machine's `PATH`, and uninstall takes it out. The value keeps its registry type, and the rest of it is never rewritten.
- Messages and docs go on saying `thinkpol`; the runbook, `thinkpol -help` and `service install -help` say what `tpol` is (owner, 2026-12-23).

## Won't handle
- The old names: they stop resolving (no backward compatibility).
- On macOS in mode `network` the system may also try a short name (`mac`) under the second zone: it takes a resolver's match domains as search domains. Both go to the node.
- In mode `network` the OS asks the node for the space's names alone, so an old name typed there (`mac.home.internal`) goes to the OS's own resolver, like any other name.
- A `tpol` or a `PATH` entry that can't be made or removed is a warning: the service matters more.
- `service update -rollback` to a version from before this, then its `service uninstall`: `tpol` stays (on Windows with the folder and its `PATH` entry), as that version doesn't know it. Remove it by hand, or install a newer version, which takes it for its own.
- An install killed while it writes `tpol.cmd` leaves a `.tpol.cmd.*` file, which keeps the folder after an uninstall.
- Windows: Ctrl+C in a command started as `tpol` may end with "Terminate batch job (Y/N)?".
- Windows: `tpol service uninstall` removes the script it was started from, so the Command Prompt may end it with "The batch file cannot be found". The uninstall is done all the same.

## Done when
In the lab a device resolves its peers under both zones in both modes and nothing under `<space>.internal`, and `tpol status` works after `service install` and is gone after `service uninstall`.

## Notes
- PRD N3 names the zone: change it there, marked (owner, 2026-12-23).

- `service update` to a version with this makes `tpol` too: an update runs the new binary's own `service install`.
- For the owner's Windows session, after the service is installed there. Each step in a **new** window.
  1. Command Prompt, not elevated: `tpol status`, then `thinkpol status`. Expect the same status from both.
  2. PowerShell, elevated: `(Get-Item 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').GetValueKind('Path')` says `ExpandString` (what it was before), and `.GetValue('Path', '', 'DoNotExpandEnvironmentNames')` on the same item ends with thinkpol's folder, with entries such as `%SystemRoot%` still unexpanded.
  3. The undo, PowerShell, elevated: `thinkpol service uninstall`. The value from step 2 is as it was before the install, and in a new window `tpol` isn't found.

## Log
- 2026-12-23 filed and started: owner's request
- 2026-12-23 owner's additions during the work: the second zone, and the names and `tpol` documented for users
- 2026-12-23 in-progress → review — built; both reviews answered (one leak fixed: systemd-resolved now has the second zone on the TUN too). Not verified: no Windows code has run, only compiled, and the names haven't been tried on a real Mac
- 2026-12-23 merged; stays in review until the Windows steps in Notes are done
- 2026-12-29 review → done — on the owner's Windows 11 PC: `tpol status` says what `thinkpol status` says; both zones resolve and `<space>.internal` doesn't; the machine's `PATH` keeps its type and its unexpanded entries, is what it was after an uninstall, and `tpol` is gone with it
