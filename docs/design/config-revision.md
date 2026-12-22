# thinkpol-vpn — Configuration revision

r6, 2026-12-11, approved by the owner. Amended 2026-12-11 by link-health r4 and r5 (transport options and link settings), and 2026-12-13 by the owner (the old sources are ignored, not refused).

What is built of it is [configuration](configuration.md): `config.json` and its flags (TP-310, TP-311), the key files (TP-315), the map's sections with only the chains a device uses (TP-316), the four places and `preferences.pb` (TP-313). This note keeps what isn't built yet and the owner's decisions. The entry point is [DESIGN.md](../../DESIGN.md).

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

## Still to build

**A member's failover choice** (TP-325). `preferences.pb` gets `failover`: `dial`, `probe` or `warm`; an unknown value reads as `dial`. The effective mode is this one when it is `dial` or equals `links.failover`, else `dial` ([link-health](link-health.md#failover-modes)). The rest of what `links` and each transport's `redial` and `skip_when_degraded` do is link-health's.

**A member's own rules.** `preferences.pb` gets `routing_rules`, a list of `match -> action` ahead of the space's, at most `rules.MaxLocalRules`, with the command that sets them. Until then a device's own rules are `config.json`'s `device.defaults.routing_rules`.

**Several spaces on a server.** `space/` can become `spaces/<id>/`.

## Locations on Windows

Approved (Q7); built with M5, with ACLs for SYSTEM and Administrators only ([windows](windows.md#files-and-paths)).

| Kind | Place |
|---|---|
| config | `%ProgramData%\thinkpol\config.json` |
| space | `%ProgramData%\thinkpol\space\` |
| preferences, crash trace | `%ProgramData%\thinkpol\preferences.pb`, `crash-trace` |
| cache | `%ProgramData%\thinkpol\cache\blobs\` |
| runtime | records under `%ProgramData%\thinkpol\run\`, keyed by boot |

## Decided (the owner, 2026-12-11)

- **No backwards compatibility:** no migration, no aliases, no old names read, no two-step map rollout (Q2, Q5).
- **Q3:** `mode` is required.
- **Q4:** `config init -mode server` lists no roles; `-roles` is required.
- **Q6:** servers don't cache to disk; their seeds live in `space/seeds/`; only devices have `blobs/` in the cache.
- **Q7:** the macOS and Windows locations are approved; Windows ACLs with M5.
- **Q8:** typed key values now.
- **D1:** the node applies map ∩ config at start and while running, reports what it left out, and stores no accepted set; server workers enforce it.
- **D2:** `crash-trace` lives in the data directory beside `preferences.pb`, not in a log directory.
- **D3:** a device gets only its chains, and no paths or peers to other exits.
- **Only the list flags grant:** a sub-key flag of an unlisted transport or role exits 78.
- **`config init`:** a device gets both transports; a server needs `-roles` and `-transports`, and on a bare host `-isolation supervisor`; `service install` passes them.
- **Permissions:** files 0600, directories 0700; group- or world-readable state is refused.
- **preferences.pb:** edited as a proto message; an unknown `split_tunnel` is `off`; a corrupt file exits 78.
- **The old sources are ignored, not refused** (2026-12-13): "new version doesn't need to understand old format at all". Nothing looks for an old file or variable.
- **The map's new sections** replaced the old ones in one release, with `min_reader` 2: an older node refuses a new map and a new node an old one, so a node moves across with its binary and its map together.

**Link health:** its keys are [link-health](link-health.md#configuration)'s (amended by its r4 and r5).
