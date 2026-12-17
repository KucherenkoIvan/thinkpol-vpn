# thinkpol-vpn — Configuration revision

r6, 2026-12-11, approved by the owner.
Amended 2026-12-11 by link-health r4 and r5: transport options and link settings.
Amended 2026-12-13 by the owner: the old sources are ignored, not refused; C10 is built with C1.

**Approved, being built** (tickets TP-310 to TP-319). TP-310 (C1, with C10 folded in) is built: `config.json` is read from the state directory until TP-313 (C4) gives it `/etc/thinkpol/` and `-config`; it and its flags are a node's only settings; TP-311 (C2) is built: a node without one doesn't start. It replaces [configuration](configuration.md)'s model as those land. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Summary

**Four kinds of file, four places.** Each is wiped for its own reason, and wiping one never touches another.

| Kind | Files | Written by | Linux | Wiping it means |
|---|---|---|---|---|
| Config | `config.json` | the operator, by hand, with `config init` or by `service install` with its flags (root, 0600); never the agent | `/etc/thinkpol/config.json` | the node won't start until a new one is written |
| The pass and the contract | `node.key`, `space.pub`, `map.bin` | keygen or enrollment; map distribution | `/var/lib/thinkpol/space/` | leaving the space |
| Preferences | `preferences.pb` | the service only | `/var/lib/thinkpol/preferences.pb` | every member choice back to its default |
| Cache (devices only) | `blobs/` | the agent | `/var/cache/thinkpol/blobs/` | nothing: refetched from peers |

Per-boot crash recovery (the connect record, the forwarding sysctls a server turned on) stays in the runtime directory (`/run/thinkpol/`). Nobody wipes it by hand.

`crash-trace` (a device service's stderr, its last run's crash) stays in the data directory, beside `preferences.pb`. It is none of the four kinds: wiping it loses only the last crash's output. It is not in a log directory: PRD S2 allows no log on a device but this trace, and `/var/log` is group-writable on Ubuntu, so it fails the trusted-directory check.

- **Config** is per machine, not per space. It says how this machine runs and caps what the map may ask. Listing a transport or a server role is the permission to use it.
- **The pass** is the node's identity (`node.key`) and the trust anchor (`space.pub`: which maps to accept). **The contract** is the signed map (`map.bin`): the node's role and requirements, the crypto for data exchange, and what it can reach.
- **Preferences** are members' last choices, kept across restarts. They are not a configuration level.
- **The cache** is a device's only: it needs its lists across restarts to route before it can fetch. A server keeps what it fetches in its workers' memory, as today, and its seeds live in `space/seeds/` (below).

A device's `config.json`:

```json
{
  "mode": "tunnel",
  "log_level": "info",
  "dns": { "enabled": true, "upstream": ["192.0.2.53"] },
  "device": {
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": true, "split_tunnel": "domestic-direct" }
  },
  "links": { "failover": "dial", "return_after": "2s" },
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "options": { "connect_timeout": "2s" }
    },
    "udp": { "redial": "off" }
  }
}
```

**What changes for an operator**

1. `node.json` becomes `config.json` in `/etc/thinkpol/`, with sections. Nothing is migrated: a clean break (see No migration).
2. **No `THINKPOL_*` setting variables.** A setting comes from a flag, then `config.json`, then the built-in default. `THINKPOL_LAB*` stays, lab only.
3. **No config is an error.** `up` without `config.json` exits 78. `thinkpol config init` writes the defaults; `-no-config` runs on them.
4. **Permissions are an allowlist.** A node runs what both its map and its `config.json` allow, and reports what it left out.
5. `mode` is `tunnel`, `network` or `server`. `network` is today's device with `routes: overlay`.
6. A server's isolation defaults to `container`. A server on a bare host sets `"isolation": "supervisor"`.
7. `device.json` becomes `preferences.pb`. `thinkpol split-tunnel` replaces `thinkpol rules preset`.

## What changed from today

