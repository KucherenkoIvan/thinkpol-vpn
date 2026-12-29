# thinkpol-vpn — API overview

This is everything a person or a script sees of thinkpol today: the CLI, the local API, the configuration, and the files on disk. It also lists the surface that three pre-M2 tickets plan to add and what TP-140 and TP-166 added since, and ends with a consistency review. It describes the `master` branch as built (TP-139). The command-by-command CLI and local API reference is in a second file, [API overview: reference](api-overview-reference.md), to keep each design file under 50 KB. The entry point is [DESIGN.md](../../DESIGN.md). Where this file and the code disagree, the code wins: this is a snapshot for review, not a source of truth.

**Where the examples come from.** Every example output here and in the reference was captured on 2026-10-28 from this branch, in two ways. Commands that need no running node ran inside a lab node, through `run()` in a throwaway test (`make lab-gotest`). Commands that need one ran against `thinkpol up` in a lab topology (`go test -tags lab`): the M0 space, `device-a` started with `-connect=false`, `server-1` serving, and a systemd node for `service`. Neither capture test is committed. Users: `root`; `alice`, in the `thinkpol` group; `mallory`, in neither. Ids, versions and timings are random per run. The example map uses `192.0.2.10` and `2001:db8::10` as the server's address. No output shown here names a lab address.

## Summary

