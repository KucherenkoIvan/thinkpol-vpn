# Commands, local API and files

What a person or a script sees of thinkpol: the commands, their exit codes, the JSON they print, the calls of the local API, and every file on the machine. `thinkpol help` lists the commands, `thinkpol <command> -h` a command's flags and their defaults. The settings are in [configuration](configuration.md).

There is no promise yet that any of this stays as it is: an update may change a command or a format.

## Commands

| For | Commands |
|---|---|
| running a node | `up`, `rollback` |
| the service | `start`, `service install`, `service update`, `service uninstall` |
| connecting | `status`, `connect`, `disconnect`, `quit` |
| spaces | `join`, `spaces`, `space`, `leave` |
| a member's choices | `mode`, `split-tunnel`, `exit`, `transport`, `address`, `connect-on-boot`, `kill-switch`, `local-network` |
| finding out what is wrong | `logs`, `report`, `diag` |
| the node owner's file | `config init`, `config check`, `config allow` |
| transports of your own | `plugin add`, `plugin list`, `plugin remove` |
| keys, for a map built by hand | `keygen`, `node keys`; on Windows `prepare` puts them and the map in place |
| a server's disguise | `camouflage check` |
| | `version` |

`thinkpol` also starts itself as `worker`, `gate`, `outlet` and `run-program`, and the system runs `service start-requested` when a member uses `start`. They aren't for typing. `tpol` is short for `thinkpol`.

- **Who may run what.** Commands that change the machine (`up`, `rollback`, `service …`, `plugin add` and `remove`, writing `config.json`) need root, or an administrator on Windows. The others ask the running service over the local API: root and the members of the `thinkpol` group may.
- **Settings** have one shape, `<setting> [value]`: without a value the command prints the setting, with one it sets it and prints the status.
- **Names.** What a person types is in kebab-case (`domestic-direct`), what a program reads in snake_case (`no_link_up`).
- **Help** that was asked for goes to stdout, a usage error to stderr. An error is `thinkpol <command>: <message>`, and one that the service gave ends with its code: `… [dns_not_protected]`.
- **Signals.** `up` stops on SIGINT or SIGTERM, a second one forces it, and SIGHUP makes it read the map file at once.

## Exit codes

BSD's `sysexits.h`. Anything short of what was asked for isn't 0. The table that decides is in `cmd/thinkpol/exitcode.go`, the local API's part of it in `refusals.go`.

| Code | When |
|---|---|
| 0 | done. Also `diag`, run by root, with no service running: it reads the machine itself |
| 1 | not done, or only in part. After `connect`, `disconnect` and a setting the status is still printed. Examples: connected but DNS isn't protected (`dns_not_protected`); a setting is kept but not in force yet (`kill_switch_not_enforced`, `split_tunnel_unavailable`); an update that was rolled back |
| 64 | bad arguments |
| 66 | a file the command line names, or the node's own keys or map, isn't there |
| 69 | the service isn't running or doesn't answer; or, after a failed `service update`, it isn't back as it was |
| 75 | busy, try again: another thinkpol process holds the machine, or another update runs |
| 77 | not allowed: needs root, or membership of the group |
| 78 | `up` can't run with this configuration, or a node in a space has no `config.json` |
| 79 | Windows, with `-window`: it failed, and no window could say so |
| 143 | `up -service` was stopped, but not by a member's `quit`, so the system starts it again |

## JSON

`status -json` and `diag` print JSON in one convention:

- the field names of the local API's messages in snake_case, every field present, unset ones as their zero value or `null`;
- enumerated values in lower snake_case (`running`), 64-bit numbers as strings, times in RFC 3339 UTC, durations in seconds (`"0.027600s"`);
- `schema_version`, raised when a field is removed, renamed or changes its meaning, not when one is added;
- `status -json -watch` prints one object per line.

Package [`localapi`](../../internal/agent/adapters/localapi/doc.go), "JSON", has the details and what each version changed.

## Status

```
$ thinkpol status
connection:       running
reach:            2 of 2 entry nodes, via relay-1
health:           ok
space:            00112233445566778899aabbccddeeff, map version 1700000000
version:          dev
split tunnel:     space
connect-on-boot:  off
kill switch:      off, local network off
links:
  relay-1  up 3m4s  rtt 27.6ms  reality
  relay-2  up 3m4s  rtt 31.4ms  reality (degraded: loss), udp (standby)
peers:
  relay-1  100.64.0.1 fd00:1:2::1  direct          handshake 3s ago   rx 220 B    tx 276 B
  relay-2  100.64.0.2 fd00:1:2::2  no path in use  no handshake       rx 0 B      tx 0 B
  exit-1   100.64.0.3 fd00:1:2::3  via relay-1     handshake 42s ago  rx 5.0 MiB  tx 700.0 KiB
dropped:   router.foreign_source 1
```

