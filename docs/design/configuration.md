# thinkpol-vpn — Configuration design

Where a setting lives, who may change it, and which value wins. Decided in the owner's session on the API overview's findings F1, F2 and F8 ([verdicts](api-overview.md#verdicts-owner-2026-11-07)). TP-166 built the device file, TP-310 the node level's `config.json`, TP-048 the kill switch's toggles; the capability ceiling (TP-312) is still to come. The mechanism is in the `agent` package doc ("Configuration and logs", "A device's connection"). The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**A revision is being built:** [config-revision.md](config-revision.md) (r6, approved) replaces this model with four kinds of file in four places. `config.json`, its flags and the precedence below are already the revision's (TP-310); until its other tickets land, this file describes what runs.

## Three levels

Configuration has three levels (owner, 2026-11-07). Each narrows the one above it, never widens it.

| Level | Who sets it | Where it lives | What it holds |
|---|---|---|---|
| Network (the space) | the admin, through the controller | the signed map | everything the space decides; each node gets only its own part ([the signed map](control-plane.md#the-signed-map)) |
| Node | the operator, as root | one root-owned file in the node's state directory | how this machine runs: operating settings only |
| Device | a member, through the local API | a small file the service writes, next to `config.json` | the member's toggles on a device-type node |

### Network level

The signed map, as designed. Each node opens only its own section (S1). Nothing here changes it.

### Node level

Operator settings, in one file (owner, 2026-11-07): how this machine runs, nothing about members, no history (S1). It is **`config.json`** in the state directory (`/etc/thinkpol/` with TP-313), root's, 0600, written by hand, by `thinkpol config init` or by provisioning, never by the agent; `up` refuses (exit 78) one others may read or another user owns, and reads it once, at start. Its keys, their types, bounds and defaults are in [config-revision](config-revision.md#configjson); `thinkpol up -help` lists each with its flag.

Without the file `up` exits 78 (TP-311). `thinkpol config init -mode tunnel|network|server` writes one with every key that has a default, `thinkpol config check` says what `up` would refuse in it, and `up -no-config` runs on the flags over the built-in defaults on purpose: a tunnel device with both transports, or, with `-mode server`, a server that must still be given its roles and transports by flags.

What says where the node's files are (`-state`, `-map`, `-api-socket`, `-api-group`) or how it is run (`-service`, `-connect`) is a flag, never in the file.

### Device level

The member's toggles on a device-type node (owner, 2026-11-07): connect-on-boot, the kill switch, allow-LAN and the rule preset (no captive-portal pause, owner, 2026-11-12). A member of the access group changes them through the local API, from the tray or the CLI, and the service stores them in a small file next to `config.json`. That file replaced `rules.local` (TP-166), and the first start after the change carries the stored preset over.

**Connect-on-boot is a member's toggle** (owner, 2026-11-07). The service always starts at boot, and the stored toggle decides whether it connects. Changing it needs no root, and no longer rewrites the service definition.

The file is **`device.json`** in the state directory (TP-166), 0600, written atomically by the service with every key (the kill switch's once a member set them), and by nothing else:

| Key | Type | Set by | Default |
|---|---|---|---|
| `connect_on_boot` | true or false | `thinkpol connect-on-boot on\|off` (local API `SetConnectOnBoot`) | false (PRD D5) |
| `rule_preset` | `"space"`, `"everything"` or `"all-but-domestic"` | `thinkpol rules preset` (`SetRulePreset`) | `"space"` |
| `rules` | list of the device's own rules, `"match -> action"` | not yet settable through the API | none |
| `kill_switch` | true or false; written once a member set it, until then the node's `device.defaults.kill_switch` holds | `thinkpol kill-switch on\|off` (`SetKillSwitch`) | the node's (false) |
| `allow_lan` | true or false; written once a member set it, until then the node's `device.defaults.allow_lan` holds | `thinkpol allow-lan on\|off` (`SetAllowLAN`) | the node's (false) |

The service definition runs `thinkpol up -service` and carries no setting. `service connect-on-boot` and `service install -connect-on-boot` are refused with a message naming `thinkpol connect-on-boot`; an install over a definition it didn't write replaces it with a warning. The first start that finds a `rules.local` (and no `device.json`) writes its preset and rules into `device.json`, removes `rules.local` and logs it. A `device.json` that can't be read or parsed stops the node from starting, as `rules.local` did; so an older binary refuses a `device.json` holding keys it doesn't know, and a rollback needs the file removed (or the newer binary installed again).

## Precedence and narrowing

For a node setting the first source that sets it wins (owner, 2026-11-07):

1. flags on `up`;
2. `config.json`;
3. the built-in default.

Nothing is read from the environment (TP-310). A flag given its default value still counts as set (TP-166). A bad value in `config.json` stops `up` even when a flag overrides it: the file is the operator's, and a mistake in it is never passed over.

The levels then combine by narrowing:

- **The map can only narrow what the node allows.** A map that asks for more than the node's ceiling is refused, as the owner decided (2026-10-18); not built yet (TP-312; PRD Decisions, "The node's own configuration caps the map").
- **Device toggles choose within what the node and the map allow** (owner, 2026-11-07).

## File formats

- **One format, JSON,** for `config.json` and the device file alike (owner, 2026-11-07). `config.json` nests and holds lists, and one format is simpler than two. JSON has no comments, so `thinkpol up -help` lists every key and its default.
- **An unknown key is an error** (TP-166): `up` exits with EX_CONFIG (78) and names the key, so a typo never reads as a default. So are a key given twice (encoding/json would keep the last), a key of another case (encoding/json would match it), a null (encoding/json would read it as the default: leave the key out instead), a value of the wrong type or out of range, invalid JSON, more than one object, and an empty file. `config.json` needs at least its `mode` and its transports; `{}` is a `device.json` without settings. The same strict reading applies to `device.json`, where a mistake stops the node from starting.
- **Linux systemd drop-ins are unsupported** (owner, 2026-11-07). `diag` reports one if it finds it, since a drop-in can replace the command line, and with it what `config.json` says: `service_drop_ins.paths` lists every `thinkpol.service.d/*.conf` and `service.d/*.conf` on systemd's system unit search path, in its order (`systemctl set-property` writes under `/etc/systemd/system.control`) (TP-166), to the group too.

## When a change takes effect

| Setting | Level | Takes effect |
|---|---|---|
| rule preset | device | at once: the call returns once the node stored it and its data plane follows it; with no data plane running, once stored, for the next start (a stopped node's call is refused as `not_running`, the preset stored all the same). Until then neither `device.json` nor the status shows it, and a call given up before the node took it changes nothing. If laying it out fails, it stays stored and is retried, and the call is refused by where the failure left the router: before the router took it, the router keeps the preset it had and the status shows the new one as not enforced yet (`rule_preset_not_enforced`); after (an exit's device, or the OS routing table), the router enforces the new preset with the rest missing, and the status shows it enforced and incomplete (`rule_preset_incomplete`) |
| connect-on-boot | device | at the next boot; a start later in the same boot, and the running node, are left as they are |
| kill switch, allow-LAN | device | at once: the call returns once the node put the kill switch in place or removed it (TP-048) |
| `config.json`'s settings | node | at the next start of `up` (TP-166: none is reloaded while running; SIGHUP re-reads only the map) |
| capability ceiling lowered under a running map | node | not built yet (TP-312) |

A binary update (`thinkpol service update`, TP-298) changes no setting: it replaces `/usr/local/bin/thinkpol`, keeps the replaced binary at `/usr/local/bin/thinkpol.previous` for `-rollback`, and restarts the agent, which reads `config.json` and `device.json` as any start does. It never writes `config.json`, `device.json`, the state directory, the map or the keys, so a rollback to a binary that refuses a newer `device.json` still needs the file fixed as above ([api-overview-reference.md](api-overview-reference.md#service-update)).

## Node groups (proposal)

**Proposal, not confirmed by the owner.** Node groups are planned, with hop groups and the controller, and may carry settings too. The orchestrator's recommendation: groups are a controller-side abstraction. Settings resolve as space defaults, then the group, then the node, and the result is compiled into each node's part of the map. Nodes never see groups, only resolved values (S1). The proposal waits for the owner's answer (TP-035).

## Keys

Keys stay as designed (owner, 2026-11-07): generated on the node, kept in the root-only state directory, never copied off. They are not settings and never go in either file. Key rotation, revoking a seized node and sealing device keys in the OS keystore are documented now and built after the concept is proven ([node safety](security.md#node-safety)).

## Open questions

From the orchestrator's review, not decided:

- How to show a setting's effective value and the source it came from.
- Per-space settings on a node that serves several spaces, and a shared node owner's ceiling over a guest space.
- Per-link transport settings living in the map.
- A schema version for the files (unknown keys are refused, TP-166).
- A network-level minimum the admin can require (e.g. the kill switch on) that a member can't turn off.
- The initial settings an invite carries.
- Settings per OS user versus per device on a shared computer.
- Windows paths and ACLs for both files (M5). Proposed in [windows.md](windows.md): the binary and `wintun.dll` in `%ProgramFiles%\thinkpol\` (SYSTEM and Administrators write, checked like `BinaryPath`'s directory); state (`config.json`, `device.json`, keys, `map.bin`, `blobs\`, `crash-trace`) in `%ProgramData%\thinkpol\` and runtime records in its `run\`, both with a protected DACL for SYSTEM and Administrators only; the boot session in the volatile key `HKLM\SOFTWARE\thinkpol\Boot`; the local API at `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`.