**What exists** (updated 2026-11-22; the findings below are the 2026-10-28 snapshot's).

- **One binary, `thinkpol`, with 30 visible commands and three hidden ones.** There are four groups:
  - the node: `up`, `rollback`;
  - local API clients: `status`, `connect`, `disconnect`, `quit`, `spaces`, `mode`, `split-tunnel`, `exit`, `transport`, `address`, `connect-on-boot`, `kill-switch`, `local-network`, `join`, `logs`, `diag`, `report`;
  - the node owner's file: `config init|check` (TP-311), `config allow` (TP-038), `plugin add|list|remove` (TP-370);
  - the service: `start`, `service install|uninstall|update`;
  - keys for a map built by hand: `keygen`; the map itself is built with `tpol-admin` (thinkpol-admin).
  
  Plus `version`, the hidden `worker` and `gate`, and `service start-requested` (what the system runs for `start`), and the hidden `service connect-on-boot`, kept only to refuse with a message (TP-166).
- **A gRPC local API, `LocalService`, with 24 calls,** over a Unix socket in a directory that only root and the `thinkpol` group can reach. The group may call everything; `Diagnose` gives it its snapshot without the host parts, and `TailLogs` the log without its details.
- **Configuration is flags and one file, `config.json`** ([configuration](configuration.md#configjson)). Nothing is read from the environment; a member's choices live in `preferences.pb`. A lab node's `thinkpol` also reads the lab variables below. The installed service runs `thinkpol up -service` and sets nothing.
- **On-disk state:**
  - the [four places](configuration.md#four-places): `config.json`; `space/`; a device's `preferences.pb`, with its `crash-trace`; a device's cache;
  - runtime locks and records under `/run/thinkpol` (macOS: `/private/var/db/thinkpol`);
  - the API's socket directory;
  - the service unit or plist;
  - the resolver configuration the node rewrites while it runs;
  - a server's cgroups under `/sys/fs/cgroup/thinkpol`.
  
  No log files.

**Top 5 findings**, ordered by what they would cost to change once M2 builds on them (full list in [Consistency findings](#consistency-findings)):

1. **F1. Nowhere to put a setting.** There is no node config file. The service definition carries only connect-on-boot. An edited one makes `service connect-on-boot` refuse to run, and `service install` writes it over. On Linux a systemd drop-in gets past this, but thinkpol neither knows about drop-ins nor removes them. macOS has only the one plist. TP-111 assumes "the root-owned file from TP-046", which was never built. TP-048's kill-switch toggle and M2's transport settings need a home too. Suggested verdict: **change**, decide the config home before TP-111 and TP-048.
2. **F2. Three ways to change a setting.** They are flags or env on `up`, a root-only rewrite of the service definition (`service connect-on-boot`), and a local API call whose result the service stores (`rules preset`). The tray can only reach the third one. PRD D4 and D5 want tray toggles. Suggested verdict: **change**, so that member-facing toggles go through the local API.
3. **F3. Two JSON dialects.** `status -json` uses protojson defaults: lowerCamelCase, zero values left out, 64-bit numbers as strings, `CONNECTION_CONNECTED`, no schema version. `diag` is snake_case, has every field, and is versioned. Suggested verdict: **change** `status -json` to diag's form before the harness and the kill-switch tests parse it.
4. **F4. Exit codes say too little.** There are only 0, 1 and 2. A partial success exits 1: a rule preset that was stored but can't be built yet, and a connect that came up without DNS protection. "Not running" and "permission denied" are both 1. Suggested verdict: **change**, define codes for scripts.
5. **F5. Enumerated strings use four spellings.** Problems and error codes are snake_case (`no_link_up`). Presets and a route's owner are kebab-case (`all-but-domestic`, `route-table`). Skip items use spaces (`inbound link`). JSON enums are SCREAMING_CASE. TP-140, TP-141 and TP-111 each add codes. Suggested verdict: **change**, write the rule down now.

## Contents

| Section | What it covers |
|---|---|
| [CLI](api-overview-reference.md#cli) (reference file) | dispatch, help, every command with flags, an example and its errors, as of the snapshot; its exit codes are stale: today's are [TP-167's](#tp-167-exit-codes-and-the-setting-shape) |
| [Local API](api-overview-reference.md#local-api) (reference file) | the socket, the two gates, every call with its access and its shapes, refusals |
| [Configuration](#configuration) | every key, its default and where it is documented; input files; lab variables |
| [On-disk state](#on-disk-state) | every file the node, the service and `keygen` write or read |
| [Built since the snapshot](#built-since-the-snapshot) | what TP-140, TP-166, TP-111, TP-048, TP-141, TP-195, TP-167 and TP-133 added |
| [Consistency findings](#consistency-findings) | F1–F21 with suggested verdicts |
| [Verdicts (owner, 2026-11-07)](#verdicts-owner-2026-11-07) | the decided conventions: configuration levels, status versus diag, exit codes, naming |

## Configuration

### Node keys

Every setting is a key of `config.json` and has a flag named after its path, which wins over the file; without either, the space's default holds for some, else the built-in one. Without the file `up` exits 78, unless `-no-config` is given ([configuration](configuration.md#sources-and-precedence)). [Configuration](configuration.md#configjson) lists the keys; `thinkpol up -help` every flag with its default. What says where the files are or how the node is run is a flag only:

| Flag | Default | Meaning |
|---|---|---|
| `-config` | `/etc/thinkpol/config.json`; macOS `/private/etc/…` | the node owner's settings |
| `-data` | `/var/lib/thinkpol`; macOS `/private/var/lib/thinkpol` | the data directory: `space/`, `preferences.pb`, `crash-trace` |
| `-cache` | `/var/cache/thinkpol`; macOS `/private/var/db/thinkpol-cache` | a device's cache |
| `-no-config` | `false` | run on the flags over the built-in defaults, without a `config.json`; refused beside one |
| `-map` | `<data>/space/map.bin` | the map file |
| `-connect` | `true` | a device run by hand connects when it starts |
| `-service` | `false` | run as the host's service: the device's connect-on-boot and connect record decide |
| `-api-socket` (`up`), `-socket` (clients) | see [Socket and gates](api-overview-reference.md#socket-and-gates) | the local API's socket |
| `-api-group` | `thinkpol` | the group that may use it |

Variables the binary reads:

- `SUDO_USER`: `service install -user`'s default.
- `DBUS_SYSTEM_BUS_ADDRESS`: the DNS reader's bus on Linux.

### Lab variables

These are not user-facing. They are read by the lab tooling and by tests, and by a node only in a lab, where `THINKPOL_LAB=1` is set: never in normal use.

| Variable | Read by | Effect |
|---|---|---|
| `THINKPOL_LAB` | tests, `thinkpol` | set in lab nodes; tests that need root or namespaces skip without it; `thinkpol` reads the next two only with it set to 1 |
| `THINKPOL_LAB_MAP_POLL` | `thinkpol`, in a lab node only | how often the map file is checked, 100 ms to 1 h; another value stops `up`; SIGHUP still reads it at once |
| `THINKPOL_LAB_KILL_SWITCH_REAPPLY` | `thinkpol`, in a lab node only | the kill switch's re-apply period, 1 s to under 10 s, its direct destinations expiring after three periods; anything else is the defaults (10 s, 30 s) |
| `THINKPOL_LAB_KEEP` | lab | a failed test's lab stays up |
| `THINKPOL_LAB_PERF` | tests | performance gates run only with it |

All of these are documented in lab/README.md "Environment", except `THINKPOL_LAB` itself, which is documented in AGENTS.md.

## On-disk state

Paths are for Linux, with macOS in parentheses where it differs. "Node" means `thinkpol up` running as root.

### The four places

Where each is and the check on all of them: [configuration](configuration.md#four-places). Every file is root's (or the node's user's), 0600; `space/`, `seeds/` and `blobs/` are 0700.

| File | Written by | Read by |
|---|---|---|
| `/etc/thinkpol/config.json` | the node's owner: by hand, `config init` or `service install` with its flags (which never replace one), `plugin add` and `remove` | node at start, `config check`, `service install`, `rollback` |
| `<data>/space/node.key`, `space.pub` | the node's owner (from `thinkpol keygen` and `tpol-admin space keygen`) | node at start; refused if `space.key`, `recovery.key` or `link-secrets.json` sits beside them |
| `<data>/spaces/<space id>/` | node, on a device: the files of `space/` for each space that isn't active | node at start |
| `<data>/active` | node, as a member switches: the id of the space to go on in | node at start, which removes it |
| `<data>/space/map.bin` | the node's owner (`tpol-admin map build`, copied in); node: a newer map from a peer | node, polled every 5 s and on SIGHUP |
| `<data>/space/seeds/` | the node's owner, on a server that seeds lists | node |
| `<data>/preferences.pb`, `<data>/space/preferences.pb` | node, when the local API sets a choice for the device, or for the space | node at start, `rollback`; one that can't be decoded stops the node |
| `<cache>/blobs/<space id>/`, with its `index` | node, on a device: lists fetched from peers | node |
| `<data>/plugins/<transport>` | `plugin add`: a plugin's program, 0755; `.lock` beside them is its lock | node, which runs it |
| `<data>/crash-trace` | a device's `service install`, created 0600 before the service starts; then its service manager: the agent's stderr (TP-141) | node at start, which empties it once it has the trace; removed by a server's `service install` (after the stop), by `service uninstall`, and by an agent that runs as a server under a device's definition |

### Runtime directory: `/run/thinkpol` (`/private/var/db/thinkpol`)

`/run` is a tmpfs on Linux. On macOS this directory survives a reboot, and each record carries its boot session.

| File | Written by | Mode (lab) | Read by |
|---|---|---|---|
| directory | node | 0700 root | — |
| `agent.lock` | node: one agent per host | 0600 root | node, `service install`, `service uninstall`, `rollback` |
| `connect` | node, under the service: the boot's connect choice, removed after a `quit`; `rollback`, recording it down | 0600 | node at start, under `agent.lock` |
| `netcfg/<dev>-<ino>.<owner>.lock` (Linux) | node: one configurator per owner and namespace | 0600 | node |
| `netcfg/` lock and route record per owner (macOS) | node | — | node; `diag` |
| `forwarding.json` | a server's supervisor, while it turns, or has turned, forwarding on (or accept_ra it couldn't put back stays 2) | 0600 | the next supervisor, after a crash |
| `pf-guard.token` (macOS only) | node: the guard's `pfctl -E` reference | — | node; `diag` |

A server's worker gets a private tmpfs mounted at `/run/thinkpol` inside its sandbox (`internal/agent/worker/sandbox_linux.go`). Its netcfg locks go there, and nothing of the host's `/run` is visible. `service uninstall` removes locks, boot records and sockets from this directory and from the socket directory, and lists anything else it leaves.

### Local API directory: `/run/thinkpol-api` (`/private/var/db/thinkpol-api`)

`api.sock` (0660 root:`thinkpol`) and `api.lock` (0600 root) are written by the node. The directory is 0750 root:`thinkpol`. Clients connect to the socket.

### Service files

| File | Written by | Mode | Read by |
|---|---|---|---|
| `/usr/local/bin/thinkpol` | `service install`, `service update` (through the new binary's `service install`) | 0755 root | the service manager |
| `/usr/local/bin/tpol` | `service install`: a relative link to `thinkpol` beside it (Windows: `tpol.cmd`); one that is anything else stays | link | whoever types it |
| `/usr/local/bin/thinkpol.previous` | `service update`: the binary its last update or rollback replaced, kept (a hard link of the installed file) before anything is installed (TP-298) | the installed binary's file: root's, only root can write (0755 as `service install` writes it) | `service update -rollback`, which installs it and keeps the binary it replaces here |
| `/usr/local/bin/.thinkpol.update.lock` | `service update`: its lock (`flock`, exit 75 while held, by the run and by every binary it runs, which inherit it: an install outlives a killed run with the lock) and the record of the run in flight, empty when none; a symlink there is refused | 0600 root | `service update`, which settles a killed run from it; stays until `service uninstall` |
| `/usr/local/bin/.thinkpol.staged-*`, `.thinkpol.previous.aside` | `service update`, while it runs: the binary being installed (a name of its own), and the older previous while the replaced one is linked in its place | 0700 root; the older previous's | `service update`; removed when it ends, and by the next run after one killed midway |
| `/etc/systemd/system/thinkpol.service` | `service install` | 0644 | systemd; `service install` warns of one that isn't byte for byte what it writes and writes it over; `service uninstall` removes it without comparing |
| `/Library/LaunchDaemons/org.thinkpol.agent.plist` (macOS) | same | 0644 | launchd; `service install`, the same way |
| `/etc/systemd/system/thinkpol-start.socket`, `thinkpol-start@.service`; `/Library/LaunchDaemons/org.thinkpol.start.plist` (macOS) | same | 0644 | the same way; the system holds the socket, `/run/thinkpol-start.sock` or `/private/var/run/org.thinkpol.start.sock`, 0660 for the group |
| `/etc/systemd/system/thinkpol.service.d/*.conf` (Linux) | no thinkpol command: only the node's owner, by hand | — | systemd only. `diag` lists drop-ins; thinkpol never changes or removes them |
| the `thinkpol` group | `service install` | — | the local API's policy |

### Cgroups (Linux servers)

| Path | Written by | Mode | Lifetime |
|---|---|---|---|
| `/sys/fs/cgroup/thinkpol` | a server's supervisor, on cgroup v2 with the memory and pids controllers delegated | 0755 root | removed when the supervisor closes |
| `/sys/fs/cgroup/thinkpol/tp-space<slot>` | the supervisor, one per worker, named after the worker's link (`internal/agent/supervisor/cgroup_linux.go`) | 0755 root | removed when the worker stops; a crash leaves it behind, and the next supervisor reuses it (`Mkdir` accepts one that exists) |

These live in the kernel's cgroup filesystem, not on disk. They are listed because they are paths the node creates on the host. A device makes none.

### Resolver configuration the node edits

| Where | What | Lifetime |
|---|---|---|
| `/etc/resolv.conf` (Linux, when not on resolved's stub) | replaced, 0644, with the header `# thinkpol: generated while the node runs; the original below is put back when it stops.`, then the node's servers, then the original kept in `#thinkpol-original` comment lines | put back on stop, or at the next start after a crash |
| systemd-resolved (Linux) | over D-Bus, the TUN is the link for every name; nothing on disk | the connection's |
| SCDynamicStore (macOS) | the node's own service DNS key, overrides of the services' DNS, and a backup of the originals in `State:/Network/thinkpol/DNS` | in memory until reboot; put back at the next start after a crash |

### Files the node owner's commands write

| File | Written by | Mode |
|---|---|---|
| `keys/` | `keygen` | 0700 |
| `<name>.key` / `<name>.pub` | `keygen` | 0600 |
| the `diag -o` file | `diag` (written aside, then renamed; regular files only) | 0600 |

### Logs

The node writes no log file. The log goes to stderr and into an in-memory ring, which `thinkpol logs` reads (PRD S2); grpc's own log joins it. Under a device's service stderr is the crash trace (TP-141, below), and the log goes only to the ring, as it does under `up -service` whenever stderr is a regular file. Under launchd, a server's stderr goes nowhere. Under systemd, a server's stderr goes to the journal, which is on disk unless the journal is volatile. `service install` doesn't make it volatile; the admin app does (TP-038).

## Built since the snapshot

### TP-140: health counts dials that never linked

| Surface | Behaviour |
|---|---|
| health | a node the device dials is a neighbor from the start, in one of the states of [`path`](../../internal/dataplane/path/doc.go), "The state of a neighbor"; only `down` is a problem. With every neighbor down it is `no_link_up` (down), else `neighbor_down` (degraded). The code is reused: the case reads the same, no adjacent node answers |
| health | a device's resolver with no direct upstream to ask, or an OS that names no DNS server now (its previous upstreams are still asked): `dns_no_upstream` (degraded). Not raised beside `dns_upstreams_stale`: unknown upstreams aren't absent ones |
| `status`, `diag` | show them with the existing rendering; the never-linked node is listed under neighbors with no links |

Answered (F5): `no_link_up` is reused; the new code is snake_case.

**What `health: ok` covers.** The neighbor check is about the first hop only; TP-195 grades exit nodes, direct or behind it, by their WireGuard handshake.

### TP-166: connect-on-boot

Connect-on-boot is the member's toggle (`thinkpol connect-on-boot on|off`, local API `SetConnectOnBoot`), the service runs `up -service`, `service connect-on-boot` and `service install -connect-on-boot` are refused, a bad configuration exits 78, and `diag` reports systemd drop-ins. [Configuration](configuration.md) is current; the findings below are the 2026-10-28 snapshot's.

### TP-111: how a node runs is its own

| Surface | Behaviour |
|---|---|
| `config.json` `mode` or `isolation`, flags `-mode`, `-isolation` | `mode` is `tunnel` (the default under `-no-config`) or `lan`; `isolation` stands in its place on a node that runs closed off (TP-395). The map never picks how a node runs (PRD A4). Any other value exits 78 |
| a section with egress on a node without `isolation`, or relay or a listener with LAN and tunnel off there, or with LAN or tunnel on one with it | runs nothing of the map: no listener, link, relay or egress, and a node that starts so leaves the host's network alone; status shows `isolation_mismatch`, and the log says what to change in `config.json`. A new map that asks a running node for it stops its data plane, and its kill switch stays as chosen |
| `service install` | a node in a space without a `config.json` is refused (78), unless `config init`'s flags are given, with which it writes one first (TP-311) |


### TP-048: the kill switch and `local-network`

| Surface | Behaviour |
|---|---|
| `thinkpol kill-switch [on\|off]`, local API `SetKillSwitch` | no value shows it (`kill-switch: on, local network off (in place); chosen here`, the last part being whose word it is); a value sets it, stored in `preferences.pb` (`kill_switch`), in effect before the call returns; the status follows. The access group may call it; a server refuses it (`closed_off`) |
| `thinkpol local-network [on\|off]`, local API `SetAllowLocalNetwork` | the same shape for the local network (`allow_local_network`): the private subnets the device is on go direct, and pass the kill switch with link-local unicast, broadcast, and link-local and site-local multicast of both families; while the tunnel is down DNS to them doesn't (RR62) |
| `config.json` `defaults.kill_switch`, `.allow_local_network`, `fail_closed_after_crash`, and their flags | the node's until a member sets a toggle, ahead of [the space's](configuration.md#defaults-from-the-space); `fail_closed_after_crash` (default true) is the crash posture's opt-out |
| `status`, `Status.kill_switch` | `kill switch: on, local network off (in place)`, or `(held by the crash posture while the connection is meant up)`, or `(not enforced: apply_failed, retrying)` (the codes: `apply_failed`, `remove_failed`, `unsupported`), or `(not applied yet)` before the agent's first apply (`not_applied`, which the health leaves to the start); with local network on, `local network on for 192.168.1.0/24`, the subnets it sends direct now; JSON `on`, `allow_local_network`, `active`, `enforced`, `error`, `local_network_subnets` |
| health | `kill_switch_not_enforced` (degraded): putting it in place or removing it failed, or it is in place but not whole (on macOS pf skips an interface, which the agent's log names), retried at the node's next event or tick (a pf skip at the first one at least 5 s, half the 10 s re-apply period, after the attempt: at worst about 15 s later; a toggle at once); `kill_switch_unsupported` (degraded): the OS can't hold it while it should be in |

There is no captive-portal pause (owner, 2026-11-12): behind a portal the member turns the kill switch off and back on, and the tray makes the off state unmissable (TP-049; RR17). Exit codes: [TP-167](#tp-167-exit-codes-and-the-setting-shape).

### TP-362: joining by a link

| Surface | Behaviour |
|---|---|
| `thinkpol join <join link>`, local API `Join`, `WatchJoin` | asks to join ([control plane](control-plane.md#a-device-joins-by-a-link)) and shows how it goes: the join code to read out while it waits, then how it ended. The service does the work, over restarts too, so closing the command stops nothing, and `thinkpol join` alone shows it again, after it has joined too. `-lan=false`, `-tunnel=false` (not both) and `-name` say what to ask for; with the tunnel the kill switch is on once joined, unless `-kill-switch=false`. Exit 0 once joined; 1 when the join request was declined, the join link was already used or expired, or the service stopped. The access group may call it |
| `thinkpol join -cancel`, local API `StopJoin` | stops joining, and forgets any keys a crash left without a map; the join request is withdrawn if the server is reached, or else stays there until the join link ends. If the server had the request, the join link works on this machine alone from then on |
| `up` without a space | `status` says `space: none yet: thinkpol join <join link> joins one`, health `no_space`, or `joining` with a join link; `spaces` lists those the machine is in beside; `connect` and every setting but the kill switch are refused (`no_space`, 1). `kill-switch` works as in a space |
| refusals of `Join` | 64: `bad_link`, `nothing_asked`, `bad_name`. 1: `already_in_space` (the link's own space, which it names: the app offers to leave it and join anew), `config_differs` (a `config.json` without the link's transport: a join never changes one), `closed_off`; `not_joining` for `WatchJoin` without a link |
| after joining | connected; connect-on-boot stays off, as on any device, unless it was on when the app left this space to join it anew |
| `thinkpol join` in a space | takes the machine out of it as the link is accepted, and asks in no space (TP-426). What can be refused is refused before that |
| `thinkpol spaces`, `thinkpol space <name or id>`, local API `Status.spaces`, `ActivateSpace` | lists the spaces the machine is in; switches to another one, connected if it was (TP-426). A joining under way is given up. Where two spaces have one name, by the id. Refused, with nothing changed: `unknown_space`, `space_unreadable`, `closed_off`, `files_elsewhere` |
| `thinkpol leave <name or id>` of a space that isn't active | asks, unless `-yes`, and removes that space's files; nothing stops |
| `thinkpol leave`, local API `Leave` | asks, unless `-yes`, then takes the machine out of its space (TP-417): the kill switch off, disconnected, its keys, the map, the lists and the member's choices removed, those for the device only with no other space left. The service goes on without a space, and the next `join` needs no restart. It works disconnected, with no server answering, and after an admin removed the machine; the admin isn't told. Refused, with nothing changed: `closed_off`, `files_elsewhere` (started with `-map` or `-no-config`). As `Quit`: `kill_switch_not_enforced`, `host_not_restored`. The access group may call it |
| local API `MakeKeys`, `HandInFirstMap` | for the admin app, on the computer that a [space begins on](control-plane.md#a-new-space): its public keys, then its first map. In a mode by the map's switches, with the kill switch on in mode `tunnel`. The computer may be in another space, which it goes from there at once (TP-426). The access group may call both. Refused: `already_in_space` (the map's own space), `closed_off`; the map also with `map_refused`, `config_differs` |

### TP-296: mode `lan`

| Surface | Behaviour |
|---|---|
| `config.json` `mode` `"lan"` (first `routes` `"overlay"`, then mode `"network"`) | the device's route table takes the other nodes' overlay addresses alone, the links leave by the physical network, and everything else follows the OS's routing, another VPN's included ([routing](routing.md#mode-lan)). The member's `thinkpol mode` goes over it (TP-371) |
| `status`, `Status.mode` | `MODE_TUNNEL` or `MODE_LAN` (JSON `tunnel`, `lan`; unspecified on a server). The text view adds `mode: lan (only the other nodes' addresses go through the space; everything else follows the system's routing and resolves direct; the kill switch isn't applied and there is no IPv6 guard)`, and the split tunnel line says `(doesn't apply in mode lan)`; the split tunnel's (`split_tunnel_*`) and the exit nodes' (`exit_node_no_handshake`) problems aren't raised |
| `thinkpol kill-switch`, `Status.kill_switch` | the toggle is stored and shown as in mode `tunnel`, and not applied: `on` true, `active` false, no error and no health problem |
| log | the start says once that the mode is `lan` and what doesn't apply |

### TP-371: the mode and address rules

| Surface | Behaviour |
|---|---|
| `thinkpol mode [tunnel\|lan]`, local API `SetMode` | what a device takes into the tunnel, over `config.json`'s mode ([configuration](configuration.md#when-a-change-takes-effect)). 1: `no_exit` (`tunnel` where the space has no way out for this device; nothing stored), `closed_off`, `start_failed`. 64: `unknown_mode` |
| `thinkpol address [<address, prefix or site> direct\|tunnel\|block\|remove]`, local API `SetAddressRules` | alone lists the member's own rules, one `<prefix> <way>` a line, the first that matches deciding; with a prefix sets or removes its rule, ahead of those that hold it, and lists them. A site by its name as well, `AddressRule.name`, always ahead of the prefixes. The call replaces the whole list. 1: `closed_off`, `names_unsupported` (a site on a Linux before 5.2), `split_tunnel_not_enforced`, `split_tunnel_incomplete`. 64: `bad_address_rule` (neither a prefix nor a site, no action, over 1024) |
| `Status.address_rules`, `Status.space_name` | the member's own rules, not `config.json`'s; the space's name |

### TP-141: a device's crash trace

| Surface | Behaviour |
|---|---|
| file | `crash-trace` in the data directory, chosen over the runtime directory because it survives a reboot (`/run` is a tmpfs on Linux) and exists before the agent makes any directory, so the manager can open it. A device's `service install` creates it 0600 root (exclusively, not through a symlink) before the service starts. A start that finds it wider, or someone else's, fixes it and logs what it fixed; one with another link isn't read (emptied, removed, the run's stderr sent to the null device); one it can't fix, cut or empty stops the start without writing to it. Holds what the runtime writes to stderr and the error `up` exits with, never the log (which then goes only to the ring) and nothing on a clean stop. A start reads its head (64 KiB, kept in memory as valid UTF-8) and cuts the file to it; the node empties it once it has the trace, so a start that fails before keeps the trace and adds its error |
| service definition | a device's plist gets `StandardErrorPath`, its unit `StandardError=append:` (systemd 240+; an older one ignores the line and keeps no trace); a server's is unchanged. `service install` picks one by the mode the node will run in: `config.json`'s, without which it is refused (TP-311), or a device's for a machine in no space yet. An agent that runs as a server under a device's definition detaches from the file and removes it: right after reading it, before anything else can fail, unless the node is known to be a device (its `config.json` says so, or it is in no space yet), so a failing start of a server, or of a node in a space without a `config.json`, adds nothing to it |
| `diag` | `last_run`: `unreadable`, `lines` (the trace's head, line by line) and `truncated`. Root only: the group's snapshot has it unreadable, "root only", when there is one. Schema 2 at head (`localapi.SchemaVersion`) |
| `status` | `last_run_crashed` and `last_run_unreadable` (`-json`), and a `last run:` line in the text for each. No health problem: health is the node's state now, and a code would hold until the next restart |

Answered: the path (`crash-trace`), the field names (`last_run`, `last_run_crashed`, `last_run_unreadable`, F5), no problem code, and the file's size bound: its head and one run's output, never the log.

### TP-195: health grades an exit node by its WireGuard handshake

| Surface | Behaviour |
|---|---|
| health | an exit node the device routes through (the exit node of a chain its rules use), directly or behind a relay, that has left a WireGuard handshake initiation unanswered for 15 s while its first hop was up, or that only servers the member turned off lead to: `exit_node_no_handshake`. Down when the exit node of the chain carrying either address family's background (`/0`) route is unanswered (a chain has one exit node, so none of its exit nodes answers): that family's destinations no other route names are lost. The background route is the action with the most addresses in the family, which may not be the default rule's: `cidr:0.0.0.0/0 -> chain:de`, `cidr:::/0 -> chain:de`, `default -> chain:nl` puts everything through de. Degraded for any other exit node unanswered, including every exit node when the background routes go direct. Only a completed handshake clears it, even if the device goes idle. While the exit node's first hop is down only `no_link_up` or `neighbor_down` is raised, and when it comes back the 15 s start over from the first initiation sent since, never from one pending from before: an exit node sent no initiation since its first hop came up (WireGuard gave up retrying for want of traffic) isn't graded until one is, and then from that one |
| `status`, `diag` | show it with the existing rendering |

The deadline is three of WireGuard's initiations in a row, which it sends 5 s apart (REKEY_TIMEOUT) while it has traffic for the exit node, so one lost packet doesn't flip health; it is also how long WireGuard waits on a session that stopped hearing back (KEEPALIVE_TIMEOUT + REKEY_TIMEOUT). A session that dies under traffic is noticed after about 30 s: WireGuard re-initiates once it has heard nothing back for 15 s, then the deadline runs. The age of the last handshake is no test: no persistent keepalive is set, so an idle exit node's last handshake grows old on a healthy device. That is also what still reads ok: an exit node nothing was sent to, and every peer that isn't an exit node, direct or relayed (RR48). An exit node once flagged stays flagged after traffic stops, until a handshake completes: reading ok for an exit node that went silent would be the worse mistake.

### TP-167: exit codes and the setting shape

Every command exits by BSD `sysexits.h` ([verdict](#exit-codes-f4)). One table maps what a command failed with to its code, first match first (`exitCodes` in `cmd/thinkpol/exitcode.go`, then `refusals` in `refusals.go` for the local API's by code); a command returns an error, never a number. Only typed errors are matched, never an errno alone: a test fails if a local API refusal has no row there.

| Exit | When | What maps to it |
|---|---|---|
| 0 | the requested state was reached | success; `-h`, `help`; root's `diag` with no agent running, the host read without it (the snapshot is all there is to take); a `service update` that held but couldn't remove its aside copy or clear its record (a warning names what stays; the next run removes it) |
| 1 | not reached, or reached in part; a change made through the local API prints the status as it is now, then the error | `dns_not_protected` (connected, the tunnel stays up), `no_exit` (mode `tunnel` in a space with no way out for this device: nothing stored), `kill_switch_not_enforced` (a kill switch or the local network allowed toggle kept while the kill switch isn't as meant: `apply_failed`, `remove_failed`, `unsupported`, `not_applied`, the node retries), `split_tunnel_unavailable` (kept, enforced failing closed), `split_tunnel_not_enforced` (kept, the router keeps the one it had; retried), `split_tunnel_incomplete` (kept and in place, the rest of its layout retried), `closed_off`, `no_space`, `already_in_space`, `not_joining`, `config_differs`, a join that ended without joining, `start_failed`, `membership_check_failed` (asking the OS for the caller's group failed: retrying won't help until it is fixed), a `service update` that rolled back (the node as it was) or refused before it changed anything, and anything not named below, a missing output directory included |
| 64 | bad arguments | no command, an unknown command or group, a bad flag (where Go's `flag` exits 2), wrong arguments, a removed form (`service connect-on-boot`, `service install -connect-on-boot`), `unknown_split_tunnel`, `unknown_mode`, `bad_address_rule`, `bad_link`, `nothing_asked`, `bad_name` |
| 66 | a named input is missing | `ENOENT` on an input the command line names or defaults (`inputError`): `up`'s data directory or `space/`, its map, key or trust file |
| 69 | the service isn't running | `service update` that failed and couldn't put the node back as it was (the replaced binary's install failed, or its agent isn't back either: the message says where the replaced binary is); `service_down` (nothing listens at the socket), `not_running` (the service answers, its node doesn't run; a kill switch toggle or a split tunnel is kept for its next start); root's `diag` with the host read but short of the agent's snapshot: `service_not_answering` (something holds the socket and gives no snapshot within a minute), `service_restarted_during_read` (an agent answers once the host was read) |
| 75 | busy, try again | another agent holds the host (`up`, `rollback`: while the installed service runs, retrying doesn't clear it); another `service update` runs; another `plugin add` or `plugin remove` runs, or waits at its question; `membership_unknown` (the OS didn't say in time whether the caller is in the group) |
| 77 | permission denied | `permission_denied`, `root_only`; `rollback` and `service install`, `service uninstall` not run as root, and `diag` with no agent answering not run as root, which reads the host itself (`agent.NeedsRootError`, `agent.ErrDiagNeedsRoot`); a named input the caller may not read (`up`'s files as a member). An `EACCES` deep in a command is 1 |
| 79 | failed, and no window could say so, or nobody closed it in five minutes | `service install`, `service uninstall` with `-window`, which the desktop app and its setup give on Windows |
| 143 | `up -service` stopped, but not by a member's `quit`: silent, and the system starts it again unless it stopped it ([service](../../internal/agent/service/doc.go), "Quit and start") | |
| 78 | bad configuration | no `config.json` in a space (without `-no-config`), or one or a flag value `up` can't run with (`agent.ConfigError`): `up`, `config check`, `config init`, `service install` |

| Surface | Behaviour |
|---|---|
| stderr | `thinkpol <cmd>: <message>`; a local API refusal (or the client's own `service_down`, `service_not_answering`, `service_restarted_during_read`, and `start_failed`, `kill_switch_not_enforced`) ends with its code: `thinkpol connect: connected, but DNS is not protected: … the tunnel stays up (DNS set by hand on "Wi-Fi") [dns_not_protected]`, the causes in parentheses (owner, 2026-11-29: the warning names its cause; the same causes are `health.dns_causes` in `status` and `diag`, and none names a DNS server's address) |
| a change not reached | `connect`, `disconnect`, `split-tunnel`, and a setting given a value: on exit 1 the current status goes to stdout (if the service answers within 5 s), the error to stderr. Other failures print nothing to stdout |
| `kill-switch [on\|off]`, `connect-on-boot [on\|off]` (and `local-network`) | `<setting> [value]`: no value prints the setting alone (`kill-switch: off, local network off`), a value sets it and prints the status. TP-048 and TP-166 built them so; no other forms exist |

Answered (implementer, open to the owner): `closed_off` is 1, not 78 (a server isn't misconfigured; the call means nothing there). Decided in review (round 1): `membership_unknown` is 75 only for a lookup that timed out, any other failure is `membership_check_failed`, 1; a missing output directory is 1 (sysexits' 73 isn't in the table); a toggle kept while the kill switch isn't enforced is 1, for every client, since the server refuses it. `split-tunnel` on a stopped node exits 69, as a kill switch toggle does (the choice is stored for the next start).

### TP-133: `diag` without a running agent

When no agent answers, root's `diag` reads the host itself with the agent's own read-only readers and writes the same snapshot ([localapi's package doc](../../internal/agent/adapters/localapi/doc.go), "Without the agent"). The open questions, answered: the fallback is automatic (the crash it is for leaves no agent to ask for a flag's sake, and the snapshot says which it was); `agent` is `running`, `not_running`, `not_answering` or `restarted_during_read`, a new field with `status_unreadable`, schema still 2; exit 0 when no agent runs (the snapshot is all there is to take), 69 when one holds the socket and doesn't answer, a stopped one included, or one answers once the host was read (the snapshot is written, short of the agent's or no dead run's), 77 for anyone but root, 1 when the snapshot can't be written. Its fields: `agent` and `status_unreadable`, beside the reference's [`Diagnostics`](api-overview-reference.md#diagnostics).

```
$ thinkpol diag; echo $?      # as alice, no agent
thinkpol diag: no agent answered, and reading the host without it is root's: its parts name public addresses: run it as root (sudo)
77
```

## Consistency findings

Nothing here is fixed by TP-139. They are a record of the CLI as it was on 2026-10-28: the variables they name are gone (TP-310). They are ordered by what each would cost to change once M2 builds on it: most expensive first. Each finding has a suggested verdict: keep, change or drop. The owner's verdicts go into the ticket's Notes.

### F1. There is no place for a node setting except the environment and flags

The service's definition is a fixed text with one variable (`THINKPOL_CONNECT_ON_BOOT`). The `service` commands compare the unit file or plist, byte for byte, with the two texts install writes (`installed()`, `internal/agent/service/install.go:333-348`). Each command treats a definition that differs in its own way:

| Command | An edited definition |
|---|---|
| `service connect-on-boot` (showing or setting) | **refused**: "the service's definition was changed by hand: … isn't what thinkpol service install writes; install again" |
| `service install` | **written over**, after a warning: the edit is lost and connect-on-boot goes back to off unless `-connect-on-boot` says otherwise (`install.go:151`) |
| `service uninstall` | **not compared**: stopped and removed like any other (`install.go:261-308`) |

So on macOS an installed node can't keep any other setting. There is one plist and no drop-in mechanism. A key added to its `EnvironmentVariables` makes `service connect-on-boot` refuse, and the next `service install` removes it.

On Linux there is a route around the check. A systemd drop-in, `/etc/systemd/system/thinkpol.service.d/<name>.conf`, can add `Environment=` lines (`THINKPOL_DNS_UPSTREAM`, `THINKPOL_MODE`, a log level, an interface) or replace `ExecStart` with flags. The check reads only the unit file, so connect-on-boot keeps working. But no part of thinkpol handles drop-ins:

- no thinkpol command writes them, and no doc mentions them;
- `status` and `diag` don't show the settings they add;
- `service install` keeps them;
- `service uninstall` leaves them behind, so a later install picks them up without saying so;
- a drop-in that sets `THINKPOL_CONNECT_ON_BOOT` wins over the unit's line (systemd applies drop-ins after the unit), so `service connect-on-boot` then shows and sets a value that has no effect.

The lab already uses a drop-in to hold off a restart (`lab/service_test.go`). So a setting has no designed home. macOS has none at all, and on Linux the only one is a systemd mechanism that thinkpol ignores. TP-111 puts its ceiling in "the root-owned file from TP-046", which was never built. TP-048's kill-switch toggle, its an option to allow the local network and opt-out, and M2's transport settings all need a home.

- Costs after M2: every M2 setting would be invented separately.
- **Suggested verdict: change.** Decide now: one root-owned node config file, read by `up`, which the service definition points at and the exact-match check ignores, or settings the service stores, like `rules.local`. Then let TP-111 and TP-048 use it. Also decide on Linux drop-ins: either support them (`diag` shows them, uninstall removes them) or document them as unsupported.

### F2. Three ways to change a setting, and the tray can reach only one

- The node owner's settings are env or flags on `up`.
- Connect-on-boot is `service connect-on-boot`: root only, a rewrite of the definition, effective from the next boot. The local API has no call for it.
- The rule preset is `SetRulePreset`: the group may call it, the service stores it in `rules.local`, and it takes effect at once.

PRD D5 and the M5 tray need a connect-on-boot toggle. D4 needs a kill-switch toggle, and D8 needs the CLI to cover everything the tray does. Only the third path works for an unprivileged tray.

- **Suggested verdict: change.** Settings a member toggles (connect-on-boot, the kill switch, `local-network`) go through the local API and are stored by the service, as the rule preset is. Settings a node's owner sets go to F1's home.

### F3. `status -json` and `diag` speak different JSON

| | `status -json` | `diag` |
|---|---|---|
| field names | lowerCamelCase (`spaceId`, `mapVersion`) | snake_case (`space_id`, `map_version`) |
| zero values | left out (`removed: false` is absent) | always present |
| schema version | none ("not the contract", localapi doc) | `schema_version: 1` |
| whitespace | protojson inserts random extra spaces so that output isn't byte-stable | same |

Both spell 64-bit numbers as strings (`"mapVersion": "1793188210"`) and enums as `CONNECTION_CONNECTED`, while the text view says `connected`. The same `Status` appears in both, spelled two ways.

- The device harness (TP-082), lab verdicts and later the tray will parse `status -json`.
- **Suggested verdict: change.** Make `status -json` use diag's options (proto names, every field), and call it the `Status` part of the v1 contract. Keep protojson's enum and int64 spelling, but write it down.

### F4. Exit codes: only 0, 1 and 2, and a partial success is 1

- `rules preset everything` stores and enforces the preset (failing closed), yet exits 1 with an error.
- `connect` that comes up without DNS protection exits 1 and prints no status, though the tunnel is up.
- "Not running", "permission denied", "runs closed off" and a real failure are all 1. A script can tell them apart only by parsing stderr prose, and the CLI never shows the machine code (`closed_off`).
- `service uninstall` with nothing installed exits 0.
- TP-133 adds a "fell back" case. The kill-switch and harness scripts will branch on these.
- **Suggested verdict: change.** Define a small table: for example 0 done, 1 failed, 2 usage, 3 not running, 4 permission denied, 5 done with a warning (print the status, put the warning on stderr). Or keep 0/1/2, make partial successes exit 0 with a warning on stderr, and put the machine code in the message.

### F5. Enumerated strings use four spellings

| Spelling | Where |
|---|---|
| snake_case | health problems (`no_link_up`, `worker_restarted`), refusal codes (`closed_off`), uplink errors, Apply steps (`route_table`), counters (`route_table.routes`) |
| kebab-case | rule presets (`all-but-domestic`), a route's owner in `diag` (`route-table`), flags |
| words with spaces | a skipped item (`inbound link`), the text renderings |
| SCREAMING_CASE | proto enums in JSON (`HEALTH_LEVEL_OK`) |

The same thing appears as `route_table` (a step), `route-table` (an owner) and `route table` (text).

- TP-140, TP-141 and TP-111 add codes, and TP-048 will add more.
- **Suggested verdict: change.** One rule: snake_case for every machine code and enumerated value. Presets and flags are typed by people and stay kebab-case. Rename `route-table` (the owner) and `inbound link` before more readers depend on them.

### F6. Command shapes: getters, setters, verbs and nouns are mixed

- Verbs: `connect`, `disconnect`, `up`, `install`. Nouns: `status`, `spaces`, `logs`, `diag`.
- `up` has no `down`: you stop it with a signal or the service manager.
- `service connect-on-boot [on|off]` shows the value without an argument and sets it with one. `rules preset <name>` only sets, and its value is read through `status`.
- The kill switch will need a third shape unless one is chosen.
- `spaces` lists, but nothing switches (D9 is M5).
- **Suggested verdict: change (small).** Adopt "`<setting> [value]`: no value shows it" for every setting (`rules preset` with no argument prints the current preset), and use the same shape for the kill switch. Keep the verb and noun commands as they are.

### F7. Flag spelling

- One socket has two names: `up -api-socket` and the clients' `-socket`. One variable feeds both.
- Output files: `diag -o` but `dev … -out`.
- Single letters only on `logs` (`-n`, `-f`) and `diag` (`-o`).
- Three boolean styles: Go booleans (`-connect`, `-dns`, `-json`), an on/off string flag (`up -connect-on-boot on|off`, `service install -connect-on-boot on|off`), and a positional argument (`service connect-on-boot on`).
- In `up -h`, every flag's type shows as `value` (go-kernel's binder). Elsewhere it shows `string`, `int` or `duration`, and string defaults are quoted on clients and unquoted on `up`.
- **Suggested verdict: change** before the kill-switch flags. Pick on/off strings or booleans for toggles, rename `diag -o` to `-out` (keeping `-o` as an alias), and make the socket one name, `-socket` everywhere, or `-api-socket` everywhere.

### F8. Settings that a member sets need root, while connect doesn't

Alice, in the group, may connect, disconnect and change the rule preset. She may not set connect-on-boot: "the service is the host's: run it as root (sudo)". PRD D5 is a member's toggle.

- **Suggested verdict: change**, together with F2.

### F9. `permission denied: only root may do that` is shown for any refused call

The refusal's client message is fixed text, whatever the call. On macOS, before TP-094, the per-call check sees only the groups a process got at login, and only the first 16 of them (`LOCAL_PEERCRED`, `peercred_darwin.go:24`). So a member who was added since their login, or whose `thinkpol` group is past the first 16, gets through the directory gate and is then refused every call, `status` included. They are told "only root may do that", which is false and points the wrong way. TP-094's device evidence shows this happening in practice.

- **Suggested verdict: change.** Word the message per call ("the log is root's only"), or make it generic ("your user may not do that: …").

### F10. Usage errors don't say what was wrong

`logs -n 0`, `service install -connect-on-boot maybe`, `service connect-on-boot maybe`, `rules preset` without an argument and `worker` without `-space` print only the synopsis. `up -mode bogus`, though, says `mode "bogus": want device or server`. Its message also carries the go-kernel prefix `config: validation:`.

- **Suggested verdict: change (cheap).** Print one line of why before the synopsis, and drop the prefix.

### F11. `help` goes to stdout and `<cmd> -h` goes to stderr

Both exit 0. `thinkpol help | less` works, but `thinkpol status -h | less` doesn't.

- **Suggested verdict: change (cheap).** Write asked-for help to stdout, and keep usage errors on stderr.

### F12. Output formats: only `status` has a machine form

`connect`, `disconnect` and `rules preset` print the status but take no `-json`. Neither do `spaces`, `logs` and `service connect-on-boot`. `diag` has no human form.

- **Suggested verdict: change (small).** Add `-json` to every command that prints a `Status` or a list, using F3's form. `diag` stays JSON only.

### F13. The CLI and the API differ in small ways

- `WatchStatus` clamps an interval below 250ms without saying so. `-interval 10ms` silently means 250ms.
- `TailLogs` treats `lines: 0` as 100. `logs -n 0` is a usage error.
- The CLI accepts a relative `-socket`. The server requires an absolute path.
- The API returns codes. The CLI shows only prose (see F4).
- `Connect` with `dns_not_protected` returns an error and no status, so a client can't show the state it reached.
- **Suggested verdict: keep, with one change:** `Connect` and `SetRulePreset` return the status together with the warning, so that clients can show both.

### F14. Docs and code disagree

- There is no user-facing CLI reference: README shows only `version`, and the runbook covers the dev and service commands. This file is the first complete list.
- Node keys missing from the docs. Method: every tracked `.md` outside `tickets/` (this overview and its reference left out) and every package `doc.go` was searched for `THINKPOL_<KEY>` and for `-<flag>` as a whole word.
  - By env name, 9 of the 14 keys appear in no doc: `THINKPOL_STATE_DIR`, `THINKPOL_MAP`, `THINKPOL_INTERFACE`, `THINKPOL_LINK_MTU`, `THINKPOL_API_SOCKET`, `THINKPOL_API_GROUP`, `THINKPOL_DNS`, `THINKPOL_DNS_UPSTREAM`, `THINKPOL_EGRESS_ALLOWED`. Six of them are documented under their flag only (the table in [Node keys](#node-keys)).
  - Counting a key as documented when either its env name or its flag appears, 3 keys appear nowhere but their flag help: `-interface` (`THINKPOL_INTERFACE`), `-link-mtu` (`THINKPOL_LINK_MTU`) and `-dns` (`THINKPOL_DNS`).
- `up -log-level`'s help says "logs go to stderr only", but the same lines go to the ring that `thinkpol logs` reads.
- `diag`'s summary, "(root's names entry and other public addresses)", is hard to read.
- TP-139's own inventory puts the connect record (`connect`) in the state directory. It is in `/run/thinkpol` (macOS `/private/var/db/thinkpol`), next to the host lock.
- **Suggested verdict: change (docs only).** Mark planned packages as planned in DESIGN.md, fix the two help texts, and link this file from the README as the CLI reference until one exists.

### F15. PRD S2 and the systemd journal

Under systemd the agent's stderr goes to the journal, which is on disk unless volatile. `service install` doesn't change that: S2 gives it to the admin app, which sets it on a machine it sets up (TP-038). TP-141 adds a deliberate on-disk exception for devices.

- **Suggested verdict: keep** . The gap closed with TP-038.

### F16. Status rendering nits

- `re-applied 1 times`.
- On a server, `uplink:` lines up with the workers' columns and lands far to the right.
- Two `udp` public listeners (IPv4 and IPv6) look the same.
- `health: ok` with a peer at `no path yet` (TP-140's case for exit nodes; for a device peer it's expected).
- **Suggested verdict: change (cheap)** for the first three. The fourth is TP-140's, built: a first hop that never linked is `no_link_up` or `neighbor_down`; an exit node, direct or behind a relay, that leaves WireGuard's initiations unanswered is `exit_node_no_handshake` (TP-195), down for the exit node carrying a background route and degraded for another, and stays so until a handshake completes; an exit node nothing was sent to still reads ok (RR48).

### F17. `service uninstall` with nothing installed

It exits 0 and says "the group thinkpol stays", even when there is no group.

- **Suggested verdict: keep** the exit 0, because uninstall is idempotent. **Change** the line so it is printed only when the group exists.

### F18. `worker` reads the node's whole config

The hidden `worker` runs `agent.LoadConfig()`, which reads every `THINKPOL_*` variable, but it uses only the log level.

- **Suggested verdict: keep.** It is harmless while validation is deferred, and TP-145 moves env reads to the composition root anyway.

### F19. `tpol-admin lists build -only kz` says "(it has 0 others)"

The count is that of the requested lists it found, not of the source's lists. The source in the example has three.

- **Suggested verdict: change** (a one-line bug).

### F20. `rules.local` is 0644 and the blobs are 0600

`rules.local` reveals the member's routing choice. It is safe only because the state directory is expected to be 0700, but `state.go` checks that the directory is not *writable* by others, not that it is unreadable.

- **Suggested verdict: change (cheap).** Write it 0600, like the other private files.

### F21. The planned surface repeats today's open choices

Each of the four planned tickets needs a code, a path or a flag name that F1, F4, F5 and F7 would decide:

- TP-111: the ceiling file, the problem code, and the change of `-mode`'s default from `auto` to `device`;
- TP-141: the trace file's path, its `diag` field and its problem code;
- TP-133: the new `agent` field, and automatic versus explicit fallback;
- TP-140: reuse `no_link_up` or add codes (answered and built: `no_link_up` is reused, `dns_no_upstream` is new).

- **Suggested verdict: change.** Settle F1, F4, F5 and F7 in the owner's session, then write the answers into those four tickets before they start.

## Verdicts (owner, 2026-11-07)

The owner's session on the findings above. The findings stay as they were found: they are the record. This section states the conventions decided, and TP-139's Notes give one line per finding with the ticket it went to. Configuration's design is in [configuration](configuration.md).

### Configuration (F1, F2, F8)

- **Three levels.** Network: the signed map, each node getting only its own part. Node: its owner's settings (mode, interface, MTU, DNS upstream, TP-111's capability ceiling, kill-switch defaults) in one root-owned file in the state directory, 0600 in a 0700 directory, operating settings only, read by `up`. Device: a member's toggles on a device (connect-on-boot, kill switch, `local-network`, rule preset), changed through the local API by a member of the access group and stored by the service in a small file next to the node file, replacing `rules.local`.
- **Precedence:** flags, then env, then the node file, then defaults (since TP-310: flags, `config.json`, defaults; [configuration](configuration.md#sources-and-precedence)). The map can only narrow what the node allows; device toggles choose within what the node and the map allow.
- **Connect-on-boot** is a member's toggle: the service always starts at boot, and the stored toggle decides whether it connects. No root needed.
- **File format:** JSON, one format for both files (owner, 2026-11-07; this revises the session's first answer, `key = value` lines, because nesting is expected).
- **Linux systemd drop-ins** are unsupported; `diag` reports one if present.
- **Keys** stay as designed. Rotating a node's keys, revoking a seized node through the map, and later sealing device keys in the OS keystore are documented now and built after the concept is proven; ephemeral nodes stay after the MVP ([security](security.md#node-safety)).
- Node groups carrying settings: not for now ([configuration](configuration.md#defaults-from-the-space)).

### `status` and `diag` (F3, F12)

- **`status`** prints the service's local state: interface, spaces, links and their state, health, toggles. Fast, with no network access.
- **`diag`** diagnoses deeper and reaches over the network: DNS through the tunnel, peers, path MTU, a leak check, the guard. Its report reveals no private information, so it can be shared. It includes a status snapshot as one section rather than computing the same thing a second way.
- **Machine output:** one convention for both: snake_case field names, every field, `schema_version`. Opt-in with `-json`, which every command that prints a status or a list gets. Human output stays text.
- After the MVP, to be decided: user-defined diag scripts over an SDK.

### Exit codes (F4)

BSD `sysexits.h`. Anything short of the requested state is not 0.

| Code | Name | When |
|---|---|---|
| 0 | — | success: the requested state was reached |
| 1 | — | failure: not reached, even when it failed closed; the status is still printed |
| 64 | EX_USAGE | bad arguments; Go's flag default of 2 maps to 64 |
| 66 | EX_NOINPUT | a named input, such as a map or a file, is missing |
| 69 | EX_UNAVAILABLE | the service isn't running (or, after a failed `service update`, isn't back as it was) |
| 75 | EX_TEMPFAIL | busy, try again (e.g. the host lock is held) |
| 77 | EX_NOPERM | permission denied |
| 78 | EX_CONFIG | bad configuration |
| 79 | — | Windows: failed, and no window could say so (`-window`) |

For example, `connect` that comes up without DNS protection exits 1, prints the status, and names the machine code on stderr.

### Naming (F5, F6, F7)

Easy to redesign later, in the owner's words.

- **Machine codes and enumerated values** are snake_case everywhere (`route_table`, `inbound_link`). Human text uses words. What people type, values and flags, is kebab-case.
- **Every setting has the shape `<setting> [value]`:** no value shows it, a value sets it (`split-tunnel off`, `kill-switch on`).
- **Toggles take `on|off`.** Plain booleans only for output switches (`-json`, `-f`).
- **One socket flag, `-socket`, everywhere**; `up` keeps `-api-socket` as an alias. **`-out` everywhere**, with `-o` kept as an alias.

### The other findings (F9–F21)

The suggested verdicts stand: the orchestrator proposed them and the owner didn't object. F13 keep, but `Connect` and `SetRulePreset` return the status together with the warning. F15 keep. F17 keep exit 0, and print the group line only when the group exists. F18 keep. All others change as suggested. F21 is settled by the above; the answers are written into TP-111, TP-141, TP-133 and TP-140.
