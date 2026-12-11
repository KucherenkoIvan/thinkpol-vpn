# thinkpol-vpn — Configuration revision (proposal)

r4, 2026-12-11, from the owner's review in chat; awaiting the owner's approval.

**Proposal.** Nothing here is built. It replaces [configuration](configuration.md)'s model once approved. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Summary

**Four kinds of file, four places.** Each is wiped for its own reason, and wiping one never touches another.

| Kind | Files | Written by | Linux | Wiping it means |
|---|---|---|---|---|
| Config | `config.json` | the operator, by hand (root, 0600); never the agent | `/etc/thinkpol/config.json` | the node won't start until a new one is written |
| The pass and the contract | `node.key`, `space.pub`, `map.bin` | keygen or enrollment; map distribution | `/var/lib/thinkpol/space/` | leaving the space |
| Preferences | `preferences.pb` | the service only | `/var/lib/thinkpol/preferences.pb` | every member choice back to its default |
| Cache | `blobs/` | the agent | `/var/cache/thinkpol/blobs/` | nothing: refetched from peers |

Per-boot crash recovery (the connect record, the forwarding sysctls a server turned on) stays in the runtime directory (`/run/thinkpol/`). Nobody wipes it by hand.

- **Config** is per machine, not per space. It says how this machine runs and caps what the map may ask. Listing a transport or a server role is the permission to use it.
- **The pass** is the node's identity (`node.key`) and the trust anchor (`space.pub`: which maps to accept). **The contract** is the signed map (`map.bin`): the node's role and requirements, the crypto for data exchange, and what it can reach.
- **Preferences** are members' last choices, kept across restarts. They are not a configuration level.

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

1. `node.json` becomes `config.json` in `/etc/thinkpol/`, with sections. `thinkpol config migrate` writes it from the old file and the old variables; `service update` runs it.
2. **No `THINKPOL_*` setting variables.** A setting comes from a flag, then `config.json`, then the built-in default. `THINKPOL_LAB*` stays, lab only.
3. **No config is an error.** `up` without `config.json` exits 78. `thinkpol config init` writes the defaults; `-no-config` runs on them.
4. **Permissions are an allowlist.** A transport or a server role missing from `config.json` is forbidden, whatever the map says.
5. `mode` is `tunnel`, `network` or `server`. `network` is today's device with `routes: overlay`.
6. A server's isolation defaults to `container`. A server on a bare host sets `"isolation": "supervisor"`.
7. `device.json` becomes `preferences.pb`, carried over at the first start. `thinkpol split-tunnel` replaces `thinkpol rules preset`.

## What changed from today

| Today | r4 |
|---|---|
| `node.json` in the state directory | `config.json` in `/etc/thinkpol/` |
| `device.json` in the state directory | `preferences.pb` beside `space/` |
| one state directory for keys, map, blobs and both files | four places (above) |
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
| a device gets every chain of the space | only the chains its rules and presets use, plus any the admin allows it |

## Sources and precedence

1. A flag on `up`.
2. `config.json`.
3. The built-in default.

- **Every key has a flag**, named after its path in kebab-case: `-dns.upstream`, `-transports.reality.connect-timeout`. The two allowlists take a list: `-transports reality,udp`, `-server.roles relay,egress`. Lists are comma-separated in a flag.
- **Run and location settings are flags only**, never in the file: `-config` (was part of `-state`), `-data` (holds `space/` and `preferences.pb`; was `-state`), `-cache`, `-map` (default `<data>/space/map.bin`), `-api-socket`, `-api-group`, `-service`, `-connect`.
- **A setting variable is refused.** `up` exits 78 on any `THINKPOL_*` variable but `THINKPOL_LAB*`, naming `config migrate`. A typo or a leftover never reads as a default. `THINKPOL_CONNECT_ON_BOOT` keeps its own message.
- **Server workers** get their settings in the worker's config from the supervisor, as today.
- **`-no-config`** runs on the built-in defaults: `mode: tunnel`, both transports, every preference default. It is refused if a `config.json` exists, so it never hides one.
- **`thinkpol config init [-mode tunnel|network|server] [-roles …]`** writes the defaults as a real file, root's 0600, and refuses to overwrite one. `service install` runs it when there is no file. `config init` and `config migrate` are the only commands that write `config.json`, both run by root; the agent never does.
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