| Today | r6 |
|---|---|
| `node.json` in the state directory | `config.json` in `/etc/thinkpol/` |
| `device.json` in the state directory | `preferences.pb` beside `space/` |
| one state directory for keys, map, blobs and both files | four places (above); a server's seeds in `space/seeds/` |
| a start carries `rules.local` into `device.json` | dropped: nothing reads `rules.local` |
| `THINKPOL_*` variable for every setting | none; flags and the file only |
| no file: every default | no file: exit 78, unless `-no-config` |
| a map may use any transport, and a server any role it asks | the map ∩ `config.json`, at start and while running (D1) |
| `mode: device` + `routes: all` / `overlay` | `mode: tunnel` / `network` |
| `isolation: namespaces` (default) / `container` | `server.isolation: supervisor` / `container` (default) |
| `interface`, `link_mtu` | `interface_name`, `transports.udp.options.max_send_mtu` |
| `dns`, `dns_upstream` (two meanings) | `dns.enabled`, `dns.upstream` (a device's); `server.egress.dns_upstream` (an exit's) |
| `egress_allowed` | `server.egress.private_prefixes` |
| `kill_switch`, `allow_lan` (node defaults under the member's names) | `device.defaults.<preference>`, for any preference |
| `connect_timeout`, `notsent_lowat` | `transports.reality.options.connect_timeout`, `.unsent_limit_bytes` |
| `redial_on_loss`, `redial_min_wait`, `redial_max_per_hour`, `redial_loss_threshold` | `transports.<name>.redial` (`"off"` or `{ min_wait, max_attempts_h }`), `transports.reality.options.loss_threshold_percent` ([link-health](link-health.md#configuration)) |
| `map_poll` | dropped: a built-in 5 s; SIGHUP re-reads the map |
| `rule_preset`: `space`, `everything`, `all-but-domestic` | `split_tunnel`: `space`, `off`, `domestic-direct` |
| key files: `map-key` and the like, bare hex | new field names, typed values; the old ones not read |
| a device gets every chain of the space if the space has rules, none otherwise | only the chains its rules and presets use, plus any the admin allows it; no paths or peers to other exits |

No old name is read anywhere: not in `config.json`, the key files, the map or the CLI.

## Sources and precedence

1. A flag on `up`.
2. `config.json`.
3. The built-in default.

- **Every key has a flag**, named after its path in kebab-case: `-dns.upstream`, `-transports.reality.redial.min-wait`. The two allowlists take a list: `-transports reality,udp`, `-server.roles relay,egress`. Lists are comma-separated in a flag.
- **A transport's `options` are its plugin's,** not core's: core checks the file down to each `options` object and passes it, unread, to the transport, which validates it (a refusal exits 78 naming the key). Their flag is one per transport, `-transports.<name>.options`, taking a JSON object whose keys override the file's, key by key: `-transports.reality.options '{"connect_timeout":"3s"}'`.
- **Only the list flags grant.** A flag that sets a sub-key of a transport or role that neither the file nor `-transports` / `-server.roles` lists exits 78.
- **Run and location settings are flags only**, never in the file: `-config` (was part of `-state`), `-data` (holds `space/`, `preferences.pb` and `crash-trace`; was `-state`), `-cache`, `-map` (default `<data>/space/map.bin`), `-api-socket`, `-api-group`, `-service`, `-connect`. Client commands take `-socket`; `THINKPOL_API_SOCKET` is dropped, for `up` and the clients both.
- **No setting variable is read** (owner, 2026-12-13; it was: `up` refuses any `THINKPOL_*` variable). A node reads nothing from its environment and says nothing about a variable it finds there: the owner, "new version doesn't need to understand old format at all". Compatibility isn't needed while there are no clients; a later change may need it. The test switches are `THINKPOL_LAB_*`, read by a node only with `THINKPOL_LAB=1`, and change a period or a size, never what is checked or allowed.
- **Server workers** get their settings in the worker's config from the supervisor, as today, now with the allowlists (Map against config).
- **`-no-config`** runs on the built-in defaults: `mode: tunnel`, both transports, every preference default. Flags go over them as over a file; with `-mode server`, the roles and the transports still have to be given. It is refused if a `config.json` exists, so it never hides one.
- **`thinkpol config init -mode tunnel|network|server`** writes the defaults as a real file, every key of the mode that has one, root's 0600, and refuses to overwrite one. `tunnel` and `network` get both transports. `server` requires `-roles` and `-transports`; on a bare host (the container check fails) it is refused unless `-isolation supervisor` is given. `service install` takes the same flags and passes them to init when there is no file, and is refused without them then; with a file they aren't used, and it says so. Nothing else writes `config.json`: these two, run by root, never the agent.
- **`thinkpol config check`** reads the file and the flags as `up` would and exits 78 on what `up` would refuse in them: the same code. It also refuses a mode the OS can't run (a server needs Linux), and runs `up`'s container check for a server in `container` isolation, so a container's file is checked in its container. Not checked: the keys, the map, `device.json` and the rest of the host (capabilities, sysctls, ports, another agent).
- **A change takes effect** at the next start of `up`, as today.
- **Who reads the mode.** `service install`, `rollback` and the crash trace's device check (`PrepareService`, `readNextStart`, `KeepOnlyOnADevice`) read `mode` from `config.json` at the default `-config` path. Without one none of them guesses it from the map (TP-311).

## config.json

JSON, read strictly: an unknown key, a key twice, a null, a wrong type or an empty file exits 78 naming the key. Key order means nothing; the map decides endpoint priority. A section of the other mode is refused: `server` in `tunnel` or `network`, `device` in `server`.

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `mode` | enum | `"tunnel"` | none: required in a file | `tunnel`: everything into the tunnel but what the rules send direct. `network`: only the space's network, beside whatever else the host runs (below). `server`. The map never changes it |
| `interface_name` | string | `"tp0"` | the platform's | 1–15 printable ASCII, no `/`, `:` or space, not `.` or `..` |
| `log_level` | enum | `"info"` | `"info"` | `debug`, `info`, `warn`, `error` |
| `dns.enabled` | bool | `true` | `true` | the node's resolver: in `tunnel` the OS resolves through it; in `network` only the space's names; an exit serves devices with it |
| `dns.upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | what the OS used | a device's only, refused on a server (an exit's is `server.egress.dns_upstream`) |
| `device.fail_closed_after_crash` | bool | `true` | `true` | the crash posture, as today; holds nothing in `network` |
| `device.defaults.<preference>` | the preference's type | `"kill_switch": true` | the built-in default | any field of `preferences.pb` (below); each optional |
| `server.isolation` | enum | `"container"` | `"container"` | `container`: the container the agent runs in isolates its one space; least rights; refused on a bare host (`/proc/sys/net` writable, or the host's network namespace). `supervisor` (was `namespaces`): the supervisor builds namespaces per space; several spaces; needs SYS_ADMIN |
| `server.ingress` | object | `{}` | absent: forbidden | the role is allowed by being listed; no keys yet |
| `server.relay` | object | `{}` | absent: forbidden | as above; relaying is explicit, no longer implied |
| `server.egress` | object | `{}` | absent: forbidden | as above, with the two keys below |
| `server.egress.private_prefixes` | list of prefixes | `["192.0.2.0/24"]` | none | private ranges the exit may still reach (was `egress_allowed`); no zone, no 4-in-6 |
| `server.egress.dns_upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | public resolvers | the exit's resolvers (was the server meaning of `dns_upstream`) |
| `links.failover` | enum | `"warm"` | `"dial"` | `dial`, `probe`, `warm`: what a dialed neighbour keeps beside its carrier ([link-health](link-health.md#failover-modes)); on a device it caps the member's `failover` |
| `links.return_after` | duration or `"off"` | `"5m"` | `"2s"` | how long a link stays on a fallback before the first try back; `"0s"` to `"24h"`; `"off"`: never |
| `transports.reality` | object | `{}` | absent: forbidden | listing it allows `reality` |
| `transports.udp` | object | `{}` | absent: forbidden | listing it allows `udp` |
| `transports.<name>.redial` | `"off"` or object | `{ "min_wait": "2m", "max_attempts_h": 4 }` | `reality`: that; `udp`: `"off"` | core's, the same for every transport: `min_wait` 10 s to 1 h, `max_attempts_h` 1 to 60 |
| `transports.<name>.skip_when_degraded` | bool | `true` | `false` | core's: a degraded link may move to another endpoint |
| `transports.<name>.options` | object | `{}` | `{}` | the plugin's own keys, validated by the plugin |
| `transports.reality.options.connect_timeout` | duration | `"2s"` | `"2s"` | 500 ms to under 6 s (the dial's own timeout) |
| `transports.reality.options.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304; was `notsent_lowat`, values unchanged |
| `transports.reality.options.loss_threshold_percent` | number | `4` | `4` | 0.5 to 50; was `redial_loss_threshold` |
| `transports.reality.options.coalesce` | bool | `true` | `false` | writes queued frames as full records (TP-304); its record-size gate's ticket flips the default to `true` |
| `transports.udp.options.max_send_mtu` | int | `1420` | 0: no cap | 0, or 756–65535, IPv6 terms (an IPv4 path MTU plus 20). A cap on what the map gives the link, else on 1460: it never raises either (the map's `link_mtu` does). Caps the outer datagrams of `udp` links only, and only what this node sends (RR70) |

**Refused at start (exit 78):** no `transports` listed; a server with no role listed; `device.defaults.kill_switch: true` in `network` mode (as `routes: overlay` with `kill_switch` today).

**`network` mode** keeps today's overlay rules ([routing](routing.md)): the rules and `split_tunnel` route nothing; there is no kill switch or IPv6 guard; a stored `kill_switch` on reads on but isn't enforced (`kill_switch_not_enforced`, degraded), not a start failure; `allow_lan` there is open on TP-309.

**Link health.** The `links` keys and each transport's `redial`, `skip_when_degraded` and `options` are [link-health](link-health.md#configuration)'s; that note says what they do. TP-310 parses and bounds-checks all of them with their defaults, so this sample starts; until link-health's H3b only `transports.reality.redial` acts (as today's loss rule), and `links` and `skip_when_degraded` act with the link-health tickets that use them.

A server:

```json
{
  "mode": "server",
  "server": {
    "isolation": "container",
    "relay": {},
    "egress": { "private_prefixes": [], "dns_upstream": ["192.0.2.53"] }
  },
  "transports": { "reality": {} }
}
```

## The space directory: node.key, space.pub, map.bin

These three are the node's membership: wiping `space/` leaves the space. A server's provisioned seeds live beside them in `space/seeds/`: admin-provided contract data, not cache. Later `space/` can become `spaces/<id>/` for a server in several spaces.

The state directory's checks move with the files: `space.key` or `recovery.key` in `<data>/` or `space/` is refused at start (they can sign the space's maps); an unexpected name in either is reported and not used; `OwnMapUnused` compares `-map` with `<data>/space/map.bin`.

A server caches nothing on disk: a seized server then exposes no admin-made list contents beyond its seeds, and a cache would gain almost nothing, since a server refetches at start.

**Key files stay text** until enrollment is designed. Field names say what each value is; keygen's admin-side files change the same way:

| File | Field | Was (not read) | Value |
|---|---|---|---|
| `node.key` | `node-id` | same | 8 bytes, hex |
| `node.key` | `map-private-key` | `map-key` | X25519, 32 bytes, hex |
| `node.key` | `wireguard-private-key` | `wireguard-key` | Curve25519, 32 bytes, hex |
| `space.pub` | `space-id` | same | 16 bytes, hex |
| `space.pub` | `signing-public-key` | `signing-key` | Ed25519, 32 bytes, hex |
| `space.pub` | `recovery-public-key` | `recovery-key` | Ed25519, 32 bytes, hex |
| `<name>.pub` (builder) | `node-id`, `map-public-key`, `wireguard-public-key` | `map-key`, `wireguard-key` | as above, public |
| `space.key` (builder) | `space-id`, `ipv6-network`, `signing-private-key` | `signing-key` | Ed25519 seed; the network a prefix, as today |
| `recovery.key` (offline) | `space-id`, `recovery-private-key` | `recovery-key` | Ed25519 seed |

**Typed values.** Keygen writes each key value with a prefix naming its kind: `tpnid:`, `tpmapsk:`, `tpmappk:`, `tpwgsk:`, `tpwgpk:`, `tpsid:`, `tpsignsk:`, `tpsignpk:`, `tprecsk:`, `tprecpk:`. The reader refuses a value whose prefix doesn't match its field, so a key pasted into the wrong line is refused, never used. Only the new names with typed values are read: an old key file is refused, naming the field.

**Map changes.** Each is a field of the section:

| Today | r6 | On the wire |
|---|---|---|
| `node.id` | unchanged: the addressee check (a section opened with this node's key must name this node) | same |
| `node.kind` | dropped: a section is a server's when `node.server` is present; `InboundLink.peer_kind` is written the same way | number `reserved` |
| `node.ipv4`, `ipv6`, `ipv4_network`, `ipv6_network` | `node.address_v4`, `address_v6`: the host address with the network's length (`100.64.0.7/10`); the masked network is checked as today (`IsOverlayIPv4`, `IsOverlayIPv6`), the address inside it | new fields; old numbers `reserved` |
| `node.allow_ingress`, `allow_egress`; relaying implied for a server | `node.server { ingress {}, relay {}, egress {}, listeners }`: one to one with `config.json`'s roles | new fields |
| `node.listeners` | under `node.server` | new field |
| `node.name`, `space_name` | `Section.dns { hostname, space_name }`; `Peer.name` unchanged | new fields |
| `inbound` | `inbound_allowlist` | rename only: same number |
| `rules` | `routing_rules` | rename only |
| `presets` | `device_presets` | rename only |
| `chains`, `links`, endpoints, `paths`, `routes` | unchanged | same |

**Roles in the map.** Absent `ingress` keeps today's ingress-off: the builder keeps the server out of devices' reach, and the reader still accepts only servers' inbound links (`AcceptsInbound`, `HiddenFromDevices`, `MayLink`). A section with any route needs `relay`, or the reader refuses it; the builder refuses a path through a server whose spec lacks `relay: true` (a new spec key beside `ingress` and `egress`).

**One change.** The new fields replace the old ones in one release; the builder writes only the new ones, and the old field numbers are `reserved`. Renames keep their numbers. `Body.format` stays 1: the envelope and the header don't change, only the section's contents. Sections are marked `min_reader` 2 (netmap.SectionReader), so an older node refuses a new map rather than misreading it, and the reader reads no reader-1 section (netmap.MinSectionReader), so a new node refuses an old map. Neither side reads the other's maps: a node moves across by a cutover (stop it, replace its binary and its `map.bin` together, start it), and a new node started on an old `map.bin` refuses to start and says so.

**Need-to-know exits (D3).** Today a device gets every chain of the space when the space has rules, and none otherwise (devmap/plan.go, `addDeviceSettings`); its peers come from the spec's paths, so it learns every exit it has a path to. In r6 a device's section carries only the chains its space rules and its split-tunnel presets use, plus those the admin allows for that device (spec `nodes[].chains`). The builder drops the device's paths to the exits of every other chain, with their peers and the routes along them, so a seized device holds no other exit's keys or addresses. A device with no path to a chain it doesn't receive is fine; one with no path to a chain it does receive fails the plan, as today. A member's own `routing_rules` naming a chain the section lacks block what they match: the rules compiler already blocks a chain with no usable exit (rules `ReasonNoChain`), and status reports the rule as skipped. Never direct.

## preferences.pb

Binary protobuf with field presence. Written only by the service, when a member of the API group changes a choice through the local API. An unset field falls back to `config.json`'s `device.defaults`, then to the built-in default. `thinkpol diag` prints it decoded. No version field: the writer edits the decoded proto message, never a struct round-trip, so fields a binary doesn't know survive its rewrite. An unknown `split_tunnel` value is handled as `off` (everything into the tunnel), and an unknown `failover` value as `dial`. A file that doesn't decode exits 78, as `device.json` does today.

| Field | Type | Set by | Built-in default | Notes |
|---|---|---|---|---|
| `connect_on_boot` | bool | `thinkpol connect-on-boot on\|off` | false (PRD D5) | the next boot |
| `split_tunnel` | enum | `thinkpol split-tunnel space\|off\|domestic-direct` | `space` | `space`: the space's rules. `off` (was `everything`): everything but local ranges into the tunnel. `domestic-direct` (was `all-but-domestic`): also the space's domestic GeoIP list direct. Ignored in `network` mode |
| `routing_rules` | list of `match -> action` | no command yet | none | was `rules`; at most `rules.MaxLocalRules`, ahead of the base |
| `kill_switch` | bool | `thinkpol kill-switch on\|off` | false (PRD D4) | turning it on is refused in `network` mode; a stored on isn't enforced there |
| `allow_lan` | bool | `thinkpol allow-lan on\|off` | false | its routing change is TP-309 |
| `failover` | enum | none yet | `links.failover` | `dial`, `probe`, `warm`; was `transport_standby`; an unknown value reads as `dial`. The effective mode is this one when it is `dial` or equals `links.failover`, else `dial` ([link-health](link-health.md#failover-modes)) |

"Domestic" stays the space's GeoIP list from the map, unchanged. A member travelling abroad still gets the home country's list: a known limitation, which chains address later.

## Map against config (D1)

A node applies the intersection of its map and its `config.json`, at start and while running, and reports what it left out as a health problem and in the log. Nothing records what was accepted: it is recomputed from the config and the map each time either is read.

| The map has | And `config.json` | Result |
|---|---|---|
| an endpoint on a transport | doesn't list it | skipped (`transport_not_allowed`, naming the link); a link left with none is down |
| a listener on a transport | doesn't list it | not opened (`transport_not_allowed`, naming the listener) |
| `ingress` | doesn't list it | not taken (`role_not_allowed`): only servers' inbound links are accepted, as with ingress off |
| `relay` | doesn't list it | not taken: its routes are not installed, the node forwards nothing |
| `egress` | doesn't list it | not taken: the node is no exit |
| a `server` part | `mode` isn't `server` | `mode_mismatch`, refused as today; `mode` never comes from the map |
| no `server` part | `mode` is `server` | refused the same way |

The rest of the map (peers, keys, revocations, chains) is taken as usual. This replaces TP-183's "a mismatch at start brings the node down" and "it saves only what it accepted, so a restart comes back to that". TP-183 is folded into C3 with that change; its ticket file is rewritten when C3 is built.

**On a server the worker enforces it.** The worker verifies and runs the signed map itself; the supervisor can't strip it. So `WorkerConfig` carries the allowed transports and roles (a new `workerConfigVersion`), and the worker applies the same table: its dial registry and listeners hold only the listed transports, its route table only with `relay`, its exit only with `egress`.

## Locations

| | Linux | macOS | Windows |
|---|---|---|---|
| config | `/etc/thinkpol/config.json` | `/private/etc/thinkpol/config.json` | `%ProgramData%\thinkpol\config.json` |
| space | `/var/lib/thinkpol/space/` | `/private/var/lib/thinkpol/space/` | `%ProgramData%\thinkpol\space\` |
| preferences | `/var/lib/thinkpol/preferences.pb` | `/private/var/lib/thinkpol/preferences.pb` | `%ProgramData%\thinkpol\preferences.pb` |
| crash trace (devices) | `/var/lib/thinkpol/crash-trace` | `/private/var/lib/thinkpol/crash-trace` | `%ProgramData%\thinkpol\crash-trace` |
| cache (devices) | `/var/cache/thinkpol/blobs/` | `/private/var/db/thinkpol-cache/blobs/` | `%ProgramData%\thinkpol\cache\blobs\` |
| runtime | `/run/thinkpol/` | `/private/var/db/thinkpol/`, as today | per-boot records under `%ProgramData%\thinkpol\run\`, keyed by boot |

macOS's `/Library/Caches` is world-writable (sticky), so it fails the trusted-directory check; `/private/var/db` is root's alone. Windows ACLs (SYSTEM and Administrators only) come with M5.

**The checks hold for each location.** What state.go and trusteddir enforce today for the one state directory applies to each place: every directory and file owned by root (or the node's user), writable by no one else, never a symlink, its parents checked the same way. Every file the agent writes is 0600 and every directory it makes 0700. The checks also refuse a group- or world-readable `config.json`, `node.key`, `preferences.pb`, `space/` and its files, the cache and its blobs. The crash trace is different: the service manager creates it, so its first mode isn't the agent's. The agent chmods it to 0600 at start, as today, and refuses it only if that chmod fails. A failed check exits 78 naming the path.

## No migration

A clean break (owner, 2026-12-13: "no, just ignore old formats"; there are no clients yet). Nothing reads `node.json`, `device.json`, the old key-file names or the old map fields, no command converts them, and nothing looks for them: a leftover `node.json` is a file the state directory doesn't know, reported like any other. An operator of a lab or test node wipes its state directory and runs `config init` and enrollment (or keygen) again.

**Rollback between two binaries after the revision:** `config.json` is read strictly, so rolling back to a binary that doesn't know a key the newer one added needs that key removed. `preferences.pb` needs nothing.

**The lab and the tests** (amended 2026-12-13) moved with C1: a lab node runs on a written `config.json`, its map poll the lab's `THINKPOL_LAB_MAP_POLL`.

## Tickets

Sized as filed; past estimates ran about twice optimistic, so plan with that buffer. Each is cut from master.

| # | Ticket | Size | Depends on | What |
|---|---|---|---|---|
| C1 | config.json | L | — | the struct and its flags from one set of tags; sections, strict reading, mode `tunnel`/`network`/`server` (required), isolation rename and `container` default, `links` and each transport's `redial`, `skip_when_degraded` and `options` parsed (`options` passed to the transport's `Configure`); sub-key flags of unlisted entries refused; with C10 folded in (owner, 2026-12-13), the node file, the setting variables and their flags deleted |
| C2 | No config is an error | S | C1 | exit 78 without a file; `config init` (`-roles`, `-transports`, `-isolation`), `config check`, `-no-config`; `service install` passes the same flags |
| C3 | Map ∩ config | L | C1, C7 | D1's table at start and while running, on devices and in server workers (`WorkerConfig`); folds in TP-183 as changed above, its macOS server refusal included; lab test of a server whose map asks for more |
| C4 | Four places | M | C1 | `-config`, `-data`, `-cache`; the checks and modes for each; the cache for devices only; seeds in `space/seeds/`; `crash-trace` in `<data>/`; the mode read from `config.json`; `rules.local` no longer read |
| C5 | preferences.pb | M | C4 | the proto, field presence, `device.defaults`, edits on the decoded message, `split-tunnel` command and API, `diag` decoding |
| C6 | Key files | S | — | new field names and typed values for every key file keygen writes |
| C7 | Map sections | M | — | the new fields in one change, `kind` gone, old numbers `reserved`, `min_reader` 2; `relay` in the spec and the reader; builder and reader |
| C8 | Need-to-know exits | M | — | the builder's chains per device; spec `nodes[].chains`; paths and peers to other exits dropped; no plan failure for a chain not received |
| C9 | Docs | S | C1–C8, C10 | configuration.md rewritten for r6; the CLI reference |
| C10 | Lab and tests off `THINKPOL_*` | M | — | folded into C1 (owner, 2026-12-13): the lab, the tests and the device-test kit on flags and written files; test switches renamed `THINKPOL_LAB_*`; `THINKPOL_*` no longer read, and not refused |

Filed as C1 TP-310, C2 TP-311, C3 TP-312, C4 TP-313, C5 TP-314, C6 TP-315, C7 TP-316, C8 TP-317, C9 TP-318, C10 TP-319.

C6, C7 and C8 can land on their own; C3 needs C7 first. C1 to C5 and C10 are one release: a binary with half of them would read a mix of the old and the new layout.

## Decided (the owner, 2026-12-11)

- **No backwards compatibility:** no migration, no aliases, no old names read, no two-step map rollout (Q2, Q5).
- **Q3:** `mode` is required.
- **Q4:** `config init -mode server` lists no roles; `-roles` is required.
- **Q6:** servers don't cache to disk; their seeds live in `space/seeds/`; only devices have `blobs/` in the cache.
- **Q7:** the macOS and Windows locations are approved; Windows ACLs with M5.
- **Q8:** typed key values now, with C6.
- **D1:** the node applies map ∩ config at start and while running, reports what it left out, and stores no accepted set; server workers enforce it.
- **D2:** `crash-trace` lives in the data directory beside `preferences.pb`, not in a log directory.
- **D3:** a device gets only its chains, and no paths or peers to other exits.
- **Only the list flags grant:** a sub-key flag of an unlisted transport or role exits 78.
- **`config init`:** a device gets both transports; a server needs `-roles` and `-transports`, and on a bare host `-isolation supervisor`; `service install` passes them.
- **Permissions:** files 0600, directories 0700; group- or world-readable state is refused.
- **preferences.pb:** edited as a proto message; an unknown `split_tunnel` is `off`; a corrupt file exits 78.
- **Tickets:** C3 is L after C1 and C7; the lab move is C10, folded into C1 (2026-12-13); the docs ticket comes last.

**Link health:** its keys are [link-health](link-health.md#configuration)'s (amended by its r4 and r5).
