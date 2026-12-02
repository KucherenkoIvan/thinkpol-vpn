# thinkpol-vpn — Configuration revision (proposal)

**Proposal, not approved by the owner.** Nothing here is built. It revises [configuration](configuration.md) as a whole after a run of tickets that each added keys of their own: TP-296 (`routes`), TP-297 (`isolation`), TP-300 (`link_mtu` and the map's per-link MTU), TP-303 (the loss rule's four keys and `connect_timeout`) and TP-305, in flight (`notsent_lowat`). The link-health redesign (docs/design/link-health.md, a proposal on its own branch) adds more knobs and leaves their level to this note; its H3 and H4 tickets wait for this revision. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

Revised once after review (2026-12-02); §8 lists each review item and how it was resolved.

**What changes for the owner, if approved**

1. **Four levels instead of three:** the map's space-wide policy and the map's per-link settings become separate levels. Node and device stay as they are.
2. **A placement test** says which level each new setting goes to. It asks, in order: does the setting give the space power over the machine, must both ends of a link agree on it, does a censor see it, is it a fact only the operator knows, or is it the member's choice.
3. **Every setting has a class** that says how its levels combine: a ceiling, an agreement, a limit, a space value, a local value or a member's toggle. A **limit** (the redial ladder, the loss threshold) is a limit from the day it ships, even while the map carries nothing to narrow, so its meaning never changes underneath the operator.
4. **`node.json` gets sections:** `server`, `device`, `dns`, `links`, `transports.<name>`, and TP-183's ceiling under `server`. Flags and variables are named after the dotted path, by one rule, generated from the one struct the agent already binds with go-kernel's `config` tags.
5. **Unit and naming conventions:** duration strings, `_percent`, `_bytes`, and keys that say what they apply to.
6. **Fixes to rules the code breaks today:** an unknown `THINKPOL_*` variable exits 78, and a key for the other mode is refused rather than ignored. The node's kill-switch keys become device defaults under a name of their own.
7. **`standby` gets three levels:** a node ceiling, a member's toggle on a device (the kill switch's pattern) and, later, the map's per-link value. They combine toward `off` only: any level saying `off`, or two naming different modes, gives `off`. The effective default is `off` everywhere.
8. **Migration with aliases:** old keys, flags and variables keep working for at least two releases and 90 days, and are reported as deprecated. `service update` checks the node file with the new binary before it swaps. A hard break would leave no `node.json` that both an old and a new binary read. `device.json` gains one key, written only once a member sets it; the map format doesn't change.

## 1. Inventory

Every setting as of master plus TP-305's branch, 2026-12-02. **Kinds:** D is a device, S a server; "both" means both. **Effect:** when a change takes effect.

### 1.1 Node settings (`node.json`, a flag on `up`, a variable)

The precedence is flag, then variable, then `node.json`, then the default. Every row takes effect at the next start of `up`.

| Setting | `node.json` | Flag | Variable | Type | Default | Bounds | Kinds | Ticket |
|---|---|---|---|---|---|---|---|---|
| run mode | `mode` | `-mode` | `THINKPOL_MODE` | enum | `device` | `device`, `server` (`auto` refused with a message) | both | TP-011, TP-111 |
| server isolation | `isolation` | `-isolation` | `THINKPOL_ISOLATION` | enum | `namespaces` | `namespaces`, `container` (`container` refused outside server mode) | S (a device silently accepts `namespaces`) | TP-297 |
| TUN name | `interface` | `-interface` | `THINKPOL_INTERFACE` | string | the platform's | 1–15 printable ASCII characters, no `/`, `:` or space | both | TP-011 |
| sender's link MTU cap | `link_mtu` | `-link-mtu` | `THINKPOL_LINK_MTU` | int (IPv6 terms) | 0, the map's or the transport's | 0, or 756–65535 | both; `udp` only (stream transports ignore it) | TP-011, TP-300 |
| log level | `log_level` | `-log-level` | `THINKPOL_LOG_LEVEL` | enum | `info` | `debug`, `info`, `warn`, `error` | both | TP-011 |
| map file poll | `map_poll` | `-map-poll` | `THINKPOL_MAP_POLL` | duration string | `5s` | ≥ 100ms | both | TP-011 |
| resolver on | `dns` | `-dns` | `THINKPOL_DNS` | bool | true | — | both | TP-020 |
| resolver upstreams | `dns_upstream` | `-dns-upstream` | `THINKPOL_DNS_UPSTREAM` | list (JSON array; comma-separated in the flag and the variable) | D: what the OS used; S: public resolvers | `IP` or `IP:port` | both, with a different meaning in each mode | TP-020, TP-098 |
| exit's reachable private prefixes | `egress_allowed` | `-egress-allowed` | `THINKPOL_EGRESS_ALLOWED` | list of prefixes | none | valid prefixes, no zone, no 4-in-6 | S (a device ignores it silently) | TP-014 |
| kill switch default | `kill_switch` | `-kill-switch` | `THINKPOL_KILL_SWITCH` | bool | false (PRD D4) | refused with `routes: overlay` | D (a server ignores it silently) | TP-048 |
| allow-LAN default | `allow_lan` | `-allow-lan` | `THINKPOL_ALLOW_LAN` | bool | false | — | D (a server ignores it silently) | TP-048 |
| crash posture | `fail_closed_after_crash` | `-fail-closed-after-crash` | `THINKPOL_FAIL_CLOSED_AFTER_CRASH` | bool | true | — | D (a server ignores it silently) | TP-048 |
| route scope | `routes` | `-routes` | `THINKPOL_ROUTES` | enum | `all` | `all`, `overlay` (refused on a server, and with `kill_switch`) | D | TP-296 |
| loss rule on | `redial_on_loss` | `-redial-on-loss` | `THINKPOL_REDIAL_ON_LOSS` | bool | true | — | both, dialed `reality` links | TP-303 |
| loss threshold | `redial_loss_threshold` | `-redial-loss-threshold` | `THINKPOL_REDIAL_LOSS_THRESHOLD` | number, a percent | 4 | 0.5–50 | both, dialed `reality` links | TP-303 |
| wait after a try | `redial_min_wait` | `-redial-min-wait` | `THINKPOL_REDIAL_MIN_WAIT` | duration string | `2m` | 10s–1h | both, dialed `reality` links | TP-303 |
| tries per hour | `redial_max_per_hour` | `-redial-max-per-hour` | `THINKPOL_REDIAL_MAX_PER_HOUR` | int | 4 | 1–60 | both, dialed `reality` links | TP-303 |
| one TCP connect's bound | `connect_timeout` | `-connect-timeout` | `THINKPOL_CONNECT_TIMEOUT` | duration string | `2s` | 500ms to under 6s (the dial's own timeout) | both, `reality` dials | TP-303 |
| unsent bytes bound | `notsent_lowat` | `-notsent-lowat` | `THINKPOL_NOTSENT_LOWAT` | `"auto"`, or an int in bytes | `"auto"`: an adaptive bound computed from thinkpol's own path signals | `"auto"`; 0 (the kernel's behaviour); or a fixed byte count, 4096–4194304 | both, `reality` sockets, Linux and macOS (Windows ignores it) | TP-305 (branch, reworked: the fixed 16 KiB default became `"auto"`) |

### 1.2 Run and location settings (a flag or a variable only, never `node.json`)

| Setting | Flag | Variable | Type | Default | Kinds | Ticket |
|---|---|---|---|---|---|---|
| state directory | `-state` | `THINKPOL_STATE_DIR` | path | the OS's | both | TP-011 |
| map file | `-map` | `THINKPOL_MAP` | path | `map.bin` in the state directory | both | TP-011 |
| local API socket | `-api-socket` (`-socket` planned as its name, F7) | `THINKPOL_API_SOCKET` | absolute path, empty for none | the OS's | both | TP-022 |
| local API group | `-api-group` | `THINKPOL_API_GROUP` | a name or gid | `thinkpol` | both | TP-022 |
| run as the service | `-service` | `THINKPOL_SERVICE` | bool | false | D (a server ignores it) | TP-166 |
| connect at start | `-connect` | `THINKPOL_CONNECT` | bool | true | D, not read with `-service` (a server ignores it) | TP-011 |

Command options that are not settings are left out of the count: `service install -user`, `service update -wait` and `-force`, and `dev map build -insecure-secrets-seed`. `THINKPOL_CONNECT_ON_BOOT` is refused with exit 78 and a message (TP-166).

### 1.3 Device settings (`device.json`, written by the service)