**Parked: link health.** `redial_on_loss`, `redial_loss_threshold`, `redial_min_wait` and `redial_max_per_hour` keep today's behaviour, bounds and names, as top-level keys of `config.json` and flags, unchanged until the link-health review decides. `return_to_preferred`, `swap_on_degraded` and standby don't exist yet and get no key here (Q1).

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

These three are the node's membership: wiping `space/` leaves the space. Later `space/` can become `spaces/<id>/` for a server in several spaces.

**Key files stay text** until enrollment is designed. Field names say what each value is:

| File | Field | Was | Value |
|---|---|---|---|
| `node.key` | `node-id` | same | 8 bytes, hex |
| `node.key` | `map-private-key` | `map-key` | X25519, 32 bytes, hex |
| `node.key` | `wireguard-private-key` | `wireguard-key` | Curve25519, 32 bytes, hex |
| `space.pub` | `space-id` | same | 16 bytes, hex |
| `space.pub` | `signing-public-key` | `signing-key` | Ed25519, 32 bytes, hex |
| `space.pub` | `recovery-public-key` | `recovery-key` | Ed25519, 32 bytes, hex |

**Proposed: typed values.** Keygen writes each value with a prefix naming its kind: `tpnid:`, `tpmapsk:`, `tpwgsk:`, `tpsid:`, `tpsignpk:`, `tprecpk:`. The reader refuses a value whose prefix doesn't match its field, so a key pasted into the wrong line is refused, never used. The reader keeps taking the old field names and bare hex, so no existing key file is rewritten (an older binary refuses both new names and prefixes: keyfile.go's reader refuses unknown fields).

**Map changes.** Each is a field of the node's section:

