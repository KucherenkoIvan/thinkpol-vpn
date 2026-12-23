---
id: TP-326
title: "Windows: the groundwork, and a probe of what the owner's machine allows"
milestone: M2w
area: build
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/windows.md#files-and-paths, docs/design/windows.md#crash-posture-boot-session-recovery, docs/design/windows.md#the-owners-machine]
needs_human: windows
owner: agent-tp-326
branch: tp-326-windows-groundwork-and-probe
---

## Goal
The two things every other Windows ticket stands on. `thinkpol.exe` builds with Wintun inside, and it can tell a directory only administrators can write from one anyone can, and one boot from the next. And one program the owner runs once shows which parts of the firewall design work on their machine, so tunnel mode and the kill switch are built on facts.

## Decisions
- The design is [windows.md](../../docs/design/windows.md) (r7, approved by the owner, 2026-12-12). Windows 11, x64, unsigned, no CI machines and no VMs: the owner's machine is the only real test.
- `wintun.dll` is fetched by a pinned hash, embedded behind a build tag, checked and rewritten at start (decision 12).

## Won't handle
- What that machine doesn't have: forwarding, native IPv6, WSL2, Docker. Their rows in RESIDUAL-RISKS.md say "unproven".
- `net stop bfe`: it stops Windows' own firewall and wipes other VPN clients' filters. The probe asks the same of two throwaway services of its own; the real one is only expected to behave alike.
- DNS over HTTPS on an adapter: asking means changing the machine's DNS settings. The report says whether it is set; its block is checked in TP-334's session.
- Defender's prompt for a listening program: asking leaves a lasting firewall rule.

## Done when
`make build-windows` makes a `thinkpol.exe`, and `make lint` covers the Windows files. The owner runs the probe in an elevated terminal: one command, a few minutes, no lasting change to the machine, and one text file at the end that answers every question tunnel mode and the kill switch depend on.

## Notes
- The older texts, with the full list of questions and what to do when an answer is no (plan B): `git show 76976bfb:tickets/backlog/TP-047-windows-dataplane.md`, `git show 76976bfb:tickets/backlog/TP-326-windows-build-harness-a0-probe.md`. Where they differ, this ticket wins.

### The owner's session, about ten minutes

The probe blocks only its own traffic, and nothing it puts in the firewall outlives a restart. Leave your other VPN programs as they usually are.

1. On the development machine: `make build-windows`. Copy `bin/thinkpol-probe.exe` to the Windows machine, into Downloads.
2. On Windows: Start, type `powershell`, choose "Run as administrator". In that window (PowerShell, elevated):

   ```powershell
   cd $HOME\Downloads
   Get-FileHash .\thinkpol-probe.exe   # the hash you were given with it
   Unblock-File .\thinkpol-probe.exe
   .\thinkpol-probe.exe
   ```

   Expect a dozen numbered lines over a few minutes, then the report's path. If the antivirus stops it or Windows refuses to run it, that is an answer too: send the message.
3. Send back `thinkpol-probe-report.txt` from the same folder, privately: it names the machine's adapters, routes and firewall entries.
4. Optional, five minutes more: what "Shut down" keeps. In the same window:

   ```powershell
   .\thinkpol-probe.exe mark
   ```

   Then Start, Power, **Shut down** (not Restart), switch on again, open the elevated PowerShell as in step 2 and run:

   ```powershell
   cd $HOME\Downloads
   .\thinkpol-probe.exe after
   ```

   It adds to the same report. Without this step we don't know whether "Shut down" clears a kill switch that is stuck on, so the docs go on telling people to use Restart, which always does.

To undo everything, at any time (elevated PowerShell, same folder):

```powershell
.\thinkpol-probe.exe cleanup
```

It removes the filters, two services (`thinkpol-probe`, `thinkpol-probe-dependent`), a DNS rule for `.thinkpol-probe.internal`, the key `HKLM\SOFTWARE\thinkpol\Boot` and the folders `thinkpol-probe` (Program Files, ProgramData) and `thinkpol-probe-plain` (ProgramData). The probe does the same itself when it ends. The program's file and the report are yours to delete; an empty registry key (`DnsPolicyConfig`, under the DNS client's service) may stay if the machine had none.

If the lines about open connections say `?`, no public DNS server answered: run it once more with the other VPN programs off. It adds to the same report.

### For TP-334: what `tailscale/wf` can't do

- No listing by provider or session, and no fetching by key: `Rules()` reads every filter there is, and fails whole on one it can't parse. The report says whether it can here.
- No change subscriptions (`FwpmFilterSubscribeChanges0`), and a session doesn't show its flags.
- Weights are exact 64-bit numbers only, not the design's `FWP_UINT8` ranges.
- `New` fails if a layer has a field of a type it doesn't know.

It has what the design's sets need: transactions, dynamic sessions, security-descriptor and range conditions, drop events. For decision 11, `wf` is enough if the report's firewall answers are YES; listing our own objects for `diag` needs a few calls of our own or a read of everything.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-13 docs: depends on TP-318 (owner, 2026-12-13: Windows after the configuration revision)
- 2026-12-23 rewritten as one feature; the epic TP-047 is gone, its probe list and plan B stay in history
- 2026-12-23 backlog → in-progress — owner: agent-tp-326, branch: tp-326-windows-groundwork-and-probe
- 2026-12-23 in-progress → review — make lint and make test pass; reviewed by Grok and go-paranoid, every finding answered. No Windows code has run yet: the owner's session is in Notes
- 2026-12-23 the probe also asks who the pipe's caller is before the first read, as the local API does; merged; stays in review until the owner's report is in
- 2026-12-23 the probe ran on a real PC (Windows 11 26H2): every firewall question of the design is a yes. The probe's own report says "NO" to ten of them, because a blocked UDP send returns success there and it waited for an error; Windows' record of dropped packets shows the blocks worked. Not shown: whether a block can name broadcast by the address type.
- 2026-12-23 review → done
