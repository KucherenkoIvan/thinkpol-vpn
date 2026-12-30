# Configuration

Where a setting lives, who may change it, and which value wins. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Three levels

Each level narrows the one above it, never widens it.

| Level | Who sets it | Where | What it holds |
|---|---|---|---|
| Network (the space) | the admin | the signed map, of which a node opens only its own section ([control plane](control-plane.md#the-signed-map)) | everything the space decides |
| Node | the node's owner, as root | `config.json` | how this machine runs; nothing about its members |
| Member | a member of the `thinkpol` group, through the local API | `preferences.pb` | the member's choices on this node; none where it runs [closed off](glossary.md#the-space) |

### Map against config

The map can only narrow what the node allows. At start and with each new map a node applies what its map and its `config.json` have in common. What the map asks beyond that is rejected, named in the status and the log, and the rest (peers, keys, revocations, chains) is taken as usual.

| The map has | And `config.json` | Result |
|---|---|---|
| an endpoint on a transport | doesn't list it | skipped (`transport_not_allowed`); a link left with none is down |
| a listener on a transport | doesn't list it | not opened (`transport_not_allowed`) |
| `ingress` | doesn't list it | not taken (`switch_not_allowed`): only links that the map marks as needing none are accepted |
| `relay` | doesn't list it, or, with LAN or tunnel on, doesn't list `ingress` | not taken: the node forwards nothing |
| `egress` | doesn't list it | not taken: the node is no exit |
| egress, or relay or a listener with LAN and tunnel off | has no `isolation` | `isolation_mismatch`: the node runs nothing of the map |
| LAN or tunnel | has `isolation` | the same |
| a [default](#defaults-from-the-space) for the timings of a transport | doesn't list it | not taken (`transport_not_allowed`) |
| a default for an option of a member's | has `isolation` | not taken (`default_not_usable`), as with a value out of bounds |

One function applies it (`Allowed.Narrow` in `internal/agent/domain`), before anything else reads the map. On a node that runs closed off the worker, which verifies the signed map itself, applies it too.

## Four places

Each is wiped for its own reason, and wiping one never touches another. `thinkpol leave` wipes all but the config, or with other spaces left only what is of that space.

| Kind | Files | Linux | macOS | Written by | Wiping it means |
|---|---|---|---|---|---|
| Config | `config.json` | `/etc/thinkpol/` | `/private/etc/thinkpol/` | the node's owner: by hand, `config init`, `config allow`, `plugin add` or `remove`, or `service install`; the agent only as it joins a space by a join link and finds none | no start until there is a new one |
| Space | `node.key`, `space.pub`, `map.bin`, `seeds/` on a node that runs closed off, and `p2p.json`: how p2p links were last reached, used for a day, the node's own to write | `/var/lib/thinkpol/space/` | `/private/var/lib/thinkpol/space/` | whoever provisions the node, or the service as it [joins by a link](control-plane.md#a-device-joins-by-a-link) | leaving the space |
| Preferences | `preferences.pb`: the device's in the data directory, each space's in `space/` | `/var/lib/thinkpol/` | `/private/var/lib/thinkpol/` | the service | every choice in it back to its default |
| Cache, none on a node that runs closed off | `blobs/<space id>/` | `/var/cache/thinkpol/` | `/private/var/db/thinkpol-cache/` | the agent | nothing: fetched again from peers |

- **On Windows** they are under `%ProgramData%\thinkpol\` ([windows](windows.md#files-and-paths)).
- **Flags move them:** `-config` (the file), `-data` (the directory of `space/` and `preferences.pb`), `-cache` and `-map` (default `<data>/space/map.bin`). The service runs on the defaults.
- **`plugins/`**, in the data directory, has the [plugins'](transports.md#transport-plugins) programs that `thinkpol plugin add` installed. Their users have to get there, so the data directory is then 0711 and `plugins/` 0755; each other file and directory stays its owner's alone.
- **`crash-trace`**, a device service's stderr with its last run's crash, is in the data directory too. It is the only log that a device keeps. It isn't in a log directory, as `/var/log` can be writable by a group.
- **`join.json`**, in the data directory from `thinkpol join <join link>` until the first map is saved or the member stops joining, holds the link and the keys the machine made for it. After a stop it is `join-stopped.json`, until the first start after the link's end or the next `join.json`, so that the link works again on this machine.
- **`spaces/<space id>/`**, in the data directory, is `space/` of each other space the device is in, and `active` the id of the one the member switches to, until the service's next start, a moment later, has put it in place.
- **`left/`**, in the data directory, is `space/` of a machine that has left its space, until its files are removed: seconds, or after a crash the next start.
- **A node that runs closed off caches nothing on disk,** so a seized one exposes no list beyond the seeds it was given. What its worker fetches stays in its memory.
- **Per-boot records** (locks, the connect choice, macOS's route records) are in `/run/thinkpol/`, or `/private/var/db/thinkpol/`. Nobody wipes them by hand.

**One check for all.** Every place and file belongs to root (or the node's user), is writable by nobody else and is never a symlink, and so is every directory on the way from `/`. Nobody else may read a file, `space/`, `seeds/` or `blobs/` either (files 0600, directories 0700). A failed check exits 78 naming the path; a list's own file that fails it is only not used. The one exception is `crash-trace`, which the service manager creates: the agent makes it 0600. A `space.key` or `recovery.key` in the data directory or `space/` is refused, as it can sign the space's maps; another unexpected name is reported and not used.

## Sources and precedence

A setting comes from the first of these that has it: a flag on `up`, `config.json`, for some options [the space](#defaults-from-the-space), the built-in default. What a member can choose, their own choice goes ahead of all. Nothing is read from the environment.

- **Every key of `config.json` but a plugin's `program` has a flag** named after its path in kebab-case: `-dns.upstream`, `-transports.reality.redial.min-wait`. Lists are comma-separated. `thinkpol up -h` lists each with its default.
- **Only a listing grants.** A transport, ingress, relay or egress is allowed by its key in the file, or by `-transports reality,udp` and `-allow relay,egress`, which replace the file's list. A sub-key flag of an entry neither lists exits 78.
- **A transport's `options` are its own,** and it checks them. Their one flag, `-transports.<name>.options`, takes a JSON object whose keys go over the file's.
- **Where the files are and how the node is run** are flags only, never in the file: the four above, `-api-socket`, `-api-group`, `-service`, `-connect`.
- **A bad value in the file stops `up`** even when a flag overrides it.

**No `config.json` exits 78,** unless the machine is in no space yet: then `up` waits for `thinkpol join <join link>`, and joining writes the file, mode `tunnel`, or `lan` when the tunnel wasn't asked for or the admin didn't give it. A file that is there stays as it is: the mode and the kill switch asked for go into the member's [preferences](#preferencespb), and a link whose transport it doesn't list is refused (`config_differs`). `up -no-config` runs without one on purpose: the flags over the defaults, in mode `tunnel` with every transport; with `-isolation` the transports still have to be given. It is refused beside a file.

**`thinkpol config init -mode tunnel|lan`**, or **`-isolation container|supervisor`** for a node that runs closed off, writes a file with every key that has a default, but those the space can have one for, which it would go ahead of, and never over a file. Joining writes the same. It allows ingress, relay and egress only by `-allow`. With `-isolation` it needs `-transports`, and a bare host takes only `supervisor`. `service install` takes the same flags and passes them on when there is no file. **`thinkpol config check`** exits 78 on what `up` would refuse in the file and the flags; it doesn't check the other places or the rest of the host.

**`thinkpol config allow <list>|none`** makes `ingress`, `relay` and `egress` what is listed of them and leaves the rest of the file as it is; a plus before the list (`+ingress,relay`) adds these to what is allowed, which other spaces of the machine may need; without a list it changes nothing. It prints what is allowed then, after the mode of a node that has one: `lan,egress,ingress`.

**`thinkpol plugin add <program>` and `plugin remove <name>`** change one transport's entry and leave the rest of the file as it is ([plugins](transports.md#transport-plugins)). A file that `up` would refuse isn't written: the last transport can't be removed, and a node with isolation `supervisor` gets no plugin.

## config.json

A member's:

```json
{
  "mode": "tunnel",
  "dns": { "upstream": ["192.0.2.53"] },
  "defaults": { "kill_switch": true, "split_tunnel": "domestic-direct" },
  "transports": { "reality": {}, "udp": {} }
}
```

One that runs closed off:

```json
{
  "isolation": "container",
  "relay": {},
  "egress": { "dns_upstream": ["192.0.2.53"] },
  "transports": { "reality": {} }
}
```

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `mode` | enum | `"tunnel"` | none: a file has it or `isolation`, never both | `tunnel`: everything into the tunnel but what the rules send direct. `lan`: only what goes to the space's nodes, beside whatever else the host runs (below). The map never changes it; the member chooses over it (`thinkpol mode`) |
| `isolation` | enum | `"container"` | none | the node runs closed off and only serves; the map never changes it. `container`: the container the agent runs in isolates its one space; least rights; refused on a bare host (`/proc/sys/net` writable, or the host's network namespace). `supervisor`: the supervisor builds network namespaces for the space and runs its worker in them; needs SYS_ADMIN |
| `ingress` | object | `{}` | absent: forbidden | the map may turn ingress on; it has no keys |
| `relay` | object | `{}` | absent: forbidden | as above; a node with LAN or tunnel on relays only if `ingress` is listed too |
| `egress` | object | `{}` | absent: forbidden | as above, with the three keys below |
| `egress.interface` | string | `"wg0"` | the default route's | what members' internet traffic and the exit node's DNS questions for them leave by, for every space, and on a node that runs closed off the links to other nodes that the map sends by it (`by_egress_interface`); the node's other links keep the default route. Missing, down or without an address: members have no internet, and those links are down ([server-agent](server-agent.md)). The agent neither creates nor configures it |
| `egress.private_prefixes` | list of prefixes | `["192.0.2.0/24"]` | none | private ranges the exit node may still reach; no zone, no 4-in-6 |
| `egress.dns_upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | Quad9, then Cloudflare | the exit node's resolvers; asked by `egress.interface` when that is set, so one on the node's own network then doesn't answer |
| `interface_name` | string | `"tp0"` | the platform's | 1–15 printable ASCII, no `/`, `:` or space, not `.` or `..` |
| `log_level` | enum | `"info"` | `"info"` | `debug`, `info`, `warn`, `error` |
| `link_redial_interval_ms` | int | `600000` | `0` | 0 to 3600000: an endpoint of another node is dialed at most once in that time (up to a quarter more, at random), counted from the start of its last dial, whether that failed or its link died later. On Linux, Android and macOS the time a machine sleeps doesn't count. With a large value, a node whose endpoints all had their dial has no link until the time is over, even if it answers again sooner, and a link that moved to another transport goes back later. Replacing a degraded link has its own limits (`redial`), and joining by a link doesn't wait, nor does a member's refresh |
| `suspend_idle_links` | bool | `true` | `false`, `true` on Android | a device closes a link that carried nothing for 3 minutes (16 s while a phone's screen is off), and the next packet opens it again and waits for that ([`path`](../../internal/dataplane/path/doc.go) "Suspended links"). Until then nothing sent to the device arrives. What the map says of a link itself goes first. No effect on a node that runs closed off, or has ingress, relay or egress on |
| `dns.enabled` | bool | `true` | `true` | the node's resolver: in `tunnel` the OS resolves through it; in `lan` only the space's names; an exit node answers members with it |
| `dns.upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | what the OS used | refused with `isolation` (an exit node's is `egress.dns_upstream`) |
| `fail_closed_after_crash` | bool | `true` | `true` | after a crash, with split tunnel `off` or `domestic-direct`, nothing but the entry nodes gets out until the node connects again ([security](security.md#kill-switch)); with `space` only the kill switch does that; holds nothing in `lan` |
| `defaults.<preference>` | the preference's type | `"kill_switch": true` | the built-in default | the choice a member hasn't made, for any [preference](#preferencespb) but `exit` and `transport_choices`, and `routing_rules`, a list of `"match -> action"` ahead of the space's; each optional |
| `transports.reality` | object | `{}` | absent: forbidden | listing it allows `reality` |
| `transports.udp` | object | `{}` | absent: forbidden | listing it allows `udp` |
| `transports.p2p` | object | `{}` | absent: forbidden | listing it allows `p2p`, which the space's admin has to turn on for a link too |
| `transports.<name>.program` | string | `"/var/lib/thinkpol/plugins/pigeon"` | none | written by `thinkpol plugin add`; makes `<name>`, any name but the built-in ones, a [plugin's](transports.md#transport-plugins) transport: the absolute path of its program, which only root can change, nor any directory it is in. The `-transports` flag lists the built-in ones alone. Linux only, and not with `isolation` `supervisor` |
| `transports.<name>.redial` | `"off"` or object | `"off"` | `{ "min_wait": "2m", "max_attempts_h": 4 }` | core's; only `reality` can tell that a link is degraded: `min_wait` 10 s to 1 h, `max_attempts_h` 1 to 60 |
| `transports.<name>.wakeup_limit_seconds` | int | `8` | the transport's: 0 for `udp` and `reality` | 0 to 30: how much longer than usual an answer may take before core counts the link as dead, and a dial as failed. A dead link is found that much later. Set it alike at both ends: with different values the end with the lower one closes links the other would keep |
| `transports.<name>.idle_check` | object | `{ "min": "1m", "max": "2m" }` | the transport's: `{ "min": "5s", "max": "14s" }` for `udp`, `{ "min": "8s", "max": "24s" }` for `reality` | an idle link is checked after a wait drawn from this range: each 5 s to 10 min, `min` not above `max`. A dead idle link is found that much later. Set it alike at both ends: with different values the link is checked as often as the shorter range says. `udp` behind a NAT needs a check before the NAT forgets the mapping |
| `transports.<name>.options` | object | `{}` | `{}` | the transport's own keys, which it checks |
| `transports.reality.options.connect_timeout` | duration | `"2s"` | `"2s"` | 500 ms to under 6 s (the dial's own timeout) |
| `transports.reality.options.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304 |
| `transports.reality.options.loss_threshold_percent` | number | `4` | `4` | 0.5 to 50 |
| `transports.reality.options.coalesce` | bool | `false` | `true` | writes queued frames as full records |
| `transports.udp.options.max_send_mtu` | int | `1420` | 0: no cap | 0, or 756–65535, IPv6 terms (an IPv4 path MTU plus 20). A cap on what the map gives the link, else on 1460: it never raises either (the map's `link_mtu` does). Caps the outer datagrams of `udp` links only, and only what this node sends (RR70) |

**Refused at start (exit 78):** both `mode` and `isolation` or neither, a member's key (`defaults`, `fail_closed_after_crash`, `dns.upstream`) beside `isolation`, no transport listed or one this build doesn't have.

**Mode `lan`** takes only the space's own network into the tunnel ([routing](routing.md)): the rules and the split tunnel route nothing, and there is no kill switch or IPv6 guard. A `kill_switch` that is on is kept there and not applied, which is no problem.

What the link settings do: [link-health](link-health.md#configuration).

## The space directory

The three files are the node's membership; the seeds of a node that runs closed off (its space's lists, provisioned by the admin, each file named by its SHA-256) are part of what the admin gave it. Key files are text, one `field: value` a line. Keygen's admin-side files are written the same way:

| File | Field | Value |
|---|---|---|
| `node.key` | `node-id` | 8 bytes, hex |
| `node.key` | `map-private-key` | X25519, 32 bytes, hex |
| `node.key` | `wireguard-private-key` | Curve25519, 32 bytes, hex |
| `space.pub` | `space-id` | 16 bytes, hex |
| `space.pub` | `signing-public-key` | Ed25519, 32 bytes, hex |
| `space.pub` | `recovery-public-key` | Ed25519, 32 bytes, hex |
| `<name>.pub` (builder) | `node-id`, `map-public-key`, `wireguard-public-key` | as above, public |
| `space.key` (builder) | `space-id`, `ipv6-network`, `signing-private-key` | Ed25519 seed; the network a prefix |
| `recovery.key` (offline) | `space-id`, `recovery-private-key` | Ed25519 seed |

**Typed values.** Each key value starts with its kind: `tpnid:`, `tpmapsk:`, `tpmappk:`, `tpwgsk:`, `tpwgpk:`, `tpsid:`, `tpsignsk:`, `tpsignpk:`, `tprecsk:`, `tprecpk:`. A value of another kind than its field's is refused, so a key pasted into the wrong line is never used.

Joining, the admin app and `thinkpol node keys` make a node's keys on the node, and nothing copies them off it. They never go in the other files. They aren't sealed in the OS's keystore ([node safety](security.md#node-safety)).

## preferences.pb

What the member chose on this node, in two files: `kill_switch`, `allow_local_network` and `connect_on_boot` for the device, in the data directory, and the rest for one space, in its directory. A device whose one file holds both has them separated at the next start. Each is binary protobuf, written whole and atomically by the service, and by nothing else. A choice the member hasn't made is `config.json`'s `defaults`, else [the space's](#defaults-from-the-space), else the built-in default.

| Field | Set by | Built-in default |
|---|---|---|
| `connect_on_boot` | `thinkpol connect-on-boot on\|off` | off |
| `split_tunnel` | `thinkpol split-tunnel space\|off\|domestic-direct` | `space` |
| `exit` | `thinkpol exit <name>` | the space's choice |
| `transport_choices` | `thinkpol transport <server> automatic\|off\|<transport>...` | automatic |
| `kill_switch` | `thinkpol kill-switch on\|off`; `thinkpol quit` and `leave` turn it off | off |
| `allow_local_network` | `thinkpol local-network on\|off` | off |
| `mode` | `thinkpol mode tunnel\|lan`, joining | `config.json`'s `mode`: `tunnel` everything, `lan` only what goes to the space's nodes |
| `address_rules` | `thinkpol address <prefix or site> direct\|tunnel\|block\|remove` | none |
| `apps` | a phone's app alone | every app |

- **`split_tunnel`:** `space` is what the space's rules say. `off` sends everything but the local ranges into the tunnel. `domestic-direct` is `off` with the space's domestic list going direct: the home country's, also for a member travelling abroad.
- **`address_rules`** go ahead of the split tunnel, the first that matches decides. A rule may name a site instead of a prefix: sites come first, whichever was added first, the narrower one ahead, then the prefixes as the member ordered them. Linux before 5.2 refuses a site (`names_unsupported`). Once the member has set one, the list stands in for `config.json`'s `defaults.routing_rules`, empty too. `tunnel` is the exit in use: the chain of the split tunnel's default rule, else the one that the map names for split tunnels; without one it blocks. In a space without rules what no rule names stays direct.
- **`apps`** are the only ones of a phone that use the tunnel, in both modes, by their Android package names; a list with no app is every app. The app itself and Google's push service stay outside whatever the list says, an app that isn't on the phone does nothing there, and what Android downloads for an app goes that app's way. With none of the list on the phone, no app uses the tunnel.
- **A newer binary's choices survive an older one:** the service edits the message as it read it, so a field it doesn't know stays in the file. A `split_tunnel` it doesn't know runs as `off`, with nothing around the tunnel; an unknown `mode` is `tunnel`, an unknown address action blocks.
- **A file that doesn't decode stops the start** (78): read as no choices, it could turn the kill switch off. Removing it takes every choice in it back.

## File formats

- **`config.json` is read strictly.** An unknown key, a key twice or in another case, a null, a wrong type, a value out of bounds, more than one object and an empty file each exit 78 naming the key, so a typo never reads as a default.
- **Linux systemd drop-ins are unsupported**: one can replace the command line, and with it what `config.json` says. `diag` lists any it finds on systemd's unit search path (`service_drop_ins.paths`), to the group too.

## When a change takes effect

| What | When |
|---|---|
| `config.json` | at the next start of `up`; SIGHUP re-reads only the map |
| `split-tunnel` | at once: the call returns once the node stored it and its data plane follows it. A stopped node stores it for its next start and answers `not_running`. If laying it out fails, it stays stored and is retried: `split_tunnel_not_enforced` while the router still has the old one, `split_tunnel_incomplete` once it enforces the new one with the rest missing |
| `address` | as `split-tunnel` |
| `mode` | at once: a connected device goes down and comes back in the other mode, with the kill switch in place meanwhile whatever its toggle, so other connections, the local network's too without the local network allowed, break. A start that fails is `start_failed`, and retried; the mode stays chosen, and the kill switch is as the new mode and its toggle have it |
| `exit` | as `split-tunnel`, with the same codes. One the space no longer offers gives way to the space's choice until it is back |
| `transport` | at once: the link in use carries on until the first of the order answers, or closes if its transport isn't in the order. Turning off the last server that is on disconnects |
| a phone's apps | at once, by [a new VPN](../../mobile/internal/android/phone.go); a connection that is open may break |
| `connect-on-boot` | at the next boot, or the next start after a `quit` |
| `kill-switch`, `local-network` | at once |
| a default of the space | with the map that changes it, as the member's own change would. `dns.upstream`: the next time the node connects. A link's timings: on an open link from its next answer on, without closing it; `link_redial_interval_ms` from an endpoint's next dial; `suspend_idle_links` at once, without closing a link in use |

**Updating the binary** (`thinkpol service update`) writes none of the four places. Going back to an older one needs any key it doesn't know removed from `config.json`; `preferences.pb` needs nothing.

## Defaults from the space

`spec.yaml`, the admin's description of the space, has them under `defaults:`, the space's at the top level and a node's own at the node, with the keys of `config.json` and, for the space, the five switches. The admin app shows them in its window *Defaults* and in each node's.

**The admin app holds one value per option for the space,** and a node follows it until the admin gives it a value of its own. The map builder works out each node's values as it builds the map, and leaves out the space's timings for a transport that none of the node's links has, so a node's section has only the result: a node doesn't learn what the others got, nor that a value is the space's.

**On the node the first that has a value wins:** what the member chose, `config.json`, the map, the built-in default. The file is about this one machine, so it goes ahead of the space. A changed default reaches every node that has nothing of its own, with the next map. `thinkpol status -json` (`sources`) and the command that shows an option say whose word it is.

**The defaults of the last section a node could run hold while it runs,** also when a map leaves it out or asks for what it doesn't do, so the kill switch never opens on the way back. After a restart on such a map there are none (RR20).

**A `config.json` written by an older `config init` or joining has every option,** which goes ahead of the space's: delete from it what the space should say.

**What a node can't use isn't taken** and is reported (`default_not_usable`; `transport_not_allowed` for the timings of a transport it doesn't list), and the rest of the map is. A node that runs closed off has no member, so it takes only the timings of links.

| Options | From the space |
|---|---|
| `kill_switch`, `split_tunnel`, `allow_local_network`, `connect_on_boot`, `dns.upstream`, `suspend_idle_links` | as above |
| `apps` | as above, but `config.json` has no such key: nobody can write that file on a phone, and a computer has no use for the list and doesn't mention it. One phone can't be given every app against the space's list, only its member can choose that |
| `link_redial_interval_ms`, a transport's `idle_check` and `wakeup_limit_seconds` | as above. Both ends of a link need them alike, so the space is the better place anyway. An `idle_check` is one option: with either end of it in `config.json`, the file's holds |
| exit, transports of a link, rules | in the map already, in the space's order |
| [the five switches](nodes.md) | filled in when the admin app adds a machine to set up over SSH or its own computer, and the node's own from then on: a changed default never turns an old node into an exit node. A machine that joins by a link has the two that its join request asks for |
| what a machine allows: ingress, relay, egress, transports, `isolation` | never by the map, as a stolen signing key must not widen it. The admin app writes it when it [sets a machine up over SSH](control-plane.md#a-machine-set-up-over-ssh) |
| what is true for one machine only: names of interfaces, addresses, the log level | no default from the space |

**A default forces nothing.** A member can change each of them. Whoever steals the signing key can change the defaults of members who never chose, as they can change the rules. A device that joined for the tunnel has its kill switch as a stored choice.