| Today | r4 | On the wire |
|---|---|---|
| `node.id` | unchanged: the addressee check (a section opened with this node's key must name this node) | same |
| `node.ipv4`, `ipv6`, `ipv4_network`, `ipv6_network` | `node.address_v4`, `address_v6`, CIDR form (`100.64.0.7/10`) | new fields |
| `node.allow_ingress`, `allow_egress`; relaying implied for a server | `node.server { ingress {}, relay {}, egress {}, listeners }`: one to one with `config.json`'s roles | new fields |
| `node.listeners` | under `node.server` | new field |
| `node.name`, `space_name` | `dns { hostname, space_name }` | new fields |
| `inbound` | `inbound_allowlist` | rename only: same number |
| `rules` | `routing_rules` | rename only |
| `presets` | `device_presets` | rename only |
| `chains`, `links`, endpoints, `paths`, `routes` | unchanged | same |

**Rollout.** The envelope and the header don't change, so `Body.format` stays 1. Renames keep their field numbers and cost nothing. The moved fields roll out in two steps, with `min_reader` (netmap.SectionReader):

1. A release that reads reader 2 takes the new fields when present, else the old. The builder writes both, with `min_reader` 1. An older node reads the old fields, as today.
2. Once every node runs that release, the builder drops the old fields and marks sections `min_reader` 2. A node still older refuses its section, keeps its last map and stops taking newer ones, as netmap's format rule says. Its status shows why.

An older node ignores `relay {}`. It relays whatever its routes say, and the builder writes no routes through a server without `relay`, so nothing widens.

**Need-to-know exits.** Today every device gets every chain of the space (devmap/plan.go, `addDeviceSettings`). In r4 a device's section carries only the chains its space rules and its split-tunnel presets use, plus those the admin allows for that device (spec `nodes[].chains`). A member's own `routing_rules` naming a chain the section lacks block what they match: the rules compiler already blocks a chain with no usable exit (rules `ReasonNoChain`), and status reports the rule as skipped. Never direct.

## preferences.pb

Binary protobuf with field presence. Written only by the service, when a member of the API group changes a choice through the local API. An unset field falls back to `config.json`'s `device.defaults`, then to the built-in default. `thinkpol diag` prints it decoded. No version field: an older binary skips fields it doesn't know and keeps them when it rewrites the file (protobuf keeps unknown fields), so a rollback needs no deletion.

| Field | Type | Set by | Built-in default | Notes |
|---|---|---|---|---|
| `connect_on_boot` | bool | `thinkpol connect-on-boot on\|off` | false (PRD D5) | the next boot |
| `split_tunnel` | enum | `thinkpol split-tunnel space\|off\|domestic-direct` | `space` | `space`: the space's rules. `off` (was `everything`): everything but local ranges into the tunnel. `domestic-direct` (was `all-but-domestic`): also the space's domestic GeoIP list direct. Ignored in `network` mode |
| `routing_rules` | list of `match -> action` | no command yet | none | was `rules`; at most `rules.MaxLocalRules`, ahead of the base |
| `kill_switch` | bool | `thinkpol kill-switch on\|off` | false (PRD D4) | refused in `network` mode |
| `allow_lan` | bool | `thinkpol allow-lan on\|off` | false | its routing change is TP-309 |
| `transport_standby` | enum | none yet | `off` | parked with link health (Q1) |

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

| | Linux | macOS (proposal) | Windows (proposal) |
|---|---|---|---|
| config | `/etc/thinkpol/config.json` | `/private/etc/thinkpol/config.json` | `%ProgramData%\thinkpol\config.json` |
| space | `/var/lib/thinkpol/space/` | `/private/var/lib/thinkpol/space/` | `%ProgramData%\thinkpol\space\` |
| preferences | `/var/lib/thinkpol/preferences.pb` | `/private/var/lib/thinkpol/preferences.pb` | `%ProgramData%\thinkpol\preferences.pb` |
| cache | `/var/cache/thinkpol/blobs/` | `/private/var/db/thinkpol-cache/blobs/` | `%ProgramData%\thinkpol\cache\blobs\` |
| runtime | `/run/thinkpol/` | `/private/var/db/thinkpol/`, as today | per-boot records under `%ProgramData%\thinkpol\run\`, keyed by boot |

macOS's `/Library/Caches` is world-writable (sticky), so it fails the trusted-directory check; `/private/var/db` is root's alone. Windows ACLs (SYSTEM and Administrators only) come with M5.

**The checks hold for each location.** What state.go and trusteddir enforce today for the one state directory applies to each of the four: every directory and file owned by root (or the node's user), writable by no one else, never a symlink, its parents checked the same way. `config.json` and `node.key` are also readable by no one else (0600). A failed check exits 78 naming the path.

## Migration

**`service update` across the revision** runs the new binary's `config migrate` before it swaps binaries. If migrate fails, the update stops with the old binary still running and prints why.

**`thinkpol config migrate [-print]`**:

- reads `node.json` and the `THINKPOL_*` variables the installed service definition carries (a systemd unit's `Environment=`, a launchd plist's), and writes `config.json`, unless one exists. `-print` only shows it. Variables in a container's run line can't be read: the runbook gives the mapping, and `config check` refuses any left over;
- maps each key: `mode: device` with `routes: all` to `tunnel`, with `overlay` to `network`; `isolation` unset or `namespaces` on a server to `supervisor` (today's default; `container` is r4's), so no server changes isolation by updating; the other keys as in the table above; `map_poll` dropped with a warning;
- lists the transports and roles the node's current map uses, all of them without a map, so the node keeps doing what it does today. It says so, and suggests removing what the node shouldn't do;
- copies `node.key`, `space.pub` and `map.bin` into `space/`, and `blobs/` into the cache. It moves nothing: the old files stay for a rollback.

**`device.json`** is carried into `preferences.pb` at the first start: `rule_preset` to `split_tunnel` (`everything` to `off`, `all-but-domestic` to `domestic-direct`), `rules` to `routing_rules`, `kill_switch` and `allow_lan` only if present. `device.json` stays where it was.

**The service definition** is rewritten without variables, as `service install` writes it. `service update` keeps the old definition beside `thinkpol.previous`.

**Rollback to a binary from before the revision:** `service update -rollback` puts back the binary and the old definition. The old binary finds its old state directory as it left it: `node.json`, `device.json` and the key files untouched; it reports `space/` and `preferences.pb` as unexpected entries and doesn't use them. One step by hand: `map.bin` there is as of the migration, so copy the newest one back (`cp space/map.bin map.bin`) before restarting, or the node starts on an older map and its revocations since. Choices a member made after the update are lost.

**Cleanup:** `config migrate -finish` removes the old files once no rollback target predates the revision. The runbook says when.

**Rollback between two binaries after the revision** needs nothing: `config.json` is read the same way, and `preferences.pb` keeps unknown fields.

**The lab and the tests** set `THINKPOL_MODE`, `THINKPOL_LINK_MTU`, `THINKPOL_MAP_POLL` and others today (lab/settings_test.go, cmd/thinkpol/up_test.go, internal/agent/node_test.go). They move to flags or a written `config.json`; a faster map poll for the lab becomes `THINKPOL_LAB_MAP_POLL`.

## Tickets

Sized as filed; past estimates ran about twice optimistic, so plan with that buffer. Each is cut from master.

| # | Ticket | Size | Depends on | What |
|---|---|---|---|---|
| C1 | config.json | M | — | the struct and its flags from one set of tags; sections, strict reading, mode `tunnel`/`network`/`server`, isolation rename and default, the parked keys flat; `THINKPOL_*` refused; the lab and tests moved to flags and files |
| C2 | No config is an error | S | C1 | exit 78 without a file; `config init`, `config check`, `-no-config`; `service install` runs init |
| C3 | Allowlists | S | C1 | transports and roles as permissions; map against config as tabled; folds in TP-183 |
| C4 | Four places | M | C1 | `-config`, `-data`, `-cache`; the trusted-directory checks for each; the cache for both kinds of node (Q6) |
| C5 | preferences.pb | M | C4 | the proto, field presence, `device.defaults`, the `device.json` carry-over, `split-tunnel` command and API, `diag` decoding |
| C6 | Migration | M | C2, C4, C5 | `config migrate` (`-print`, `-finish`), the update pre-check, the definition kept for rollback; runbook |
| C7 | Key files | S | — | new field names, typed values, old names and bare hex still read |
| C8 | Map sections | L | — | the new fields, reader 2 reading both, the builder writing both; later step 2 |
| C9 | Need-to-know exits | S | — | the builder's chains per device; spec `nodes[].chains` |
| C10 | Docs | S | C1–C6 | configuration.md rewritten for r4; the CLI reference |

C7, C8 and C9 are independent of the rest and of each other. C1 to C6 are one release: the update can't half-migrate.

## Open questions for the owner

| # | Question | Recommendation |
|---|---|---|
| Q1 | The parked link-health knobs: the four `redial_*` keys (today's), and `return_to_preferred`, `swap_on_degraded`, standby (new). Where do they live? | Keep the four as they are, flat in `config.json`, until the link-health review decides; give the three new ones no key until then, as r4 does. Decide them in that review, not here |
| Q2 | Old names: an alias window or a hard break? (Variables are gone either way.) | **A hard break for `config.json`.** r3 wanted aliases because no `node.json` would satisfy both binaries. Now each binary has its own file, and the update migrates once, so aliases buy nothing. Keep reading old key-file names and bare hex for good (cheap, and keys are never rewritten); keep `thinkpol rules preset` as an alias of `split-tunnel` for one release |
| Q3 | Is `mode` required in a file, or default `tunnel`? | **Required.** A server that forgot it would come up as a device; the map can't fix it |
| Q4 | What does `config init -mode server` list as roles? | **Nothing by default: `-roles` is required.** Least rights, and the operator says what the machine is for |
| Q5 | The map's moved fields: two steps under `min_reader`, or a format bump? | **Two steps.** A bump needs the same rollout first anyway, and the header doesn't change |
| Q6 | A server's `blobs/` are its seeds today: it reads them but keeps what it fetches in its workers' memory (state.go's doc). Wiping them would lose the seeds, so they aren't a cache yet | **Make them a cache:** a server's supervisor writes verified blobs it fetched into the cache, as a device does. An admin can still pre-seed one |
| Q7 | The macOS and Windows locations above | Approve as proposed; Windows ACLs with M5 |
| Q8 | Typed key values (`tpmapsk:` and the rest): now, or with enrollment? | **Now, with C7.** A cheap check against the one mistake text files invite; enrollment can keep them |
