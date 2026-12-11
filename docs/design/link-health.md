# thinkpol-vpn — Link health

r4, 2026-12-11, from the owner's review in chat; awaiting the owner's approval.

How a node judges its links and what it does about them. Nothing here is built. It reworks what [path-liveness](path-liveness.md) (TP-080), TP-300 (return to the preferred endpoint) and TP-303 (loss-driven redial) built, and keeps their numbers unless a change is named. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Summary

**The model.** Transports are plugins. A transport dials, listens, and judges its own links: each link reports `healthy`, `degraded` or `down`, with a short reason (`degraded: loss`). Its internals (loss, round trip, unsent bytes) go to diagnostics only. Core never reads them; it acts on health alone, with one rule for choosing an endpoint and a cooldown per endpoint. Liveness (path-liveness) stays core's: a link that stops answering is closed, whatever its transport says.

**Configuration** is `config.json` only; nothing of it is in the map. A device's:

```json
{
  "links": { "failover": "dial", "return_after": "2s" },
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "skip_when_degraded": false,
      "options": { "connect_timeout": "2s", "unsent_limit_bytes": "auto", "loss_threshold_percent": 4 }
    },
    "udp": { "redial": "off", "options": { "max_send_mtu": 1420 } }
  }
}
```

**What changes for an operator**
1. The four `redial_*` keys become `transports.<name>.redial`; `reality`'s and `udp`'s own keys move under `transports.<name>.options`.
2. `links.failover` (`dial`, `probe`, `warm`) and `links.return_after` are new; their defaults are today's behaviour.
3. `skip_when_degraded` (new, off) lets a degraded link move to another endpoint.
4. **Behaviour changes, each in its own ticket:** a link that dies moves to the next endpoint instead of redialing the same one first; failed returns cool down the endpoint that failed, not every return; a redial no longer stops a return under way.
5. A remote change of a server's settings is M4's provisioning (TP-038) writing `config.json` and reloading, not the map.

## The plugin interface

```go
type Health uint8 // Healthy (zero), Degraded, Down
type Report struct{ Health Health; Reason string } // "loss", "stalled"

type Transport interface {
	Name() string
	Configure(options json.RawMessage) error // transports.<name>.options; the plugin validates
	Dialer() Dialer
	Listen(ctx context.Context, cfg ListenConfig, a Admission) (Listener, error)
}
type Link interface {
	ReadPacket(p []byte) (int, error)
	WritePacket(p []byte) error
	Close() error
	Health() Report            // the transport's own verdict
	Diag() map[string]string   // shown, never read by core
}
```

- The sketch shows what changes. Today's optional parts stay as they are (`transport.go`, `registry.go`): `ControlWriter`, `PathObserver` (core's rate and round trip handed in, `pathview.go:35`), the map checks, `Overhead`.
- **Core pulls `Health()` every 2 s** on every open link; the plugin keeps the call cheap and keeps whatever windows or baselines it needs between calls.
- **No trial question.** r3's `TrialJudge` is gone: a transport that wants a baseline keeps it inside its own judgement (`reality` remembers its last lossy run per endpoint and judges a fresh link to it against that). Cost: trials are slightly cruder, since core no longer pairs the old link with the new one.
- `ResendReader` (`resends.go:20`) becomes `reality`'s internal. Its rule stays: a listener of a transport that may be redialed keeps a credential's two newest links (`reality/listener.go:197`).
- Every call is a small message (an enum, a short string, a string map), so it can cross a process boundary later.

**The built-in transports' reports.**