`connection` says what the node itself does, whether or not anybody answers:

| | |
|---|---|
| `stopped` | off on purpose |
| `starting`, `running` | on its way up; up |
| `retrying` | a start failed, or a server serves none of its listeners; it is tried again |
| `removed` | the map has no place for this node; it starts once a map has one |
| `serving` | a node that only serves |

`reach` says how many of the nodes this device links to itself answer, and which one carries the internet traffic. A server knows other nodes by their ids alone and prints those. More lines come when there is something to say: a last run that crashed, maps refused, entries of the map that weren't applied. The status holds no public address, key or secret.

### Health

`ok`, `degraded` or `down`, with codes for the reasons:

| Code | Means |
|---|---|
| `no_space`, `joining` | the machine is in no space, or on its way into one |
| `stopped`, `starting`, `retrying`, `removed_from_space` | as `connection` above |
| `isolation_mismatch` | the map asks for relaying, exiting or listening on a node that doesn't run closed off, or for a member's traffic on one that does. The node runs nothing of the map |
| `transport_not_allowed`, `switch_not_allowed` | the map wants what `config.json` doesn't list, so it isn't used |
| `linux_only`, `default_not_usable` | the map wants what this system can't do |
| `transport_plugin_down` | a plugin doesn't run, and is started again |
| `apply_failed`, `entries_skipped` | part of the map couldn't be laid out, or used |
| `no_link_up`, `neighbor_down` | none, or not all, of the nodes this one links to answer |
| `exit_node_no_handshake` | an exit node in use has left WireGuard's handshake unanswered for 15 s. Down if the internet traffic goes by it, degraded otherwise. An exit node that nothing was sent to isn't judged |
| `worker_down`, `worker_restarted`, `links_refused` | on a server: its space's process, or its public ports |
| `egress_interface_down` | the interface that members' traffic should leave by is gone, so they have no internet |
| `split_tunnel_unavailable` | the space has no exit or no domestic list for it. Nothing leaves |
| `split_tunnel_not_enforced`, `split_tunnel_incomplete` | laying it out failed and is tried again |
| `rule_chain_unavailable` | a rule names an exit that this device can't use. What the rule matches is blocked |
| `route_table_not_enforced` | the system's routes aren't as they should be: traffic may go around the tunnel |
| `policy_rules_ahead`, `overlay_routes_ahead` | another program's routes come first and may take traffic around the tunnel |
| `route_records_corrupt` | macOS: routes are left that no record explains |
| `ipv6_guard_not_enforced`, `ipv6_guard_unsupported` | IPv6 of programs that pick their own interface may go around the tunnel |
| `kill_switch_not_enforced`, `kill_switch_unsupported` | the kill switch isn't as it should be |
| `dns_not_protected` | names may be looked up outside the tunnel; `dns_causes` says why |
| `dns_no_upstream`, `dns_upstreams_stale`, `dns_upstream_refused`, `dns_no_answer` | names may not resolve |
| `space_names_not_resolved` | mode `lan`: the space's own names may not resolve |

Codes may be added. Two things that look like a fault and aren't: a server doesn't count a device that is off, and an idle exit node keeps an old handshake.

## Local API

