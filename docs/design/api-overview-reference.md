# thinkpol-vpn — API overview: CLI and local API reference

> **Since this snapshot:** every setting is `config.json`'s or a flag's, and no environment variable is read (TP-310), and `config init` and `config check` are new and a `config.json` is required (TP-311; [`up`](#up), [`config init`](#config-init) and [`config check`](#config-check) below are current); a node's files are in [four places](configuration.md#four-places), and `split-tunnel` replaced `rules preset` (TP-313; the names below are current, the captured outputs' other lines aren't); connect-on-boot is the member's toggle (`connect-on-boot on|off`, `SetConnectOnBoot`), the service runs `up -service` and sets no variable, old connect-on-boot forms are refused, `diag` reports systemd drop-ins and (TP-133) [works with no agent](api-overview.md#tp-133-diag-without-a-running-agent), and (TP-167) [exit codes](api-overview.md#tp-167-exit-codes-and-the-setting-shape) are sysexits; `join` and its three calls are new ([TP-362](api-overview.md#tp-362-joining-by-a-link)). [Configuration](configuration.md) is current; what follows is not updated.

The CLI and local API half of the [API overview](api-overview.md) (TP-139), split out to keep each file under the design docs' 50 KB limit. The overview has the summary, the configuration, the on-disk state, the planned surface and the consistency findings (`Fn` below). Where the examples come from: [API overview](api-overview.md), first paragraphs. As there, the code wins where this file disagrees with it.

## CLI

### Dispatch, help and exit codes

Commands are registered one per file in `cmd/thinkpol/` with a space-separated path (`cmd/thinkpol/cli.go`). A group (`config`, `service`) is never a command itself: naming one lists its commands. Flags are Go's `flag` package: a single dash (`-json`; `--json` works too), placed after the command path.

| Invocation | Prints | To | Exit |
|---|---|---|---|
| `thinkpol` (no arguments) | the command list | stderr | 2 |
| `thinkpol help`, `-h`, `-help`, `--help` | the command list | stdout | 0 |
| `thinkpol <group>` (e.g. `service`) | that group's commands | stderr | 2 |
| `thinkpol <group> help` | that group's commands | stdout | 0 |
| `thinkpol nope`, `thinkpol service nope` | `thinkpol: unknown command "service nope"`, then the list | stderr | 2 |
| `thinkpol <cmd> -h` | synopsis, summary, flags with defaults | stderr | 0 |
| a bad flag | `flag provided but not defined: -bogus`, then synopsis and flags | stderr | 2 |
| wrong arguments | synopsis and summary only, no reason | stderr | 2 |
| any other failure | `thinkpol <cmd>: <message>` | stderr | 1 |
| success | the command's output | stdout | 0 |

The command list (`thinkpol help`):

```
usage: thinkpol <command> [arguments]

commands:
  address                  list this device's own rules for addresses, or change one
  connect                  connect this device: bring its data plane up on the latest map
  diag                     print a JSON snapshot of what the node changed on the host (root's names entry and other public addresses)
  disconnect               disconnect this device: take its data plane down (the service keeps running)
  keygen                   make nodes' keys, for a map built by hand
  leave                    take this machine out of a space, after asking: its keys, the map and your choices there are removed. Out of the active one, or without a name, the kill switch goes off too, and the service waits for thinkpol join or thinkpol space. The admin isn't told
  mode                     show or set what goes through the space: the internet too (tunnel), or only what goes to its nodes (lan)
  logs                     print the running node's in-memory log (whole to root only: the group's has no debug lines and no addresses)
  quit                     turn the kill switch off, disconnect this device and end the service, with traffic going direct; it stays down until thinkpol start or the machine's restart
  report                   print what to send to whoever helps you: the status, a joining, the log; no keys, join links or public addresses. With -save it goes to a file on the desktop, whose path is printed
  rollback                 after an agent died: remove what it left on this host (routes, leak guard, DNS changes, the kill switch) and record this boot disconnected; as root, refused (exit 75) while another thinkpol process holds the host
  service connect-on-boot  show or set whether the service connects this device at boot (off by default); setting it needs root
  service install          run this node as a service (systemd, launchd), started at boot; as root
  service uninstall        stop the service and remove it and its binary (its group and the node's keys and map stay); as root
  service update           install another thinkpol binary as the service's, keeping the installed one, and put it back unless the agent comes back as it was; as root
  space                    switch to another space that this machine is in; the kill switch holds meanwhile, and a joining that is under way is given up
  spaces                   list the spaces this machine is in: name, id, mode and which is active
  split-tunnel             show or set what this device sends into the tunnel
  start                    start the installed service if it is down; after a quit it connects only with connect-on-boot on; for the thinkpol group, no root needed
  status                   show the running node's state: connection, relays that answer, health, links, peers
  up                       run this node from its keys, map and config.json
  version                  print the version
```

Signals. `up` owns SIGINT and SIGTERM: the go-kernel app shuts down gracefully, and a second signal forces it. SIGHUP re-reads the map. Every other command cancels on the first SIGINT or SIGTERM, and a second one kills it. A `status -watch` or `logs -f` that is interrupted ends cleanly, with exit 0.

### Commands at a glance

| Command | Talks to | Who may run it | Output | Machine-readable |
|---|---|---|---|---|
| `version` | nothing | anyone | one line | no |
| `up` | the host | root (it changes routes, DNS, the firewall) | log lines on stderr | no (logfmt lines) |
| `status` | local API `GetStatus` / `WatchStatus` | root, group | status block | `-json` |
| `connect` | `Connect` | root, group | status block | no |
| `disconnect` | `Disconnect` | root, group | status block | no |
| `quit` | `Quit` | root, group | one line | no |
| `leave` | `Leave` | root, group | a question, one line | no |
| `start` | the service manager | root, group | `ok` | no |
| `space` | `GetStatus`, `ActivateSpace` | root, group | status block | no |
| `spaces` | `GetStatus` | root, group | name, id, mode and which is active, a space per line | no |
| `split-tunnel` | `SetSplitTunnel` | root, group | status block | no |
| `mode` | `SetMode` | root, group | status block | no |
| `address` | `SetAddressRules` | root, group | one rule per line | no |
| `logs` | `TailLogs` | root (whole), group (without its details) | log lines | no |
| `report` | `GetStatus`, `WatchJoin`, `TailLogs`, `Diagnose` | root, group; for anyone else it says that the service refused | text: a summary, a joining, status, log, details; with `-save` a new file on the desktop, else in the home folder or the temporary one, and its path | no |
| `diag` | `Diagnose` | root (whole), group (no host parts) | JSON | always JSON |
| `rollback` | the host | root | one line per part | not yet (TP-181) |
| `service install` | the service manager | root | a few lines | no |
| `service uninstall` | the service manager | root | a few lines | no |
| `service update` | the binary to install, the service manager, `GetStatus` | root | a few lines | no |
| `service connect-on-boot` | the service definition | anyone to show it, root to set it | one line | no |
| `keygen` | files | anyone | file list | no |
| `worker`, `gate` (hidden) | the supervisor's pipe | the supervisor, or for `gate` a member's own `thinkpol up` | none | n/a |

### `version`

Prints the version, the Go version and the platform. The version comes from `-ldflags -X main.version` (`make build`), else the build info, else `dev`. It takes no flags.

```
$ thinkpol version
thinkpol dev go1.26.10 linux/arm64
```

It is the binary you run's. The running agent's, the installed binary's, is `status`'s `version` line (`agent_version` in `-json`).

Errors: an extra argument is a usage error (exit 2).

### `up`

Runs the node from [its files](configuration.md#four-places): a device's data plane, or a server's supervisor and workers. It also serves the local API unless `-api-socket` is empty. Its settings are `config.json`'s keys, each with a flag that overrides it ([Node keys](api-overview.md#node-keys)). Without a `config.json` it exits 78; `-no-config` runs on the built-in defaults instead (a device in mode `tunnel`, with both transports), and exits 78 beside a `config.json`.

Synopsis: `thinkpol up [-config file] [-data dir] [-cache dir] [-map file] [-no-config] [flags]`. `-h` prints every flag; a setting's help names its key:

```
  -log-level value
    	config.json's log_level: debug, info, warn or error; logs go to stderr only (default info)
```

A setting `up` can't run with exits 78, every fault of the file or of the flags printed together, each naming its key or its flag:

```
$ thinkpol up -mode bogus -log-level loud
thinkpol up: /etc/thinkpol/config.json: flag -mode: "bogus": want tunnel, lan
flag -log-level: "loud": want debug, info, warn, error
$ thinkpol up
thinkpol up: no /etc/thinkpol/config.json: write one with `thinkpol config init -mode tunnel|lan`, with -isolation supervisor|container in place of -mode on a node that only serves, or run on the built-in defaults with `thinkpol up -no-config`
```

So do `a device that starts disconnected needs the local API to connect: set an API socket` and `API socket %q: want an absolute path`.

A file or directory that others could change, or a secret they could read, exits 78 too, naming it. Later errors come from the host, for example `another thinkpol agent is running on this host (it holds /run/thinkpol/agent.lock)`. Exit codes: 0 after a clean stop, 64 for an unknown flag or an extra argument, 75 while another agent holds the host, 66 for a missing `space/`, key or map, 77 for one it may not read, 78 for a configuration it can't run with, 1 for any other failure.

Its output is logfmt lines on stderr, and the same lines go into the in-memory ring that `thinkpol logs` reads (from a lab run):

```
time=2026-10-28T11:50:14.854Z level=INFO msg="tunnel running" service=thinkpol space=740e402e696b17850eebc1d43a451bd1
```

### `config init`

Writes `config.json`, root's 0600, in a directory it makes if it is missing, with every key of its mode that has a default, and prints `wrote <path>`. It never replaces anything of that name (exit 1) and leaves nothing behind when it fails.

Synopsis: `thinkpol config init [-config file] -mode tunnel|lan|-isolation supervisor|container [-allow list] [-transports list]`.

`-allow` (`ingress`, `relay`, `egress`) is what the map may turn on, none without it. With `-mode` every transport is allowed unless `-transports` names fewer. `-isolation` needs `-transports` given, and outside a container it has to be `supervisor`:

```
$ sudo thinkpol config init -isolation container -allow relay -transports reality
thinkpol config init: a node that runs closed off on this host itself needs -isolation supervisor: container isolation refuses to run where /proc/sys/net is writable (a host, or a privileged container): …
```

Exit codes: 0, 1 (there is one already), 64, 77 for a directory the caller may not write, 78 for flags no `config.json` can be made of, or a directory others can write.

### `config check`

Reads `config.json` and the flags exactly as `up` does, with `up`'s flags, and prints `ok`, or exits 78 with `up`'s message. A server is refused on an OS other than Linux, and one in `container` isolation outside a container, so check its file in its own. Not checked: the keys, the map, `preferences.pb` and the rest of the host (capabilities, sysctls, ports, another agent). Synopsis: `thinkpol config check [-config file] [up's flags]`.

### Local API clients: `status`, `connect`, `disconnect`, `spaces`, `split-tunnel`, `logs`, `diag`

Every one of these takes `-socket path`. Its default is the platform's default socket, the same one `up -api-socket` defaults to. The client probes the socket first, so a missing service or a caller without access gets a plain message. All of them exit 0 on success, 1 on any refusal or failure, and 2 on a usage error.

Errors that every client can print (`internal/agent/adapters/localapi/client.go`, `errors.go`):

| Situation | Message (after `thinkpol <cmd>: `) |
|---|---|
| nothing listens at the socket | ``the thinkpol service is not running (nothing listens at /run/thinkpol-api/api.sock): `thinkpol start` starts it; if it doesn't stay up, `thinkpol config check`, run as root or an administrator, says whether its settings stop it`` |
| the socket's directory refuses the caller | `permission denied: the local API at /run/thinkpol-api/api.sock is for root and the members of its group` |
| a call the caller's level doesn't allow | `permission denied: only root may do that` |
| a server refusing a device-only call | `this node runs closed off (isolation in config.json): it serves its spaces whenever it runs` |
| the node has stopped (`not_running`; a call made before the node starts waits instead of failing) | `the node is not running` |
| a data plane that failed to start | `starting the data plane failed at step "tun"; the service's log has the details` |
| the socket can't be reached for another reason | `connecting to the local API at /run/thinkpol-api/api.sock: <err>` |
| a code the client doesn't know (a newer service) | `refused: <code>` |
| the service stops during a call | ``the thinkpol service is not running: `thinkpol start` starts it; if it doesn't stay up, `thinkpol config check`, run as root or an administrator, says whether its settings stop it`` |
| any other gRPC failure | `<grpc code>: <message, sanitized>` |

#### `status`

Shows the node's state. Synopsis: `thinkpol status [-socket path] [-json] [-watch] [-interval d]`.

| Flag | Default | Meaning |
|---|---|---|
| `-socket` | see above | the local API's socket |
| `-json` | false | print the status as JSON, in the local API's JSON convention (below) |
| `-watch` | false | keep printing until interrupted: a blank line between statuses, or one JSON object after another |
| `-interval` | `1s` | how often with `-watch`; the service clamps it to at least 250ms |

`status` reads the service's state only: it asks the local API over its socket and nothing else, and the service answers from what it holds, with no network access and no look at the host (that is `diag`). A server's service asks its worker for the links and counters, for at most a second.

The text leaves out what nobody can act on; `-json` has everything.

A device, stopped (alice):

```
$ thinkpol status
connection:       stopped
health:           down: stopped
space:            740e402e696b17850eebc1d43a451bd1, map version 1793188210
version:          v0.2.0
split tunnel:     space (applies once connected)
connect-on-boot:  off
kill switch:      off, local network off
```

Running:

```
$ thinkpol status
connection:       running
reach:            2 of 2 entry nodes, via relay-1
health:           ok
space:            740e402e696b17850eebc1d43a451bd1, map version 1793188210
version:          v0.2.0
split tunnel:     space
connect-on-boot:  off
kill switch:      off, local network off
links:
  relay-1  up 3m4s  rtt 27.6ms  reality
  relay-2  up 3m4s  rtt 31.4ms  reality (degraded: loss), udp (standby)
peers:
  relay-1  100.64.0.1 fded:8bed:923::1  direct          handshake 3s ago   rx 220 B    tx 276 B
  relay-2  100.64.0.2 fded:8bed:923::2  no path in use  no handshake       rx 0 B      tx 0 B
  exit-1   100.64.0.3 fded:8bed:923::3  via relay-1     handshake 42s ago  rx 5.0 MiB  tx 700.0 KiB
dropped:   router.foreign_source 1
```

`connection` is what the node's own side does:

- `stopped`: down on purpose, or the node isn't running;
- `starting`: on its way up;
- `running`: a device's data plane is up, whether or not anything answers;
- `retrying`: a device's start failed, or a server serves none of its listeners, and it is tried again;
- `removed`: the map has no place for the node; it starts once a map has one;
- `serving`: a server.

`reach` is which of a running device's entry nodes (the nodes it links to itself) answer: `none (no entry node answers)`, `1 of 2 entry nodes`, and, once traffic flows, `via` the one that carries what no other rule names. The names are those of the space's map; a node without one shows its id.

A server (root), which knows its nodes by id only:

```
$ thinkpol status
connection:  serving
health:      ok
space:       740e402e696b17850eebc1d43a451bd1, map version 1793188210
version:     v0.2.0
worker:      ready 1h0m0s ago
uplink:      eth0, ipv4 on, ipv6 off, forwarding on/on
listeners:
  reality  routed 12, unauthenticated 3
links:
  431756c42f1667bf  up 1h0m0s  rtt 31ms  reality
  3c9da4619392d106  no answer  rtt -
dropped:            router.blocked 4
```

A device that is off is `no answer` here and no health problem of the server's.

Other lines appear when they apply:

- `maps refused: N since the node started (the service's log says why)`;
- `retrying: yes, see the service's log`;
- `last apply: failed at <step>`;
- `ipv6: off in the tunnel (<code>)`;
- `not applied as written:`, with the map's entries left out and the rules not enforced as written, each with its reason;
- `split tunnel: off (unavailable in this space: failing closed)`;
- `uplink: none (<code>): no space has egress`, with the interface `config.json` names after the code (`interface_down: wg0`);
- `links: unknown, the worker did not answer` (or its report can't be read), on a server whose worker gives none;
- in parentheses after a link's transport, what sets it apart: `down`, `standby`, or its health as its transport last reported it (`degraded: loss`; a dialed link the node holds is asked every 2 s, an accepted one never);
- `route table:`, with `N policy rules of other software come first and may route around the tunnel` or `N routes of other software take overlay addresses around the tunnel`.

`relayed:` is there once the node has passed on other nodes' traffic, and says how much (`path.forwarded_bytes`). `dropped:` lists only drop counters that are nonzero; `status -json` has every counter.

`status -json` (the same device, abridged: the counters, and most of the zero values). The convention is the localapi package doc's "JSON", the same as `diag`'s:

- the schema's own field names, snake_case, the same as the local API's `Status`, so the tray reading the API and a script reading the CLI see the same names;
- every field present: an unset one as its zero value, or `null` for a message (`data_plane` while the data plane is down, `uplink` on a device, a peer's `last_handshake` before the first, a neighbor's `up_since` while it is down; a link's `diag` is `{}` on a transport that shows nothing, and `reality`'s has no `resent_share` before its first judged window or where the OS gives no counters);
- `schema_version` (9: 9 replaced a neighbor's `up` and `suspended` with `state`, 7 gave fields the glossary's words, such as `tunnel` to `connection` and `programs` to `plugins`, 6 renamed `rule_preset` and `rule_preset_unavailable` to `split_tunnel` and `split_tunnel_unavailable`, with new values, 5 replaced a neighbor's `redials_tried`, `redials_moved` and `redials_kept` with `redials`, 4 renamed `connection` to `tunnel`, with new values), the CLI's own, in every document whatever the service sent: bumped when a field is removed or renamed or changes type or meaning, not when one is added; a link's `diag` keys are its transport's, and renaming a built-in transport's key bumps it. Enumerated values (enums, health problems) may grow without a bump, and counters come and go (a missing one is 0). With a service older than the CLI, a field the service never sends reads as its zero value under the CLI's version;
- enum values in lower snake_case without their type's prefix, as the text view spells them (`running`, `ok`, `device`; the zero value is `unspecified`); otherwise protojson's value spelling: 64-bit integers as strings, timestamps in RFC 3339 UTC, durations as seconds with 0, 3, 6 or 9 fractional digits, as protojson writes them (`"3s"`, `"3.200s"`, `"0.027600s"`); an enum value the CLI's schema doesn't know (a newer service's) is `unknown`, as in the text view;
- two-space indent, the same bytes for the same state; with `-watch`, one compact object per line (NDJSON), for line readers.

```json
{
  "isolation": "",
  "space_id": "740e402e696b17850eebc1d43a451bd1",
  "map_version": "1793188210",
  "removed": false,
  "connection": "running",
  "retrying": false,
  "health": {
    "level": "ok",
    "problems": []
  },
  "data_plane": {
    "mtu": 1328,
    "ipv6": true,
    "ipv6_off": "",
    "last_apply_error": "",
    "peers": [
      {
        "node_id": "431756c42f1667bf",
        "device": "overlay",
        "addresses": ["100.64.0.1", "fded:8bed:923::1"],
        "first_hop": "431756c42f1667bf",
        "last_handshake": "2026-10-28T11:50:15.085267719Z",
        "rx_bytes": "220",
        "tx_bytes": "276",
        "name": "relay-1"
      }
    ],
    "neighbors": [
      {
        "node_id": "431756c42f1667bf",
        "state": "up",
        "up_for": "3.200s",
        "rtt": "0.027600s",
        "dialed": true,
        "links": [
          {
            "transport": "udp",
            "dialed": true,
            "endpoint": 0,
            "active": true,
            "up": true,
            "up_for": "3.200s",
            "rtt": "0.027600s",
            "packets_in": "4",
            "packets_out": "5",
            "bytes_in": "412",
            "bytes_out": "530",
            "queue_full": "0",
            "wg_control_queue_full": "0",
            "queue_expired": "0",
            "min_rtt": "0.027100s",
            "health": "healthy",
            "health_reason": "",
            "diag": {}
          }
        ],
        "up_since": "2026-10-28T11:50:13.100Z",
        "redials": "0"
      }
    ],
    "egresses": [ ... ],
    "skipped": [],
    "listeners": 0,
    "counters": {
      "route_table.routes": "159",
      "route_table.reapplies": "1",
      "route_table.reapplies.resume": "1",
      "route_table.events.links": "4",
      "router.foreign_source": "1",
      ...
    },
    "interface": "tun0"
  },
  "workers": [],
  "public_listeners": [],
  "split_tunnel": "space",
  "rules_enforced": true,
  "split_tunnel_unavailable": false,
  "uplink": null,
  "maps_refused": "0",
  "connect_on_boot": false,
  "last_run_crashed": false,
  "last_run_unreadable": false,
  "mode": "tunnel",
  "reach": { "entry_nodes_up": 1, "entry_nodes": 1, "via": "relay-1" },
  "data_plane_error": "",
  "schema_version": 9
}
```

The health problem vocabulary (`internal/agent/status.go`): `stopped`, `removed_from_space`, `isolation_mismatch` (the map asks for what only a node that runs closed off does, or for LAN or tunnel on one that does: it runs nothing of the map), `default_not_usable` (the space's default for an option, which the node can't use), `transport_not_allowed` and `switch_not_allowed` (the map asks for a transport, ingress, relay or egress that `config.json` doesn't list, so it isn't used; `health.rejected` names each, and the text view prints them beside the problem), `linux_only` (the map has this node listen by `udp` or `reality`, or let traffic out, which a member's machine does on Linux only; `health.rejected` names each), `transport_plugin_down` (a plugin doesn't run and is started again; `health.plugins_down` has each with its reason: `refused`, `no_start`, `exited`, `no_answer`), `starting`, `retrying`, `apply_failed`, `no_link_up`, `neighbor_down`, `entries_skipped` (`data_plane.skipped` says what and why: a rule or a node of the map that can't be used, or sites that go direct by name and don't open), `worker_down`, `worker_restarted`, `links_refused`, `egress_interface_down` (`egress.interface` is missing, down or can't be routed to: members have no internet; `uplink.error` says which), `split_tunnel_unavailable`, `split_tunnel_not_enforced` (laying out the stored split tunnel failed before the router took it, and is retried: the router keeps the one it had meanwhile), `split_tunnel_incomplete` (the router enforces the stored one, but laying out the rest of it, an exit node's device or the OS routing table, failed and is retried), `rule_chain_unavailable` (a rule names a chain this device doesn't have, or whose exit node it can't use: what the rule matches is blocked), `route_table_not_enforced`, `policy_rules_ahead`, `overlay_routes_ahead`, `ipv6_guard_not_enforced`, `ipv6_guard_unsupported`, `dns_not_protected`, `dns_upstreams_stale`, `dns_upstream_refused`, `dns_no_upstream`, `dns_no_answer` (most of what the node's resolver asked in the last minute, at least ten queries, got no answer; on a server, its worker's resolver), `space_names_not_resolved` (mode `lan`: the OS couldn't be given the node's resolver for the space's names, or ignores it, as Windows does under Group Policy's own name rules, RR83), `exit_node_no_handshake`. `dns_not_protected` comes with its causes, `health.dns_causes` (owner, 2026-11-29): short texts for a person, each one thing the user may fix, e.g. `DNS set by hand on "Wi-Fi"`, `another resolver takes names under corp.example.net ("Corp VPN")`, `another resolver takes every name (/etc/resolver)`, `the DNS override on "Wi-Fi" didn't hold`, `systemd-resolved link eth1 has domain ~example.net`, `systemd-resolved has global domain ~example.net`, `rewriting /etc/resolv.conf failed`, `pointing the system's DNS at the node failed`; a failure the OS adapter doesn't name is `unexpected, the service's log says more`. A cause names a network service by its name in the network settings, quoted, as Go quotes strings (a label the user typed may hold anything; what acts on a terminal is escaped besides, as in every string the API sends), a link by its interface name, and match domains (the first three of a longer list, each cut to 64 bytes, then how many more); never a DNS server's address, which stays in the service's log. A match domain may be a reverse zone (`2.0.192.in-addr.arpa`): it names a range of addresses another resolver answers for, never the address of a server. The text view prints them beside the problem, `degraded: dns_not_protected (DNS set by hand on "Wi-Fi"; …)`. While pointing the OS at the node fails part way, `dns_upstreams_stale` may stand beside it: the failure's causes and what the OS configuration still says of itself are both reported. The list is free-form text and may grow; a script branches on the problem code, not on a cause. A device in mode `lan` never raises `dns_not_protected`: the OS gets the node's resolver for the space's names alone, every other name staying with the OS's resolvers ([routing](routing.md#mode-lan)). A dialed node that never linked is listed as a neighbor, down, once a dial attempt has failed or the path layer's dial timeout (6 s) has passed since the dial started: `no_link_up` when no other neighbor is up, `neighbor_down` when another one is. `dns_no_upstream` also covers an OS that names no DNS server now (the resolver keeps asking the previous ones), and isn't raised beside `dns_upstreams_stale`. `exit_node_no_handshake` is an exit node the device routes through (the exit node of a chain its rules use), directly or behind a relay, that has left a WireGuard handshake initiation unanswered for 15 s (three of WireGuard's initiations, 5 s apart) while its first hop was up: down when the exit node of the chain carrying either address family's background (`/0`) route is unanswered (a chain has one exit node, so none of its exit nodes answers), degraded for any other exit node unanswered. The background route is the action with the most addresses in its family, not necessarily the default rule's: rules before it may take every address. Only a completed handshake clears it, even if the device goes idle after. While the exit node's first hop is down only `no_link_up` or `neighbor_down` is raised, and when it comes back the 15 s start over from the first initiation sent since, never from one pending from before: an exit node sent no initiation since its first hop came up (WireGuard stops retrying 90 s after traffic stops) isn't graded until one is, and then from that one. An exit node nothing was sent to isn't graded, nor is any peer that isn't an exit node (RR48).

#### `connect` and `disconnect`

Bring a device's data plane up or down. The service keeps running and keeps following the map. Both print the status once the change is done, the kill switch included: its line shows it as the change leaves it (the crash posture's hold comes with a connect and goes with a disconnect). The only flag is `-socket`.

```
$ thinkpol connect
connection:       running
reach:            1 of 1 entry nodes
health:           ok
…
```

```
$ thinkpol disconnect
connection:       stopped
health:           down: stopped
…
```

Calling either one twice is harmless: a second `disconnect` prints the same block and exits 0.

Errors:

- On a server: `this node runs closed off (isolation in config.json): it serves its spaces whenever it runs`.
- A failed start: `starting the data plane failed at step "<step>"; …`. The step is `tun`, `engine`, or an Apply step: `section`, `removals`, `interface`, `devices`, `router`, `route_table`.
- A connect that came up but whose OS may resolve outside the tunnel: `connected, but DNS is not protected: the system may resolve names outside the tunnel (the service's log says why); the tunnel stays up`. It exits 1 and prints no status (F4).

#### `spaces`

Lists the spaces that this machine is in, with what goes through each, and marks the active one (TP-426). The only flag is `-socket`.

```
$ thinkpol spaces
home    740e402e696b17850eebc1d43a451bd1  tunnel  active
family  0c5f1d1b6b0f4c0e9a3d2e7f8a9b0c1d  lan
```

#### `space`

`thinkpol space <name or id>` switches to another of them, waits up to 15 s for the service to be there, and prints its status block. Two spaces of one name are told apart by their ids.

#### `split-tunnel`

Shows or sets what a device sends into the tunnel: `space` (what the space's rules say), `off` (everything but the local ranges), or `domestic-direct` (`off`, the space's domestic list direct). The service stores the choice in `preferences.pb`. Synopsis: `thinkpol split-tunnel [-socket path] [space|off|domestic-direct]`. Without a value it prints the current one, `split-tunnel: space`. With one it prints the status once the data plane and the kill switch follow it: the kill switch's line shows whether the crash posture holds it.

```
$ thinkpol split-tunnel space
connection:   running
health:       ok
…
split tunnel: space
…
```

Errors:

```
$ thinkpol split-tunnel off        # the M0 map has no chain
thinkpol split-tunnel: this space can't build that split tunnel (no chain, or no domestic list): it is kept, and enforced failing closed
$ echo $?
1
$ thinkpol split-tunnel sometimes
thinkpol split-tunnel: no such split tunnel: space, off or domestic-direct
```

After the first error the choice *is* stored and enforced: `status` then shows `health: degraded: split_tunnel_unavailable` and `split tunnel: off (unavailable in this space: failing closed)`. On a server, it is refused with the server message.

#### `logs`

Prints the agent's in-memory log ring: whole to root, and to the `thinkpol` group without debug lines, plugins' lines and addresses. Synopsis: `thinkpol logs [-socket path] [-n lines] [-f]`.

| Flag | Default | Meaning |
|---|---|---|
| `-n` | `100` | how many of the last lines; below 1 is a usage error |
| `-f` | false | keep printing new lines until interrupted |

```
$ thinkpol logs -n 3
time=2026-10-28T11:50:20.756Z level=INFO msg="split tunnel set" service=thinkpol split_tunnel=off
time=2026-10-28T11:50:21.210Z level=INFO msg="route table applied" service=thinkpol space=740e402e696b17850eebc1d43a451bd1 routes=56 took=428ms
time=2026-10-28T11:50:22.135Z level=INFO msg="split tunnel set" service=thinkpol split_tunnel=space
```

When the ring dropped lines before they could be sent, a line `... N lines dropped from the log before they could be sent` comes first. Outside the group: `permission denied`.

#### `diag`

Writes a JSON snapshot of the node's state and of what it changed on the host. It changes nothing. Synopsis: `thinkpol diag [-socket path] [-o file|-]`.

| Flag | Default | Meaning |
|---|---|---|
| `-o` | `-` | write to this file, mode 0600, written beside it and renamed over it; `-` (or empty) prints it |

The JSON is part of the v1 contract, at `schema_version` 9 (above), in the same convention as `status -json` (above): the schema's snake_case names, every field present, an unset one as its zero value or null, the same bytes for the same state; its `status` is the service's, and the top-level `schema_version` is the CLI's, as in `status -json`. A part the agent couldn't read has only `unreadable` set. Root and the service's user get everything. The group gets `host_parts: false`, with the routes, policy rules, guard, kill switch and DNS marked unreadable. The group's snapshot, abridged:

```json
{
  "schema_version": 9,
  "taken_at": "2026-10-28T11:50:23.009313333Z",
  "os": "linux",
  "agent_version": "dev",
  "host_parts": false,
  "status": { "isolation": "", "space_id": "740e402e696b17850eebc1d43a451bd1", "map_version": "1793188210", "connection": "running", "…": "…" },
  "tun": { "unreadable": "", "name": "thinkpol0", "index": 11, "mtu": 1328, "up": true, "running": true,
            "addresses": ["100.64.0.2/10", "fded:8bed:923::2/48", "fe80::21e2:a03c:5b23:ce92/64"] },
  "last_apply": {
    "unreadable": "",
    "started": "2026-10-28T11:50:14.679812760Z",
    "took": "0.085776458s",
    "failed": "",
    "steps": [ { "step": "section", "took": "0.014132875s", "failed": false }, "…" ]
  },
  "routes": { "unreadable": "root only: it names public addresses", "routes": [], "unrecorded_proto2": [] },
  "policy_rules": { "unreadable": "root only: it names public addresses", "rules": [] },
  "guard": { "unreadable": "root only: it names public addresses", "where": "", "rules": null, "exempt": null, "nftables": null, "pf": null },
  "kill_switch": { "unreadable": "root only: it names public addresses", "where": "", "rules": null, "sets": null, "nftables": null, "pf": null },
  "dns": { "unreadable": "root only: it names public addresses", "sources": [] }
}
```

Root's snapshot fills those five parts. An excerpt from the same run:

```json
  "guard": {
    "unreadable": "",
    "where": "nftables table inet thinkpol-guard",
    "present": true,
    "rules": { "unreadable": "", "rules": [
      { "chain": "output", "text": "meta oifname \"lo\" accept", "counted": false, "packets": "0", "bytes": "0", "evaluations": "0", "states": "0" },
      "…" ] },
  "dns": { "unreadable": "", "sources": [
      { "name": "resolv.conf", "unreadable": "", "present": true, "resolvers": [
          { "interface": "", "scoped": false, "servers": ["100.64.0.2", "fded:8bed:923::2"], "domains": [], "search": [],
            "order": 0, "flags": "", "reach": "", "options": ["timeout:1", "attempts:1"], "node_written": true } ] },
      { "name": "systemd-resolved", "unreadable": "", "present": false, "resolvers": [] } ] }
```

The full schema is the `Diagnostics` message in `proto/thinkpol/localapi/v1/localapi.proto`.

Why DNS isn't protected is in its `status`, `health.dns_causes` (owner, 2026-11-29), beside the `dns` section's resolvers: the causes name the service or link, the `dns` section shows its servers (to root only).

Errors:

```
$ thinkpol diag -o /dev/null
thinkpol diag: /dev/null: not a regular file: refusing to replace it
```

`-o` refuses anything that isn't a regular file, any symlink included.

### `service install`

Run as root, it does the following:

- checks that the node can run from the default places;
- creates the `thinkpol` group and adds the installing user;
- copies the running binary to `/usr/local/bin/thinkpol`;
- writes the definition (systemd `/etc/systemd/system/thinkpol.service`, or launchd `/Library/LaunchDaemons/org.thinkpol.agent.plist`);
- starts the service.

Run again, it replaces the binary and restarts the service, and keeps connect-on-boot unless the flag sets it. Synopsis: `thinkpol service install [-connect-on-boot on|off] [-user name]`.

| Flag | Default | Meaning |
|---|---|---|
| `-connect-on-boot` | empty | `on` or `off`; empty: as installed, else `off` |
| `-user` | `$SUDO_USER` unless that is root | added to the `thinkpol` group; empty: no one |

```
$ sudo thinkpol service install        # SUDO_USER=alice
alice is in group thinkpol: the local API is theirs from their next login
installed and started /etc/systemd/system/thinkpol.service (connect-on-boot off)
```

The unit it writes (the whole file; beside it only the start socket's two, `thinkpol-start.socket` and `thinkpol-start@.service`, though on Linux a systemd drop-in in `/etc/systemd/system/thinkpol.service.d/` can still add settings that thinkpol neither sees nor removes: see [F1](api-overview.md#f1-there-is-no-place-for-a-node-setting-except-the-environment-and-flags)):

```ini
# Written by thinkpol service install; thinkpol service uninstall removes it.
# Settings: /etc/thinkpol/config.json; connect-on-boot:
# thinkpol connect-on-boot on|off. Drop-ins are unsupported (thinkpol diag reports them).
[Unit]
Description=thinkpol node agent
After=network.target systemd-resolved.service
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/local/bin/thinkpol up -service
# SIGHUP to the agent alone re-reads the map at once; a server's workers
# don't handle it, so never signal the whole unit.
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
# 0 is a member's quit alone; 143 any other clean stop.
RestartPreventExitStatus=0
SuccessExitStatus=143
RestartSec=5
KillMode=mixed
TimeoutStopSec=60

[Install]
WantedBy=multi-user.target
Also=thinkpol-start.socket
```

The launchd plist carries the same settings: `ProgramArguments` `up -service`, `RunAtLoad`, `KeepAlive` unless it exits 0, `ThrottleInterval` 5 and `ExitTimeOut` 60. It has no `StandardOutPath`; since TP-141 a device's has `StandardErrorPath`, its crash trace (a device's unit `StandardError=append:`), and a server's has none ([API overview](api-overview.md#tp-141-a-devices-crash-trace)).

Errors:

| Situation | Message (after `thinkpol service install: `) | Exit |
|---|---|---|
| not root | `the service is the host's: run it as root (sudo)` | 1 |
| Linux without systemd | `this host doesn't run systemd (no /run/systemd/system): run thinkpol up under your own service manager` | 1 |
| macOS without `/Library/LaunchDaemons` | `no /Library/LaunchDaemons: this isn't macOS's launchd` | 1 |
| no keys or map yet | `this node can't run yet: data directory: open /var/lib/thinkpol: no such file or directory` | 1 |
| an agent run by hand holds the host lock | `a thinkpol agent runs outside the service (it holds the host lock): stop it, then run this again` | 1 |
| the binary's directory is writable by others | `the service's binary would be in a directory others can change: …` | 1 |
| `-connect-on-boot maybe` | synopsis only | 2 |
| a definition edited by hand | a `warning: … installing anew, connect-on-boot off unless -connect-on-boot says otherwise` line, then it goes on | 0 |

A failed stop or start says what is left: whether the installed service was stopped, that the new definition is on disk, and what the manager reports.

Since TP-311 it also takes `config init`'s `-mode`, `-isolation`, `-allow` and `-transports`: on a node without a `config.json` it writes one from them first, and without them exits 78 before anything changes. A node with a `config.json` keeps it, and the install says the flags weren't used.

### `service uninstall`

Run as root, it does the following:

- stops the service; the agent takes its data plane down as it stops;
- undoes what a crashed agent left, holding the host lock: a device's routing, guard and DNS, and a server's (what its supervisor's next start would undo: the spaces' veths, the forwarding sysctls it turned on and its isolation tables), printing an `undid what a crashed agent left: …` line for each of the server's;
- removes the definition, the binary, the previous one and the update's lock;
- clears the agent's runtime directories of locks, boot records and sockets.

The group and the node's files (settings, keys, map, choices, cache) stay. It never compares the definition with what install writes: an edited one is removed like any other. A systemd drop-in directory (`thinkpol.service.d/`) stays. Synopsis: `thinkpol service uninstall [-force]`.

| Flag | Meaning |
|---|---|
| `-force` | remove the definition and the binary even if undoing what a crashed agent left fails; the failure is printed as `warning: left on the host, undo it yourself: …` and it exits 0 |
| `-spaces` | Windows only: remove the group and the node's files too |
| `-window` | Windows only: say in a window how it went |

```
$ sudo thinkpol service uninstall
undid what a crashed agent left: the space link tp-space0
undid what a crashed agent left: the root's IPv4 forwarding (net.ipv4.ip_forward) and what turning it on changed
undid what a crashed agent left: the nftables table inet thinkpol-supervisor
undid what a crashed agent left: the nftables table arp thinkpol-supervisor-arp
stopped and removed /etc/systemd/system/thinkpol.service
the group thinkpol stays; remove it yourself if nothing else uses it
```

The `undid` lines appear only after a server crashed; a clean uninstall prints the last two lines. With nothing installed it still exits 0 and prints the group line alone. If something other than locks and records is left in a runtime directory, it prints `left in /run/thinkpol, not the agent's locks or boot records: …`.

If undoing what a crashed agent left fails, uninstall stops there, after the service is stopped and disabled, so the binary is still there to try again:

```
$ sudo thinkpol service uninstall
thinkpol service uninstall: undoing what a crashed agent left failed: supervisor: IPv4 (net.ipv4.ip_forward) forwarding still on: the isolation tables stay
the service is stopped, but its definition (/etc/systemd/system/thinkpol.service) and its binary (/usr/local/bin/thinkpol) are still on disk; run this again once that is fixed, or with -force to remove them anyway and leave this on the host
```

It exits 1. With neither the definition nor the binary on disk there is nothing for `-force` to keep, so the failure is the `warning: left on the host` line and it exits 0, as with nothing installed. Other errors: not root, and an agent run by hand holding the lock, with the same messages as install.

### `service update`

Replaces the installed binary with another, as root (TP-298), and puts it back unless the agent comes back as it was. Synopsis: `thinkpol service update [-force] [-wait d] <new binary>`, or `thinkpol service update -rollback [-wait d]`.

| Flag | Default | Meaning |
|---|---|---|
| `-force` | false | install the binary even if it is the installed one |
| `-wait` | `1m` | how long to wait for the agent to be back as it was before putting the replaced binary back |
| `-rollback` | false | put back the binary the last update or rollback replaced, `/usr/local/bin/thinkpol.previous` |

It:

- refuses unless the service is installed (its definition and `/usr/local/bin/thinkpol`, a regular file only root can change, in a directory only root can change);
- takes the update's lock, `/usr/local/bin/.thinkpol.update.lock` (root's 0600, an `flock` held until it ends, however it ends, and by every binary it runs for as long as that one runs: they inherit it): while another update or rollback, or a binary one ran, holds it, it refuses with exit 75. A lock file that is a symlink, or that others can read or change, is refused (move it away). The file is also the record of the run in flight (empty when none), from which the next run settles one that was killed (below);
- copies the new binary beside the installed one (`/usr/local/bin/.thinkpol.staged-*`, a name of its own, root's 0700), reading it only if it is a regular file (not a FIFO, a device or a symlink), so what it checks is what it installs, and runs its `version` (10 s at most): it refuses one that doesn't run, isn't thinkpol's, is built for another platform than the installed binary (this host's, when that one doesn't say), or is byte for byte the installed one (unless `-force`);
- reads the agent's state through the local API: its mode, its connection, the spaces whose worker is ready (an agent that doesn't answer is waited on only until it answers, and the update says so);
- keeps the installed binary as the previous before anything is installed: it records the run, moves an older `/usr/local/bin/thinkpol.previous` aside (`/usr/local/bin/.thinkpol.previous.aside`) and hard-links the installed binary as `thinkpol.previous` (the same file: root's, its mode, which only root can write), then syncs the directory. From there the replaced binary's bytes are `thinkpol.previous`, whatever happens to the update;
- runs the new binary's `service install -user=` (no one is added to the group), in a process group of its own and to its end even if the update is interrupted: it copies itself over `/usr/local/bin/thinkpol` with a rename, writes its own definition, and restarts the agent, as `service install` does;
- waits, up to `-wait`, until the local API answers with the agent back as it was and it stays so for 3 s with its workers not started again meanwhile: a device connected if it was, disconnected if it was (one that was connecting, connected or connecting), a server serving if it served with every space's worker ready that was, the same mode, the new version (an agent that doesn't report its version, one older than TP-298, is taken for any), and no crash of its last run since the install (a crash loop slower than the 3 s shows there from the second start). An agent under the service answers about a second after its start and a device is connected seconds later (its data plane is local, no handshake is waited on); a failing start is retried every 5 s, so a minute is about ten starts;
- once it holds, it marks its record held, removes the aside copy (the older previous is replaced) and clears the record. If removing the aside copy or clearing the record fails, the update still holds and exits 0, with a warning naming what stays; the next update or rollback removes it;
- if it doesn't, or the first SIGINT or SIGTERM ends the wait, it runs the replaced binary's own `service install` (from `thinkpol.previous`), waits the same way, puts the older previous back from aside, and exits 1 saying what failed and that it rolled back. Later signals are told and ignored, and so are SIGHUP and SIGPIPE (a closed ssh session): the put back runs to its end. A new binary whose install refused before it replaced the installed one changed nothing: the agent is only waited on (installed again only if it isn't back), and it exits 1 saying the installed binary was never replaced. When putting back fails (the replaced binary's install fails, or its agent isn't back either), it exits 69 saying what is installed and that `thinkpol.previous` holds the replaced binary: `thinkpol service update -rollback` puts it back.

A run killed outright (SIGKILL, power loss) leaves the node running the old binary or the new one, the old one's bytes in `/usr/local/bin/thinkpol` or `thinkpol.previous`, and its record. A binary it was running (an install, in a process group of its own) runs on to its end and holds the lock until then: the next update or rollback exits 75 meanwhile. The next update or rollback settles the killed run first, under the lock: where it had held, its record is cleared and the aside copy removed; where the installed binary is still (or again) the one it replaced, the previous is put back as it was and the run goes on; where it had installed its binary but never saw the agent back, an update refuses (exit 1), naming both binaries, and a rollback drops the aside copy and the record (even if it then refuses) and puts back the replaced one. A staged copy a killed run left is removed.

`-rollback` does the same with `/usr/local/bin/thinkpol.previous` as the new binary (run from aside once the installed one is linked in its place), the installed one becoming the previous, so a second rollback undoes the first; a previous that doesn't run, is the installed binary, or isn't a regular file only root can change, is refused. `-force` installing the installed binary again keeps nothing: `thinkpol.previous` stays as it was, and a failure there exits 69 with nothing to put back, or 1 if the install failed and the agent runs as it did. Neither touches the node's files; what an older binary makes of a newer one's is in [configuration](configuration.md#when-a-change-takes-effect).

```
$ sudo thinkpol service update ./thinkpol
update: v0.2.0 → v0.3.0
  installed and started /etc/systemd/system/thinkpol.service
update done: the agent runs v0.3.0, back as it was; /usr/local/bin/thinkpol.previous is the replaced binary (thinkpol service update -rollback)
$ sudo thinkpol service update -rollback
rollback: v0.3.0 → v0.2.0
  installed and started /etc/systemd/system/thinkpol.service
rollback done: the agent runs v0.2.0, back as it was; /usr/local/bin/thinkpol.previous is the replaced binary (thinkpol service update -rollback)
```

Two builds of one version (a `-dirty` one) print `v0.3.0 → v0.3.0 (another build)`. A new binary whose agent never comes back:

```
$ sudo thinkpol service update ./thinkpol
update: v0.2.0 → v0.3.0
  installed and started /etc/systemd/system/thinkpol.service
update failed: the agent wasn't back as it was within 1m0s: its local API doesn't answer: the thinkpol service is not running (nothing listens at /run/thinkpol-api/api.sock): `thinkpol start` starts it; if it doesn't stay up, `thinkpol config check`, run as root or an administrator, says whether its settings stop it; putting v0.2.0 back
  installed and started /etc/systemd/system/thinkpol.service
thinkpol service update: update to v0.3.0 failed: the agent wasn't back as it was within 1m0s: …; rolled back: the binary it replaced runs again, back as it was
```

Errors (exit 1 unless said): not root (77), a missing binary (66), bad arguments (64), another update running (75), the node not back after a failed update or rollback (69: putting the replaced binary back failed, or its agent isn't back either), `the service is not installed (no /etc/systemd/system/thinkpol.service): thinkpol service install installs it`, `the new binary doesn't run here: …`, `the new binary is built for linux/arm64, the service runs linux/amd64`, `it is the installed binary (v0.3.0): nothing to update; -force installs it again`, `there is no previous binary to roll back to (/usr/local/bin/thinkpol.previous): only an update keeps one`. A relay that runs in a container is updated by replacing its image instead (TP-297).

### `service connect-on-boot`

With no argument it shows the installed service's setting. With `on` or `off`, as root, it rewrites the definition and reloads the manager. The running agent isn't restarted: the setting counts from the next boot. A device keeps its last connect or disconnect for the rest of a boot, in the [connect record](api-overview.md#on-disk-state). Synopsis: `thinkpol service connect-on-boot [on|off]`. It has no flags.

```
$ thinkpol service connect-on-boot
connect-on-boot: off
$ sudo thinkpol service connect-on-boot on
connect-on-boot on: from the next boot
```

Errors:

- `the service is not installed`
- `the service is the host's: run it as root (sudo)` (setting it as alice, though she is in the group)
- `the service's definition was changed by hand: /etc/systemd/system/thinkpol.service isn't what thinkpol service install writes; install again`
- an argument other than `on` or `off` is a usage error, exit 2

### `rollback`

For a member whose agent died and won't come back, or was stopped with the kill switch in place (a stop fails closed like a crash: [security.md](security.md#kill-switch)). Run as root, it takes the host lock and refuses while another thinkpol process holds it (a running agent, or a service install, uninstall or rollback), touching nothing. Holding it, it:

- records this boot's connect choice as down (the [connect record](api-overview.md#on-disk-state)), first, so a rollback cut short (killed, or a second Ctrl-C: it doesn't stop at the first, which it ignores) still settles it: a service's next start in this boot comes up disconnected instead of putting the crash posture's kill switch back, and its own start-time cleanup finishes the job. Only the kill-switch toggle, on, puts the kill switch back at that start, in the down shape. A start reads the record under the same lock, and taking it never waits: one the service manager began while rollback ran is refused the lock, and the service manager's next restart reads rollback's record;
- runs the agent's start-time cleanup, as `service uninstall` does (`agent.Platform.ClearHost`): a server's leftovers (only where a server runs: Linux), the route table's routes, rules and IPv6 leak guard, the overlay's routes, the resolver configuration a crashed run changed, and on Windows the firewall's rule that lets the space's nodes in;
- removes the kill switch, whatever left it: the nftables table `inet thinkpol-killswitch` on Linux; on macOS the anchor `com.apple/001.thinkpol-killswitch`, the pf reference that keeps pf enabled for it, and that reference's record.

Every part is tried whatever failed before it. The service stays installed. Synopsis: `thinkpol rollback`. It has no flags. On a Linux device whose kill-switch toggle is off:

```
$ sudo thinkpol rollback
none left: a server's leftovers (the spaces' veths, the forwarding its supervisor turned on, its nftables tables)
none left: the route table's routes and policy rules, its IPv6 leak guard, and what direct sites need of the kernel
none left: the overlay's routes
none left: the OS's resolver configuration (what a crashed run changed, put back)
none left: the kill switch (the nftables table inet thinkpol-killswitch)
recorded: disconnected, as this boot's connect choice: a service's next start in this boot comes up disconnected (`thinkpol connect` connects it again)
the host has no tunnel: traffic goes direct, and stays so at a service's next start in this boot: the kill switch's toggle is off
```

`none left` means none of that part is on the host now, whether or not the dead agent left any of it; but on Windows with its firewall service stopped, the rule that lets the space's nodes in may be, for an adapter that is gone. A server's part prints an `undid: …` line for each thing it undid, as uninstall's. The last line depends on the node's settings: with the toggle on, ``the host has no tunnel: traffic goes direct until a service's next start in this boot puts the kill switch back, in the down shape: its toggle is on (`thinkpol kill-switch off` once the agent runs)``; on a node that runs closed off, `recorded: …; a node that runs closed off doesn't read it` and `… traffic goes direct until a service's next start serves the space again`; in mode `lan`, `…: mode lan has no kill switch`; on a node without `isolation` whose map asks for what needs it, `…; a service's next start carries nothing: the map asks for what only a node that runs closed off does, and config.json has no "isolation"`; settings that can't be read, a missing `config.json` included, say so, and that the toggle decides.

Exit codes:

- 0: nothing of a dead agent's is left, and the choice is recorded.
- 1: a part failed: it prints `LEFT: <part>: <error>` instead of `none left`, the last line is missing, and the error is ``part of what a dead agent left is still on the host (above): fix what failed and run `thinkpol rollback` again``. Or, on a device, the record failed: `NOT RECORDED: this boot's connect choice: <error>; a service's next start in this boot may connect and put the kill switch back` (without the kill switch where it never comes back: mode `lan`, or a node without `isolation` whose map needs it), with ``this boot's connect choice wasn't recorded (above): a service's next start in this boot may connect; fix what failed and run `thinkpol rollback` again``. A human looks at what failed.
- 75 (EX_TEMPFAIL): refused, nothing touched, nothing on stdout; the error ends with the host lock's own, naming the lock file; stop the service (or wait for the install, uninstall or rollback) and run it again:

```
$ sudo thinkpol rollback
thinkpol rollback: another thinkpol process holds the host: a running agent, or a service install, uninstall or rollback; rollback only undoes what a dead agent left. An install, uninstall or rollback: run this again once it ends. A running agent: `thinkpol kill-switch off` and `thinkpol disconnect` take its tunnel down, or stop it (a stop leaves the kill switch in place) and run this again. The host lock: another thinkpol agent is running on this host (it holds /run/thinkpol/agent.lock)
```

Not root: `rollback changes the host's routing, firewall and resolvers: run it as root (sudo)`, exit 1. Text output only for now: `-json` is TP-181's.

### `keygen`

Makes nodes' keys, for a space without an admin app (`docs/runbook-by-hand.md`). Keys are never replaced. Synopsis: `thinkpol keygen [-out dir] <name>...`; `-out` (default `keys`) is the directory for `<name>.key` and `<name>.pub`, both 0600. The space's keys, its maps and lists are made with `tpol-admin` ([thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin), "Maps by hand").

```
$ thinkpol keygen -out keys server-1 device-a
node server-1, id bb4af31c4ce8d8dd
  keys/server-1.key  private, for server-1 only
  keys/server-1.pub  public, for the map builder
node device-a, id 2c5ca96b4c413151
  keys/device-a.key  private, for device-a only
  keys/device-a.pub  public, for the map builder
$ thinkpol keygen -out keys device-a
thinkpol keygen: keys/device-a.key exists; keys are never replaced
```

### `worker` (hidden)

Synopsis: `thinkpol worker -space <id>`. It runs one space's sandboxed worker. Only a server's supervisor starts it, with its pipe on stdin and stdout, an empty environment and the node's level as `-log-level`. It is left out of every listing but runs if typed, and without `-space` it prints its synopsis and exits 2.

### `gate` (hidden)

Synopsis: `thinkpol gate`. It reads what strangers send to a node's public ports ([`gate`](../../internal/agent/gate/doc.go)). Only a running thinkpol starts it; typed, it fails.

## Local API

The gRPC service `thinkpol.localapi.v1.LocalService` (`proto/thinkpol/localapi/v1/localapi.proto`, server in `internal/agent/adapters/localapi/`). Its documentation is the package doc and [desktop client](desktop-client.md#the-local-api).

### Socket and gates

| | Linux | macOS | Windows |
|---|---|---|---|
| socket | `/run/thinkpol-api/api.sock` | `/private/var/db/thinkpol-api/api.sock` | the pipe `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api` |
| directory | 0750 root:`thinkpol` (0700 without the group) | same | none: the pipe's rights, SYSTEM and Administrators full, `thinkpol` read and write |
| socket mode | 0660 root:`thinkpol` (0600 without the group) | same | — |
| lock | `api.lock`, 0600, next to the socket | same | — |
| peer credentials | `SO_PEERCRED` + `SO_PEERGROUPS` | `LOCAL_PEERCRED` (the login groups, first 16 only: TP-094) | the token the client connected with |

The gates work as follows:

1. **The directory.** Only root, the service's user and the group can reach the socket. On Windows the pipe's rights do this, with administrators for root. Anyone else fails at `connect()`, and the CLI says `permission denied: the local API at … is for root and the members of its group`.
2. **Each call.** The caller's kernel-recorded credentials are checked against `methodAccess` (`internal/agent/adapters/localapi/auth.go`). Root and the service's user have `AccessAdmin`. Members of the group have `AccessControl`. Anyone else has `AccessNone`. A call missing from the table needs `AccessAdmin`.

Limits: 32 connections and 16 calls per connection. All watchers share one status snapshot, taken at most every 250ms. If the API can't serve, the node runs on and retries every 10s.

### Calls

| Call | Kind | Needs | Request | Response | Refusals |
|---|---|---|---|---|---|
| `GetStatus` | unary | control | `{}` | `{ status: Status }` | — |
| `WatchStatus` | server stream | control | `{ interval: Duration }` (unset: 1s; at least 250ms) | stream of `{ status: Status }`, the first at once | — |
| `Connect` | unary | control | `{}` | `{ status: Status }` once up and the kill switch follows | `closed_off`, `not_running`, `dns_not_protected`, `start_failed` |
| `Disconnect` | unary | control | `{}` | `{ status: Status }` once down and the kill switch follows | `closed_off`, `not_running` |
| `Refresh` | unary | control | `{}` | `{ status: Status }` once each link has answered or failed, after 10 s at the latest | `closed_off`, `not_running` |
| `Quit` | unary | control | `{}` | `{}` once traffic goes direct, just before the service ends | `closed_off`, `not_running`, `kill_switch_not_enforced` (`remove_failed`), `host_not_restored` |
| `Leave` | unary | control | `{ space_id: string }` (empty: the active one) | `{}` once the machine has left it. The active one: once traffic goes direct and none is active; the service goes on, its API gone for a moment | `Quit`'s, `no_space`, `unknown_space`, `files_elsewhere` |
| `ActivateSpace` | unary | control | `{ space_id: string }` | `{}` once the active space has stopped; the service goes on in the other one, its API gone for a moment | `unknown_space`, `space_unreadable`, `not_running`, `files_elsewhere`, `closed_off` |
| `SetSplitTunnel` | unary | control | `{ split_tunnel: string }` | `{ status: Status }` once the data plane and the kill switch follow | `unknown_split_tunnel`, `split_tunnel_unavailable` (stored anyway), `split_tunnel_not_enforced` (stored, the router keeps the one it had until a retry lays it out), `split_tunnel_incomplete` (stored and in place, the rest of its layout retried), `not_running` (stored for the next start), `closed_off` |
| `TailLogs` | server stream | control (without its details), admin (whole) | `{ lines: uint32 (0: 100), follow: bool }` | stream of `{ lines: [string], missed: uint64 }` | — |
| `Diagnose` | unary | control (host parts: admin) | `{}` | `{ diagnostics: Diagnostics }` | — |
| `HandInMap` | unary | control | `{ map: bytes }`, the signed envelope | `{ version }` once saved; the node runs it seconds later | `map_refused`, `map_not_newer`, `space_not_active` |
| `WatchServers` | server stream | control | `{ servers: [node id], now }` | stream of `{ server, map_version, waiting: [ { place, sealed } ], records: [sealed], now }`, one server's at a time, when it first answers and on each change; with `now` set also every 10 s | `unknown_node`, `closed_off` |

Any call can also fail with `permission_denied`.

Refusals are domain errors, which go-kernel's grpckit sends: the code is the gRPC status's message, and in its details, with what the error says besides, an `ErrorInfo` (`reason`: the code; `metadata`). The words are for who shows them: the command's are in `cmd/thinkpol/refusals.go`.

| Code | gRPC code | What the command says |
|---|---|---|
| `permission_denied` | PermissionDenied | permission denied: only root may do that |
| `closed_off` | FailedPrecondition | this node runs closed off (isolation in config.json): it serves its spaces whenever it runs |
| `not_running` | Unavailable | the node is not running |
| `files_elsewhere` | FailedPrecondition | this service was started with -map or -no-config, so it can't go on without its space: stop it and remove its files by hand |
| `split_tunnel_unavailable` | FailedPrecondition | this space can't build that split tunnel (no chain, or no domestic list): it is kept, and enforced failing closed |
| `split_tunnel_not_enforced` | FailedPrecondition | the choice is stored, but laying it out failed before the router took it: the router keeps the split tunnel it had until a retry succeeds (see the status) |
| `split_tunnel_incomplete` | FailedPrecondition | the choice is stored and in place, but laying out the rest of it (an exit node's device or the OS routing table) failed: retrying (see the status) |
| `unknown_split_tunnel` | InvalidArgument | no such split tunnel: space, off or domestic-direct |
| `unknown_space` | InvalidArgument | this machine has no such space: `thinkpol spaces` lists its spaces |
| `space_unreadable` | FailedPrecondition | this machine's files of that space can't be read (the service's log says why): `thinkpol leave` removes them, and a new join link brings the machine back |
| `space_not_active` | FailedPrecondition | a map of a space that this machine isn't running now: `thinkpol space <name or id>` starts it |
| `map_refused` | FailedPrecondition | not a map this node can use: another space's, or damaged |
| `map_not_newer` | FailedPrecondition | the node has a newer map, or another one with the same version |
| `unknown_node` | InvalidArgument | no such node in this node's map |
| `dns_not_protected` (`causes`: `health.dns_causes` joined by `; `, if there are any) | FailedPrecondition | connected, but DNS is not protected: … the tunnel stays up (<causes>) (owner, 2026-11-29) |
| `start_failed` (`step`) | FailedPrecondition | starting the data plane failed at step "<step>" |
| `kill_switch_not_enforced` (`reason`) | FailedPrecondition | the setting is kept, but the kill switch is not enforced: <reason> |
| `host_not_restored` (`left`) | FailedPrecondition | some of what the service changed on this machine couldn't be put back (<left>), so it runs on, disconnected: try again |

### `Status`

`Status` is the shape that `status`, `connect`, `disconnect` and `split-tunnel` render, and it is inside `Diagnostics`. Fields:

- `isolation`: `supervisor` or `container` on a node that runs closed off, else empty;
- `space_id`, `map_version`, `removed`;
- `spaces`: a device's, active or not: `id`, `active`, `name`, `mode`, and `unreadable` for one whose files don't read;
- `connection`: `stopped`, `starting`, `running`, `retrying`, `removed` or `serving`;
- `reach`: how many of a device's entry nodes answer, of how many, and the one carrying the background traffic; null on a server and while the data plane is down;
- `retrying`;
- `health`: a level (`ok`, `degraded`, `down`), its problems, `dns_causes`, why `dns_not_protected` (empty without it; owner, 2026-11-29), and `rejected`, what of the map `config.json` doesn't allow or the node can't use (`item`, `reason`);
- `data_plane`: MTU, IPv6 and why it is off, last Apply error, peers, neighbors and their links, egresses, skipped entries, listeners, and counters by name; a server's is its worker's report, null with `data_plane_error` (`no_answer`, `bad_report`) when a ready worker gives none;
- `workers`, `public_listeners`, `uplink`: on a server;
- `split_tunnel`, `rules_enforced`, `split_tunnel_unavailable`, `connect_on_boot`: a device's toggles (TP-048 adds the kill switch and `local-network` here); `rules_enforced` is set only while the data plane's router enforces `split_tunnel` (unset while stopped, and while the router still enforces the one it had; a router that enforces it while the rest of its layout is retried leaves it set, with the problem `split_tunnel_incomplete`);
- `sources`: whose word each setting is (a member's, and those the space can have a default for), by its key in `config.json`; `dns.upstream` is what the next connect takes: chosen here, this machine's file, the space, built in (TP-409);
- `maps_refused`, `last_run_crashed`, `last_run_unreadable`;
- `agent_version`: the running agent's `thinkpol version` (TP-298), empty from an older agent;
- `space_name`; `address_rules`: the member's own (TP-371); `apps`: a phone's that use the tunnel, empty for every app;
- `mode`: `tunnel` or `lan`, a device's mode: the member's choice over `config.json`'s (TP-296: in `lan` the route table takes the other nodes' overlay addresses alone, the rules and the split tunnel route nothing, names outside the space resolve direct, the kill switch isn't applied and there is no IPv6 leak guard); `unspecified` on a server;
- no `schema_version` on the wire: the CLI's JSON adds its own (the localapi package doc's "JSON").

`data_plane` also has `interface`, the TUN's name.

Nothing in it is a public address, a key or a secret. Nodes and spaces are opaque hex ids (on a device a peer also has its name in the space), and the addresses are the overlay's. Every string is sanitized by the server and again by the client.

### `Diagnostics`

`schema_version` (9, the service's; `diag`'s JSON says the CLI's), `taken_at`, `os`, `agent_version`, `host_parts`, `status`, `tun`, `last_apply`, `routes`, `policy_rules`, `guard`, `kill_switch`, `dns`, `service_drop_ins`, `service` (Windows: what its service manager has of the service), `last_run`. `routes`, `policy_rules`, `guard`, `kill_switch` and `dns` are host parts: root's only, because they name public addresses (`kill_switch` gives its sets' sizes, not their entries); `last_run` is root's too. The schema version is bumped when a field is removed or renamed or changes type or meaning. An added field doesn't bump it.
