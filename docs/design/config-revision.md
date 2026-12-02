# thinkpol-vpn — Configuration revision (proposal)

**Proposal, not approved by the owner.** Nothing here is built. It revises [configuration](configuration.md) as a whole after a run of tickets that each added keys of their own: TP-296 (`routes`), TP-297 (`isolation`), TP-300 (`link_mtu` and the map's per-link MTU), TP-303 (the loss rule's four keys and `connect_timeout`) and TP-305, in flight (`notsent_lowat`). The link-health redesign (docs/design/link-health.md, a proposal on its own branch) adds more and leaves their level to this note. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**What changes for the owner, if approved**

1. **Four levels instead of three:** the map's space-wide policy and the map's per-link settings become separate levels. Node and device stay as they are.
2. **A placement test** says which level each new setting goes to. It asks, in order: does the setting give the space power over the machine, must both ends of a link agree on it, does a censor see it, is it a fact only the operator knows, or is it the member's choice.
3. **`node.json` gets sections:** `server`, `device`, `dns`, `links`, `transports.<name>`, and TP-183's ceiling under `server`. Flags and variables are named after the dotted path, by one rule.
4. **Unit and naming conventions:** duration strings, `_percent`, `_bytes`, and keys that say what they apply to.
5. **Fixes to rules the code breaks today:** an unknown `THINKPOL_*` variable exits 78, and a key for the other mode is refused rather than ignored. The node's kill-switch keys become device defaults under a name of their own.
6. **Migration with aliases:** old keys, flags and variables keep working for a window and are reported as deprecated. A hard break would leave no `node.json` that both an old and a new binary read, so `service update` and `-rollback` could not cross it. `device.json` and the map format don't change.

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
| loss threshold | `redial_loss_threshold` | `-redial-loss-threshold` | `THINKPOL_REDIAL_LOSS_THRESHOLD` | number, **percent** (code holds a fraction) | 4 | 0.5–50 | both, dialed `reality` links | TP-303 |
| wait after a try | `redial_min_wait` | `-redial-min-wait` | `THINKPOL_REDIAL_MIN_WAIT` | duration string | `2m` | 10s–1h | both, dialed `reality` links | TP-303 |
| tries per hour | `redial_max_per_hour` | `-redial-max-per-hour` | `THINKPOL_REDIAL_MAX_PER_HOUR` | int | 4 | 1–60 | both, dialed `reality` links | TP-303 |
| one TCP connect's bound | `connect_timeout` | `-connect-timeout` | `THINKPOL_CONNECT_TIMEOUT` | duration string | `2s` | 500ms to under 6s (the dial's own timeout) | both, `reality` dials | TP-303 |
| unsent bytes bound | `notsent_lowat` | `-notsent-lowat` | `THINKPOL_NOTSENT_LOWAT` | int, bytes | 16384 | 0 (the kernel's), or 4096–4194304 | both, `reality` sockets, Linux and macOS (Windows ignores it) | TP-305 (branch) |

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

The last column recommends whether each stays internal; for the link timers it agrees with link-health.md (§4).

| Constant | Value | Where | Stay internal? |
|---|---|---|---|
| busy-link quiet S | 0.5–1.5 s, drawn | `path.Options.Burst` | yes: liveness math (path-liveness.md) rests on it |
| response bound R | 250 ms–1 s | `path.Options.Response` | yes |
| idle probe range I | `reality` 8–24 s, `udp` 5–14 s | `path.defaultIdle`, `Options.IdleDefault` | yes. A censor sees these ranges (owner's decision 2 of 2026-11-22). If one is ever exposed, it is map policy, never node |
| control hold | 500 ms | `transport.MaxControlHold` | yes |
| dial timeout | 6 s | `path.DefaultDialTimeout` | yes; `connect_timeout` is bounded by it |
| dial backoff | 250 ms to 5 s | `Options.RedialMin`, `RedialMax` | yes (link-health.md keeps it built-in) |
| return to a preferred endpoint: proof, retry, keep, strikes | 3 s; 2 s–60 s; 30 s; 10 × proof; 5 strikes | `PreferProof`, `PreferRetry`, `maxKeep`, `youngFor`, `maxStrikes` | yes (link-health.md keeps them built-in) |
| failover hold-down | 20 s | `path.Failover{HoldDown}` | yes (link-health.md keeps it built-in) |
| link queue | 256 packets, CoDel 5 ms / 100 ms | `Options.QueueLen`, `codelTarget`, `codelInterval` | yes (TP-302 measured them) |
| loss rule window, sample, trial, retirement | 512 KiB, 2 s, 2 min, 3.5 min | `path` loss tuning, `lossTrial`, `shadowAfter` | yes; `shadowAfter` couples the listener to the dialer's trial, so it must never become a one-end knob |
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

### P2. Three unrelated "egress" settings

- `egress_allowed` (node): private prefixes an exit may still reach. It widens a built-in refusal.
- `allow_egress` (map): this server may be an exit.
- TP-183's ceiling will add a third: the node allows egress at all.

The first two are near-anagrams with unrelated meanings.

### P3. Units

- `redial_loss_threshold` is a percent (4), but the code holds a fraction (`Threshold: 0.04`), and TP-303's ticket wrote "about 2 %". Nothing in the key's name says which.
- Durations are strings in the files (`"2m"`) and integers with a unit suffix in the map (`time_window_s`, `batch_window_us`).
- `notsent_lowat` is in bytes, and its name doesn't say so.
- Lists are JSON arrays in the file but comma-separated in a flag or a variable. That is acceptable, but nowhere written down as the rule.
- MTUs are in IPv6 terms, which is unusual. It is documented in three places, but no name shows it.

### P4. Names that don't say what they apply to

- `connect_timeout` and `notsent_lowat` are `reality`'s alone, and `redial_*` too, since loss is read from TCP_INFO.
- `link_mtu` acts on `udp` alone; stream transports ignore it.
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
2. **Strict parsing stops at the file.** An unknown key in `node.json` exits 78. An unknown `THINKPOL_*` variable is ignored. A typo in a container run line, such as `-e THINKPOL_REDIAL_MIN_WAITT=10s`, runs with the default and says nothing. Variables are how a container is configured (the runbook's run line).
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

### P11. Growth

There are 19 flat keys today. The link-health knobs add perhaps ten more, and TP-183 adds a nested ceiling. A flat namespace with prefixes is already straining.

### P12. One node value for every space

On a server that serves several spaces, a node key applies to every space's worker. This is already an open question in configuration.md. It stays open here, but the sections below leave room for it (§3.4).

## 3. The proposed model

### 3.1 Levels

| Level | Who sets it | Where | Who sees it | What it holds |
|---|---|---|---|---|
| **Space policy** | the admin | the map, resolved by the builder into each node's part | the nodes it concerns, as resolved values only | rules, chains, presets, names, ranges; the space's **link policy** (the redial ladder, returns, swaps, `reality`'s loss threshold: §4), later a minimum for members' toggles |
| **Link** | the admin, or the builder from facts | the map, on each link's endpoint and inbound link, per end | the link's two ends | transport, address, credential and transport settings; MTU; shaping; per-link overrides of the space's link policy |
| **Node** | the operator, as root | `node.json`, flags and variables | this machine | the ceiling; mode and isolation; the machine's facts (interface, DNS upstreams, its network's MTU, socket tuning); **limits** on the space's link policy; defaults for the member's toggles |
| **Device** | a member, through the local API | `device.json` | this device | connect-on-boot, rule preset and own rules, kill switch, allow-LAN |

The map stays one message. Space policy and link are two levels because they answer different questions: what the space wants of every link, and what this one link is. Nodes never see a space default, only each link's resolved value. That is the rule the node-groups proposal already makes (S1).

### 3.2 Where a setting belongs

Ask the questions in order; the first yes places the setting.

1. **Does it give the space power over the machine or its resources?** This covers listening publicly, forwarding, egress, relaying and isolation, and also a connection held open for the link's life, with the battery and data it costs (a `hot` standby). Then it goes to the **node, as a ceiling**: the map may ask, and the effective value is what both allow (TP-183; PRD, "The node's own configuration caps the map"). The node's built-in default counts as its ceiling until the operator sets one, so a map can't opt a node in. Why: a stolen signing key must not turn a member's machine into an exit, nor make it hold connections it didn't agree to.
2. **Must both ends of a link agree, or does one end's value change what the other must do?** This covers MTU, transport settings, credentials and the time window. Then it goes in the **map, per link**, because only the map sees both ends. A node may at most cap such a value where capping one end is safe, and it never sets one.
3. **Does it change what a censor sees across the space, or the load on other nodes?** This covers rhythms, retry patterns, idle links and shaping. Then it is **space policy**, overridable per link. A node may move it only in its **safe direction**, the one that adds no traffic or tell (§3.6). Why: the admin answers for the space's fingerprint (a fleet-wide default is one, RR32's reasoning), and a node's operator answers for their own node, which a narrower value can only make quieter.
4. **Is it a fact about this machine or its network that only its operator knows?** This covers the interface, upstream DNS, the uplink's MTU, kernel buffers, the time a connect takes on this uplink, logging and the map file. Then it goes to the **node**, which alone sets it.
5. **Is it the member's choice on their device?** Then it goes to the **device**. The node gives defaults, and the space may one day set a minimum (Q8).

Applied to today's settings:

| Setting | Test | Level |
|---|---|---|
| mode, isolation, ingress, egress, relay, egress exceptions | 1 | node ceiling; the map asks for ingress and egress |
| link MTU | 2 (both ends) and 4 (the uplink) | map per link (binding); the node only caps it |
| shaping, `reality` time window, fingerprint | 2 and 3 | map per link |
| `standby` (link-health) | 1: a held connection, battery and data | node ceiling (devices `off`, servers `hot`); the map narrows per link |
| redial ladder, `return_to_preferred`, `swap_on_degraded`, `reality`'s loss threshold | 3 | space policy, per link; the node narrows |
| `connect_timeout` | 4: a fact about this uplink's SYN loss | node, under `transports.reality` |
| `notsent_lowat` | 4: a socket's buffer | node, under `transports.reality` |
| interface, log level, map poll, DNS | 4 | node |
| `routes`, `fail_closed_after_crash` | 4: the operator's on this machine; a member can't change them | node, under `device` |
| kill switch, allow-LAN, preset, connect-on-boot | 5 | device; the node gives the defaults |

The only settings that change level are the redial ladder and the loss threshold. configuration.md has them at node level (owner, 2026-11-07). This note keeps them there until the map can carry them (the controller, M4), and then makes the map the source and the node a limit (Q1).

### 3.3 Naming and units

- **Keys** are snake_case. Groups are nested objects, and a key never repeats its section: `links.redial.min_wait`, not `links.redial.redial_min_wait`.
- **Flags** are the dotted path in kebab-case: `-links.redial.min-wait`. Go's flag package takes dots. Top-level keys keep their flags (`-mode`).
- **Variables** are `THINKPOL_` followed by the path uppercased, with dots and dashes turned into `_`: `THINKPOL_LINKS_REDIAL_MIN_WAIT`.
- **One table** generates flags, variables, the file's keys and the CLI reference, so they can't drift apart (T1).
- **Durations** are Go duration strings everywhere a person writes one: `node.json`, `device.json`, the spec, flags and variables (`"2m"`, `"500ms"`). The map keeps integers with a unit suffix (`_ms`, `_us`), as a machine format should, and the spec converts.
- **Shares** are a number in percent, and the key ends in `_percent`: `loss_threshold_percent: 4`. Rejected: a fraction, because docs, status and tickets all speak in percent, and a mistyped 4 read as a fraction would mean 400 %. Also rejected: a `"4%"` string, because a number checks its own type.
- **Sizes** are whole bytes, and the key ends in `_bytes`. MTUs are the exception: `mtu` is bytes by convention and in IPv6 terms, which is stated once in the reference.
- **Rates** look like `max_per_hour`.
- **Booleans:** a switch is named for what it turns on (`redial.on_degraded`, `return_to_preferred`; `dns.enabled` where nothing more specific fits). A member's toggle keeps its own name (`kill_switch`). The CLI keeps `on|off` (F6).
- **Enumerated values** are snake_case in files (F5) and kebab-case where people type them. `device.json`'s `rule_preset` values stay kebab-case as a frozen exception: changing them would strand a rollback (P7.4).
- **Lists** are JSON arrays in files and comma-separated in a flag or a variable.
- **Every key says where it applies** through its section: `server.*`, `device.*`, `transports.<name>.*`. A key in a section that doesn't apply is refused (§3.6).
- **Names say what they bound.** `notsent_lowat` becomes `transports.reality.unsent_limit_bytes` (the reference names `TCP_NOTSENT_LOWAT`). `egress_allowed` becomes `server.egress_exceptions`. The node's `link_mtu` becomes `links.max_mtu`, a cap. The spec's per-node `link_mtu` becomes `uplink_mtu`, a fact about the node's network.

### 3.4 Grouping: the shape of `node.json`

```json
{
  "mode": "server",
  "log_level": "info",
  "interface": "tp0",
  "map": { "poll": "5s" },
  "dns": { "enabled": true, "upstream": ["192.0.2.53", "[2001:db8::53]:53"] },
  "server": {
    "isolation": "container",
    "ceiling": { "ingress": true, "egress": true, "relay": true },
    "egress_exceptions": ["192.0.2.0/24"]
  },
  "device": {
    "routes": "all",
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": false, "allow_lan": false }
  },
  "links": {
    "max_mtu": 1420,
    "standby": "off",
    "return_to_preferred": true,
    "swap_on_degraded": false,
    "redial": { "on_degraded": true, "min_wait": "2m", "max_per_hour": 4 }
  },
  "transports": {
    "reality": { "connect_timeout": "2s", "loss_threshold_percent": 4, "unsent_limit_bytes": 16384 },
    "udp": { }
  }
}
```

- `mode` stays at the top. It is the ceiling's preset (TP-183: `device` or `server`), and `server.ceiling` holds the capabilities within it. A `server` section in device mode is refused (exit 78), as is a `device` section in server mode.
- `device.defaults` takes over the node's `kill_switch` and `allow_lan` (P1). The name says what they are.
- `links` holds what applies to every link of the node, whatever the transport: the link-health redesign's lifecycle knobs (§4) and the MTU cap.
- `transports.<name>` holds a transport's own node settings (§3.5).
- **Per-space room (P12).** A later `spaces.<space id>` object may hold `links` and `transports` again, narrowing the node's for one guest space. Its shape is the same, so no rename is needed when it comes.
- **`device.json` keeps its shape** (§5.2).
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
    transports: {reality: {loss_threshold_percent: 4}}
```

The builder resolves the policy for each link, with a `links` entry's override winning, and writes the result into the link's endpoint and inbound link. Nodes never see `policy`.

### 3.5 Per-transport settings

A transport owns its configuration at every level, as it already owns its map settings (opaque bytes it encodes and decodes):

| Level | Today | Proposed |
|---|---|---|
| map | `Listener.settings`, `Endpoint.settings`, `InboundLink.settings`: bytes the transport decodes | unchanged |
| spec | `nodes[].reality` (listener) | `nodes[].transports.<name>` for the listener, `links[].transports.<name>` for a link; `reality:` stays an alias |
| node | flat keys (`connect_timeout`, `notsent_lowat`) | `transports.<name>`: an object the transport decodes with its own type, strictly |

For a future plugin system, a transport registers a **node config type** with the agent: a Go struct with JSON tags, defaults and a `Check` method. It also declares which generic `links.*` mechanisms it supports: loss measurement, health probes, MTU budgeting. The agent's reader passes `transports.<name>` to the transport's type, and derives that section's flags and variables by the same rule as everyone else's. An unknown transport name is refused (exit 78).

A generic `links.*` key that no transport on this node supports isn't refused, since the map may add such a link later. Status lists it as unused under the current map (P8). Rejected: each transport owning a copy of the generic link keys. Health and the loss rule would then fork per transport, and the path layer, not the transport, runs them.

### 3.6 Precedence and narrowing

**Within the node level** nothing changes: flag, then variable, then `node.json`, then the built-in default. A flag given its default value, or a variable set to the empty string, still counts as set. A bad value in the file stops `up` even when something overrides it.

**Across levels**, each class of setting has one combining rule:

| Class | Effective value |
|---|---|
| capability (test 1) | what the map asks, within the node's ceiling; more is refused as TP-183 decides |
| agreement (test 2) | the map's value for the link. Where the class allows a cap (MTU), the smaller of the map's and the node's `links.max_mtu`. A node never sets an agreement value |
| policy (test 3) | per field, the narrower of the map's value for the link and the node's limit; with no map value (a map built before the field existed, or before the controller), the node's value or the built-in default (Q1) |
| local (test 4) | the node's |
| member (test 5) | `device.json`'s; else `device.defaults`; else the built-in default; within a future space minimum |

**The safe direction** is declared per policy field, in the one table of T1:

| Field | Narrower is |
|---|---|
| `links.redial.on_degraded` | false |
| `links.redial.min_wait` | longer |
| `links.redial.max_per_hour` | lower |
| `links.return_to_preferred` | false |
| `links.swap_on_degraded` | false |
| `transports.reality.loss_threshold_percent` | higher |
| `links.standby` (a ceiling, test 1, but ordered the same way) | `off` < `cold` < `hot` |

**A key that doesn't apply** is refused, with exit 78 naming the key and the mode. This covers a `server` section in device mode, `device.*` in server mode, and an unknown `transports.<name>`. A generic key no current link uses is reported, not refused (§3.5).

**An unknown `THINKPOL_*` variable** exits 78 too, naming it, or naming its new name if it moved. The allowlist covers `THINKPOL_LAB` and `THINKPOL_LAB_*` (P10), and `THINKPOL_CONNECT_ON_BOOT` keeps its own message.

**Effective values and their sources** are shown by `thinkpol config show [-json]`: each setting, its value and where it came from (flag, variable, file, map with the link, device, default). The same data goes into `diag` as one section (P9).

## 4. The link-health knobs

The source is link-health.md as pushed on `design-link-health` (2026-12-02), "Configuration". That note proposes the knobs and leaves their level here. It suggests the node level for most of them, with the map narrowing `standby`.

**The rule**, by §3.2's test:

- **A held connection,** with its cost in battery, data and the far node's slots, is test 1. It is a node ceiling that the map narrows. This covers `standby`. The ceiling's built-in default depends on the mode (devices `off`, servers `hot`), and it counts until the operator sets one. So a map can lower a server to `cold` but can't put a device on `hot`. This is link-health.md's own suggestion.
- **Anything that changes when a link is judged, redialed, returned or swapped** is test 3, space policy. A censor sees each of these (RR71, RR73), and each loads the far node. It goes in the map per link, with the node narrowing it, and stays node-only until the map can carry it (Q1).
- **A transport's own measure** goes in that transport's section (§3.5), at the level its test gives: `reality`'s loss threshold is policy, and its connect timeout is local.
- **Anything both ends read** stays built-in, or goes in the map per link if it is ever exposed; never in `node.json`. One example is the trial cap, which the accepting end's slot rule derives its 3.5 minutes from. A one-end value there would let the two ends drift apart, which link-health.md's "one built-in pair both ends read" exists to prevent.
- **A value derived from others,** like the `reality` stall (max(2 s, 4 × srtt)), stays a constant. Only its inputs could become knobs.

**Each knob placed.** The node keys are the §3.4 shape, and map fields are named after them.

| Knob (link-health.md) | Values, default | Test | Level | `node.json` | Narrower | Both ends? |
|---|---|---|---|---|---|---|
| `standby` | `off`, `cold`, `hot`; devices `off`, servers `hot` | 1 | node ceiling; map narrows per link | `links.standby` | `off` < `cold` < `hot` | no: the accepting end's slot rule allows a standby on another transport whatever the dialer's mode |
| `return_to_preferred` | bool, true | 3 (RR71's tell) | space policy; node narrows | `links.return_to_preferred` | false | no |
| `redial_on_degraded` (today `redial_on_loss`) | bool, true | 3 (RR73) | space policy; node narrows | `links.redial.on_degraded` | false | no |
| `redial_min_wait` | 10 s to 1 h, 2 min | 3 | space policy; node narrows | `links.redial.min_wait` | longer | no |
| `redial_max_per_hour` | 1 to 60, 4 | 3 | space policy; node narrows | `links.redial.max_per_hour` | lower | no |
| `swap_on_degraded` | bool, false | 3 (RR73) | space policy; node narrows | `links.swap_on_degraded` | false | no |
| `reality` loss threshold (today `redial_loss_threshold`) | 0.5 to 50 %, 4 % | 3 | space policy, `reality`'s section; node narrows | `transports.reality.loss_threshold_percent` | higher | no |
| `reality` connect timeout (today `connect_timeout`) | 500 ms to under 6 s, 2 s | 4 (this uplink's SYN loss) | node | `transports.reality.connect_timeout` | — | no |
| `cold_proof_every` | 1 min to 24 h, 10–20 min | 3 if exposed | built-in, as link-health.md suggests; if ever exposed, space policy | — | longer | no |
| `reality` window, sample, window age | 512 KiB, 2 s, 1 min | — | built-in | — | — | no |
| `reality` stall | max(2 s, 4 × srtt) | derived | built-in | — | — | no |
| `udp` probe loss, `udp` refused | a quarter of the last 20 probes; 3 within 2 s | — | built-in | — | — | no |
| proof, keep | 3 s, 30 s | — | built-in | — | — | no |
| trial cap | 2 min | both ends | built-in; never `node.json` | — | — | **yes**: the slot rule's 3.5 min derives from it |
| return rounds, strike cap | 2 s–60 s, 16 min | — | built-in | — | — | no |
| uniform degradation | 3 tries, 1 h | — | built-in | — | — | no |
| give up, short-lived ladder | 250 ms–5 s; 5 min, 5 s → 5 min | — | built-in | — | — | no |
| dial timeout | 6 s | — | built-in (bounds `connect_timeout`) | — | — | no |
| standby idle range | the transport's | 3 (a censor sees it) | built-in (link-health.md Q8); if ever exposed, space policy, never node | — | longer | no |
| hop hold-down | 20 s | — | built-in | — | — | no |

**Where this note differs from link-health.md's suggestions.** link-health.md suggests the node level for `return_to_preferred`, the redial ladder and `swap_on_degraded`. This note makes them space policy that the node narrows, and keeps them node-only until the map can carry them (Q1), so nothing changes for the operator before the controller. Both notes agree on the effective value, the narrower of the map's and the node's. Where they part is when the operator set nothing: under link-health.md the node's built-in default caps the map; here the map's value holds. `standby` is the one knob where the built-in default does cap the map (test 1).

**Mixed mesh.** No knob above needs the far end to agree, so none needs `min_reader`. A node that ignores the map's policy runs its own values, which affects only its own links' behaviour. The slot rule is built-in at both ends.

## 5. Migration

### 5.1 `node.json`, flags and variables: aliases for a window

| Old | New |
|---|---|
| `mode`, `log_level`, `interface` | unchanged |
| `map_poll` | `map.poll` |
| `dns` | `dns.enabled` |
| `dns_upstream` | `dns.upstream` |
| `isolation` | `server.isolation` |
| `egress_allowed` | `server.egress_exceptions` |
| `kill_switch`, `allow_lan` | `device.defaults.kill_switch`, `device.defaults.allow_lan` |
| `fail_closed_after_crash` | `device.fail_closed_after_crash` |
| `routes` | `device.routes` |
| `link_mtu` | `links.max_mtu` |
| `redial_on_loss` | `links.redial.on_degraded` (link-health widens it to any transport's `degraded`; today only `reality` reports one) |
| `redial_loss_threshold` | `transports.reality.loss_threshold_percent` (same number) |
| `redial_min_wait` | `links.redial.min_wait` |
| `redial_max_per_hour` | `links.redial.max_per_hour` |
| `connect_timeout` | `transports.reality.connect_timeout` |
| `notsent_lowat` | `transports.reality.unsent_limit_bytes` |

Flags and variables move the same way: `-redial-min-wait` becomes `-links.redial.min-wait`, and `THINKPOL_REDIAL_MIN_WAIT` becomes `THINKPOL_LINKS_REDIAL_MIN_WAIT`. Run settings (§1.2) keep their names. `-socket` arrives as F7 decided, with `-api-socket` kept as an alias.

**Recommended: accept the old names for a window, then refuse them.**

- **During the window,** an old key, flag or variable is read as its new name. The log warns once, and status raises `config_deprecated` naming each old name. Giving a setting under both its old and its new name is refused (exit 78), so it is never a question which wins. Old and new keys for different settings may be mixed, so a file can move one key at a time.
- **After the window,** an old name exits 78 with the message "key `redial_min_wait` moved to `links.redial.min_wait`". The table of moved names stays in the binary for good, for that message.
- **Tools:**
  - `thinkpol config check [file]` reads a `node.json` the way `up` would and exits 78 on what `up` would refuse, without starting anything.
  - `thinkpol config migrate [file]` prints the new shape. It never writes the file: the operator writes it, since nothing but the operator or provisioning ever writes `node.json`.
- **The window** lasts until the release after the one that brings the new names (Q2). The runbook names the release at which the old names stop.

**Why not a hard break.** An old binary refuses the new keys and a new binary would refuse the old ones, so no `node.json` would satisfy both. `service update` restarts the agent with the node file as it is. With a hard break, the new binary would exit 78 and `service update` would put the old one back on its own (TP-298). Updating would then mean stopping the service, editing the file and starting it by hand, on every node. Rolling back would mean editing the file again. With aliases, the old file works with both binaries, and the operator migrates it once they no longer need `-rollback`.

**The order for an operator:**

1. `service update`.
2. Check that `status` is healthy and only says `config_deprecated`.
3. Run `config migrate`, review its output, and write it.
4. Restart.

Before step 3, a rollback needs nothing. After it, a rollback to a binary from before the revision needs the old file back, so keep the old file next to the new one until the window ends. `config migrate` says this when it prints.

### 5.2 `device.json`: unchanged

Its keys already pass the placement test, and any change to them strands a rollback, because an older binary refuses keys it doesn't know (P7.4). So:

- no key is renamed;
- `rule_preset` keeps its kebab-case values;
- the schema gets one rule: a new key is written only once a member sets it, as `kill_switch` and `allow_lan` already are. A device whose member never touched a new toggle rolls back cleanly.

### 5.3 The spec and the map

- **The spec is dev tooling.** One admin runs it on one machine, and only its output travels. So `link_mtu` on a node becomes `uplink_mtu` as a hard break: `dev map build` fails with "`link_mtu` is now `uplink_mtu`". `links:`, `policy:` and `reality.time_window` are new fields. `reality:` stays as an alias of `transports.reality:`.
- **The map's format doesn't change.** Resolved link policy is a new message on `Endpoint` and `InboundLink`, made of new proto fields that older nodes ignore by the format rule (control-plane.md).
- **A field a node must not ignore** rolls out with the section's `min_reader`. One such field is a both-ends agreement the link-health design may add. None of today's settings needs it.

### 5.4 A mixed mesh

- **A rename on the wire?** No setting renamed here appears on the wire or in the map, so old and new nodes interoperate as before. Each reads its own `node.json` in its own shape.
- **A map with link policy and an older node:** the older node ignores the policy and runs its node values or its defaults. That is safe for policy fields, since policy shapes one node's own behaviour. It is not safe for an agreement field, hence `min_reader`.
- **A newer node and a map without link policy:** the node uses its node values, as today (§3.6).
- **A worker and its supervisor** are always one build (`workerConfigVersion`), so the worker config changes with the code, with no compatibility to keep.

### 5.5 `service update` and rollback

- **`service update`** never writes `node.json` or `device.json` (TP-298), and that stays so. Aliases make both binaries read the old file (§5.1), and `device.json` doesn't change (§5.2). A rollback across the revision therefore works without touching a file, unless the operator has already migrated `node.json`.
- **Rollback after migrating:** in that case the old binary exits 78 naming the first new key, and `service update -rollback` sees an agent that didn't come back. The runbook says to put the old file back first. `config migrate` printing a reminder is the cheapest guard. Making the old binary read the new shape is impossible, since it is already shipped.

## 6. Ticket plan

In order; each is cut from master and merged after review.

| # | Ticket | Size | Depends on | What |
|---|---|---|---|---|
| 0 | TP-305 lands as built | — | — | keeps `notsent_lowat` flat; T2 moves it with the rest (Q7) |
| T1 | One settings table | M | — | a single registry of node settings (path, type, unit, default, bounds, kinds, class, safe direction, flag, variable, effect) replaces the per-key code in `Config`, `NodeSettings`, `ApplyNodeFile` and `check`; flags, variables and the CLI reference's table are generated from it; no behaviour change, every current name kept; tests: every key round-trips through file, flag and variable |
| T2 | `node.json` sections and aliases | M | T1 | the §3.4 shape, the §5.1 aliases, both-names refusal, `config_deprecated`, `thinkpol config check` and `config migrate`; `device.defaults` (P1), `server.egress_exceptions` (P2), `links.max_mtu`, `transports.reality`; configuration.md and the runbook rewritten for it |
| T3 | Refuse what doesn't apply | S | T2 | exit 78 for a section of the other mode and for an unknown `THINKPOL_*` variable (allowlist: `THINKPOL_LAB*`); keys that are moot under the current map shown as unused |
| T4 | `thinkpol config show` | S | T1 | every effective setting with its source, `-json` with `schema_version`; a `diag` section from the same data (P9) |
| T5 | Transport-owned node config | S | T2 | the registry hook of §3.5: `transports.<name>` decoded by the transport's own type, its flags and variables derived; `reality` moves to it |
| T6 | Spec: links and the unset map fields | M | — | `uplink_mtu` (hard rename), `links:` per pair (`mtu`, `shaping`, per end with `from:`), `reality.time_window`; the builder fills `Endpoint`/`InboundLink`; closes P5's unreachable fields |
| T7 | Link-health knobs placed | — | link-health design approved, T1 | not a ticket of its own: H3 and H4 of link-health.md add their knobs through T1's table, at §4's places; TP-303's keys move in T2 |
| T8 | Space link policy in the map | M | T6, the controller's map builder (M4), link-health's knobs | a `LinkPolicy` message on `Endpoint`/`InboundLink`, spec `policy.links`, the builder's resolution, the node's per-field narrowing; `min_reader` for any agreement field |
| T9 | Drop the old names | S | T2 plus the window (Q2) | old keys, flags and variables exit 78 with the "moved to" message |

T1 to T5 are two M and three S tickets; past estimates on this project ran about twice optimistic, so plan with that buffer. T6 is independent and can run beside them. T8 waits for M4. TP-183's ceiling lands in `server.ceiling` once T2 is in. If TP-183 is started first, it uses T2's shape from the start, since T1 and T2 come first in the order.

## 7. Open questions for the owner

| # | Question | Recommendation |
|---|---|---|
| Q1 | The redial ladder, the loss threshold, and link-health's policy knobs (`return_to_preferred`, `swap_on_degraded`): space policy in the map with the node narrowing (§3.6), or node-only as decided on 2026-11-07? | **The map with node narrowing, built with the controller (T8).** Until then the node sets them freely. A censor sees these rhythms across the space, which is the admin's to answer for, and an operator can still make their node quieter. Until the map carries a field, the node's value isn't narrowing anything, so today's experiments with a lower threshold keep working. |
| Q2 | Old names: aliases for a window, or a hard break? How long is the window? | **Aliases** (§5.1): a hard break leaves no file both binaries read, so `service update` can't cross it. **The window lasts until the release after the one that brings the new names**, or the M3 tag, whichever is later. |
| Q3 | A variable for every setting (by the derived name), or variables only for the run settings? | **A variable for every setting.** A container is configured with variables (the runbook's relay run line), and one derivation rule keeps them from drifting. T3's refusal of unknown variables removes their one hazard, the silent typo. |
| Q4 | `node.json`'s MTU caps only this node's sends, so a small uplink still loses what the far end sends (P6). Keep it as a cap with a warning, or remove it in favour of the map's `uplink_mtu`? | **Keep it as `links.max_mtu`, a cap.** Status warns when it is below a link's map MTU ("incoming datagrams above it may be lost; set `uplink_mtu` in the spec"). The real fix is the far end learning it, in band or through path MTU discovery (RR70), and that is a transports ticket. |
| Q5 | Shares in percent (`threshold_percent: 4`) or as fractions (0.04)? | **Percent, with `_percent` in the name** (§3.3). |
| Q6 | A key for the other mode (`kill_switch` on a server): refuse with exit 78 after the window, or only warn? | **Refuse** (T3). configuration.md's rule is that a typo never reads as a default, and a key that does nothing is the same mistake. During the window, warn. |
| Q7 | TP-305's key: land it as `notsent_lowat` and move it with the rest, or rename it on its branch first? | **Land it as is.** It moves in T2 like every other key, at the cost of one more alias. Holding TP-305 for a schema that isn't built yet would gain nothing. |
| Q8 | A space minimum for members' toggles, such as the kill switch required on: in scope? | **Not now.** Leave room for it as `policy.device.minimum` in the spec and a resolved field in device sections, built with the controller. The device level then chooses within it, which is what configuration.md already says. |
| Q9 | A `"version"` key in `node.json`? | **No.** The shape and the aliases carry the migration. An older binary would refuse a `"version"` key as unknown anyway, so it would add a key without helping a rollback. |
