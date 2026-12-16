# thinkpol-vpn — Configuration design

Where a setting lives, who may change it, and which value wins. Decided in the owner's session on the API overview's findings F1, F2 and F8 ([verdicts](api-overview.md#verdicts-owner-2026-11-07)). TP-166 built the node file and the device file, TP-048 the kill switch's toggles; the capability ceiling (TP-183) is still to come. The mechanism is in the `agent` package doc ("Configuration and logs", "A device's connection"). The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**A revision is proposed:** [config-revision.md](config-revision.md) (r6, awaiting the owner's approval) replaces this model with four kinds of file in four places, `config.json` and `preferences.pb`; until it is approved and built, this file describes what runs.

## Three levels

Configuration has three levels (owner, 2026-11-07). Each narrows the one above it, never widens it.

| Level | Who sets it | Where it lives | What it holds |
|---|---|---|---|
| Network (the space) | the admin, through the controller | the signed map | everything the space decides; each node gets only its own part ([the signed map](control-plane.md#the-signed-map)) |
| Node | the operator, as root | one root-owned file in the node's state directory | how this machine runs: operating settings only |
| Device | a member, through the local API | a small file the service writes, next to the node file | the member's toggles on a device-type node |

### Network level

The signed map, as designed. Each node opens only its own section (S1). Nothing here changes it.

### Node level

Operator settings, in one file (owner, 2026-11-07):

- the mode, a server's isolation, the interface, the link MTU, the DNS upstream;
- how links redial: the loss rule and the connect timeout (TP-303);
- the capability ceiling of TP-183 (after the MVP);
- the kill switch's defaults.

The file is root-owned, 0600, in the 0700 state directory; `up` refuses (exit 78) one others may read or another user owns. It holds operating settings only: nothing about members, no history (S1). `up` reads it at start. It is **`node.json`** in the state directory (TP-166), written by hand or by provisioning, never by the agent. Its keys, each optional, are `up`'s flags in snake_case:

| Key | Type | Flag | Default |
|---|---|---|---|
| `mode` | `"device"` or `"server"`; never the map's node kind (TP-111). A device runs no server's section: one whose map makes it a server carries nothing and leaves the host alone (`mode_mismatch`) | `-mode` | `"device"` |
| `isolation` | `"namespaces"` or `"container"`: a server's. `"container"` takes the container the server runs in as its one space's isolation, needing no SYS_ADMIN ([container mode](server-agent.md#container-mode)); refused outside server mode, and at the start where `/proc/sys/net` is writable or the network namespace is the host's | `-isolation` | `"namespaces"` |
| `interface` | string, a TUN name | `-interface` | the platform's |
| `link_mtu` | whole number, 756 to 65535; 0 is the default. The MTU of the network under the node's links in IPv6 terms (an IPv4 path MTU plus 20; [transports](transports.md), "MTU"): it caps this node's budget for every datagram (`udp`) link, so only what this node sends; the spec's `link_mtu` binds both ends of a link. Stream transports (`reality`) ignore it: TCP segments their packets to fit the path | `-link-mtu` | the map's for each link, else the transport's: 1460 `udp`; stream transports always 1500 |
| `log_level` | `"debug"`, `"info"`, `"warn"` or `"error"` | `-log-level` | `"info"` |
| `map_poll` | duration string, at least `"100ms"` | `-map-poll` | `"5s"` |
| `dns` | true or false | `-dns` | true |
| `dns_upstream` | list of `"IP"` or `"IP:port"` | `-dns-upstream` | a device: what the OS used; an exit: public resolvers |
| `egress_allowed` | list of prefixes | `-egress-allowed` | none |
| `kill_switch` | true or false: the device's kill switch until a member sets it | `-kill-switch` | false (PRD D4) |
| `allow_lan` | true or false: whether the kill switch lets the LAN out, until a member sets it | `-allow-lan` | false |
| `fail_closed_after_crash` | true or false: the crash posture (under the "everything" and "all but domestic" presets the kill switch's rules are in place while the connection is meant up, the toggle off, so a crash leaves them); false opts out | `-fail-closed-after-crash` | true |
| `routes` | `"all"` or `"overlay"`: what a device's route table takes into the tunnel. `"all"` is everything but what the rules send direct; `"overlay"` the other nodes' overlay addresses alone, beside another VPN that keeps the rest ([routing](routing.md#overlay-only-routes); TP-296): the rules, chains and rule preset don't apply, the OS gets the node's resolver for the space's names alone (`dns_not_protected` isn't raised), names outside the space resolve direct, the kill switch can't be on, and there is no IPv6 leak guard. Another value, `"overlay"` on a server, and `"overlay"` with `kill_switch` true are refused (exit 78) | `-routes` | `"all"` |
| `redial_on_loss` | true or false: a dialed `reality` link whose outer TCP connection keeps resending moves to a fresh connection to the same endpoint if that resends clearly less ([path-liveness](path-liveness.md#loss)); false still measures each link's resent share and shows it in the status, and never redials | `-redial-on-loss` | true |
| `redial_loss_threshold` | number, a percentage, 0.5 to 50: the share of bytes resent, in two windows of 512 KiB in a row, that makes a link lossy | `-redial-loss-threshold` | 4 |
| `redial_min_wait` | duration string, `"10s"` to `"1h"`: the wait after a loss-driven redial, doubled for each try in a row whose fresh connection was no better; after three such, an hour | `-redial-min-wait` | `"2m"` |
| `redial_max_per_hour` | whole number, 1 to 60: the most loss-driven redials a link starts in any hour | `-redial-max-per-hour` | 4 |
| `connect_timeout` | duration string, `"500ms"` to under `"6s"` (the dial's own timeout, which would leave no retry): how long one TCP connect of a `reality` dial may take before a fresh socket, from a new source port, tries again; `reality`'s alone (`udp` has no connect) | `-connect-timeout` | `"2s"` |
| `notsent_lowat` | `"auto"`, a whole number of bytes from 4096 to 4194304, or 0 for the kernel's default: the most a `reality` link's TCP connection holds not yet sent (`TCP_NOTSENT_LOWAT`: Linux; set on macOS too, where a loopback measurement showed it holding the writer back little; nothing on Windows), dialled and accepted alike, so packets queued behind a burst wait in the link's queue, where WireGuard's handshakes go first and CoDel bounds the wait ([overlay](overlay.md)), rather than in the kernel's. It adds at most its size at the path's rate to a packet's wait and doesn't limit the bytes in flight. `"auto"` sizes each link's bound from what the path layer measures of it: a quarter of its bandwidth-delay product (the highest rate written over the last 10 s × the shortest round trip in that time), 16 KiB to 4 MiB, 16 KiB until measured. Since that round trip includes the bound's own wait, and under a two-way load the far end's (its acks wait behind it), under a saturating load the bound settles near a third of the path's own round trip at the link's rate one way and a half both ways: within a step of that, from a quarter as it climbs to at most 0.6 (one-way) or 1.5 (two-way) of it after the round trip falls (and the path's round trip includes any queue at its bottleneck that never drains); below about 0.5 Mbit/s at 100 ms the 16 KiB floor holds more. A refused option keeps the kernel's own bound under `"auto"` (counted as `path.unsent_bound_refused`, logged); a fixed size refused fails the link. Each `reality` link's bound in force is its `diag`'s `unsent_bound` in `thinkpol status -json`. A fixed size serves one kind of path: 16 KiB costs about a tenth of the goodput at 100 Mbit/s and 100 ms, 128 KiB puts back most of the delay at 2 Mbit/s (TP-305). In the JSON file `"auto"` is a string and a size a number; in the environment and the flag, `auto` or the digits | `-notsent-lowat` | `"auto"` |

What says where the node's files are (`-state`, `-map`, `-api-socket`, `-api-group`) or how it is run (`-service`, `-connect`) is not in the file.

### Device level

The member's toggles on a device-type node (owner, 2026-11-07): connect-on-boot, the kill switch, allow-LAN and the rule preset (no captive-portal pause, owner, 2026-11-12). A member of the access group changes them through the local API, from the tray or the CLI, and the service stores them in a small file next to the node file. That file replaced `rules.local` (TP-166), and the first start after the change carries the stored preset over.

**Connect-on-boot is a member's toggle** (owner, 2026-11-07). The service always starts at boot, and the stored toggle decides whether it connects. Changing it needs no root, and no longer rewrites the service definition.

The file is **`device.json`** in the state directory (TP-166), 0600, written atomically by the service with every key (the kill switch's once a member set them), and by nothing else:

| Key | Type | Set by | Default |
|---|---|---|---|
| `connect_on_boot` | true or false | `thinkpol connect-on-boot on\|off` (local API `SetConnectOnBoot`) | false (PRD D5) |
| `rule_preset` | `"space"`, `"everything"` or `"all-but-domestic"` | `thinkpol rules preset` (`SetRulePreset`) | `"space"` |
| `rules` | list of the device's own rules, `"match -> action"` | not yet settable through the API | none |
| `kill_switch` | true or false; written once a member set it, until then the node's `kill_switch` holds | `thinkpol kill-switch on\|off` (`SetKillSwitch`) | the node's (false) |
| `allow_lan` | true or false; written once a member set it, until then the node's `allow_lan` holds | `thinkpol allow-lan on\|off` (`SetAllowLAN`) | the node's (false) |

The service definition runs `thinkpol up -service` and carries no setting. `service connect-on-boot` and `service install -connect-on-boot` are refused with a message naming `thinkpol connect-on-boot`; an install over a definition that still carries `THINKPOL_CONNECT_ON_BOOT` says the setting moved and is off until a member turns it on: an old definition's "on" is not carried over (owner, 2026-11-07); turn it on again with `thinkpol connect-on-boot on`. `up` refuses to start (exit 78) while `THINKPOL_CONNECT_ON_BOOT` is in its environment, which only an older definition sets: run `thinkpol service install` to replace it. The first start that finds a `rules.local` (and no `device.json`) writes its preset and rules into `device.json`, removes `rules.local` and logs it. A `device.json` that can't be read or parsed stops the node from starting, as `rules.local` did; so an older binary refuses a `device.json` holding keys it doesn't know, and a rollback needs the file removed (or the newer binary installed again).

## Precedence and narrowing

For a node setting the first source that sets it wins (owner, 2026-11-07):

1. flags on `up`;
2. the environment (`THINKPOL_*`);
3. the node file;
4. the built-in default.

A flag given its default value, or a variable set to the empty string, still counts as set (TP-166). A bad value in the node file stops `up` even when a flag or a variable overrides it: the file is the operator's, and a mistake in it is never passed over.

The levels then combine by narrowing:

- **The map can only narrow what the node allows.** A map that asks for more than the node's ceiling is refused, as the owner decided (2026-10-18), built in TP-183 (PRD Decisions, "The node's own configuration caps the map").
- **Device toggles choose within what the node and the map allow** (owner, 2026-11-07).

## File formats

- **One format, JSON,** for the node file and the device file alike (owner, 2026-11-07). Nesting is expected (TP-183's ceiling holds lists, a node that serves several spaces needs settings per space, allow-LAN takes prefixes), and one format is simpler than two. JSON has no comments, so the CLI reference lists every key and its default (TP-181).
- **An unknown key is an error** (TP-166): `up` exits with EX_CONFIG (78) and names the key, so a typo never reads as a default. So are a key given twice (encoding/json would keep the last), a key of another case (encoding/json would match it), a null (encoding/json would read it as the default: leave the key out instead), a value of the wrong type or out of range, invalid JSON, more than one object, and an empty file (`{}` is a file without settings). The same strict reading applies to `device.json`, where a mistake stops the node from starting.
- **Linux systemd drop-ins are unsupported** (owner, 2026-11-07). `diag` reports one if it finds it, since a drop-in can set `THINKPOL_*` variables behind the node file's back: `service_drop_ins.paths` lists every `thinkpol.service.d/*.conf` and `service.d/*.conf` on systemd's system unit search path, in its order (`systemctl set-property` writes under `/etc/systemd/system.control`) (TP-166), to the group too.

## When a change takes effect

| Setting | Level | Takes effect |
|---|---|---|
| rule preset | device | at once: the call returns once the node stored it and its data plane follows it; with no data plane running, once stored, for the next start (a stopped node's call is refused as `not_running`, the preset stored all the same). Until then neither `device.json` nor the status shows it, and a call given up before the node took it changes nothing. If laying it out fails, it stays stored and is retried, and the call is refused by where the failure left the router: before the router took it, the router keeps the preset it had and the status shows the new one as not enforced yet (`rule_preset_not_enforced`); after (an exit's device, or the OS routing table), the router enforces the new preset with the rest missing, and the status shows it enforced and incomplete (`rule_preset_incomplete`) |
| connect-on-boot | device | at the next boot; a start later in the same boot, and the running node, are left as they are |
| kill switch, allow-LAN | device | at once: the call returns once the node put the kill switch in place or removed it (TP-048) |
| node file settings | node | at the next start of `up` (TP-166: none is reloaded while running; SIGHUP re-reads only the map) |
| capability ceiling lowered under a running map | node | refused and reported, as TP-183 handles a map asking for more |

A binary update (`thinkpol service update`, TP-298) changes no setting: it replaces `/usr/local/bin/thinkpol`, keeps the replaced binary at `/usr/local/bin/thinkpol.previous` for `-rollback`, and restarts the agent, which reads the node file and `device.json` as any start does. It never writes `node.json`, `device.json`, the state directory, the map or the keys, so a rollback to a binary that refuses a newer `device.json` still needs the file fixed as above ([api-overview-reference.md](api-overview-reference.md#service-update)).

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
- Windows paths and ACLs for both files (M5). Proposed in [windows.md](windows.md): the binary and `wintun.dll` in `%ProgramFiles%\thinkpol\` (SYSTEM and Administrators write, checked like `BinaryPath`'s directory); state (`node.json`, `device.json`, keys, `map.bin`, `blobs\`, `crash-trace`) in `%ProgramData%\thinkpol\` and runtime records in its `run\`, both with a protected DACL for SYSTEM and Administrators only; the boot session in the volatile key `HKLM\SOFTWARE\thinkpol\Boot`; the local API at `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`.
