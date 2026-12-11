# thinkpol-vpn — Configuration revision (proposal)

r5, 2026-12-11, the owner's answers to r4 applied; awaiting the owner's approval.

**Proposal.** Nothing here is built. It replaces [configuration](configuration.md)'s model once approved. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Summary

**Four kinds of file, four places.** Each is wiped for its own reason, and wiping one never touches another.

| Kind | Files | Written by | Linux | Wiping it means |
|---|---|---|---|---|
| Config | `config.json` | the operator, by hand (root, 0600); never the agent | `/etc/thinkpol/config.json` | the node won't start until a new one is written |
| The pass and the contract | `node.key`, `space.pub`, `map.bin` | keygen or enrollment; map distribution | `/var/lib/thinkpol/space/` | leaving the space |
| Preferences | `preferences.pb` | the service only | `/var/lib/thinkpol/preferences.pb` | every member choice back to its default |
| Cache (devices only) | `blobs/` | the agent | `/var/cache/thinkpol/blobs/` | nothing: refetched from peers |

Per-boot crash recovery (the connect record, the forwarding sysctls a server turned on) stays in the runtime directory (`/run/thinkpol/`). Nobody wipes it by hand.

`crash-trace` (a device service's stderr, its last run's crash) is none of the four kinds: it is a log, in the log directory (Locations). Wiping it loses only the last crash's output.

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
  "transports": {
    "reality": { "connect_timeout": "2s" },
    "udp": {}
  }
}
```

**What changes for an operator**

1. `node.json` becomes `config.json` in `/etc/thinkpol/`, with sections. Nothing is migrated: a clean break (see No migration).
2. **No `THINKPOL_*` setting variables.** A setting comes from a flag, then `config.json`, then the built-in default. `THINKPOL_LAB*` stays, lab only.
3. **No config is an error.** `up` without `config.json` exits 78. `thinkpol config init` writes the defaults; `-no-config` runs on them.
4. **Permissions are an allowlist.** A transport or a server role missing from `config.json` is forbidden, whatever the map says.
5. `mode` is `tunnel`, `network` or `server`. `network` is today's device with `routes: overlay`.
6. A server's isolation defaults to `container`. A server on a bare host sets `"isolation": "supervisor"`.
7. `device.json` becomes `preferences.pb`. `thinkpol split-tunnel` replaces `thinkpol rules preset`.

## What changed from today

| Today | r5 |
|---|---|
| `node.json` in the state directory | `config.json` in `/etc/thinkpol/` |
| `device.json` in the state directory | `preferences.pb` beside `space/` |
| one state directory for keys, map, blobs and both files | four places (above); a server's seeds in `space/seeds/` |
| `crash-trace` in the state directory | `crash-trace` in the log directory (Locations) |
| a start carries `rules.local` into `device.json` | dropped: nothing reads `rules.local` |
| `THINKPOL_*` variable for every setting | none; flags and the file only |
| no file: every default | no file: exit 78, unless `-no-config` |
| a map may use any transport, and a server any role it asks | only what `config.json` lists (TP-183's ceiling, as an allowlist) |
| `mode: device` + `routes: all` / `overlay` | `mode: tunnel` / `network` |
| `isolation: namespaces` (default) / `container` | `server.isolation: supervisor` / `container` (default) |
| `interface`, `link_mtu` | `interface_name`, `transports.udp.max_send_mtu` |
| `dns`, `dns_upstream` (two meanings) | `dns.enabled`, `dns.upstream` (a device's); `server.egress.dns_upstream` (an exit's) |
| `egress_allowed` | `server.egress.private_prefixes` |
| `kill_switch`, `allow_lan` (node defaults under the member's names) | `device.defaults.<preference>`, for any preference |
| `connect_timeout`, `notsent_lowat` | `transports.reality.connect_timeout`, `.unsent_limit_bytes` |
| `map_poll` | dropped: a built-in 5 s; SIGHUP re-reads the map |
| `rule_preset`: `space`, `everything`, `all-but-domestic` | `split_tunnel`: `space`, `off`, `domestic-direct` |
| key files: `map-key` and the like, bare hex | new field names, typed values; the old ones not read |
| a device gets every chain of the space | only the chains its rules and presets use, plus any the admin allows it |

No old name is read anywhere: not in `config.json`, the key files, the map or the CLI.

## Sources and precedence

1. A flag on `up`.
2. `config.json`.
3. The built-in default.

- **Every key has a flag**, named after its path in kebab-case: `-dns.upstream`, `-transports.reality.connect-timeout`. The two allowlists take a list: `-transports reality,udp`, `-server.roles relay,egress`. Lists are comma-separated in a flag.
- **Run and location settings are flags only**, never in the file: `-config` (was part of `-state`), `-data` (holds `space/` and `preferences.pb`; was `-state`), `-cache`, `-map` (default `<data>/space/map.bin`), `-api-socket`, `-api-group`, `-service`, `-connect`.
- **A setting variable is refused.** `up` exits 78 on any `THINKPOL_*` variable but `THINKPOL_LAB*`, naming the flag or key to use. A typo or a leftover never reads as a default. `THINKPOL_CONNECT_ON_BOOT` keeps its own message.
- **Server workers** get their settings in the worker's config from the supervisor, as today.
- **`-no-config`** runs on the built-in defaults: `mode: tunnel`, both transports, every preference default. It is refused if a `config.json` exists, so it never hides one.
- **`thinkpol config init -mode tunnel|network|server [-roles …]`** writes the defaults as a real file, root's 0600, and refuses to overwrite one. `-mode server` lists no roles: `-roles` is required with it. `service install` runs it when there is no file. `config init` is the only command that writes `config.json`, run by root; the agent never does.
- **`thinkpol config check`** reads the file and the flags as `up` would and exits 78 on what `up` would refuse.
- **A change takes effect** at the next start of `up`, as today.

## config.json

JSON, strict as `node.json` is today: an unknown key, a key twice, a null, a wrong type or an empty file exits 78 naming the key. Key order means nothing; the map decides endpoint priority. A section of the other mode is refused: `server` in `tunnel` or `network`, `device` in `server`.

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `mode` | enum | `"tunnel"` | none: required in a file | `tunnel`: everything into the tunnel but what the rules send direct. `network`: only the space's network, beside whatever else the host runs; no rules, kill switch or IPv6 guard. `server`. The map never changes it |
| `interface_name` | string | `"tp0"` | the platform's | 1–15 printable ASCII, no `/`, `:` or space |
| `log_level` | enum | `"info"` | `"info"` | `debug`, `info`, `warn`, `error` |
| `dns.enabled` | bool | `true` | `true` | the node's resolver: a device's OS resolves through it; an exit serves devices with it |
| `dns.upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | what the OS used | a device's only, refused on a server (an exit's is `server.egress.dns_upstream`) |
| `device.fail_closed_after_crash` | bool | `true` | `true` | the crash posture, as today |
| `device.defaults.<preference>` | the preference's type | `"kill_switch": true` | the built-in default | any field of `preferences.pb` (below); each optional |
| `server.isolation` | enum | `"container"` | `"container"` | `container`: the container the agent runs in isolates its one space; least rights; refused on a bare host (`/proc/sys/net` writable, or the host's network namespace). `supervisor` (was `namespaces`): the supervisor builds namespaces per space; several spaces; needs SYS_ADMIN |
| `server.ingress` | object | `{}` | absent: forbidden | the role is allowed by being listed; no keys yet |
| `server.relay` | object | `{}` | absent: forbidden | as above; relaying is explicit, no longer implied |
| `server.egress` | object | `{}` | absent: forbidden | as above, with the two keys below |
| `server.egress.private_prefixes` | list of prefixes | `["192.0.2.0/24"]` | none | private ranges the exit may still reach (was `egress_allowed`); no zone, no 4-in-6 |
| `server.egress.dns_upstream` | list of `IP` or `IP:port` | `["192.0.2.53"]` | public resolvers | the exit's resolvers (was the server meaning of `dns_upstream`) |
| `transports.reality` | object | `{}` | absent: forbidden | listing it allows `reality` |
| `transports.reality.connect_timeout` | duration | `"2s"` | `"2s"` | 500 ms to under 6 s (the dial's own timeout) |
| `transports.reality.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304; was `notsent_lowat`, values unchanged |
| `transports.udp` | object | `{}` | absent: forbidden | listing it allows `udp` |
| `transports.udp.max_send_mtu` | int | `1420` | 0: the map's, else 1460 | 0, or 756–65535, IPv6 terms (an IPv4 path MTU plus 20). Caps the outer datagrams of `udp` links only, and only what this node sends (RR70) |

**Refused at start (exit 78):** no `transports` listed; a server with no role listed; `device.defaults.kill_switch: true` in `network` mode (as `routes: overlay` with `kill_switch` today).

**Parked: link health.** `redial_on_loss`, `redial_loss_threshold`, `redial_min_wait` and `redial_max_per_hour` keep today's behaviour, bounds and names, as top-level keys of `config.json` and flags, unchanged until the link-health review decides. `return_to_preferred`, `swap_on_degraded` and standby don't exist yet and get no key here.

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

A server caches nothing on disk: a seized server then exposes no admin-made list contents beyond its seeds, and a cache would gain almost nothing, since a server refetches at start.

**Key files stay text** until enrollment is designed. Field names say what each value is:

| File | Field | Was (not read) | Value |
|---|---|---|---|
| `node.key` | `node-id` | same | 8 bytes, hex |
| `node.key` | `map-private-key` | `map-key` | X25519, 32 bytes, hex |
| `node.key` | `wireguard-private-key` | `wireguard-key` | Curve25519, 32 bytes, hex |
| `space.pub` | `space-id` | same | 16 bytes, hex |
| `space.pub` | `signing-public-key` | `signing-key` | Ed25519, 32 bytes, hex |
| `space.pub` | `recovery-public-key` | `recovery-key` | Ed25519, 32 bytes, hex |

**Typed values.** Keygen writes each value with a prefix naming its kind: `tpnid:`, `tpmapsk:`, `tpwgsk:`, `tpsid:`, `tpsignpk:`, `tprecpk:`. The reader refuses a value whose prefix doesn't match its field, so a key pasted into the wrong line is refused, never used. Only the new names with typed values are read: an old key file is refused, naming the field.

**Map changes.** Each is a field of the node's section:

| Today | r5 | On the wire |
|---|---|---|
| `node.id` | unchanged: the addressee check (a section opened with this node's key must name this node) | same |
| `node.ipv4`, `ipv6`, `ipv4_network`, `ipv6_network` | `node.address_v4`, `address_v6`, CIDR form (`100.64.0.7/10`) | new fields; old numbers `reserved` |
| `node.allow_ingress`, `allow_egress`; relaying implied for a server | `node.server { ingress {}, relay {}, egress {}, listeners }`: one to one with `config.json`'s roles | new fields |
| `node.listeners` | under `node.server` | new field |
| `node.name`, `space_name` | `dns { hostname, space_name }` | new fields |
| `inbound` | `inbound_allowlist` | rename only: same number |
| `rules` | `routing_rules` | rename only |
| `presets` | `device_presets` | rename only |
| `chains`, `links`, endpoints, `paths`, `routes` | unchanged | same |

**One change.** The new fields replace the old ones in one release; the builder writes only the new ones, and the old field numbers are `reserved`. Renames keep their numbers. `Body.format` stays 1: the envelope and the header don't change, only the section's contents. Sections are marked `min_reader` 2 (netmap.SectionReader), so an older node refuses a new map rather than misreading it; there are no older nodes to care about.

**Need-to-know exits.** Today every device gets every chain of the space (devmap/plan.go, `addDeviceSettings`). In r5 a device's section carries only the chains its space rules and its split-tunnel presets use, plus those the admin allows for that device (spec `nodes[].chains`). A member's own `routing_rules` naming a chain the section lacks block what they match: the rules compiler already blocks a chain with no usable exit (rules `ReasonNoChain`), and status reports the rule as skipped. Never direct.

## preferences.pb

Binary protobuf with field presence. Written only by the service, when a member of the API group changes a choice through the local API. An unset field falls back to `config.json`'s `device.defaults`, then to the built-in default. `thinkpol diag` prints it decoded. No version field: a binary skips fields it doesn't know and keeps them when it rewrites the file (protobuf keeps unknown fields).

| Field | Type | Set by | Built-in default | Notes |
|---|---|---|---|---|
| `connect_on_boot` | bool | `thinkpol connect-on-boot on\|off` | false (PRD D5) | the next boot |
| `split_tunnel` | enum | `thinkpol split-tunnel space\|off\|domestic-direct` | `space` | `space`: the space's rules. `off` (was `everything`): everything but local ranges into the tunnel. `domestic-direct` (was `all-but-domestic`): also the space's domestic GeoIP list direct. Ignored in `network` mode |
| `routing_rules` | list of `match -> action` | no command yet | none | was `rules`; at most `rules.MaxLocalRules`, ahead of the base |
| `kill_switch` | bool | `thinkpol kill-switch on\|off` | false (PRD D4) | refused in `network` mode |
| `allow_lan` | bool | `thinkpol allow-lan on\|off` | false | its routing change is TP-309 |
| `transport_standby` | enum | none yet | `off` | parked with link health |

"Domestic" stays the space's GeoIP list from the map, unchanged. A member travelling abroad still gets the home country's list: a known limitation, which chains address later.

## Map against config

| The map has | And `config.json` | Result |
|---|---|---|
| an endpoint on a transport | doesn't list it | the endpoint is skipped; status reports it (`transport_not_allowed`, naming the link). A link left with none is down |
| a listener on a transport | doesn't list it | the map is refused, as TP-183 handles a map that asks for more |
| a server role (`ingress`, `relay`, `egress`) | doesn't list it | the map is refused the same way |
| a `server` part | `mode` isn't `server` | `mode_mismatch`, as today; the device carries nothing a server does |

TP-183's ceiling becomes these allowlists. Its handling stays as the ticket says: at start a refused map leaves the node down; while running, the node keeps its last accepted roles, takes the rest of the map, and reports the refusal.

## Locations

| | Linux | macOS | Windows |
|---|---|---|---|
| config | `/etc/thinkpol/config.json` | `/private/etc/thinkpol/config.json` | `%ProgramData%\thinkpol\config.json` |
| space | `/var/lib/thinkpol/space/` | `/private/var/lib/thinkpol/space/` | `%ProgramData%\thinkpol\space\` |
| preferences | `/var/lib/thinkpol/preferences.pb` | `/private/var/lib/thinkpol/preferences.pb` | `%ProgramData%\thinkpol\preferences.pb` |
| cache (devices) | `/var/cache/thinkpol/blobs/` | `/private/var/db/thinkpol-cache/blobs/` | `%ProgramData%\thinkpol\cache\blobs\` |
| runtime | `/run/thinkpol/` | `/private/var/db/thinkpol/`, as today | per-boot records under `%ProgramData%\thinkpol\run\`, keyed by boot |
| crash trace (devices) | `/var/log/thinkpol/crash-trace` | `/Library/Logs/thinkpol/crash-trace` | `%ProgramData%\thinkpol\logs\crash-trace` |

macOS's `/Library/Caches` is world-writable (sticky), so it fails the trusted-directory check; `/private/var/db` is root's alone. Windows ACLs (SYSTEM and Administrators only) come with M5.

**The checks hold for each location.** What state.go and trusteddir enforce today for the one state directory applies to each place: every directory and file owned by root (or the node's user), writable by no one else, never a symlink, its parents checked the same way; the log directory too. `config.json` and `node.key` are also readable by no one else (0600). A failed check exits 78 naming the path.

## No migration

A clean break: there are no deployments and no clients yet. Nothing reads `node.json`, `device.json`, the old key-file names or the old map fields, and no command converts them. An operator of a lab or test node wipes its state directory and runs `config init` and enrollment (or keygen) again.

**Rollback between two binaries after the revision** needs nothing: `config.json` is read the same way, and `preferences.pb` keeps unknown fields.

**The lab and the tests** set `THINKPOL_MODE`, `THINKPOL_LINK_MTU`, `THINKPOL_MAP_POLL` and others today (lab/settings_test.go, cmd/thinkpol/up_test.go, internal/agent/node_test.go). They move to flags or a written `config.json`; a faster map poll for the lab becomes `THINKPOL_LAB_MAP_POLL`.

## Tickets

Sized as filed; past estimates ran about twice optimistic, so plan with that buffer. Each is cut from master.

| # | Ticket | Size | Depends on | What |
|---|---|---|---|---|
| C1 | config.json | M | — | the struct and its flags from one set of tags; sections, strict reading, mode `tunnel`/`network`/`server` (required), isolation rename and `container` default, the parked keys flat; `THINKPOL_*` refused; the lab and tests moved to flags and files |
| C2 | No config is an error | S | C1 | exit 78 without a file; `config init` (`-roles` required for a server), `config check`, `-no-config`; `service install` runs init |
| C3 | Allowlists | S | C1 | transports and roles as permissions; map against config as tabled; folds in TP-183 |
| C4 | Four places | M | C1 | `-config`, `-data`, `-cache`; the trusted-directory checks for each; the cache for devices only; a server's seeds in `space/seeds/`; `crash-trace` to the log directory; `rules.local` no longer read |
| C5 | preferences.pb | M | C4 | the proto, field presence, `device.defaults`, `split-tunnel` command and API, `diag` decoding |
| C6 | Key files | S | — | new field names and typed values only |
| C7 | Map sections | M | — | the new fields in one change, old numbers `reserved`, `min_reader` 2; builder and reader |
| C8 | Need-to-know exits | S | — | the builder's chains per device; spec `nodes[].chains` |
| C9 | Docs | S | C1–C5 | configuration.md rewritten for r5; the CLI reference |

C6, C7 and C8 are independent of the rest and of each other. C1 to C5 are one release: a binary with half of them would read a mix of the old and the new layout.

## Decided (the owner, 2026-12-11)

- **No backwards compatibility:** no migration, no aliases, no old names read, no two-step map rollout (Q2, Q5).
- **Q3:** `mode` is required.
- **Q4:** `config init -mode server` lists no roles; `-roles` is required.
- **Q6:** servers don't cache to disk; their seeds live in `space/seeds/`; only devices have `blobs/` in the cache.
- **Q7:** the macOS and Windows locations are approved; Windows ACLs with M5.
- **Q8:** typed key values now, with C6.

**Parked:** the link-health knobs (the four `redial_*` keys as they are; no key yet for `return_to_preferred`, `swap_on_degraded`, standby) until the link-health review.
