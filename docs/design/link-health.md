# thinkpol-vpn — Link health

r6, 2026-12-12, approved by the owner

How a node judges its links and what it does about them. Only H1 is built (TP-320: health, diagnostics, `reality`'s absolute loss rule, a redial that needs `degraded`, a `down` carrier closed); the rest is not. It reworks what [path-liveness](path-liveness.md) (TP-080), TP-300 (return to the preferred endpoint) and TP-303 (loss-driven redial) built, and keeps their numbers unless a change is named. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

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
4. A remote change of a server's settings is M4's provisioning (TP-038) writing `config.json` and reloading, not the map.

**Behaviour changes, each named in its ticket:**
- H3a: a carrier that dies moves to the next endpoint instead of redialing its own first, one extra dial per death (RR76); failed returns cool only the endpoint that failed, not every return; a redial no longer stops a return under way; cooldowns and the carrier survive a map edit that keeps their endpoint; every wait is spread ±25 %.
- H3b: the trial judge goes. A redial keeps the old link only for the 30 s keep and never hands back for loss. A slow lossy link that never reads `degraded` (under about 105 kbit/s, too little for three windows (the first unjudged) in 2 min) counts each redial a success, so it redials up to `max_attempts_h` (4) an hour, against about 1 an hour today (`redial.go:29`–`:35`, `:256`–`:258`; RR73). Redial counters survive a map edit that keeps the neighbour.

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
- `PathView` gains `CurrentRate` (added by TP-304): the rate written in the pace estimator's current half window, beside `SendRate`, the 10 s maximum; `reality` sets its record cap from it, so core keeps no record sizes.
- **Core pulls `Health()` every 2 s on dialed links only** (the carrier, a move's candidate, a backup); an accepted link's never: the accepting end ignores health; its status shows none (TP-320). The accepting end ignores health: it acts through liveness and the shadow rule, as built (`redial.go:527`).
- **No trial question.** A transport that wants a baseline keeps it inside its own judgement (`reality`'s, below). Cost: trials are slightly cruder, since core no longer pairs the old link with the new one.
- `ResendReader` (`resends.go:20`) becomes `reality`'s internal once path's judge goes (H3b). Its rule stays: a listener of a transport that may be redialed keeps a credential's two newest links (`reality/listener.go:197`).
- Every call is a small message (an enum, a short string, a string map), so it can cross a process boundary later.
- **Plugin-SDK follow-ups,** where core is not yet transport-blind: the idle range is a path table keyed by the name `reality` (`node.go:138`); core acts on the `unsent` bound `ObservePath` returns (`pace.go:150`–`:156`, `:126`–`:131`).

**The built-in transports' reports.**

| Transport | `degraded` | `down` | `Diag()` |
|---|---|---|---|
| `reality` | `loss`, read in windows of 512 KiB while the link sends data. A link's first window is not judged. If the plugin remembers a lossy run on this endpoint (its last), the link stays `healthy` until its 2 judged windows are in; then it reads `degraded` unless their mean is under `loss_threshold_percent` and at most half that run's mean (TP-303's trial rule, `redial.go:417`–`:428`). After those, or with no run remembered, absolute: two windows in a row at or over the threshold (4 %), and a window under it clears it (`redial.go:202`–`:214`) | none yet (a stall rule is later, inside the plugin) | `resent_share`, `unsent_bound` (the bound in force), `srtt` |
| `udp` | none yet: a loss rule needs a loss view (later, inside the plugin) | none: refusals are swallowed, as today (`udp/dialer.go:93`) | `refused`, `too_long` |

## Health and core's reactions

**The link machine,** one per link, on both ends. It names states today's flags hold (`upCh`, `done`, `closeAt`).

| State | Meaning | Ends |
|---|---|---|
| `Dialing` | a dial in flight, within the dial timeout (6 s, `node.go:33`) | dialer |
| `Proving` | open, no answer yet; closed if none within 6 s (`liveness.go:301`) | both |
| `Up` | answered; liveness `answered` ⇄ `suspect` (core), health from `Health()` (transport, dialed links) | both |
| `Closing` | close notice queued; closed when written, or after 50 ms (`liveness.go:28`) | both |
| `Closed` | with a reason: `dial_failed`, `never_up`, `dead`, `down`, `far_end`, `transport`, `retired`, `stopped` | both |

**Core's reactions,** on the dialing end.

| The carrier on transport T | Core does |
|---|---|
| liveness finds it dead (T after suspect, `liveness.go:312`), or it reports `down` | closes it; an up `warm` backup carries; if none, Seeking dials by the rule |
| reports `degraded` | if T's `redial` isn't `"off"` and its limits allow one now: **redial** the same endpoint. Otherwise, if T's `skip_when_degraded`: **skip**, pick another endpoint. Otherwise **stay**: a degraded link beats none |
| a return is due on a fallback | **return**: pick an endpoint |
| `healthy`, or suspect | nothing. No voluntary move starts from a suspect carrier or to a suspect candidate |

**A redial** dials the carrier's endpoint and moves as any voluntary move does (below). T's limits, per neighbour and transport: after a redial, the next waits `min_wait`, doubled for each failed redial in a row, 1 h after three (`redial.go:256`); at most `max_attempts_h` start in any hour (`redial.go:202`). A redial **fails** when its candidate fails the proof, dies within 30 s of taking the traffic, or turns `degraded` within 2 min of it. Any other ending resets the doubling. Until H3b, a redial is today's judged hand-over (`redialLossy`, `prefer.go:361`–`:420`), run by the machine as its one move.

**A voluntary move** (return, skip, redial) is make before break, as built (`prefer.go:368` handOver): the candidate must stay up and `healthy` through the proof (3 s, `node.go:163`); then both ends send on it, and the old carrier stays open, idle and probed, for the keep (30 s, `prefer.go:18`, `:343`). If the candidate dies in the keep, the old carrier takes the traffic back (hand-back). One move at a time: a return due during a redial waits for it, and the other way round (today a redial stops a return's proof, `prefer.go:182`).

## The endpoint rule and cooldowns

**One rule.** Whenever core must pick an endpoint for a neighbour (Seeking after a death or a failed dial; a skip; a return), it takes **the first endpoint in the map's preference order that is not on cooldown and isn't the current one.**
- **The current one:** while a link carries, the carrier's endpoint; while nothing carries (Seeking), the endpoint dialed last. On a death, N5 skips c's endpoint for the first dial, then includes it again.
- **A return or a skip never picks an endpoint of the carrier's own transport** (as today's returns, `prefer.go:78`–`:85`: a `udp` listener keeps one link per credential and follows the newest sender, so such a move can't be make before break). A death's pick may, and moves on whatever its transport.
- **Known limit: a death onto the carrier's own transport strands the link there.** No return can take it back to the dead endpoint, so it stays on the new one until the new one dies, or a skip finds an endpoint of another transport. Why accepted: a return on the same transport can't be make before break (above). Example: A and B `reality`, C `udp`, in that order. A dies → B; `return_after` passes → no return to A; B dies → A if off cooldown, else C.
- **A return moves only to an earlier endpoint** than the current one: our reading of the rule, since a return exists to get back to a preferred endpoint. If the rule finds none, a return or skip stays.
- **In Seeking, if every endpoint is excluded,** core dials the one whose cooldown ends first, the current one included: cooldowns order the dials and never hold one back (the give-up waits as today). A neighbour with one endpoint always dials it.

Example, endpoints A, B, C in that order, on different transports: A dies → B. B degrades, skip allowed → A if A is off cooldown, else C; B goes on cooldown. With only A and B and A cooling down, B stays until A's cooldown ends; then the return picks A.

**Return timing.** The first return try is due `return_after` after a link starts carrying on a fallback. A later one waits max(`return_after`, the cooldown left on the first endpoint the rule could take).

**Cooldown is per endpoint** (today one strike counter per neighbour, `prefer.go:46`; this changes). Built in, derived from today's timers:

| Event on an endpoint | Its cooldown | Today |
|---|---|---|
| a failed dial, or a link that closes before it is proved (a Seeking dial: its first answer; a move's candidate: also 3 s `healthy`) | 2 s, doubled per such failure in a row, up to 60 s | return rounds, `prefer.go:266`–`:283`, `node.go:162` |
| a failed move: a link that took the traffic over by a move dies within 30 s, or hands back; and **a skip away from it** | 60 s × 2^(n−1), n the failed moves in a row, up to 16 min | strikes, `prefer.go:51`, `:60`; cap `maxStrikes`, `:27` |
| a link that is proved | clears the failed-dial count | |
| a link that carried for 30 s or more stops carrying, other than by a skip | clears the failed-move count | `prefer.go:60`–`:66` |

- A skip thus closes the skip↔return loop: the return can't take the endpoint just left until its cooldown ends, and each skip in a row doubles it.
- A link that came up in Seeking and dies young is no failed move, as today (`prefer.go:151`–`:153`).
- **While a link carries, backoff is always enforced:** no dial goes to an endpoint on cooldown, not a return's, a skip's or a probe's. A redial also waits for T's limits.
- **Every wait is spread ±25 %:** Seeking's give-up, returns, redials, cooldowns. This carries out the 2026-12-02 decision folding the 250 ms redial-after-death and dial-loop jitter into the machine ticket; today the give-up waits have none (`link.go:898`).
- **Map edits.** Cooldowns are keyed by the endpoint's full identity as `sameEndpoints` compares it (`node.go:429`–`:434`): transport, dialer, address, credential, settings, shaping. A changed SNI is a new endpoint with no cooldown. The carrier survives an edit that keeps its endpoint, reordered or not; today any edit to a neighbour's endpoints closes it (`node.go:379`–`:388`, `prefer.go:155`–`:157`). The redial counters survive an edit that keeps the neighbour; today they start over (`redial.go:184`–`:187`).

**The neighbour machine,** one per dialed neighbour. It replaces the control flow of `startDial` (`link.go:858`), `hold` (`prefer.go:118`), `prefer` (`:266`) and `redialLossy` (`redial.go:442`). Events due at the same instant are taken in a fixed order (closes, then link events, then timers, then health), so a run on a fake clock is reproducible.

| # | From | Event | To | Action |
|---|---|---|---|---|
| N1 | `Seeking` | the give-up wait is over | `Seeking` | dial by the rule (Seeking's current: the endpoint dialed last) |
| N2 | `Seeking` | that dial failed, or its link closed before its first answer | `Seeking` | the endpoint's failed-dial cooldown grows; the wait doubles, 250 ms → 5 s |
| N3 | `Seeking` | the dialed link answered, or a `warm` backup is up | `Steady{l}` | l carries |
| N4 | `Steady{c}` | c closed or `down`; a `warm` backup b is up | `Steady{b}` | b carries at once, no dial, whatever the rule would pick |
| N5 | `Steady{c}` | c closed or `down`; no backup up | `Seeking` | dial by the rule after 250 ms ±25 % (today's wait, `link.go:896`, now spread), skipping c's endpoint; if c took over by a move under 30 s ago, a failed move on its endpoint |
| N6 | `Steady{c}` | c `degraded`, a redial allowed; or a skip; or a return due | `Moving{c, cand}` | dial the pick (a `warm` backup on it is the candidate, no dial) |
| N7 | `Moving{c, cand}` | cand up and `healthy` for the proof | `Keeping{cand, c}` | cand carries; c kept for 30 s; after a skip, a failed move on c's endpoint |
| N8 | `Moving{c, cand}` | cand failed: dial failed, closed, not `healthy` | `Steady{c}` | cand's endpoint's failed-dial cooldown grows; a redial counts failed |
| N9 | `Moving{c, cand}` | c closed or `down` | `Steady{cand}` if up, else `Seeking` | as N4 or N5 |
| N10 | `Keeping{n, o}` | the keep (30 s) ran out | `Steady{n}` | o closed, or kept as the `warm` backup if it is on the backup's endpoint |
| N11 | `Keeping{n, o}` | n closed | `Steady{o}` | hand-back: a failed move on n's endpoint |
| N12 | `Keeping{n, o}` | o closed | `Steady{n}` | the move goes on |
| N13 | any | the node stopped, or the table dropped the neighbour | ends | its links closed (`stopped`); the cooldowns stay with the node, by endpoint |

`pick()` (`link.go:124`) stays as it is and reads the machine's carrier where it reads `active` today. The follower's per-packet choice during a move is the pick's, as built.

## failover modes

What a dialed neighbour keeps beside its carrier: `links.failover`, and on a device also the member's `failover` in `preferences.pb`.

| Mode | What it does | Failover when the carrier dies | Costs |
|---|---|---|---|
| `dial` (default) | nothing kept or checked: today | the liveness bound (2.0–4.5 s busy), then a dial by the rule | none beyond today's |
| `probe` | every ~15 min ±25 % (built in), each endpoint off cooldown and not on the carrier's transport is dialed, held for the proof (3 s), closed; a failure grows its cooldown, a pass clears it. No probe runs during `Moving` or `Keeping`; a round due then waits for `Steady` | the liveness bound, then a dial by the rule, which puts the endpoints the probes found bad last | dials while healthy too (RR71) |
| `warm` | one backup link open, idle-probed on its transport's own idle range: on the rule's pick among the endpoints of transports other than the carrier's; a return's old carrier stays on as the backup when it is on that endpoint | the liveness bound, then the backup carries with no dial (N4) | a second visible connection held open (RR74) |

- Neither a probe nor a backup is ever on the carrier's transport: a `reality` listener keeps two links per credential (`reality/listener.go:197`), the second for a redial, and a third supersedes the oldest; a `udp` listener keeps one, which follows the newest sender (`udp/listener.go:222`–`:226`).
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
| `….redial.max_attempts_h` | int | `2` | `4` | 1 to 60, per neighbour |
| `transports.<name>.skip_when_degraded` | bool | `true` | `false` | |
| `transports.<name>.options` | object | `{}` | `{}` | the plugin's own keys |
| `reality` `options.connect_timeout` | duration | `"3s"` | `"2s"` | 500 ms to under 6 s |
| `reality` `options.unsent_limit_bytes` | `"auto"` or int | `"auto"` | `"auto"` | 0 (the kernel's), or 4096–4194304 |
| `reality` `options.loss_threshold_percent` | number | `5` | `4` | 0.5 to 50 (was `redial_loss_threshold`) |
| `reality` `options.coalesce` | bool | `true` | `false` | TP-304; its record-size gate's ticket flips the default to `true` |
| `udp` `options.max_send_mtu` | int | `1420` | 0: no cap | 0, or 756–65535; a cap on the map's, else on 1460, never raising either (RR70) |
| `preferences.pb` `failover` | enum | `warm` | unset: `links.failover` | `dial`, `probe`, `warm`; was `transport_standby`; capped as above |

Built in, not keys: the proof (3 s), the keep and the young window (30 s), the redial failure window (2 min), the shadow bound (3.5 min, `redial.go:41`), the cooldown ladder, the give-up backoff (250 ms → 5 s), the dial timeout (6 s), the ±25 % spread, the `probe` period, `reality`'s windows (512 KiB, 2 s, 1 min) and its 2 relative windows.

## Status and diagnostics

`LinkStatus` and the local API's `Link` gain `health` (`healthy`, `degraded`, `down`) and `health_reason`, and `diag`, the transport's `Diag()` as a string map (an accepted link's read on the request). `resent_share` and `unsent_bound` (fields 15, 16) move into `reality`'s `diag` under the same names; their numbers are `reserved` and `schema_version` bumps (no clients yet). `unsent_limit_bytes` stays a config key only.

`NeighborStatus` and `Neighbor` gain: the effective `failover`; the last action (redial, skip, return, death, hand-back), its reason and time; per endpoint, its cooldown's end and failure counts; and the redial counts as today (`RedialCounts`, `redial.go:273`), per transport. `thinkpol status`:

```
neighbors:
  2f6c8a01d4e9b730	up 2h13m	rtt 41ms	reality (carrier degraded: loss), udp (backup healthy)
	last: redial 14:02 (degraded: loss); next redial after 14:31; udp cooldown till 14:05
```

## Risks

| Row | Change |
|---|---|
| RR71 (changed) | With `probe`, every endpoint not on the carrier's transport is dialed about four times an hour while the carrier is healthy too, each held 3 s. `return_after: "off"` stops return dials altogether: the switch RR71 left to the owner. A later return try waits at least `return_after`. The defaults keep today's row |
| RR73 (changed) | **Redials without the judge (H3b), on by default for `reality`.** A redial is kept or not by health alone: the old connection closes 30 s after the move, never handed back for loss. On a slow lossy path that never reads `degraded`, each redial counts a success, so the device opens a new TLS connection up to `max_attempts_h` (4) times an hour for as long as the loss lasts, against about one an hour today, where uniform loss stops the tries after three. Bounded by `max_attempts_h`; an operator lowers it, or sets `redial: "off"`. With `skip_when_degraded` (off by default), a degraded link moves to another endpoint of another transport: a censor sees the traffic move to a connection of a different kind, at most once per cooldown of the endpoint left (1, 2, 4 … 16 min) |
| RR74 (new) | **A `warm` backup is a second visible connection:** two connections to one node for the link's life, one silent but for its idle exchange, tied to the first by its timing; on a phone, about twice the radio wake-ups when idle. Why accepted: opt-in, by configuration; the default is `dial` |
| RR75 (new) | **Core trusts a plugin's `down`.** A plugin that reports `down` on evidence an attacker can forge (an ICMP error) lets an on-path forger end working links. Why accepted: the built-in transports report no `down` yet; the plugin SDK's conformance tests will state what may cause one |
| RR76 (new) | **A death costs an extra dial, on by default (H3a).** When a carrier on A dies, the device dials B (often another transport), carries on it, and dials A again `return_after` (2 s) later, keeping B open 30 s beside it: a censor that killed A sees a dial of a second kind at once and A again seconds later. Today one redial of A follows the death (`link.go:875`, after 250 ms). Why accepted: a death on a blocked A no longer waits out a dead redial; spread ±25 %, and A's later tries follow RR71's cooldowns |

## Tickets

Serial. Each keeps master working: defaults equal today's behaviour until the ticket that changes it, and that ticket says so. Past estimates ran about twice optimistic; the sizes below allow for it.

| # | Size | Needs | What | Proved by |
|---|---|---|---|---|
| H1 health and diag | M | — | `Health()` and `Diag()` on links; `reality` gets its own windows and reports `degraded: loss`, absolute rule only; path's redial starts on `degraded`; path keeps its meter, `ResendReader` and the judge for the trial; status `health`, `health_reason`, `diag` (`resent_share`, `unsent_bound`); `Health()` pulled on dialed links only | TP-303's unit tests and labs unchanged (TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn); `reality`'s windows tested in the plugin |
| H2 one clock | M | H1 | the dial loop, prefer, redial and settle timers on the node's injectable clock; no behaviour change | TP-300's and TP-303's tests off real time; `-race` reruns |
| H3a the machine | L | H2, TP-310 | the neighbour machine; the endpoint rule for death, return and Seeking, its same-transport exception for returns and skips; per-endpoint cooldowns keyed by full identity; `links.return_after` and return timing; ±25 % on every wait; the carrier across map edits. A redial still runs today's judged hand-over as the one move. Behaviour changes: the H3a list in the summary | every row of N1–N13 on the fake clock; the rule's cases (one endpoint, all cooling, same transport, current); A and B on one transport: death → B, no return after `return_after`, B's death → A; cooldowns across an edit that keeps, reorders, drops an endpoint or changes its settings; lab: TestALinkReturnsToRealityAfterFallingBackToUDP, a blackholed primary |
| H3b redial in the machine | M | H3a | redial as N6–N12 with the 30 s keep; the judge, path's meter and its `ResendReader` use removed; `reality`'s relative windows; `transports.<name>.redial` per transport, counters per neighbour and transport, kept across edits. Behaviour change: the H3b list (RR73) | unit: limits, failure rule, counters across an edit; TestALossyConnectionMovesToACleanOne still passes; TestUniformLossDoesNotChurn rewritten to the new bound (at most `max_attempts_h` an hour) |
| H4 skip | M | H3b | `skip_when_degraded` (default false); the skip's cooldown | unit: the skip↔return loop bounded by the ladder; lab, new: a lossy `reality` endpoint beside a clean `udp` one, where a skip pays off: the acceptance for turning it on anywhere |
| H5 failover modes | L | H4, TP-314 | `links.failover`, the `failover` preference and its ceiling; `probe` rounds (other transports, not during a move); the `warm` backup's upkeep, its takeover on a death before the rule, the old carrier kept as backup | unit: each mode's rows, the ceiling's table; lab, new: `warm` fails over with no dial with two endpoints on the carrier's transport; `probe` rounds spread; the spread of idle probes with a backup beside an idle link |

Filed as TP-320 (H1), TP-321 (H2), TP-322 (H3a), TP-323 (H3b), TP-324 (H4), TP-325 (H5).

- **The configuration revision first:** TP-310 parses and bounds-checks every key of this note with its default, `links.*` and `skip_when_degraded` included, with no effect until the ticket that makes each act (so its sample config doesn't exit 78), and adds `Transport.Configure`. Until H3b only `transports.reality.redial` feeds today's node-wide `LossRedial` (`node.go:78`–`:80`); `udp`'s is checked and ignored. TP-314 stores and validates `failover`, with no effect until H5.
- H1 and H2 need neither: `reality` gets its loss threshold from its `options` (TP-310). Until H3b the threshold also reaches path's judge.

## Decided

- **Q1 (owner, 2026-12-11):** returns and skips never move to an endpoint of the carrier's own transport; deaths may.
- **Q2 (owner, 2026-12-11):** with nothing carrying, cooldowns only order the dials and never hold one back; the give-up waits as today.
- **Q3 (owner, 2026-12-11):** the member's `failover` preference defaults to `links.failover`.
- **Redial without the judge (owner, 2026-12-11):** accepted, with no `unknown` health state and no hand-back for loss; RR73 above.
- **A death moves to the next endpoint, whatever its transport (owner, 2026-12-12):** no redial of the dead endpoint first; the stranding that follows on a same-transport pick is accepted as a known limit (the endpoint rule).

## Not in this note

- The short-lived (young-death) ladder and which deaths count: give-up and redial backoff cover the tell for now; censor detection and reactions come after there is data and test infra to check them.
- The churn row that ladder bounded: goes with it.
- `swap_on_degraded`: `skip_when_degraded` per transport replaces it.
- A separate `udp` redial switch: `transports.udp.redial` is it, `"off"` by default.
- `TrialJudge`, and an `unknown` health state: a transport keeps its baseline inside its own health.
- RR65's acked-progress veto: `reality`'s own liveness tuning, later, inside the plugin.
- Link settings in the map (`LinkPolicy`) and its ceiling, limit and space-value classes: `config.json` only.
- A loss rule for `udp` and a stall rule for `reality`: later, inside each plugin.
- Send-queue drops stay shown and decide nothing (TP-302, `link.go:550`).