| Key | Type | Set by (local API) | Default | Effect | Ticket |
|---|---|---|---|---|---|
| `connect_on_boot` | bool | `thinkpol connect-on-boot` (`SetConnectOnBoot`) | false (PRD D5) | the next boot | TP-166 |
| `rule_preset` | enum, **kebab-case** values: `space`, `everything`, `all-but-domestic` | `thinkpol rules preset` (`SetRulePreset`) | `space` | at once | TP-166 |
| `rules` | list of `"match -> action"`, at most `rules.MaxLocalRules` | not settable through the API yet | none | the next start | TP-166 |
| `kill_switch` | bool, written once a member sets it | `thinkpol kill-switch` (`SetKillSwitch`) | the node's `kill_switch` | at once | TP-048 |
| `allow_lan` | bool, written once a member sets it | `thinkpol allow-lan` (`SetAllowLAN`) | the node's `allow_lan` | at once | TP-048 |

### 1.4 The map, through the spec (`dev map build`)

Map changes take effect on the map's apply, at the next poll or on SIGHUP. Every node runs the map's own part. Spec changes take effect after the next build and distribution, and every build draws fresh secrets.

| Spec field | Map field | Type | Default | Level it binds | Ticket |
|---|---|---|---|---|---|
| `lab` | none | bool | false | the build | TP-061 |
| `space.name` | `Section.space_name` | DNS label | none | space | TP-020 |
| `space.ipv4` | `NodeSettings.ipv4_network` | prefix in 100.64.0.0/10 | 100.64.0.0/10 | space | TP-004 |
| `space.ipv6` | `NodeSettings.ipv6_network` | ULA /48 | from `space.key` | space | TP-004 |
| `lists[]` (`name`, `file`) | `Header.blobs`, `Section.blobs` | blob refs | none | space | TP-016 |
| `rules[]` | `Section.rules` | `match -> action` | none | space (every device) | TP-015 |
| `chains[]` (`name`, `exit`) | `Section.chains` | name, server | none | space | TP-015 |
| `presets` (`domestic`, `chain`) | `Section.presets` | names | none | space | TP-018 |
| `nodes[].name`, `kind` | `NodeSettings.name`, `kind` | label; `server` or `device` | none | node | TP-004 |
| `nodes[].ipv4`, `ipv6` | `NodeSettings.ipv4`, `ipv6` | addresses | the lowest free | node | TP-004 |
| `nodes[].endpoints[]` | `Link.endpoints` (address, transport) | `transport://ip:port` | none | link (dialer's end) | TP-004 |
| `nodes[].listen[]` | `NodeSettings.listeners` | `transport://ip:port` | derived from endpoints | node | TP-004 |
| `nodes[].reality.target`, `server_names` | `RealityListenSettings`, `RealityDialSettings.server_name` | ip:port; names | none (required with `reality` endpoints) | node (listener) and link (dialer) | TP-087 |
| `nodes[].ingress`, `egress` | `NodeSettings.allow_ingress`, `allow_egress` | bool | false (refused on a device) | node, capped by TP-183's ceiling later | TP-013 |
| `nodes[].lists` | `Section.blobs` (named) | names | none | node | TP-016 |
| `nodes[].link_mtu` | `Endpoint.link_mtu`, `InboundLink.link_mtu` (the smaller of the two ends') | int (IPv6 terms) | 0, the transport's | **both ends of every link of the node** | TP-300 |
| `paths[]` | peers, links, routes, credentials | lists of node names | none | space | TP-004 |

The map also carries fields that **no spec field sets**. Only code or tests reach them:

| Map field | Type | Default | Binds |
|---|---|---|---|
| `Shaping` (padding buckets or random, `batch_window_us`, `jitter_us`, `cover_interval_us`), per link and per end | proto message | none | one end; the receiver undoes it from the wire format alone |
| `RealityListenSettings.time_window_s` | int, seconds | 0, which means 300 (also the maximum) | the listener |
| `RealityDialSettings.fingerprint` | string | `chrome` | the dialer |
| `Section.min_reader` | int | set by the builder | the section |

### 1.5 Built-in constants that are tunables in disguise

The last column recommends whether each stays internal; for the link timers it agrees with link-health.md ("Configuration").

| Constant | Value | Where | Stay internal? |
|---|---|---|---|
| busy-link quiet S | 0.5–1.5 s, drawn | `path.Options.Burst` | yes: liveness math (path-liveness.md) rests on it |
| response bound R | 250 ms–1 s | `path.Options.Response` | yes |
| idle probe range I | `reality` 8–24 s, `udp` 5–14 s | `path.defaultIdle`, `Options.IdleDefault` | yes. A censor sees these ranges (owner's decision 2 of 2026-11-22). If one is ever exposed, it is a space value, never node |
| control hold | 500 ms | `transport.MaxControlHold` | yes |
| dial timeout | 6 s | `path.DefaultDialTimeout` | yes; `connect_timeout` is bounded by it |
| dial backoff | 250 ms to 5 s | `Options.RedialMin`, `RedialMax` | yes (link-health.md keeps it built-in, adding jitter and the short-lived ladder) |
| return to a preferred endpoint: proof, retry, keep, strikes | 3 s; 2 s–60 s; 30 s; 10 × proof; 5 strikes | `PreferProof`, `PreferRetry`, `maxKeep`, `youngFor`, `maxStrikes` | yes (link-health.md keeps them built-in) |
| failover hold-down | 20 s | `path.Failover{HoldDown}` | yes (link-health.md keeps it built-in) |
| link queue | 256 packets, CoDel 5 ms / 100 ms | `Options.QueueLen`, `codelTarget`, `codelInterval` | yes (TP-302 measured them) |
| loss rule window, sample, trial, retirement | 512 KiB, 2 s, 2 min, 3.5 min | `path` loss tuning, `lossTrial`, `shadowAfter` | yes; `shadowAfter` couples the listener to the dialer's trial, so it must never become a one-end knob (link-health.md H2b moves both to one shared place) |
| MTU raise hold | 10 s | `dataplane.DefaultMTURaiseHold` | yes |
| V1 liveness | probe every 2 s, dead after 6 s | `probeEveryV1`, `deadAfterV1` | yes (old peers only) |
| `reality` handshake, target dial, target recheck | 15 s, 10 s, 10 s–2 min | `reality` listener | yes |
| clock skew | 5 min | `transport.MaxClockSkew` | yes, it is the ceiling of `time_window_s` |
| `udp` connection-id period, sender takeover | 1 h, 30 s | `udp` | yes |
| kill switch re-apply, direct-destination expiry | 10 s, 30 s | `killSwitchReapply`, `firewall.DirectTimeout` | yes |
| retry after a failed apply or start | 5 s (a server's 60–140 % of it) | `agent.RetryAfter` | yes |
| DNS cache | max TTL 1 h, negative 30 s to 5 min | `dns` | yes |
| worker reply window | 2 min | `supervisor.replyWindow` | yes |
| local API group cache | 10 s, failures 5 s | `localapi` | yes |

### 1.6 Lab-only knobs

These are read only with `THINKPOL_LAB=1`. A value outside the bounds falls back to the product's, except the legacy queue, which refuses one.

| Variable | Overrides | Bounds |
|---|---|---|
| `THINKPOL_LAB_MTU_RAISE_HOLD` | MTU raise hold | 100 ms to under 10 s |
| `THINKPOL_LAB_KILL_SWITCH_REAPPLY` | kill switch re-apply | 1 s to under 10 s |
| `THINKPOL_LAB_PATH_LEGACY_QUEUE` | the pre-TP-302 link queue | 1–65536 packets |
| `THINKPOL_LAB_WG_TIMER_SCALE` | WireGuard's timers in the lab build | the lab's |

**Count:** the six surfaces hold 65 settings:

- 19 node settings, 6 run settings and 5 device keys;
- 24 spec fields and 7 map-only fields (the 4 shaping fields counted one by one);
- 4 lab knobs.

Besides these, 20 groups of built-in constants are tunables in disguise.

## 2. Problems

### P1. One name, two meanings: `kill_switch` and `allow_lan`

In `node.json` these keys are a default that holds until a member sets the toggle. In `device.json` they are the member's value. A member's value overrides the node's both ways, so the node level can't require the kill switch on. configuration.md says each level narrows the one above it, and that isn't so for these two keys: the node gives a default, not a limit. Anyone reading either file can't tell from the name which kind of value it is.

The same trap waits for the redial keys: today a plain node value, they would silently become a limit once the map carries link policy. §3.6 makes them limits from the start.

### P2. Three unrelated "egress" settings

- `egress_allowed` (node): private prefixes an exit may still reach. It widens a built-in refusal.
- `allow_egress` (map): this server may be an exit.
- TP-183's ceiling will add a third: the node allows egress at all.

The first two are near-anagrams with unrelated meanings.

### P3. Units

- `redial_loss_threshold` is written as a percent (4), and the code converts it to a fraction (0.04). Nothing in the key's name says a percent is wanted. A fraction written by mistake (0.04) is refused only because it falls under the 0.5 floor, and TP-303's ticket wrote "about 2 %" of a default that is 4.
- Durations are strings in the files (`"2m"`) and integers with a unit suffix in the map (`time_window_s`, `batch_window_us`).
- `notsent_lowat` takes bytes or `"auto"`, and its name says neither.
- Lists are JSON arrays in the file but comma-separated in a flag or a variable. That is acceptable, but nowhere written down as the rule.
- MTUs are in IPv6 terms, which is unusual. It is documented in three places, but no name shows it.

### P4. Names that don't say what they apply to

- `connect_timeout` and `notsent_lowat` are `reality`'s alone, and `redial_*` too, since loss is read from TCP_INFO.
- `link_mtu` acts on `udp` alone, and only on what this node sends; stream transports ignore it.
- `notsent_lowat` is kernel jargon (`TCP_NOTSENT_LOWAT`).
- `routes` holds a route scope, which status calls `route_scope`.
- `rule_preset`'s values in `device.json`, a machine file, are kebab-case (`all-but-domestic`). The F5 verdict makes enumerated values snake_case and keeps kebab-case for what people type.
- The `redial_` prefix stands in for a section, and the link-health knobs would add another such prefix.

### P5. Per-link settings stored per node

- **One value for every link.** The loss rule, `connect_timeout` and `notsent_lowat` apply to every link of the node: to a device's near relay and its far one alike, and to a server's links with other servers and with devices alike. None can vary by neighbour, endpoint or transport.
- **The spec's `link_mtu` is per node.** It states a fact about the node's own network well, since a link takes the smaller of its ends'. But a fact about one path between two nodes (a tunnel under one link) has no field.
- **Map fields nothing sets.** The map can say shaping, the `reality` time window and the fingerprint per link or per listener, and no spec field sets them (§1.4).

### P6. Map fields bind both ends; node keys bind one, under the same name

The spec's `link_mtu` binds both ends: the map gives each end the smaller of the two. `node.json`'s `link_mtu` caps only what this node sends.

That leaves a gap. An operator whose uplink is smaller than the map says sets `node.json` `link_mtu`. Their node then sends small enough, but the far end still sends at the map's size, and those datagrams cross the same small uplink and are lost without a word (RR70). The key fixes half the problem it is there for, and its name, shared with the spec's, hides that.

The other one-end node keys (`connect_timeout`, the loss rule, `notsent_lowat`) are sound as one-end settings: only the dialer, or only this socket, acts on them. The listener's retirement of a moved link (`shadowAfter`) assumes the dialer's trial length. That holds only because both are constants.

### P7. configuration.md's own rules, broken

1. **Narrowing.** See P1. `egress_allowed` widens egress's refusals, which is the operator's right on their machine, but TP-183 must put it under the ceiling.
2. **Strict parsing stops at the file.** An unknown key in `node.json` exits 78. An unknown `THINKPOL_*` variable is ignored. A typo in a container run line, such as `-e THINKPOL_REDIAL_MIN_WAITT=10s`, runs with the default and says nothing. Variables are how a container is configured (the runbook's run line). The same blindness makes a renamed variable unsafe to roll back across (§5.5).
3. **Exit 78 for a key that doesn't apply.** Only some keys are checked against the mode. `routes: overlay` on a server is refused, and `isolation: container` on a device. `kill_switch` on a server is not.
4. **`device.json` strictness against rollback.** An older binary refuses a `device.json` with keys it doesn't know (documented). Any rename there would strand every device that rolls back.

### P8. Keys ignored without a word

- A server ignores `kill_switch`, `allow_lan`, `fail_closed_after_crash`, `-service` and `-connect`.
- A device ignores `egress_allowed` and `isolation: namespaces`.
- A node whose links are all `udp` ignores the loss rule, `connect_timeout` and `notsent_lowat`.
- Windows ignores `notsent_lowat`.
- Stream transports ignore `link_mtu`.
- `dns_upstream` means a domestic resolver on a device and the exit's upstream on a server. The role is the same, but the meaning isn't.

### P9. No effective value and no source

`status` shows a few settings (`route_scope`, the kill switch) but not the rest, and never where a value came from (flag, variable, file, map, default). configuration.md already lists this as an open question. It gets worse with every level added.

### P10. A fourth surface, undocumented

The `THINKPOL_LAB_*` knobs change product constants in the product binary, gated only on `THINKPOL_LAB=1`. They are bounded and safe. Still, configuration.md doesn't list them, and the strict-variable rule (P7.2) needs them on an allowlist.

### P11. Growth, and two registries in waiting

There are 19 flat keys today. The link-health knobs add about six more, and TP-183 adds a nested ceiling. A flat namespace with prefixes is already straining.

Each key is also written out three times: as a field of `Config` with go-kernel `config` tags (the variable and the flag), as a field of `NodeSettings` (the file), and as a hand-written line of `ApplyNodeFile` and `check`. A new table beside those would be a fourth.

### P12. One node value for every space

On a server that serves several spaces, a node key applies to every space's worker. This is already an open question in configuration.md. It stays open here, but the sections below leave room for it (§3.4).

## 3. The proposed model

### 3.1 Levels

| Level | Who sets it | Where | Who sees it | What it holds |
|---|---|---|---|---|
| **Space policy** | the admin | the map, resolved by the builder into each node's part | the nodes it concerns, as resolved values only | rules, chains, presets, names, ranges; the space's **link policy** (the redial ladder, returns, swaps, `reality`'s loss threshold: §4), later a minimum for members' toggles |
| **Link** | the admin, or the builder from facts | the map, on each link's endpoint and inbound link, per end | the link's two ends | transport, address, credential and transport settings; MTU; shaping; per-link overrides of the space's link policy |
| **Node** | the operator, as root | `node.json`, flags and variables | this machine | the ceiling (including `links.max_standby`); mode and isolation; the machine's facts (interface, DNS upstreams, its network's MTU, socket tuning); **limits** on the space's link policy; defaults for the member's toggles |
| **Device** | a member, through the local API | `device.json` | this device | connect-on-boot, rule preset and own rules, kill switch, allow-LAN, standby |

The map stays one message. Space policy and link are two levels because they answer different questions: what the space wants of every link, and what this one link is. Nodes never see a space default, only each link's resolved value. That is the rule the node-groups proposal already makes (S1).

### 3.2 Where a setting belongs

Ask the questions in order; the first yes places the setting.

1. **Does it give the space power over the machine or its resources?** This covers listening publicly, forwarding, egress, relaying and isolation, and also a connection held open for the link's life, with the battery and data it costs this machine (a `hot` standby). Then it goes to the **node, as a ceiling**: the map may ask, and the effective value is what both allow (TP-183; PRD, "The node's own configuration caps the map"). Where the resource is the member's (a device's battery), the member's toggle caps it too. The built-in default counts until someone sets one, so a map can't opt a node in. Why: a stolen signing key must not turn a member's machine into an exit, nor make it hold connections it didn't agree to.
2. **Must both ends of a link agree, or does one end's value change what the other must do?** This covers MTU, transport settings, credentials and the time window. Then it goes in the **map, per link**, because only the map sees both ends. A node may at most cap such a value where capping one end is safe, and it never sets one.
3. **Does it change what a censor sees across the space, or the load on other nodes?** This covers rhythms, retry patterns, idle links and shaping. Then it is **space policy**, overridable per link. If the setting has a **safe direction**, the one that adds no traffic, tell or held connection, it is a **limit**: a node may move it only that way (§3.6). If it has none, so that each value trades one tell for another, it is a **space value**: the map alone sets it, and a node has no key for it. Why: the admin answers for the space's fingerprint (a fleet-wide default is one, RR32's reasoning), and a node's operator answers for their own node, which a narrower value can only make quieter.
4. **Is it a fact about this machine or its network that only its operator knows?** This covers the interface, upstream DNS, the uplink's MTU, kernel buffers, the time a connect takes on this uplink, logging and the map file. Then it goes to the **node** as a **local value**, which it alone sets.
5. **Is it the member's choice on their device?** Then it goes to the **device**. The node gives defaults, and the space may one day set a minimum (Q8).

Applied to today's settings and link-health's:

| Setting | Test | Class | Level |
|---|---|---|---|
| mode, isolation, ingress, egress, relay, egress private prefixes | 1 | ceiling | node; the map asks for ingress and egress |
| `standby` | 1: a held connection, this machine's battery and data | ceiling | node (`links.max_standby`) and, on a device, the member's toggle; the map's value per link; combined toward `off` only (§3.7) |
| link MTU | 2 (both ends) and 4 (the uplink) | agreement | map per link (binding); the node only caps what it sends |
| shaping, `reality` time window, fingerprint | 2 and 3 | agreement | map per link |
| redial ladder (`on_degraded`, `min_wait`, `max_per_hour`), `udp`'s redial switch, `reality`'s loss threshold | 3, with a safe direction | limit | space policy per link; the node narrows |
| `return_to_preferred`, `swap_on_degraded` | 3, no safe direction | space value | map only; the built-in default until the map carries it |
| `connect_timeout` | 4: a fact about this uplink's SYN loss | local | node, under `transports.reality` |
| `notsent_lowat` | 4: a socket's buffer | local | node, under `transports.reality` |
| interface, log level, map poll, DNS | 4 | local | node |
| `routes`, `fail_closed_after_crash` | 4: the operator's on this machine; a member can't change them | local | node, under `device` |
| kill switch, allow-LAN, preset, connect-on-boot | 5 | member | device; the node gives the defaults |

**No safe direction, why.** `return_to_preferred` false stops the returns' proof dials (RR71's tell), but leaves the traffic on a fallback, often the transport the space ranked lower because a censor reads it more easily. `swap_on_degraded` true moves traffic between transports (RR73's tell); false keeps it on a link known to be throttled. Either way a node trades one tell for another that the space's other nodes share, so the choice is the admin's alone.

The settings that change level are the redial ladder, the loss threshold, `return_to_preferred` and `swap_on_degraded`. configuration.md has the first two at node level (owner, 2026-11-07). Under this note they stay settable at the node as limits, which mean the same thing as today's values while the map is silent (§3.6), and the map becomes their source when it can carry them (T9, Q1).

### 3.3 Naming and units

- **Keys** are snake_case. Groups are nested objects, and a key never repeats its section: `links.redial.min_wait`, not `links.redial.redial_min_wait`.
- **Flags** are the dotted path in kebab-case: `-links.redial.min-wait`. Go's flag package takes dots. Top-level keys keep their flags (`-mode`, `-map-poll`).
- **Variables** are `THINKPOL_` followed by the path uppercased, with dots and dashes turned into `_`: `THINKPOL_LINKS_REDIAL_MIN_WAIT`. Two paths could derive one name (`links.redial_x` and `links.redial.x`); a test over the whole registry refuses any collision, between new names and against the old names kept as aliases (T1).
- **One struct** holds every node setting; flags, variables, the file's keys and the CLI reference's table are derived from it, so they can't drift apart (§3.5, T1).
- **Durations** are Go duration strings everywhere a person writes one: `node.json`, `device.json`, the spec, flags and variables (`"2m"`, `"500ms"`). The map keeps integers with a unit suffix (`_ms`, `_us`), as a machine format should, and the spec converts.
- **Shares** are a number in percent, and the key ends in `_percent`: `loss_threshold_percent: 4`. Rejected: a fraction, because docs, status and tickets all speak in percent, and a mistyped 4 read as a fraction would mean 400 %. Also rejected: a `"4%"` string, because a number checks its own type.
- **Sizes** are whole bytes, and the key ends in `_bytes`. A size key may also take a keyword where the setting has a mode (`"auto"`); the suffix still says what a number means. MTUs are the exception: `mtu` is bytes by convention and in IPv6 terms, which is stated once in the reference.
- **Rates** look like `max_per_hour`.
- **Booleans:** a switch is named for what it turns on (`redial.on_degraded`, `return_to_preferred`; `dns.enabled` where nothing more specific fits). A member's toggle keeps its own name (`kill_switch`, `standby`). The CLI keeps `on|off` (F6).
- **Ceilings** start with `max_` when the key sits beside the value it caps or could be mistaken for it: `links.max_standby`, `links.max_send_mtu`.
- **Enumerated values** are snake_case in files (F5) and kebab-case where people type them. `device.json`'s `rule_preset` values stay kebab-case as a frozen exception: changing them would strand a rollback (P7.4).
- **Lists** are JSON arrays in files and comma-separated in a flag or a variable.
- **Every key says where it applies** through its section: `server.*`, `device.*`, `transports.<name>.*`. A key in a section that doesn't apply is refused (§3.6).
- **Names say what they bound.** `notsent_lowat` becomes `transports.reality.unsent_limit_bytes` (the reference names `TCP_NOTSENT_LOWAT`). `egress_allowed` becomes `server.egress_private_prefixes`. The node's `link_mtu` becomes `links.max_send_mtu`, a cap on what this node sends. The spec's per-node `link_mtu` becomes `uplink_mtu`, a fact about the node's network.

### 3.4 Grouping: the shape of `node.json`

```json
{
  "mode": "server",
  "log_level": "info",
  "interface": "tp0",
  "map_poll": "5s",
  "dns": { "enabled": true, "upstream": ["192.0.2.53", "[2001:db8::53]:53"] },
  "server": {
    "isolation": "container",
    "ceiling": { "ingress": true, "egress": true, "relay": true },
    "egress_private_prefixes": ["192.0.2.0/24"]
  },
  "device": {
    "routes": "all",
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": false, "allow_lan": false, "standby": "off" }
  },
  "links": {
    "max_send_mtu": 1420,
    "max_standby": "hot",
    "redial": { "on_degraded": true, "min_wait": "2m", "max_per_hour": 4 }
  },
  "transports": {
    "reality": { "connect_timeout": "2s", "loss_threshold_percent": 4, "unsent_limit_bytes": "auto" },
    "udp": { "redial_on_degraded": false }
  }
}
```

- `mode` stays at the top. It is the ceiling's preset (TP-183: `device` or `server`), and `server.ceiling` holds the capabilities within it. A `server` section in device mode is refused (exit 78), as is a `device` section in server mode.
- `map_poll` stays a top-level key. A `map` section would give `-map.poll` beside `-map`, the map file's path, two flags a reader would take for one setting. The map file's path is a run setting (§1.2) and stays out of the file.
- `device.defaults` takes over the node's `kill_switch` and `allow_lan` (P1), and holds the member's `standby` default (§3.7). The name says what they are.
- `links` holds what applies to every link of the node, whatever the transport: the redial ladder's limits, the standby ceiling and the MTU cap. `return_to_preferred` and `swap_on_degraded` have no node key (§3.2).
- `transports.<name>` holds a transport's own node settings (§3.5): its local values (`connect_timeout`, `unsent_limit_bytes`) and its limits (`reality`'s loss threshold, `udp`'s redial switch).
- **Per-space room (P12).** A later `spaces.<space id>` object may hold `links` and `transports` again, narrowing the node's for one guest space. Its shape is the same, so no rename is needed when it comes.
- **`device.json`** keeps its shape and gains one key, `standby` (§5.2).
- **The spec** gains a per-pair section and a space policy section, both optional:

```yaml
nodes:
  - name: server-1
    uplink_mtu: 1420          # was link_mtu: this node's network, binds both ends of its links
    reality: {target: 192.0.2.80:443, server_names: [www.example.net], time_window: 5m}
links:                        # optional, one entry per pair of neighbours a path links
  - between: [device-a, server-1]
    mtu: 1400                 # this link only, binds both ends; the smaller of it and the ends' uplink_mtu
    shaping: {padding: {buckets: [512, 1024, 1500]}}   # both ends alike, or per end with from: <node>
    redial: {min_wait: 5m}                             # overrides the space's for this link
policy:                       # the space's link policy, every link unless a links entry overrides it
  links:
    redial: {on_degraded: true, min_wait: 2m, max_per_hour: 4}
    return_to_preferred: true
    swap_on_degraded: false
    standby: hot              # asks; each node's ceiling and member decide
    transports: {reality: {loss_threshold_percent: 4}, udp: {redial_on_degraded: false}}
```

The builder resolves the policy for each link, with a `links` entry's override winning, and writes the result into the map: the transport-agnostic part into a `LinkPolicy` on the dialer's `Link` (policy runs only where a link is dialed, so the accepting end's `InboundLink` carries none), and each transport's part into that transport's own dial settings (`reality`'s threshold into `RealityDialSettings`). Nodes never see `policy`.

### 3.5 Per-transport settings, and one registry

A transport owns its configuration at every level, as it already owns its map settings (opaque bytes it encodes and decodes):

| Level | Today | Proposed |
|---|---|---|
| map | `Listener.settings`, `Endpoint.settings`, `InboundLink.settings`: bytes the transport decodes | unchanged; a transport's share of the link policy (`reality`'s loss threshold) goes into its own settings message, never into the generic `LinkPolicy` |
| spec | `nodes[].reality` (listener) | `nodes[].transports.<name>` for the listener, `links[].transports.<name>` for a link, `policy.links.transports.<name>`; `reality:` stays an alias |
| node | flat keys (`connect_timeout`, `notsent_lowat`) | `transports.<name>`: a section the transport declares |

**The registry is the struct the agent already has.** `agent.Config` binds every node setting's variable and flag through go-kernel's `config` package (`env:`, `default:`, `flag:`, `help:` tags; `config.BindFlags`, v0.20.0, which walks nested structs). The file side is a second struct (`NodeSettings`) and hand-written code (`ApplyNodeFile`, `check`). T1 adds thinkpol's own tags to the same fields and derives the file side from them by reflection:

| Tag | Says |
|---|---|
| `json:` | the key in its section, which gives the dotted path |
| `class:` | `ceiling`, `agreement`, `limit`, `local` or `member` (§3.6) |
| `narrower:` | for a limit or a ceiling, the safe direction: `false`, `longer`, `lower`, `higher`, or an order (`off<cold<hot`) |
| `bounds:` | the range or the values, checked the same way for the file, the variable and the flag |
| `alias:` | the old key, flag and variable it replaces (§5.1) |
| `applies:` | the mode and, where it matters, the OS (`server`, `device`, `linux,darwin`) |

go-kernel keeps doing what it does: variables, defaults and flags, read by its own walker, which ignores tags it doesn't know. thinkpol's walker reads the rest: the file through `encoding/json` with unknown fields refused, the aliases, the sources (`os.LookupEnv` and `flag.FlagSet.Visit` say what was set), the bounds and the classes. The derived variable name is checked against the `env:` tag in a test, so the tag stays the one place a name is written.

**Why not move these tags into go-kernel.** The owner's stance (2026-12-02) is to balance outside dependencies, which are harder to port and maintain, against building everything in, which grows the debt. go-kernel is already a dependency and already holds the half that is generic; adding nothing there keeps it a general kernel. Classes, narrowing and aliases are this project's concepts, and the walker that reads them is small (a struct walk over the same fields) and pure Go, so it ports wherever the agent builds. If a second project ever needs the file and alias half, that is the time to move it into go-kernel, as a library change of its own. Rejected: a separate table of settings beside the struct, which would be a fourth place a key is written (P11).

**A transport's section.** For a future plugin system, a transport registers a struct of its own with the same tags. Each field declares its type, bounds, class and, for a limit, its narrower direction; the agent's walker merges the struct into the registry under `transports.<name>`, and derives its flags and variables by the same rule as everyone else's. The transport also declares which generic `links.*` mechanisms it supports: loss measurement, health probes, MTU budgeting. An unknown transport name is refused (exit 78).

A generic `links.*` key that no transport on this node supports isn't refused, since the map may add such a link later. Nor is a key whose `applies:` names another OS (`unsent_limit_bytes` on Windows), so one `node.json` can serve several platforms. Both are shown as unused by `config show` and status (P8). Rejected: each transport owning a copy of the generic link keys. Health and the loss rule would then fork per transport, and the path layer, not the transport, runs them.

### 3.6 Precedence and narrowing

**Within the node level** nothing changes: flag, then variable, then `node.json`, then the built-in default. A flag given its default value, or a variable set to the empty string, still counts as set. A bad value in the file stops `up` even when something overrides it. An old name counts as its new name at its own surface (§5.1).

**Across levels**, each class has one combining rule:

| Class | Who sets it | Effective value |
|---|---|---|
| ceiling (test 1) | the node; for `standby`, the member too | what the map asks, within the node's ceiling (and the member's toggle); more is refused as TP-183 decides. `standby` is a value, not an amount: it combines toward `off` only (§3.7) |
| agreement (test 2) | the map per link | the map's value. Where the class allows a cap (MTU), the smaller of the map's and the node's `links.max_send_mtu`. A node never sets an agreement value |
| limit (test 3, safe direction) | the map per link; the node as a limit | per field, the narrower of the map's value for the link and the node's limit. While the map is silent (a map built before the field existed, or before T9), the node's limit is the value, else the built-in default |
| space value (test 3, no safe direction) | the map only | the map's value for the link, else the built-in default |
| local (test 4) | the node | the node's |
| member (test 5) | the member | `device.json`'s; else `device.defaults`; else the built-in default; within a future space minimum |

**A limit is a limit from the day it ships.** configuration.md and the CLI reference describe `links.redial.*`, `transports.reality.loss_threshold_percent` and `transports.udp.redial_on_degraded` as limits now: "the most this node allows; used as the value while the map says nothing". An operator who sets one gets today's behaviour until the map carries the field, and after that never a looser value than they set. Without this, the same key would silently change meaning on the day T9 lands (P1's trap again).

An unset limit is no limit: it lets the map's value through, and the built-in default applies only while the map is silent. So a map can loosen a field only up to the operator's limit, and only if the operator set one.

**`config show` names the source** of every effective value (flag, variable, file, map with the link, device, default) and, for a limit, both sides: "2m (node limit; the map says nothing)" or "10m (map, link to 2f6c8a01; node limit 5m)". Once T9 lands, a node limit looser than the map's value has no effect. Status then raises `config_limit_ignored`, naming the key and the links, so an operator who set a value to experiment learns it isn't what runs. The condition is informational: it doesn't make the node unhealthy.

**The safe direction** is declared per field, in its `narrower:` tag:

| Field | Class | Narrower is |
|---|---|---|
| `links.redial.on_degraded` | limit | false |
| `links.redial.min_wait` | limit | longer |
| `links.redial.max_per_hour` | limit | lower |
| `transports.reality.loss_threshold_percent` | limit | higher |
| `transports.udp.redial_on_degraded` | limit | false |
| `links.max_standby`, the member's `standby` | ceiling | toward `off` only: `off` if any level says `off` or two name different modes (§3.7) |
| `links.max_send_mtu` | agreement cap | smaller |

**A key that doesn't apply** is refused, with exit 78 naming the key and the mode. This covers a `server` section in device mode, `device.*` in server mode, and an unknown `transports.<name>`. A generic key no current link uses, and a key for another OS, are reported, not refused (§3.5).

**An unknown `THINKPOL_*` variable** exits 78 too, naming it, or naming its new name if it moved. The rule applies where the variables are read as settings: `up` and `config check`. Other commands (`status`, `diag`, `service ...`) run in shells with whatever an operator exported and ignore them, as today. The allowlist covers `THINKPOL_LAB` and `THINKPOL_LAB_*` (P10), and `THINKPOL_CONNECT_ON_BOOT` keeps its own message. Because the refusal covers names from later releases too, any binary from T5 on refuses a variable a newer release introduced, so a rollback across a later rename fails loudly instead of running on defaults (§5.5).

**Effective values and their sources** are shown by `thinkpol config show [-json]`. The same data goes into `diag` as one section (P9).

### 3.7 `standby`: three levels

A hot standby holds a second connection per dialed neighbor for the link's life. Its costs fall on three parties, and each gets its own say:

- **This machine** (data, sockets): the operator's ceiling, `links.max_standby`.
- **A device's battery and radio:** the member's toggle, `standby` in `device.json`, set through the local API (`thinkpol standby off|cold|hot`, `SetStandby`). It follows the kill switch's pattern (TP-048): `device.defaults.standby` gives the default until a member sets it, and the key is written only once they do.
- **The far node:** no setting. The accepting end's shadow rule keeps at most one accepted link per transport per neighbor (link-health.md, "The accepting end"), and the standby rule picks another transport than the carrier's. So a dialer's standby costs the far node at most one more connection per neighbor, bounded by a built-in rule, which is already true of today's shadow rule (RR75). A listener needs no knob to protect itself.
- **The space** (what a censor sees, RR74): the map's per-link value, from T9 on.

**`standby` is a value, not an amount.** `cold` isn't a narrowing of `hot`: it adds a proof dial per backup every 15 min while the carrier is healthy (RR71's tell), which `hot` doesn't, and `hot` holds a connection (RR74), which `cold` doesn't. Only `off` costs less on every axis. So there is no order `off` < `cold` < `hot`, and the levels combine toward `off` only: each level that speaks names a mode (the node's `links.max_standby` if set; on a device, the member's toggle; the map's value for the link once it carries one), and the effective mode is the one they all name, or `off` if any names `off` or two name different modes.

| | Server | Device |
|---|---|---|
| `links.max_standby` built-in | `off`: the operator opts in by setting `hot` or `cold` | unset, which is no cap: a built-in `hot` would turn a member's `cold` into `off` |
| member's toggle | none | `device.json` `standby`, else `device.defaults.standby`, else `off` |
| effective default | `off` | `off`, because the toggle's default is `off` |

The effective default is `off` in both modes, as link-health.md's one built-in default asks; what differs is who opts in. On a server it is the operator, by the ceiling. On a device it is the member, through the toggle, since the battery is theirs; `device.defaults.standby` is the node's default for that toggle, not a level of its own, and an operator who sets `links.max_standby` on a device lets through only the mode they name. A map can't put either on `cold` or `hot` alone (test 1): on a server the built-in ceiling says `off`, and on a device the member's default does.

## 4. The link-health knobs

The source is link-health.md as pushed on `design-link-health` (revision 3, 2026-12-02), "Configuration", which gives each knob a class (limit or value) and a suggested level and leaves the level to this note. Its classes match this note's: its limits are §3.6's limits or ceilings, and its values are local or built-in.

**The rule**, by §3.2's test:

- **A held connection,** with its cost in battery, data and sockets, is test 1: a ceiling, with the member's toggle on a device (§3.7). This covers `standby`.
- **Anything that changes when a link is judged, redialed, returned or swapped** is test 3, space policy. A censor sees each of these (RR71, RR73), and each loads the far node. Where it has a safe direction it is a limit the node may set; where it has none it is a space value only.
- **A transport's own measure** goes in that transport's section (§3.5), at the level its test gives: `reality`'s loss threshold and `udp`'s redial switch are limits, and `reality`'s connect timeout is local.
- **Anything both ends read** stays built-in, or goes in the map per link if it is ever exposed; never in `node.json`. One example is the trial cap, which the accepting end's shadow bound derives its 3.5 minutes from. A one-end value there would let the two ends drift apart, which link-health.md's shared place (H2b) exists to prevent.
- **A value derived from others,** like the `reality` stall (max(2 s, 4 × srtt)), stays a constant. Only its inputs could become knobs.

**Each knob placed.** Node keys are the §3.4 shape; map fields are named after them.

| Knob (link-health.md) | Values, default | Test | Class | Level | `node.json` | Map | Narrower |
|---|---|---|---|---|---|---|---|
| `standby` | `off`, `cold`, `hot`; effective default `off` | 1 | ceiling and member | node ceiling (a server's built-in `off`; a device's unset, no cap), member's toggle on a device; the map's value per link | `links.max_standby`, `device.defaults.standby`; `device.json` `standby` | `LinkPolicy.standby` | toward `off` only (§3.7) |
| `return_to_preferred` | bool, true | 3, no safe direction (RR71) | space value | map only; lab only until the map's link policy ships (`THINKPOL_LAB_RETURN_TO_PREFERRED`) | — | `LinkPolicy.return_to_preferred` | — |
| `redial.on_degraded` (today `redial_on_loss`) | bool, true | 3 (RR73) | limit | space policy; node narrows | `links.redial.on_degraded` | `LinkPolicy.redial` | false |
| `redial.min_wait` | 10 s to 1 h, 2 min | 3 | limit | as above | `links.redial.min_wait` | `LinkPolicy.redial` | longer |
| `redial.max_per_hour` | 1 to 60, 4 | 3 | limit | as above | `links.redial.max_per_hour` | `LinkPolicy.redial` | lower |
| `swap_on_degraded` | bool, false | 3, no safe direction (RR73) | space value | map only; lab only until the map's link policy ships (`THINKPOL_LAB_SWAP_ON_DEGRADED`) | — | `LinkPolicy.swap_on_degraded` | — |
| `udp`'s redial switch | bool, false until H3e's lab | 3 (RR73) | limit | space policy, `udp`'s section; node narrows | `transports.udp.redial_on_degraded` | `udp`'s dial settings | false |
| `reality` loss threshold (today `redial_loss_threshold`) | 0.5 to 50 %, 4 % | 3 | limit | space policy, `reality`'s section; node narrows | `transports.reality.loss_threshold_percent` | `reality`'s own dial settings, `RealityDialSettings.loss_threshold_percent`; never `LinkPolicy` | higher |
| `reality` connect timeout (today `connect_timeout`) | 500 ms to under 6 s, 2 s | 4 (this uplink's SYN loss) | local | node | `transports.reality.connect_timeout` | — | — |
| `reality` unsent bound (TP-305, today `notsent_lowat`) | `"auto"`, 0, or 4096–4194304 bytes; `"auto"` | 4 (this socket) | local | node | `transports.reality.unsent_limit_bytes` | — | — |
| cold proof period | 1 min to 24 h; 15 min ±25 % | 3 if exposed | built-in | built-in, as link-health.md suggests; if ever exposed, a limit (longer) | — | — | longer |
| `reality` window, sample, window age | 512 KiB, 2 s, 1 min | — | built-in | built-in | — | — | — |
| `reality` stall | max(2 s, 4 × srtt) | derived | built-in | built-in | — | — | — |
| `udp` missed frames, `udp` refused | 4 % over two windows of ≥ 1,000 frames, 2 of 8 probes idle; 3 within 2 s | — | built-in | built-in | — | — | — |
| proof | 3 s | — | built-in | built-in | — | — | — |
| keep (the fallback kept, the dwell) | min(10 × the proof, 30 s) = 30 s | — | built-in | built-in | — | — | — |
| young window (a move that dies within it is a strike) | 10 × the proof = 30 s | — | built-in | built-in | — | — | — |
| trial cap, shadow bound | 2 min; 3.5 min | both ends | built-in | built-in, one shared place; never `node.json` | — | — | — |
| return rounds, strike cap | 2 s–60 s, 16 min | — | built-in | built-in | — | — | — |
| uniform degradation | 3 tries, 1 h | — | built-in | built-in | — | — | — |
| give up, short-lived ladder | 250 ms–5 s ±25 %; 5 min, 5 s → 5 min | — | built-in | built-in | — | — | — |
| standby upkeep after a failure | 30 s doubling to 16 min, ±25 % | — | built-in | built-in | — | — | — |
| dial timeout | 6 s | — | built-in | built-in (bounds `connect_timeout`) | — | — | — |
| standby idle range | the transport's | 3 (a censor sees it) | built-in | built-in (link-health.md Q8); if ever exposed, a space value, never node | — | — | — |
| hop hold-down | 20 s | — | built-in | built-in | — | — | — |

**Agreed with link-health.md.** Its revision 3 takes this note's places: `return_to_preferred` and `swap_on_degraded` are space values with no node key, lab-only until the map's link policy ships (on P10's allowlist, as the other lab knobs are); `standby` is a ceiling and a member's toggle combined toward `off` only, with a server's built-in ceiling `off` and a device's unset; `reality`'s loss threshold travels in `RealityDialSettings`, not in a generic link message. The two notes' tables list the same knobs at the same places.

**Mixed mesh.** No knob above needs the far end to agree, so none needs `min_reader`. A node that ignores the map's policy runs its own values, which affects only its own links' behaviour. The trial cap and the shadow bound are built-in at both ends.

**Order against link-health's tickets.** H3a needs T1, T2 and T3: TP-303's keys under their new names, old names accepted, and the limit class. H4 needs T7, the standby settings. H3e and H5 add their switches through the registry at §4's places.

## 5. Migration

### 5.1 `node.json`, flags and variables: aliases for a window

| Old | New |
|---|---|
| `mode`, `log_level`, `interface`, `map_poll` | unchanged |
| `dns` | `dns.enabled` |
| `dns_upstream` | `dns.upstream` |
| `isolation` | `server.isolation` |
| `egress_allowed` | `server.egress_private_prefixes` |
| `kill_switch`, `allow_lan` | `device.defaults.kill_switch`, `device.defaults.allow_lan` |
| `fail_closed_after_crash` | `device.fail_closed_after_crash` |
| `routes` | `device.routes` |
| `link_mtu` | `links.max_send_mtu` |
| `redial_on_loss` | `links.redial.on_degraded` (see below) |
| `redial_loss_threshold` | `transports.reality.loss_threshold_percent` (same number) |
| `redial_min_wait` | `links.redial.min_wait` |
| `redial_max_per_hour` | `links.redial.max_per_hour` |
| `connect_timeout` | `transports.reality.connect_timeout` |
| `notsent_lowat` | `transports.reality.unsent_limit_bytes` (same values, `"auto"` included) |

Flags and variables move the same way: `-redial-min-wait` becomes `-links.redial.min-wait`, and `THINKPOL_REDIAL_MIN_WAIT` becomes `THINKPOL_LINKS_REDIAL_MIN_WAIT`. Run settings (§1.2) keep their names. `-socket` arrives as F7 decided, with `-api-socket` kept as an alias.

**`redial_on_loss` changes meaning, slightly.** Today it redials a `reality` link whose outer connection keeps resending. `links.redial.on_degraded` redials any transport's link that reports `degraded` (link-health.md). For `reality` that is the same thing, since its `degraded` is TP-303's two lossy windows. A `udp` link redials only when `transports.udp.redial_on_degraded` is on too, and that is off by default. So an old file means exactly what it meant, and the alias is exact until an operator turns `udp`'s switch on. The reference says so at the new key.

**Recommended: accept the old names for a window, then refuse them.**

- **During the window,** an old key, flag or variable is read as its new name. The log warns once, and status raises `config_deprecated` naming each old name.
- **Both names at once.** Within one surface, a setting given under both its old and its new name is refused (exit 78): a file with `redial_min_wait` and `links.redial.min_wait`, two flags, or two variables. Across surfaces the ordinary precedence holds, whichever name each uses: an old variable beats a new key in the file, and a new flag beats an old variable. The rule is the same one a setting already follows, with an old name counting as its new name at its own surface, so a file can move one key at a time while a run line still carries an old variable.
- **After the window,** an old name exits 78 with the message "key `redial_min_wait` moved to `links.redial.min_wait`". The table of moved names stays in the binary for good, for that message.
- **Tools (T4):**
  - `thinkpol config check [file]` reads a `node.json` and the environment the way `up` would and exits 78 on what `up` would refuse, without starting anything.
  - `thinkpol config migrate [file]` prints the new shape. It never writes the file: the operator writes it, since nothing but the operator or provisioning ever writes `node.json`.
  - `thinkpol config migrate -env` prints the renames for the `THINKPOL_*` variables set in its environment, one line each, old and new, with the reminder of §5.5.
  - `service update` runs the new binary's `config check` against the node file and the service's environment before it swaps binaries. If the check fails, the update stops with the old binary still running, prints the check's message and suggests `config migrate`. This catches the end of the window, and any value the new release refuses, before the service goes down.
- **The window** lasts at least two releases and at least 90 days after the release that brings the new names, whichever ends later (Q2). The runbook names the release at which the old names stop, and T10 lands no earlier.

**Why not a hard break.** An old binary refuses the new keys and a new binary would refuse the old ones, so no `node.json` would satisfy both. With a hard break, `service update` would put the old binary back on its own (TP-298), and updating would mean stopping the service, editing the file and starting it by hand, on every node. Rolling back would mean editing the file again. With aliases, the old file works with both binaries, and the operator migrates it once they no longer need `-rollback`.

**The order for an operator:**

1. `service update`.
2. Check that `status` is healthy and only says `config_deprecated`.
3. Run `config migrate`, review its output, and write it. Leave the variables alone (§5.5).
4. Restart.

Before step 3, a rollback needs nothing. After it, a rollback to a binary from before the revision needs the old file back, so keep the old file next to the new one until the window ends. `config migrate` says this when it prints.

### 5.2 `device.json`: one key added, nothing renamed

Its keys already pass the placement test, and any change to them strands a rollback, because an older binary refuses keys it doesn't know (P7.4). So:

- no key is renamed;
- `rule_preset` keeps its kebab-case values;
- the schema gets one rule: a new key is written only once a member sets it, as `kill_switch` and `allow_lan` already are. A device whose member never touched a new toggle rolls back cleanly;
- `standby` (T7) is the first key under that rule. A device whose member set it can't roll back to a binary from before T7 until the key is removed from `device.json` (by root; the local API has no "unset" today, for the kill switch either); the runbook says so.

### 5.3 The spec and the map

- **The spec is dev tooling.** One admin runs it on one machine, and only its output travels. So `link_mtu` on a node becomes `uplink_mtu` as a hard break: `dev map build` fails with "`link_mtu` is now `uplink_mtu`". `links:`, `policy:` and `reality.time_window` are new fields. `reality:` stays an alias of `transports.reality:`.
- **The map's format doesn't change.** Resolved link policy is a new `LinkPolicy` message on the map's `Link` (the dialer's record of a neighbor), and a transport's share of it new fields in its own dial settings (`RealityDialSettings.loss_threshold_percent`, `udp`'s redial switch). All are new proto fields that older nodes ignore by the format rule (control-plane.md).
- **A field a node must not ignore** rolls out with the section's `min_reader`. One such field is a both-ends agreement the link-health design may add. None of today's settings needs it.

### 5.4 A mixed mesh

- **A rename on the wire?** No setting renamed here appears on the wire or in the map, so old and new nodes interoperate as before. Each reads its own `node.json` in its own shape.
- **A map with link policy and an older node:** the older node ignores the policy and runs its node values or its defaults. That is safe for limits, since a limit shapes one node's own behaviour, and for space values, since the older node runs the built-in default the space had before. It is not safe for an agreement field, hence `min_reader`.
- **A newer node and a map without link policy:** the node uses its limits as values, or the built-in defaults (§3.6).
- **A worker and its supervisor** are always one build (`workerConfigVersion`), so the worker config changes with the code, with no compatibility to keep.

### 5.5 `service update` and rollback

- **`service update`** never writes `node.json` or `device.json` (TP-298), and that stays so. It now checks first (§5.1). Aliases make both binaries read the old file, and `device.json` doesn't change unless a member sets `standby`. A rollback across the revision therefore works without touching a file, unless the operator has already migrated `node.json`.
- **Rollback after migrating the file:** the old binary exits 78 naming the first new key, and `service update -rollback` sees an agent that didn't come back. The runbook says to put the old file back first, and `config migrate` prints that reminder. Making the old binary read the new shape is impossible, since it is already shipped.
- **Rollback after renaming a variable: the silent case.** A binary from before T5 ignores a `THINKPOL_*` variable it doesn't know. If an operator renames `THINKPOL_REDIAL_MIN_WAIT` to `THINKPOL_LINKS_REDIAL_MIN_WAIT` in a container's run line, or in a service environment, and then rolls back to such a binary, it doesn't fail: it runs with the default and says nothing. Neither the operator nor `service update -rollback` sees it. So:
  - **the runbook keeps the old variable names** in every run line until no rollback target predates the revision, which is the window's end at the earliest; the aliases make the new binary read them;
  - **`config migrate -env`** prints the renames but tells the operator to apply them only after that point;
  - **from T5 on** a binary refuses unknown `THINKPOL_*` variables, those of later releases included, so a rollback between two post-T5 binaries across any later rename fails loudly. The silent case is limited to rollbacks onto binaries from before T5.

## 6. Ticket plan

In order; each is cut from master and merged after review. Past estimates on this project ran about twice optimistic, so plan with that buffer.

| # | Ticket | Size | Depends on | What |
|---|---|---|---|---|
| 0 | TP-305 lands as reworked | — | — | keeps `notsent_lowat` flat, with `"auto"`; T3 moves it with the rest (Q7) |
| T1 | One registry on go-kernel's tags | M | — | thinkpol's tags (`json:`, `class:`, `narrower:`, `bounds:`, `alias:`, `applies:`) on `agent.Config`'s fields; `NodeSettings`, `ApplyNodeFile` and `check` derived by reflection; source tracking; the CLI reference's table generated; a test that derived variable names match the `env:` tags and never collide; no behaviour change, every current name kept; tests: every key round-trips through file, flag and variable |
| T2 | Transport-owned sections | S | T1 | a transport registers a struct with the same tags, each field declaring type, bounds, class and narrower direction; the registry merges it under `transports.<name>`; `reality` and `udp` declare theirs, still bound to today's flat names |
| T3 | `node.json` sections, aliases, limits | M | T2 | the §3.4 shape, the §5.1 aliases, both-names refusal per surface, `config_deprecated`; `device.defaults` (P1), `server.egress_private_prefixes` (P2), `links.max_send_mtu`, `transports.reality`, `transports.udp`; the limit class documented as limits; configuration.md and the runbook rewritten for it, the runbook keeping the old variable names |
| T4 | `config check`, `config migrate`, update pre-check | S | T3 | the two commands and `-env`; `service update` runs the new binary's check before the swap and refuses with a migrate hint. Ships in the same release as T3, which opens the window |
| T5 | Refuse what doesn't apply | S | T3 | exit 78 for a section of the other mode and for an unknown `THINKPOL_*` variable in `up` and `config check` (allowlist: `THINKPOL_LAB*`); keys that are moot under the current map or OS shown as unused |
| T6 | `thinkpol config show` | S | T1 | every effective setting with its source, both sides of a limit, `-json` with `schema_version`; a `diag` section from the same data (P9) |
| T7 | Standby settings | S | T3 | `links.max_standby`, `device.defaults.standby`, `device.json` `standby`, `SetStandby` and `thinkpol standby`; values other than `off` refused with exit 78 ("standby modes arrive with link-health's H4") until H4 lifts it, so no key is accepted and ignored |
| T8 | Spec: links and the unset map fields | M | — | `uplink_mtu` (hard rename), `links:` per pair (`mtu`, `shaping`, per end with `from:`), `reality.time_window`; the builder fills `Endpoint`/`InboundLink`; closes P5's unreachable fields |
| T9 | Space link policy in the map | L | T3, T8, the controller's map builder (M4), link-health's H3a and H4 | `LinkPolicy` on the map's `Link`, the transports' policy fields in their dial settings, spec `policy.links`, the builder's resolution, the node's per-field narrowing, `config_limit_ignored`; `min_reader` for any agreement field |
| T10 | Drop the old names | S | T3 plus the window (Q2) | old keys, flags and variables exit 78 with the "moved to" message |

**Before link-health's tickets:** H3a waits for T3 (and so T1, T2); H4 waits for T7. T4 ships with T3. T5 and T6 can follow in any order. T8 is independent and can run beside them. T9 waits for M4. TP-183's ceiling lands in `server.ceiling` once T3 is in; if TP-183 starts first, it uses T3's shape from the start, since T1 to T3 come first in the order.

T1 to T7 are two M and five S tickets.

## 7. Open questions for the owner

| # | Question | Recommendation |
|---|---|---|
| Q1 | The redial ladder, the loss threshold and `udp`'s redial switch: space policy in the map with the node narrowing as a limit (§3.6), or node-only as decided on 2026-11-07? | **Limits now, the map later (T9).** They ship as node limits in T3, which act as the value while the map is silent, so nothing changes for the operator before T9, and the key's meaning never changes after it. A censor sees these rhythms across the space, which is the admin's to answer for, and an operator can still make their node quieter. T9 is tied to the controller (M4) because configuration.md puts the space level there; if the owner wants space policy from the spec sooner, T9 can be built on `dev map build` alone. |
| Q2 | Old names: aliases for a window, or a hard break? How long is the window? | **Aliases** (§5.1): a hard break leaves no file both binaries read. **The window is at least two releases and at least 90 days, whichever ends later,** and `service update` checks the file before it swaps (T4). |
| Q3 | A variable for every setting (by the derived name), or variables only for the run settings? | **A variable for every setting.** A container is configured with variables (the runbook's relay run line), and one derivation rule, checked by T1's collision test, keeps them from drifting. T5's refusal of unknown variables removes their one hazard, the silent typo. |
| Q4 | `node.json`'s MTU caps only this node's sends, so a small uplink still loses what the far end sends (P6). Keep it as a cap with a warning, or remove it in favour of the map's `uplink_mtu`? | **Keep it, renamed `links.max_send_mtu`**, so the name says it caps only sends. Status warns when it is below a link's map MTU ("incoming datagrams above it may be lost; set `uplink_mtu` in the spec"). The real fix is the far end learning it, in band or through path MTU discovery (RR70), and that is a transports ticket. |
| Q5 | Shares in percent (`loss_threshold_percent: 4`) or as fractions (0.04)? | **Percent, with `_percent` in the name** (§3.3). |
| Q6 | A key for the other mode (`kill_switch` on a server): refuse with exit 78 after the window, or only warn? | **Refuse** (T5). configuration.md's rule is that a typo never reads as a default, and a key that does nothing is the same mistake. During the window, warn. A key for another OS is the exception: reported, not refused, so one file serves several platforms. |
| Q7 | TP-305's key: land it as `notsent_lowat` (now `"auto"`, 0 or bytes) and move it with the rest, or rename it on its branch first? | **Land it as is.** It moves in T3 like every other key, at the cost of one more alias; its values carry over unchanged to `transports.reality.unsent_limit_bytes`. Holding TP-305 for a schema that isn't built yet would gain nothing. |
| Q8 | A space minimum for members' toggles, such as the kill switch required on: in scope? | **Not now.** Leave room for it as `policy.device.minimum` in the spec and a resolved field in device sections, built with the controller. The device level then chooses within it, which is what configuration.md already says. |
| Q9 | A `"version"` key in `node.json`? | **No.** The shape and the aliases carry the migration. An older binary would refuse a `"version"` key as unknown anyway, so it would add a key without helping a rollback. |
| Q10 | `standby`: a member's toggle on a device beside the operator's ceiling (§3.7), with the device's ceiling unset by default (no cap) so the member decides, or the operator's ceiling alone? | **The toggle.** The battery and the radio are the member's, as the kill switch's choice is. The levels combine toward `off` only, so an operator who sets the ceiling lets through only the mode they name, and `off` turns standby off for every member. The ceiling's default is unset, not `hot`: a built-in `hot` would turn a member's `cold` into `off`. The effective default stays `off`, from the toggle's default. |
| Q11 | `return_to_preferred` and `swap_on_degraded` as space values with no node key, holding their built-in defaults until T9? | **Yes.** Neither direction is safe (§3.2), so a node turning either changes the space's fingerprint. Lab-only variables cover H3a's and H5's experiments. If RR71's choice (returns off) is wanted before T9, it is a change of the built-in default, for every node at once, which is what a space-wide choice means before the map can carry it. |

## 8. Review response

The first review (pocket-torvalds, on the first draft) asked for twelve changes. Each is resolved here:

| # | Item | Resolution |
|---|---|---|
| 1 | Policy keys would silently become limits at T8 | Applied. They are limits from T3 on, documented as such and used as the value while the map is silent (§3.6); `config show` shows both sides; T9 raises `config_limit_ignored` |
| 2 | Renamed variables break a rollback silently | Applied. §5.5 states the case; the runbook keeps the old names until no rollback target predates the revision; `config migrate -env` prints the renames; from T5 on, unknown variables, a later release's included, are refused |
| 3 | `standby` as a ceiling and a member's toggle | Applied. `links.max_standby`, the member's `standby` in `device.json` with `device.defaults.standby`, the far end protected by its built-in shadow rule, the map's value per link; the levels combine toward `off` only, and a device's ceiling is unset by default (§3.7) |
| 4 | `return_to_preferred`, `swap_on_degraded` have no safe direction | Applied. Space values, map only (§3.2), with lab knobs until T9 |
| 5 | The loss threshold belongs to `reality`'s map settings | Applied. `RealityDialSettings`; `LinkPolicy` stays transport-agnostic (§3.4, §5.3) |
| 6 | A transport's fields must declare type, bounds, class and direction | Applied (§3.5, T2) |
| 7 | One registry on go-kernel's tags | Applied, with the split stated in §3.5: go-kernel keeps variables and flags, thinkpol's walker reads its own tags, nothing is added to go-kernel |
| 8 | Ticket structure | Applied, with one difference: the transport hook is its own S ticket before the sections (T2) rather than merged into them, which the review allowed ("or before"); `config check`/`migrate` split out (T4); T9 is L |
| 9 | A longer window and an update pre-check | Applied (§5.1, T4) |
| 10 | Names | Applied: `links.max_send_mtu`, `server.egress_private_prefixes` |
| 11 | `redial_on_loss`'s meaning; both names per surface | Applied (§5.1). Both names within one surface are refused; across surfaces precedence decides |
| 12 | Nits | Applied: P3 reworded; `map_poll` stays top-level, so no `map` section sits beside `-map`; the variable refusal applies to `up` and `config check` only |