| Transport | `degraded` | `down` | `Diag()` |
|---|---|---|---|
| `reality` | `loss`: two windows of 512 KiB in a row resent `loss_threshold_percent` (4 %) or more, read while the link sends data; a window under it clears it (TP-303's rule, `redial.go:155`, `:202`, moved into the plugin) | none yet (a stall rule is later, inside the plugin) | `resent_share`, `unsent_limit_bytes`, `srtt` |
| `udp` | none yet: a loss rule needs a loss view (later, inside the plugin) | none: refusals are swallowed, as today (`udp/dialer.go:93`) | `refused`, `too_long` |

## Health and core's reactions

**The link machine,** one per link, on both ends. It names states today's flags hold (`upCh`, `done`, `closeAt`).

| State | Meaning | Ends |
|---|---|---|
| `Dialing` | a dial in flight, within the dial timeout (6 s, `node.go:33`) | dialer |
| `Proving` | open, no answer yet; closed if none within 6 s (`liveness.go:301`) | both |
| `Up` | answered; liveness `answered` ⇄ `suspect` (core), health from `Health()` (transport) | both |
| `Closing` | close notice queued; closed when written, or after 50 ms (`liveness.go:28`) | both |
| `Closed` | with a reason: `dial_failed`, `never_up`, `dead`, `down`, `far_end`, `transport`, `retired`, `stopped` | both |

**Core's reactions,** on the dialing end. The accepting end acts only through liveness and the shadow rule, as built (`redial.go:527`).

| The carrier on transport T | Core does |
|---|---|
| liveness finds it dead (T after suspect, `liveness.go:312`) | closes it; picks an endpoint (the rule below) |
| reports `down` | the same: closes it (`down`), picks an endpoint |
| reports `degraded` | if T's `redial` isn't `"off"` and its limits allow one now: **redial** the same endpoint. Otherwise, if T's `skip_when_degraded`: **skip**, pick another endpoint. Otherwise **stay**: a degraded link beats none |
| `return_after` has passed on a fallback | **return**: pick an endpoint; move only to one earlier than the current one |
| `healthy`, or suspect | nothing. No voluntary move starts from a suspect carrier or to a suspect candidate |

**A redial** dials the carrier's endpoint, and moves as any voluntary move does (below). T's limits: after a redial, the next waits `min_wait`, doubled for each failed redial in a row, 1 h after three (`redial.go:256`); at most `max_attempts_h` start in any hour (`redial.go:202`). A redial **fails** when its link fails the proof, dies within 30 s of taking the traffic, or turns `degraded` within 2 min of it (today's trial cap, `redial.go:35`). Any other ending resets the doubling.

**A voluntary move** (return, skip, redial) is make before break, as built (`prefer.go:368` handOver): the candidate must stay up and `healthy` through the proof (3 s, `node.go:163`); then both ends send on it, and the old carrier stays open, idle and probed, for the keep (30 s, `prefer.go:18`, `:343`). If the candidate dies in the keep, the old carrier takes the traffic back (hand-back). One move at a time: a return due during a redial waits for it, and the other way round (today a redial stops a return's proof, `prefer.go:182`).

## The endpoint rule and cooldowns

**One rule.** Whenever core must pick an endpoint for a neighbour (the carrier died or went `down`; a skip; `return_after` passed), it takes **the first endpoint in the map's preference order that is not on cooldown and isn't the current one.** A return moves only if that endpoint is earlier than the current one; otherwise the link stays.

Example, endpoints A, B, C in that order: A dies → B. B degrades, skip allowed → A if A is off cooldown, else C. With only A and B and A cooling down, B stays until A's cooldown ends; then the return picks A.

**Cooldown is per endpoint** (r3 kept one strike counter per neighbour, `prefer.go:46`; this changes). Built in, derived from today's timers:

| Event on an endpoint | Its cooldown | Today |
|---|---|---|
| a failed dial, or a link that closes before its proof (3 s) | 2 s, doubled per such failure in a row, up to 60 s, ±25 % | return rounds, `prefer.go:266`–`:283`, `node.go:162` |
| a failed move: a link that took the traffic over dies within 30 s, or hands back | 60 s × 2^(n−1), n the failed moves in a row, up to 16 min, ±25 % | strikes, `prefer.go:51`, `:60`; cap `maxStrikes`, `:27` |
| a link that passes its proof | clears the failed-dial count | |
| a link that carries for 30 s | clears the failed-move count | `prefer.go:65` |

- **Backoff is always enforced.** While a link carries, no dial goes to an endpoint on cooldown: not a return's, a skip's or a probe's. A redial also waits for T's limits.
- **With nothing carrying,** a cooldown orders the dials but never holds one back: core dials the first endpoint off cooldown, else the one whose cooldown ends first, at today's give-up pace (250 ms doubling to 5 s, `link.go:862`, `:901`). A node with no link never waits out a 16-minute cooldown.
- **Cooldowns survive a map edit** that keeps the endpoint: they are keyed by the endpoint itself (transport, address, credential), not by its index. Today every ladder starts over (`link.go:858`).
- **A death moves on.** Today a carrier that dies after coming up is redialed on endpoint 0 at once (`link.go:875`); with the rule it moves to the next endpoint, and the return brings it back after `return_after`.

**The neighbour machine,** one per dialed neighbour. It replaces the control flow of `startDial` (`link.go:858`), `hold` (`prefer.go:118`), `prefer` (`:266`) and `redialLossy` (`redial.go:442`). Events due at the same instant are taken in a fixed order (closes, then link events, then timers, then health), so a run on a fake clock is reproducible.

| # | From | Event | To | Action |
|---|---|---|---|---|
| N1 | `Seeking` | the give-up wait is over | `Seeking` | dial by the rule (nothing carrying, above) |
| N2 | `Seeking` | that dial failed, or its link closed before its proof | `Seeking` | the endpoint's cooldown grows; the wait doubles, 250 ms → 5 s |
| N3 | `Seeking` | a link came up (a dial, or a `warm` backup) | `Steady{l}` | l carries |
| N4 | `Steady{c}` | c closed or `down`; a `warm` backup is up on the rule's pick | `Steady{b}` | b carries at once, no dial |
| N5 | `Steady{c}` | c closed or `down`; nothing up to take over | `Seeking` | dial by the rule at once; a failed move grows c's endpoint's cooldown |
| N6 | `Steady{c}` | c `degraded`, a redial allowed; or a skip; or a return due | `Moving{c, cand}` | dial the pick (a `warm` backup on it is the candidate, no dial) |
| N7 | `Moving{c, cand}` | cand up and `healthy` for the proof | `Keeping{cand, c}` | cand carries; c kept for 30 s |
| N8 | `Moving{c, cand}` | cand failed: dial failed, closed, not `healthy` | `Steady{c}` | cand's endpoint's cooldown grows; a redial counts failed |
| N9 | `Moving{c, cand}` | c closed or `down` | `Steady{cand}` if up, else `Seeking` | as N4 or N5 |
| N10 | `Keeping{n, o}` | the keep (30 s) ran out | `Steady{n}` | o closed, or kept as the `warm` backup if it is on the backup's endpoint |
| N11 | `Keeping{n, o}` | n closed | `Steady{o}` | hand-back: a failed move on n's endpoint |
| N12 | `Keeping{n, o}` | o closed | `Steady{n}` | the move goes on |
| N13 | any | the node stopped, or the table dropped the neighbour or its endpoints | ends | its links closed (`stopped`); the cooldowns stay with the node, by endpoint |

`pick()` (`link.go:124`) stays as it is and reads the machine's carrier where it reads `active` today. The follower's per-packet choice during a move is the pick's, as built.

## failover modes

What a dialed neighbour keeps beside its carrier: `links.failover`, and on a device also the member's `failover` in `preferences.pb`.

| Mode | What it does | Failover when the carrier dies | Costs |
|---|---|---|---|
| `dial` (default) | nothing kept or checked: today | the liveness bound (2.0–4.5 s busy), then a dial by the rule | none beyond today's |
| `probe` | every ~15 min ±25 % (built in), each endpoint but the carrier's that is off cooldown is dialed, held for the proof (3 s), closed; a failure grows its cooldown, a pass clears it | the liveness bound, then a dial that skips the endpoints the probes found bad | dials while healthy too (RR71) |
| `warm` | one backup link open, idle-probed on its transport's own idle range: on the rule's pick among the endpoints of transports other than the carrier's; a return's old carrier stays on as the backup when it is on that endpoint | the liveness bound, then the backup carries with no dial (N4) | a second visible connection held open (RR74) |

- The backup is never on the carrier's transport: a `reality` listener keeps two links per credential (`reality/listener.go:197`) and a `udp` listener one, which follows the newest sender.
- A backup that closes or goes `down` is redialed under its endpoint's cooldown; one that is `degraded` stays (it beats none).
- **The member's choice is an unordered ceiling.** On a device the effective mode is the member's when it is `dial` or equal to `links.failover`, and `dial` otherwise; `dial` is always allowed. `probe` and `warm` cost on different axes (dials against a held connection), so neither stands in for the other. On a server, `links.failover` alone.

## Configuration

Core checks `config.json` down to each `options` object and passes that object through, unread, to the transport's `Configure`, which validates it; a refusal exits 78 naming the key, as any other. A flag `-transports.<name>.options` takes a JSON object whose keys override the file's, key by key; the other keys have flags named after their path, as the configuration revision says (`-links.failover`, `-transports.reality.redial.min-wait`). Only the list flags grant: a flag under a transport that isn't listed exits 78.

| Key | Type | Example | Default | Bounds, notes |
|---|---|---|---|---|
| `links.failover` | enum | `"warm"` | `"dial"` | `dial`, `probe`, `warm` |
| `links.return_after` | duration or `"off"` | `"5m"` | `"2s"` (today's first return round, `prefer.go:53`) | `"0s"` (at once) to `"24h"`; `"off"`: never return |
| `transports.<name>.redial` | `"off"` or object | `"off"` | `reality`: `{ "min_wait": "2m", "max_attempts_h": 4 }`; `udp`: `"off"` | replaces `redial_on_loss`, `redial_min_wait`, `redial_max_per_hour` |
| `….redial.min_wait` | duration | `"5m"` | `"2m"` | 10 s to 1 h |
| `….redial.max_attempts_h` | int | `2` | `4` | 1 to 60 |
| `transports.<name>.skip_when_degraded` | bool | `true` | `false` | |
| `transports.<name>.options` | object | `{}` | `{}` | the plugin's own keys |
| `reality` `options.connect_timeout` | duration | `"3s"` | `"2s"` | 500 ms to under 6 s |
| `reality` `options.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304 |
| `reality` `options.loss_threshold_percent` | number | `5` | `4` | 0.5 to 50 (was `redial_loss_threshold`) |
| `udp` `options.max_send_mtu` | int | `1420` | 0: the map's, else 1460 | 0, or 756–65535 (RR70) |
| `preferences.pb` `failover` | enum | `warm` | unset: `links.failover` | `dial`, `probe`, `warm`; was `transport_standby`; capped as above |

Built in, not keys: the proof (3 s), the keep and the young window (30 s), the trial cap (2 min), the shadow bound (3.5 min, `redial.go:41`), the cooldown ladder, the give-up backoff (250 ms → 5 s), the dial timeout (6 s), the `probe` period, `reality`'s windows (512 KiB, 2 s, 1 min).

## Status and diagnostics

`LinkStatus` and the local API's `Link` gain `health` (`healthy`, `degraded`, `down`) and `health_reason`, and `diag`, the transport's `Diag()` as a string map. `resent_share` and `unsent_bound` (fields 15, 16) move into `reality`'s `diag`; their numbers are `reserved` and `schema_version` bumps (no clients yet).

`NeighborStatus` and `Neighbor` gain: the effective `failover`; the last action (redial, skip, return, death, hand-back), its reason and time; per endpoint, its cooldown's end and failure counts; and the redial counts as today (`RedialCounts`, `redial.go:273`). `thinkpol status`:

```
neighbors:
  2f6c8a01d4e9b730	up 2h13m	rtt 41ms	reality (carrier degraded: loss), udp (backup healthy)
	last: redial 14:02 (degraded: loss); next redial after 14:31; udp cooldown till 14:05
```

## Risks

| Row | Change |
|---|---|
| RR71 (changed) | With `probe`, every endpoint but the carrier's is dialed about four times an hour while the carrier is healthy too, each held 3 s. `return_after: "off"` stops return dials altogether: the switch RR71 left to the owner. The defaults keep today's row |
| RR73 (changed) | A redial follows a transport's `degraded`, within that transport's `redial` limits. With `skip_when_degraded`, a degraded link moves to another endpoint, possibly another transport: a censor sees the traffic move from one connection to another of a different kind. Off by default |
| RR74 (new) | **A `warm` backup is a second visible connection:** two connections to one node for the link's life, one silent but for its idle exchange, tied to the first by its timing; on a phone, about twice the radio wake-ups when idle. Why accepted: opt-in, by configuration; the default is `dial` |
| RR75 (new) | **Core trusts a plugin's `down`.** A plugin that reports `down` on evidence an attacker can forge (an ICMP error) lets an on-path forger end working links. Why accepted: the built-in transports report no `down` yet; the plugin SDK's conformance tests will state what may cause one |

## Tickets

Serial. Each keeps master working: defaults equal today's behaviour until the ticket that changes it, and that ticket says so. Past estimates ran about twice optimistic.

| # | Size | Needs | What | Proved by |
|---|---|---|---|---|
| H1 health and diag | M | — | `Health()` and `Diag()` on links; TP-303's loss rule moves into `reality` as `degraded: loss`; path redials on `degraded`; status `health`, `health_reason`, `diag`; `resent_share` and `unsent_bound` into `diag`. Path's trial judge stays until H3 | TP-303's unit tests and labs unchanged (TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn); the meter's tests move into `reality` |
| H2 one clock | M | H1 | the dial loop, prefer, redial and settle timers on the node's injectable clock; no behaviour change | TP-300's and TP-303's tests off real time; `-race` reruns |
| H3 the endpoint rule | L | H2, TP-310 | the neighbour machine; per-endpoint cooldowns keyed by endpoint; the one rule for death and return; `links.return_after` (default `"2s"`). Changes: a death moves to the next endpoint; failed returns cool only their endpoint; cooldowns survive a map edit; a redial waits for a return's move | every row of N1–N13 on the fake clock; cooldowns across a map edit that keeps, reorders, drops an endpoint; lab: TestALinkReturnsToRealityAfterFallingBackToUDP, a blackholed primary |
| H4 per-transport reactions | M | H3 | `transports.<name>.redial` drives redials; the trial judge goes (a redial fails by the rule above); `skip_when_degraded` (default false) | unit: the redial limits and failure rule; lab, new: a lossy `reality` endpoint beside a clean one, where a skip pays off: the acceptance for turning it on anywhere |
| H5 failover modes | M | H4, TP-314 | `links.failover`, the `failover` preference and its ceiling; `probe` rounds; the `warm` backup's upkeep, takeover and the old carrier kept as backup | unit: each mode's rows, the ceiling's table; lab, new: `warm` fails over with no dial; `probe` rounds spread; the idle matrix with a backup beside an idle link |

H3, H4 and H5 need the configuration revision's TP-310 first (the `links` and `transports.<name>` shape); H5 also TP-314 (`preferences.pb`). H1 and H2 need neither. Until H1, the agent hands `reality`'s parsed `loss_threshold_percent` to path as today's threshold.

## Open questions for the owner

1. **Same-transport endpoints as a pick.** Today a return never dials an earlier endpoint of the carrier's own transport (`prefer.go:85`): a `udp` listener keeps one link per credential and follows the newest sender, so a move between two `udp` endpoints of one node can't be make before break. The rule as decided picks them. *Recommended:* for a return or a skip, the rule passes over endpoints of the carrier's transport; a death's pick takes them. The same holds for a `udp` redial, if anyone turns it on: the old link stops receiving once the new one sends.
2. **Nothing carrying, every endpoint cooling down.** The rule picks none, and today's give-up loop (`link.go:893`–`:901`) never waits more than 5 s. *Recommended:* as written above, cooldowns only order the dials while nothing carries.
3. **The member's default.** The configuration revision gives an unset preference `device.defaults`, then the built-in default; a built-in `dial` would leave a device on `dial` whatever `links.failover` says. *Recommended:* the `failover` preference's built-in default is the node's `links.failover`.

## Not in this note

- The short-lived (young-death) ladder and which deaths count: give-up and redial backoff cover the tell for now; censor detection and reactions come after there is data and test infra to check them.
- RR76, the churn that ladder bounded: goes with it.
- `swap_on_degraded`: `skip_when_degraded` per transport replaces it.
- A separate `udp` redial switch: `transports.udp.redial` is it, `"off"` by default.
- `TrialJudge`: a transport keeps its baseline inside its own health.
- RR65's acked-progress veto: `reality`'s own liveness tuning, later, inside the plugin.
- Link settings in the map (`LinkPolicy`) and its ceiling, limit and space-value classes: `config.json` only.
- A loss rule for `udp` and a stall rule for `reality`: later, inside each plugin.
- Send-queue drops stay shown and decide nothing (TP-302, `link.go:550`).
