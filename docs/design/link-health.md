# thinkpol-vpn — Link health

How a node judges its links and when it moves to another connection. Approved (owner, 2026-12-12) and built (TP-320, TP-322) but for [what TP-325 adds](#what-tp-325-adds), put off (owner, 2026-12-23). TP-322 left out much of the approved r6 (`git show 5ed4d80b:docs/design/link-health.md`): this is what remains. The mechanism is in [`path`](../../internal/dataplane/path/doc.go) "Switching"; `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**Transports are plugins that judge their own links.** Each link reports `healthy`, `degraded` or `down`, with a short reason (`degraded: loss`), and its internals (loss, round trip, unsent bytes) as diagnostics that core never reads. Core acts on health alone. Whether a link still answers is core's own judgement ([path-liveness](path-liveness.md)), whatever its transport says.

## The plugin interface

```go
type Transport interface {
	Name() string
	Configure(options json.RawMessage) error // transports.<name>.options; the plugin validates
	DefaultTiming() Timing // wakeup_limit_seconds and idle_check where neither the config nor the space sets one
	Dialer() Dialer
	Listen(ctx context.Context, cfg ListenConfig, a Admission) (Listener, error)
}
type Link interface {
	ReadPacket(p []byte) (int, error)
	WritePacket(p []byte) error
	Close() error
	Health() Report          // healthy, degraded or down, and why
	Diag() map[string]string // shown, never read by core
}
```

- Core asks the health of the link it dialed and that carries the traffic, every 2 s; never an accepted link's.
- `reality` reports `degraded: loss` ([when](path-liveness.md#loss)), `udp` nothing: it can't see its loss. Neither reports `down` (RR75).
- Every call is a small message: a transport may be [a program of its own](transports.md#transport-plugins).
- **A link may refuse to be suspended**, if it is a `Suspender` too, and is told when it is; only a plugin's is one ([`path`](../../internal/dataplane/path/doc.go) "Suspended links").
- **An endpoint or a listener may have no address:** the transport's `CheckEndpoint` and `Listen` decide; `udp` and `reality` refuse.
- Where core still knows its transports: core acts on the unsent bound a link returns, and the map's check, which has no transports to ask, knows `udp` and `reality` by name (`linksettings.NeedsAddress`): only others may leave an address out.

## The endpoint rule and cooldowns

One loop per neighbour, on the dialing end:

| The connection that carries | The loop |
|---|---|
| closed, or `down` | dials the next endpoint in the map's order that isn't cooling down |
| `degraded` | opens a fresh one to the same endpoint, moves the traffic once it was answered, and closes the old one 10 s later, plus the new one's `wakeup_limit_seconds`. At most 4 times an hour, at least 2 minutes apart, spread (`redial`), and only while the connection still reads `degraded` |
| on a later endpoint | tries the earlier ones of other transports that aren't cooling down, and moves back the same way |

- **An endpoint that failed cools down** for 2 s, doubled for each failure in a row, up to 5 minutes, spread ±25 %. A failure is a dial that failed while another connection carried, or a connection that closed; an endpoint whose connection carried for 5 minutes starts over. So a censor that lets a connection up and kills it under traffic can't keep the link swinging.
- **A new connection isn't compared with the old one.** If it is as lossy, it stays until the next try (RR73). If it closes in that time, the old one, still open, carries on.
- **Known limit: a connection that moved on to an endpoint of its own transport stays there** until it dies. Going back can't be make before break: a `udp` listener keeps one link per credential.
- **`link_redial_interval_ms` caps how often an endpoint is dialed** (0, no cap, by default): at most once in that time, counted from the start of its last dial, also when nothing carries. Each endpoint has its own count, so another one takes over at once. The cost of a large value: once every endpoint had its dial, there is no link to that node until the first one's time is over. Going back to an earlier endpoint also waits until the one in use may be dialed again, or nothing could take over if the earlier one died. Replacing a `degraded` connection doesn't wait, nor does a member's refresh (TP-433).
- **A suspended connection** ([`path`](../../internal/dataplane/path/doc.go) "Suspended links") hasn't failed: its endpoint doesn't cool down, and the next dial goes to it. Cooldowns, intervals and counts go on meanwhile, so with a `link_redial_interval_ms` the packet that wakes the link may have to wait for the first endpoint whose time is over.
- A map edit that changes the neighbour's endpoints reconnects, and starts the cooldowns, intervals and counts over.
- **Transports picked by hand** ("Automatic" too) start them over as well, but the connection in use carries on if its endpoint is still listed: the earlier endpoints are tried at once, and it moves as in the last row (TP-387). If it isn't, it closes at once ([which are listed](desktop-client.md#the-desktop-app), TP-390).

## Configuration

In `config.json`; the space can have a default for `link_redial_interval_ms`, `wakeup_limit_seconds` and `idle_check` ([configuration](configuration.md#defaults-from-the-space)), and nothing else of it is in the map. Core checks the file down to each `options` object and passes that, unread, to the transport's `Configure`; a refusal exits 78 naming the key.

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `link_redial_interval_ms` | int | `600000` | `0` | 0 to 3600000 ([configuration](configuration.md#configjson)) |
| `transports.<name>.redial` | `"off"` or object | `"off"` | `{ "min_wait": "2m", "max_attempts_h": 4 }` | `reality` alone reports `degraded` |
| `….redial.min_wait` | duration | `"5m"` | `"2m"` | 10 s to 1 h |
| `….redial.max_attempts_h` | int | `2` | `4` | 1 to 60, per neighbour |
| `transports.<name>.wakeup_limit_seconds` | int | `8` | the transport's | 0 to 30 ([configuration](configuration.md)) |
| `transports.<name>.idle_check` | object | `{ "min": "1m", "max": "2m" }` | the transport's | 5 s to 10 min |
| `transports.<name>.options` | object | `{}` | `{}` | the plugin's own keys |
| `reality` `options.connect_timeout` | duration | `"3s"` | `"2s"` | 500 ms to under 6 s |
| `reality` `options.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304 |
| `reality` `options.loss_threshold_percent` | number | `5` | `4` | 0.5 to 50 |
| `reality` `options.coalesce` | bool | `false` | `true` | TP-304; on by default since TP-338 |
| `udp` `options.max_send_mtu` | int | `1420` | 0: no cap | 0, or 756–65535; a cap on the map's, else on 1460, never raising either (RR70) |

## What TP-325 adds

Not built, its keys included; everything is off by default.

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `links.failover` | enum | `"warm"` | `"dial"` | `dial`, `probe`, `warm` |
| `transports.<name>.skip_when_degraded` | bool | `true` | `false` | below |
| `preferences.pb` `failover`, `defaults.failover` | enum | `warm` | unset: `links.failover` | `dial`, `probe`, `warm`; capped as below |

### Failover modes

What a dialed neighbour keeps beside the connection that carries: `links.failover`, and on a device also the member's `failover` in `preferences.pb`.

| Mode | What it does | When the connection dies | Costs |
|---|---|---|---|
| `dial` (default) | nothing kept or checked: today | found within the liveness bound (2.0–4.5 s busy), then a dial | none beyond today's |
| `probe` | every ~15 min ±25 %, each endpoint not cooling down and not on the carrying connection's transport is dialed, held for 3 s, closed; a failure cools it down. Not during a move | the same bound, then a dial, which puts the endpoints the probes found bad last | dials while healthy too (RR71) |
| `warm` | one backup connection open, probed at its transport's own idle range, on the first endpoint of another transport that isn't cooling down | the same bound, then the backup carries with no dial | a second visible connection held open, tied to the first by its timing; on a phone, about twice the radio wake-ups when idle (a new RR74) |

- Neither a probe nor a backup is ever on the carrying connection's transport: a `reality` listener keeps two links per credential, the second for a redial, and a `udp` listener one, which follows the newest sender.
- A backup that closes is dialed again under its endpoint's cooldown; one that is `degraded` stays (it beats none).
- **The member's choice is an unordered ceiling.** On a device the effective mode is the member's when it is `dial` or equal to `links.failover`, and `dial` otherwise. `probe` and `warm` cost on different axes (dials against a held connection), so neither stands in for the other. On a server, `links.failover` alone. The status shows the effective mode.

### `skip_when_degraded`

A `degraded` connection that may not be replaced now moves to another endpoint, of another transport, and the endpoint it left cools down for a minute, doubled for each such move in a row up to 16 minutes: otherwise the loop would go straight back. Without the key it stays: a degraded link beats none. A censor sees the traffic move to a connection of a different kind (RR73).

## Decided

- **Q1 (owner, 2026-12-11):** returns and skips never move to an endpoint of the carrier's own transport; deaths may.
- **Q2 (owner, 2026-12-11):** with nothing carrying, cooldowns only order the dials and never hold one back; the give-up waits as today (250 ms, doubled up to 5 s).
- **Q3 (owner, 2026-12-11):** the member's `failover` preference defaults to `links.failover`.
- **Redial without the judge (owner, 2026-12-11):** accepted, with no `unknown` health state and no hand-back for loss; RR73.
- **A death moves to the next endpoint, whatever its transport (owner, 2026-12-12):** no redial of the dead endpoint first; the stranding that follows on a same-transport pick is accepted as a known limit (the endpoint rule).
