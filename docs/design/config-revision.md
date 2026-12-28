# thinkpol-vpn — Configuration revision

r6, 2026-12-11, approved by the owner. Amended 2026-12-11 by link-health r4 and r5 (transport options and link settings), and 2026-12-13 by the owner (the old sources are ignored, not refused).

What is built of it is [configuration](configuration.md): `config.json` and its flags (TP-310, TP-311), the key files (TP-315), the map's sections with only the chains a device uses (TP-316), the four places and `preferences.pb` (TP-313). This note keeps how the map is held to `config.json` (TP-312, built), what isn't built yet and the owner's decisions. The entry point is [DESIGN.md](../../DESIGN.md).

## Map against config (D1)

A node applies the intersection of its map and its `config.json`, at start and with each new map, and reports what it rejected as a health problem and in the log (TP-312). Nothing records what was accepted.

| The map has | And `config.json` | Result |
|---|---|---|
| an endpoint on a transport | doesn't list it | skipped (`transport_not_allowed`, naming the link); a link left with none is down |
| a listener on a transport | doesn't list it | not opened (`transport_not_allowed`, naming the listener) |
| `ingress` | doesn't list it | not taken (`switch_not_allowed`): only links the map marks as needing none are accepted, as with ingress off |
| `relay` | doesn't list it, or on a node with LAN or tunnel on refuses `ingress` | not taken: its routes are not installed, the node forwards nothing |
| `egress` | doesn't list it | not taken: the node is no exit node |
| egress, or relay or a listener with LAN and tunnel off | has no `isolation` | `isolation_mismatch`: the node runs nothing of the map; `isolation` never comes from the map |
| LAN or tunnel | has `isolation` | the same |
| a [default](configuration.md#defaults-from-the-space) for the timings of a transport | doesn't list it | not taken (`transport_not_allowed`) |
| a default for an option of a member's | has `isolation` | not taken (`default_not_usable`), as with a value out of bounds |

The rest of the map (peers, keys, revocations, chains) is taken as usual. The status names each rejected thing beside its code: `switch_not_allowed (relay)`, `transport_not_allowed (link to server-1 over udp; reality listener)`.

**One function applies it** (`Allowed.Narrow` in `agent/domain`), to the map's section before anything reads it. A worker verifies and runs the signed map itself, so `WorkerConfig` carries the allowed transports and switches and the worker narrows the section too.

## Still to build

**A member's failover choice** (TP-325): `failover` in `preferences.pb`, an unknown value read as `dial` ([link-health](link-health.md#what-tp-325-adds), with `links.failover` and `skip_when_degraded`).

**A member's own rules.** Built for addresses: `address_rules` and `thinkpol address` (TP-371). Rules by any other match are `config.json`'s `defaults.routing_rules`, which the member's stand in for.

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

In the words of that day: since TP-395 (2026-12-27) `isolation` stands for `mode: server`, and `-allow` for `-roles`.

- **No backwards compatibility:** no migration, no aliases, no old names read, no two-step map rollout (Q2, Q5).
- **Q3:** `mode` is required.
- **Q4:** `config init -mode server` lists no roles; `-roles` is required.
- **Q6:** servers don't cache to disk; their seeds live in `space/seeds/`; only devices have `blobs/` in the cache.
- **Q7:** the macOS and Windows locations are approved; Windows ACLs with M5.
- **Q8:** typed key values now.
- **D1:** the node applies map ∩ config at start and with each new map, reports what it rejected, and stores no accepted set; server workers enforce it.
- **D2:** `crash-trace` lives in the data directory beside `preferences.pb`, not in a log directory.
- **D3:** a device gets only its chains, and no paths or peers to other exit nodes.
- **Only the list flags grant:** a sub-key flag of an unlisted transport or role exits 78.
- **`config init`:** a device gets both transports; a server needs `-roles` and `-transports`, and on a bare host `-isolation supervisor`; `service install` passes them.
- **Permissions:** files 0600, directories 0700; group- or world-readable state is refused.
- **preferences.pb:** edited as a proto message; an unknown `split_tunnel` is `off`; a corrupt file exits 78.
- **The old sources are ignored, not refused** (2026-12-13): "new version doesn't need to understand old format at all". Nothing looks for an old file or variable.
- **The map's new sections** replaced the old ones in one release, with `min_reader` 2: an older node refuses a new map and a new node an old one, so a node moves across with its binary and its map together.

**Link health:** its keys are [link-health](link-health.md#configuration)'s (amended by its r4 and r5).