The gRPC service `thinkpol.localapi.v1.LocalService`. [`localapi.proto`](../../proto/thinkpol/localapi/v1/localapi.proto) documents each call with its refusals, package [`localapi`](../../internal/agent/adapters/localapi/doc.go) who may call it, and [apisocket](../../apisocket/doc.go) connects to it from Go. [Desktop client](desktop-client.md#the-local-api) says how an app uses it.

| | Linux | macOS | Windows |
|---|---|---|---|
| Socket | `/run/thinkpol-api/api.sock` | `/private/var/db/thinkpol-api/api.sock` | the pipe `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api` |
| Who reaches it | root and the `thinkpol` group | the same | administrators and the `thinkpol` group |

| Calls | For |
|---|---|
| `GetStatus`, `WatchStatus`, `Refresh` | how the node is; asking its links now |
| `Connect`, `Disconnect`, `Quit` | the connection, and ending the service |
| `SetMode`, `SetSplitTunnel`, `SetExit`, `SetTransports`, `SetAddressRules`, `SetApps`, `SetConnectOnBoot`, `SetKillSwitch`, `SetAllowLocalNetwork` | a member's choices |
| `Join`, `WatchJoin`, `StopJoin`, `ActivateSpace`, `Leave` | getting into a space, switching, and leaving |
| `TailLogs`, `Diagnose` | the log and a snapshot of what thinkpol changed on the machine |
| `MakeKeys`, `HandInFirstMap`, `HandInMap`, `WatchServers` | the admin app's, on the admin's own computer |

Root and the group may make every call. `TailLogs` and `Diagnose` leave out for the group what names public addresses. At most 32 connections are served, with 16 calls each.

A refusal is a gRPC status whose message is a code, such as `closed_off` or `unknown_space`, with the same code and its details in an `ErrorInfo`.

## Files

`<data>`, `<cache>` and `config.json` are the [four places](configuration.md#four-places):

| | Linux | macOS | Windows |
|---|---|---|---|
| settings | `/etc/thinkpol/config.json` | `/private/etc/thinkpol/config.json` | `%ProgramData%\thinkpol\config.json` |
| `<data>` | `/var/lib/thinkpol` | `/private/var/lib/thinkpol` | `%ProgramData%\thinkpol` |
| `<cache>` | `/var/cache/thinkpol` | `/private/var/db/thinkpol-cache` | `%ProgramData%\thinkpol\cache` |

Everything in them is root's and closed to everybody else (files 0600, directories 0700), but for the plugins' programs, which run as another user.

| File | What | Written by |
|---|---|---|
| `config.json` | the node owner's settings | its owner, `config init`, `config allow`, `service install`, `plugin` |
| `<data>/space/node.key`, `space.pub` | the node's private keys, and the space's public ones | joining, `node keys`, or a person |
| `<data>/space/map.bin` | the newest map the node has | the service; a person who runs a space by hand |
| `<data>/space/seeds/` | lists that a server hands out | a person |
| `<data>/space/preferences.pb`, `<data>/preferences.pb` | a member's choices for the space, and for the device | the service |
| `<data>/space/p2p.json` | how direct links were last reached: addresses at home, ports and a secret, used for a day | the service |
| `<data>/spaces/<space id>/`, `<data>/active` | the same files of a space that isn't active, and which one is to be | the service |
| `<data>/join.json`, `join-stopped.json` | a joining that isn't finished: the link, and the keys made for it | `join`, the service |
| `<data>/left/` | a space that the machine has left, for the seconds until its files are removed | the service |
| `<data>/plugins/` | the plugins' programs | `plugin add` |
| `<data>/crash-trace` | on a device: what the last run left when it crashed. Never the log | the system's service manager |
| `<cache>/blobs/<space id>/` | lists fetched from servers | the service |

**The log** is kept in memory. `thinkpol logs` reads it, and no file holds it. In container mode nothing of it goes to stderr, which Docker keeps in a file: only the error that `thinkpol up` ends with and a crash do. On a server under systemd, stderr goes to the system's journal too, which is on disk unless it is set to stay in memory ([running a space by hand](../runbook-by-hand.md#what-lives-where) says how).

While it runs, in `/run/thinkpol` (macOS `/private/var/db/thinkpol`):

| File | What |
|---|---|
| `agent.lock` | one thinkpol per machine |
| `connect` | whether the member left the device connected, for this boot |
| `netcfg/` | locks, and on macOS a record of the routes |
| `forwarding.json` | on a server: what to put back when forwarding is turned off |
| `pf-guard.token`, `pf-killswitch.token` | macOS: thinkpol's hold on the packet filter |

What `service install` writes:

| File | |
|---|---|
| `/usr/local/bin/thinkpol`, `tpol` | the program and its short name (Windows: `%ProgramFiles%\thinkpol`) |
| `/usr/local/bin/thinkpol.previous`, `.thinkpol.*` | the program that the last update replaced, and the updates' own files |
| `/etc/systemd/system/thinkpol.service`, `thinkpol-start.socket`, `thinkpol-start@.service` | Linux |
| `/Library/LaunchDaemons/org.thinkpol.agent.plist`, `org.thinkpol.start.plist` | macOS |
| the group `thinkpol` | who may use the local API. `service uninstall` leaves it, and the node's keys and settings |

What it changes of the system's while it runs, and puts back:

| | |
|---|---|
| DNS | Linux: systemd-resolved, or `/etc/resolv.conf` with the original kept in it. macOS: the dynamic store, with a copy in `State:/Network/thinkpol/DNS`. Windows: see [Windows](windows.md#dns) |
| routes | see [routing](routing.md) |
| the firewall | Linux: the nftables tables `thinkpol-guard` and `thinkpol-killswitch`, on a server `thinkpol-supervisor` and `thinkpol-supervisor-arp`. macOS: pf anchors under `com.apple`. Windows: see [Windows](windows.md) |
| cgroups | on a server `/sys/fs/cgroup/thinkpol` |

After a crash or a stop the kill switch stays, on purpose. `thinkpol rollback`, run by root, removes everything that a dead thinkpol left and says part by part what it found.

## Environment

thinkpol takes no settings from the environment. `service install` reads `SUDO_USER` to know whom to add to the group. The lab's variables are in the [lab's own page](../../lab/README.md#environment), and `thinkpol` reads them only there.
