# thinkpol-vpn — Link health and the link lifecycle

How a node judges each of its links and decides their fate: one health report per link, one explicit lifecycle per link, one policy per dialed neighbor. **Proposal (2026-12-02), awaiting the owner's approval;** nothing here is built. It rebuilds what [path-liveness](path-liveness.md) (TP-080), TP-300 (return to the preferred endpoint) and TP-303 (loss-driven redial) built as separate machines, and keeps their rules and numbers unless a change is named. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**What changes for the owner**
1. **Redial on a health report.** Every reason a link is replaced today (silence, a lossy outer connection, a fallback endpoint) becomes a health report or a policy rule fed by one; the dial loop only executes what the policy asks.
2. **One shared health shape.** Each transport judges its own internals and reports `healthy`, `degraded` or `down`, with an optional reason. Path and the policy act on that state alone; raw numbers reach the status and logs, never a decision.
3. **Every link is tracked in the background:** the active link from its traffic, backups from liveness alone.
4. **Standby modes `hot`, `cold` and `off`,** configurable. Recommended defaults: `off` on devices, which is today's behaviour; `hot` between servers.
5. **One lifecycle state machine per link,** on both the dialing and the accepting end.
6. **Behaviour changes,** each a fix of today's code or opt-in: the dial loop's waits are jittered; links that die young in a row back off; a death skips endpoints known bad; a degraded link on a fallback returns before it redials; a `hot` standby takes over at once. Listed in [Policy](#what-changes-behaviour).
7. **Configuration:** the knobs are listed with defaults and bounds; where each lives is left to the configuration revision (a separate note).

## Today, as built

Seven mechanisms judge a link or decide its fate. They grew one ticket at a time, and each keeps its own state, clock and caps.

| Mechanism | Signal | State | Action | Where |
|---|---|---|---|---|
| **Liveness** (TP-080) | acks in every frame, probe replies; the answer timer (busy: S + R after a frame, idle: I) | per link `liveness`: clock, `suspectAt`, `idleAt`, `probing`, `deadAt`, `closeAt`; srtt and rttvar of probes | suspect: a probe at once, a second at T/2, to the siblings too; dead after T: close notice, close; a never-answered link closes after `DialTimeout` (6 s); a hint (packets arriving on another link) makes a link silent for R suspect | `liveness.go:292` checkLocked, `:194` wroteLocked, `:218` suspectLocked, `:347` nudge, `:362` hint, `:450` siblings; `node.go:603` hint on a link move |
| **Dial loop** | the held link's outcome: never up, died, stopped; a failed dial | `backoff`, `next` endpoint, `failures` | dial `next`; on a failure, the next endpoint after a backoff doubling 250 ms → 5 s; after a link that came up and died, at once (250 ms) from endpoint 0, or from the fallback after a young move | `link.go:849` startDial, `:864` holdDied, `:889` the wait, `:892` doubling |
| **Return to the preferred endpoint** (TP-300) | the held link sits on endpoint i > 0; an earlier endpoint of another transport stays up for `PreferProof` (3 s) | `returns.strikes`, a `preferRun` | background proof dials, a round every 2 s doubling to 60 s, ±25 %; make before break (`handOver`, no judge); the fallback kept idle 30 s (`keepFallback`); a move that dies within 30 s is a strike: the next round waits 60 s, doubled per strike to 16 min; an orphaned candidate takes over at once | `prefer.go:85` preferred, `:118` hold, `:266` prefer, `:291` tryPreferred, `:60` moved, `:343` keepFallback, `:368` handOver, `:446` settle |
| **MTU follower** (TP-300) | each neighbor's active link while up, its budget | `raiseSince` | lower the overlay MTU at once, raise after 10 s | `internal/dataplane/mtu.go:52` followLinks, `overlay.go:133` upMTU |
| **Loss-driven redial** (TP-303) | the outer TCP's bytes sent and resent (`ResendReader`), read every 2 s while the link sends data | `lossMeter` windows of 512 KiB; `redials`: run, failed, notBefore, tries | two windows ≥ 4 % → a fresh connection to the same endpoint, proved 3 s, handed over with a judge (first window skipped, mean of two under 4 % and ≤ half the baseline); waits 2 min doubling, 1 h after three no-better tries, ±25 %, at most 4 an hour | `redial.go:155` meter, `:202` shouldTry, `:235` done, `:256` wait, `:418` judge, `:442` redialLossy |
| **Shadow retire** (TP-303, accepting end) | the newest accepted link of a transport up ≥ 3.5 min | none (recomputed every 500 ms) | retire the neighbor's other accepted links of that transport but the active one | `redial.go:527` retireShadows, `node.go:555` |
| **Send queue** (TP-302) | a lane full; CoDel's sojourn | per-link counters | drop the frame and count it (`queue_full`, `wg_control_queue_full`, `queue_expired`); **no fate decision** | `link.go:542` enqueue, `codel.go:61` dequeue |
| **Neighbor pick** | the leader's and follower's packets, `doubted()` | `active`, `pinned`, `carried`, `lastRecv` | which of a neighbor's links carries its traffic | `link.go:124` pick, `:86` promote |
| **Hop failover** | each hop's `Up` and `UpFor` (carried across moves) | the peer's or route's current hop | stay while up; an earlier hop takes over once up 20 s; the follower follows | `select.go:68` Failover, `:83` hold-down, `node.go:177`; `bind.go:421` follow |
| **Transport-level** | reality: a connect unanswered within 2 s; the listener's third link of a credential; udp: a refused read | in the adapter | reality retries a fresh socket within the dial's 6 s, supersedes the oldest of three links; **udp swallows a refusal (ICMP) and waits** | `reality/dialer.go:49`, `reality/listener.go:416`, `udp/dialer.go:94` |

### Where they overlap or conflict

- **Three clocks.** Liveness runs on the node's injectable timer (`afterFunc`); the dial loop on `time.After`, prefer, the loss watch, the judge and settle on `time.NewTimer` and tickers. Only liveness can be driven by a fake clock: the TP-300 and TP-303 tests wait in real time or steer the clock's reads by hand, and the races their reviews found (settle's time-up branch against the winner's close, a closing active link) sat between timers on different clocks.
- **Four notions of "young".** A link's `upSince`, the neighbor's `carriedSince` (Failover's 20 s), TP-300's `youngFor` (30 s after a move) and the accepting end's `shadowAfter` (3.5 min, the newest link's age). They are tuned apart; the last is derived from the dialer's internal constants (`lossTrial + maxKeep + 1 min`), so a dialer whose trial or keep grows outlives the accepting end's bound without either end knowing.
- **Unbounded churn after a link that came up.** `holdDied` resets the backoff to 250 ms and the failures to 0 (`link.go:866`). A censor that lets each connection live a few seconds, then blackholes it, gets a fresh dial every few seconds forever: no strike, no cap, no jitter. TP-303's caps and TP-300's strikes bound only their own tries.
- **The dial loop has no jitter.** Its waits are 250 ms doubling to exactly 5 s; with a blackholed endpoint each round costs the 6 s dial timeout, so a blocked device dials on a fixed ~11 s beat. Prefer's rounds were jittered for RR71's reason; the dial loop's weren't.
- **A death forgets what health learned.** After a link on a fallback dies, the loop starts again at endpoint 0 (`prefer.go:154`), whatever its strikes say; a blackholed first endpoint costs the full 6 s dial timeout before the fallback is dialed. Only a move that died young resumes at the fallback.
- **Two make-before-break ladders on one link.** TP-300's strikes and TP-303's waits are separate; a try stops prefer's dials (`prefer.go:182`) and prefer starts over when it ends. Each is bounded; their sum (RR71 plus RR73) is stated nowhere, and a lossy link on a fallback may redial its fallback, stopping the return that would fix both.
- **Signals counted and never acted on.** Queue drops (TP-302), a transport's too-long refusals (TP-300's warning) and udp's refused reads are known to some layer and decide nothing; the last is known to the transport within a round trip while path waits up to 4.5 s (busy) or 16 s (idle) for liveness.
- **Liveness can't tell a deaf far end from our own backlog.** A one-way upload over `reality` whose probe waits behind about 2 s of unsent data closes a working link (RR65, "Deep send buffers"); `TCP_INFO` would show the stream still moving.
- **The loss rule lives in path but is `reality`'s physics.** Windows of resent bytes, slow start's skipped window and the half-baseline judge are facts about TCP, coded in path against `ResendReader`; an out-of-process transport could never take part.
- **The waits' lifetime is the dial loop's:** a map change that changes the link's endpoints, or a restart, starts every ladder over (documented, path-liveness "Lifetime").

## Signals

Two kinds, kept apart: path computes the first on every link; each transport computes the second from its own internals and reports only a state.

**Common path signals,** the same on every transport, computed by path:

| Signal | From | Used for |
|---|---|---|
| The answer timer: suspect, dead | liveness, as built | `down` (dead); suspect pauses voluntary moves |
| Probe round trip (srtt, rttvar) and probe loss (sent, answered) | liveness's probes | handed to the transport's check (below); status |
| Queue drops: `queue_full`, `wg_control_queue_full`, `queue_expired` | the send lanes | status only |
| Bytes and packets in and out; data out since the last pull | the reader and writer | the sampling gate (as TP-303's), status |
| Too-long refusals, read and write failures | the transport's errors, as the port defines them | handed to the transport's check; status |

**Transport-private health,** each transport's own internals. Path never reads them; the transport maps them onto the shared state:

| Transport | Internals | `degraded` when | `down` when | Raw numbers shown |
|---|---|---|---|---|
| `reality` | `TCP_INFO` (Linux), `TCP_CONNECTION_INFO` (macOS): bytes sent, resent, acked, unsent, the kernel's srtt; none on Windows yet | two windows of 512 KiB in a row resend the threshold (4 %) or more, judged as TP-303 does (sampled while the link sends data, a window older than a minute starts over); back to `healthy` once a window resends under the threshold | unsent data, and no byte acked for max(2 s, 4 × the kernel's srtt): the stream is stalled | resent share, kernel srtt, unsent bytes |
| `udp` | refused reads (ICMP unreachable), too-long refusals, the probe loss path hands it | a quarter or more of its last 20 probes unanswered; or too-long refusals in two sample periods in a row | three refused reads within 2 s | probe loss, refused, too long |
| a future transport | its own | its own rule | its own rule | its own |

Probe loss sits in `udp`'s row though path counts it, because what a lost probe means is the transport's: on a datagram link it is loss; on a stream it is a stall that liveness already covers, and `reality` ignores it. So path hands each check a read-only view of the common signals, and the transport decides what they mean. RTT is never a verdict of its own (a long path isn't a bad one): `reality` uses the kernel's srtt only to scale its stall rule.

**Combining them.** A link's state is the worse of path's and the transport's, with two guards:
- path's own state is `healthy`, or `down` once liveness found it dead; queue drops make no state (CoDel's drops are how a saturated link is supposed to behave, and acting on them would churn every busy link);
- a transport's `down` closes the link only while liveness has it suspect; alone it counts as `degraded`. An ICMP error or a TCP stall can be forged or transient; liveness's answer is the proof, the transport's report only makes the close earlier.

### The transport-side interface

```go
// package transport

type HealthState uint8

const (
	Healthy HealthState = iota
	Degraded
	Down
)

// Health is a transport's verdict on one of its links. Reason is a short
// code for the status and logs ("resent_share", "stalled", "refused");
// path never branches on it.
type Health struct {
	State  HealthState
	Reason string
}

// PathView is what path saw of the link since it was opened: liveness's
// probes, the data moved, the transport's own refusals. Read-only.
type PathView struct {
	ProbesSent, ProbesAnswered uint64
	DataOut, DataIn            uint64 // packets, probes and replies excluded
	TooLong                    uint64
}

// HealthChecker is a Link that judges its own health.
type HealthChecker interface {
	// Health judges the link on its own; ok is false until the
	// transport has judged anything.
	Health(v PathView) (h Health, ok bool)
	// HealthAgainst judges the link as a replacement for old, another
	// link of the same transport to the same far end: Healthy means
	// clearly better than old, Degraded no better; ok is false until
	// judged.
	HealthAgainst(old Link, v PathView) (h Health, ok bool)
}

// HealthMetrics is a Link that shows raw numbers for the status and
// logs. Nothing decides on them.
type HealthMetrics interface {
	Metrics() []Metric // name, value, unit
}
```

- **A report is a verdict, with raw numbers beside it for people.** The state is the contract; the reason and the metrics are display.
- **`HealthAgainst`** carries TP-303's trial without path comparing numbers: `reality` keeps a link's last lossy run as its baseline and answers `Healthy` only if the candidate, its first window skipped, resent under the threshold and at most half that baseline over its next two windows. A pure state couldn't: a candidate at 4.5 % against uniform loss of 5 % straddles the threshold and would read `healthy` half the time, the churn TP-303 round 1 removed (B1, B2). `udp` answers it as `Health`.
- **Not ok until judged.** A trial that ends without a judgement counts no better, as TP-303's unjudged trial does.
- **Cadence: pull, at path's pace.** The active link and a link on trial are read every 2 s while they sent data since the last read (TP-303's gate: one system call per busy link per 2 s); every other link at each answer to an idle probe, at most once per I, adding no frame and no wake-up. The transport keeps its windows between reads. A transport without `HealthChecker` (`memory`, an old plugin) is judged by path's signals alone.
- **Ready for plugins.** The three calls cross a process boundary as small messages (an enum, a short string, a list of named numbers), at most one call per link per 2 s; the plugin needs nothing from path but the view.
- `ResendReader` becomes `reality`'s internal. The "keeps two" rule it carried in the contract stays: a listener of any transport whose links path may redial keeps a credential's two newest links (transporttest's `KeepsTwo`).

## Health per link

A **tracker** per link holds the last report (state, reason, when), path's view, and the transport's metrics as last read, and tells the policy when the combined state changes. Every link has one from its first answer to its close:

- **The active link** (and one on trial) is judged from its traffic: liveness's busy rules, and the transport's check every 2 s while it sends data.
- **Backups** (standby, a fallback kept after a move, a proof candidate) are judged from liveness alone: their idle exchange, one per I, and the transport's check at each of its answers, which on an idle link can say only `down` (udp's refusals, a stall) or nothing.
- **Accepted links** are tracked too: today's accepting end judges nothing but silence. A server's tracker shows what it sees; the policy runs only where a link is dialed, so the accepting end acts on health only through its slot rule (below).

### Standby modes

What a dialed neighbor keeps beside its active link, per neighbor (`standby`):

| Mode | What is kept | Failover when the active link dies | Costs |
|---|---|---|---|
| `hot` | one backup link open and idle-probed: the first endpoint, in the map's order, of a transport other than the active link's (the accepting end keeps one link per transport: [the slot rule](#the-accepting-end)) | the busy bound (2.0–4.5 s), then a swap with no dial; a dead standby is found within its idle bound (26 s on `reality`, 16 s on `udp`), within 5.5 s if it is a sibling of a suspect link | a second connection held for the link's life, at both ends; its idle exchange: on `reality` about 270 an hour, each a padded record each way and their ACKs, about 350 KB an hour (8 MB a day); on `udp` 450 an hour, about 100 KB an hour; on a phone, the standby's draws are independent of the active link's, so an idle device wakes its radio about twice as often; a censor sees two long-lived connections of the device to one node, one silent but for its exchange (new RR74) |
| `cold` | nothing open; each backup endpoint proved by a dial every 10–20 min (drawn, ±25 % around 15), kept 3 s, closed; the result remembered | the busy bound, then a dial of the first endpoint proved last time (no dial timeout spent on a known-bad one), one round trip to connect and two for the hello on `reality` | a dial per backup per 15 min on average while the link is healthy, about 8 KB each on `reality` (TLS handshake), 4 an hour; RR71's tell, now also on the primary (changed RR71) |
| `off` | nothing kept, nothing proved | the busy bound, then dials in the map's order, endpoints under penalty skipped ([Policy](#policy)); each unreachable endpoint not yet known bad costs up to the 6 s dial timeout | none beyond today's |

Returns to the preferred endpoint (TP-300) are not a standby: they run in every mode, as today, and can be turned off on their own (`return_to_preferred`). In `hot` mode the return's proof is the standby itself when the preferred endpoint is the standby's.

**Recommended defaults** (open question 1): `off` on devices, which is today's behaviour, adds no tell and costs no battery; `hot` on server-to-server links, which aren't on battery, already hold many connections, and whose chain bounds assume a warm backup (path-liveness, "Chains"). `cold` is for a device whose operator values a faster failover over an occasional dial.

## The link lifecycle

One explicit state machine per link replaces today's flags (`upCh`, `done`, `closeAt`, the neighbor's `active`, `pinned`, `carried`) and the control flow spread over `hold`, `handOver` and `settle`. Two regions run side by side in every open state: **liveness** (answered ⇄ suspect, as built) and **health** (the tracker's state). Liveness's dead and a transport's `down` while suspect are events of the lifecycle; the rest of health is the policy's.

| State | Meaning | Ends |
|---|---|---|
| `Dialing` | a dial in flight (dialing end) | dialer only |
| `Proving` | open, no answer yet | both |
| `Standby` | up, carrying none of our traffic: a hot standby, a proof candidate, an accepted link not picked | both |
| `Active` | up, the neighbor's traffic goes out on it | both |
| `Trial` | active on probation, its predecessor kept as `Fallback` | dialer |
| `Fallback` | the predecessor of a link on trial: up, idle, probed, reading, ready to take the traffic back | dialer |
| `Draining` | lost a hand-over: reading, nothing new queued, until settled | dialer |
| `Closing` | a close notice queued; closed after it is written, or after `closeGrace` (50 ms) | both |
| `Closed` | terminal, with a reason: `dial_failed`, `never_up`, `dead`, `down`, `far_end`, `superseded`, `revoked`, `retired`, `shadow`, `not_needed`, `stopped` | both |

```mermaid
stateDiagram-v2
    [*] --> Dialing: the policy asks for a link (dialer)
    [*] --> Proving: accepted (listener)
    Dialing --> Proving: dial returned a link
    Dialing --> Closed: dial failed or timed out
    Proving --> Standby: first answer
    Proving --> Closed: no answer within the dial timeout
    Standby --> Trial: promote, voluntary (up for the proof)
    Standby --> Active: promote, forced (no active link); or picked (the far end's traffic came on it)
    Active --> Standby: another link picked (accepting end, follower)
    Active --> Fallback: its successor promoted
    Trial --> Active: trial passed, or ended unjudged
    Trial --> Draining: trial failed (hand back)
    Fallback --> Active: hand back
    Fallback --> Draining: its successor passed
    Draining --> Active: the winner closed while draining
    Draining --> Closing: settled, or the keep ran out
    Standby --> Closing: shadow, not needed, proof done
    Active --> Closing: dead, or down while suspect
    Trial --> Closing: dead
    Fallback --> Closing: dead
    Closing --> Closed: notice written, or 50 ms
    Closed --> [*]
    note right of Active
        In every open state: liveness answered or suspect;
        any open state goes to Closed on the far end's notice,
        a transport close (superseded, revoked, fatal)
        or the node stopping (not drawn).
    end note
```

| # | From | Event | Guard | To | Action | End |
|---|---|---|---|---|---|---|
| 1 | — | the policy asks for a link | — | `Dialing` | dial with the dial timeout | D |
| 2 | `Dialing` | dial failed or timed out | — | `Closed` (`dial_failed`) | the policy counts it | D |
| 3 | `Dialing` | dial returned a link | — | `Proving` | start the reader and writer, probe at once | D |
| 4 | — | accepted | the listener's identity is in the node's space, not the node itself | `Proving` | as 3 | A |
| 5 | `Proving` | first answer | — | `Standby` | `upSince`; the tracker starts | both |
| 6 | `Proving` | the dial timeout since it opened | — | `Closed` (`never_up`) | | both |
| 7 | `Standby` | promote, voluntary (return, redial, swap) | up for the proof (3 s), healthy; no other hand-over in flight | `Trial` | the old `Active` → `Fallback`; a follower pins the new link | D |
| 8 | `Standby` | promote, forced | no active link: the first link up, or the active one closed | `Active` | the move is young for 30 s: a death within it is a strike (TP-300) | D |
| 9 | `Standby` | picked: the leader moves to a link it accepted once the follower's packets come on it, if newer or its active link is suspect; the follower to where the leader's latest packet came from | up | `Active` | the previous `Active` → `Standby` (accepting end); the MTU follower is told | A, follower |
| 10 | `Trial` | passed: a return's keep (30 s) ran out; a redial's or swap's candidate answered `Healthy` against the old | — | `Active` | `Fallback` → `Draining` | D |
| 11 | `Trial` | failed: answered `Degraded` against the old, or closed | `Fallback` open | `Draining` | `Fallback` → `Active` (hand back); a strike or a no-better try | D |
| 12 | `Trial` | the trial's cap (2 min) ran out unjudged | — | `Active` | `Fallback` → `Draining`; the try counts no better | D |
| 13 | `Fallback` | closed | — | `Closed` | the trial goes on with no fallback: not a try (TP-303), still counted toward the cap | D |
| 14 | `Draining` | settled: the far end seen on the winner, none of its data on this link for 2 × the winner's RTT (50 ms at least), the lanes drained; or the keep (30 s) since the move | the winner open | `Closing` | close notice (`retired`) | D |
| 15 | `Draining` | the winner closed | this link open | `Active` | hand back | D |
| 16 | any up | a deadline missed (busy or idle), a hint while silent for R, a sibling's second probe | reads acks | liveness: suspect | probe at once, again at T/2 to the siblings too | both |
| 17 | liveness: suspect | an answer | — | liveness: answered | draw S and I afresh | both |
| 18 | any up | no answer within T of suspect | — | `Closing` (`dead`) | close notice | both |
| 19 | any up | the transport reports `down` | liveness suspect | `Closing` (`down`) | close notice | both |
| 20 | `Standby` | the slot rule: a newer accepted link of its transport, from the same neighbor, up 3.5 min | not `Active` | `Closing` (`shadow`) | | A |
| 21 | `Standby` | the policy drops it: a proof done (cold), the mode changed, a standby `degraded` | — | `Closing` (`not_needed`) | the endpoint's result is remembered | D |
| 22 | any open | the far end's close notice; the transport closed it; the node stopped or the table dropped the endpoint | — | `Closed` | | both |
| 23 | `Closing` | the notice written, or `closeGrace` | — | `Closed` | removed from the neighbor | both |

**Make before break** is 7 → 10 → 14: both ends send on the new link while the old one is open. **Hand-back** is 11 and 15: the old link never closed, so the traffic returns with no redial. **Settle** is 14's guard, as built (TP-303 round 3's fix kept: the winner's close is checked before the keep runs out). **The pick** is 9, as built: the lower node id leads; the follower pins a link it promoted until the leader's packets come on it.

**One clock.** Every timer of the machine, the tracker and the policy runs on the node's injectable clock, so every transition is testable on a fake clock.

### The accepting end

The accepting end dials nothing and runs no policy: its links move by the far end's packets (9), close by the far end's notice, by liveness, or by the transport. One rule of its own, generalized from the shadow retire: **the slot rule.** Per neighbor it keeps at most one accepted link per transport, plus, for 3.5 minutes after the newest came up, the one it replaces (a redial's try). With today's maps this is exactly `retireShadows`. With `hot` standby the dialer keeps its standby on another transport, which the rule allows. The 3.5 minutes are derived from the dialer's trial cap and keep, which become one built-in pair both ends read (so they can't drift apart).

## Policy

One policy per dialed neighbor acts on the trackers' states and the lifecycle's events. It replaces `hold`, `prefer`, `redialLossy` and the dial loop's own decisions; the dial loop becomes its executor. Four actions:

| Action | What | When | Bounds |
|---|---|---|---|
| **redial** | a fresh connection to the same endpoint and transport, proved, then a trial against the old (`HealthAgainst`) | the active link is `degraded` and `redial_on_degraded` is on | TP-303's ladder as built: 2 min after a try, doubled per no-better try in a row, 1 h after three, ±25 %; at most 4 tries an hour; a not-a-try counts toward both |
| **swap** | traffic to another endpoint or transport | forced: the active link is `down` or closed: to an up standby at once (8), else dial (give up below); voluntary: the active link's endpoint is uniformly degraded (below) and `swap_on_degraded` is on: to the first healthy endpoint of another transport, proved and on trial | voluntary swaps share the redial ladder's waits and cap |
| **return** | traffic back to an earlier endpoint of another transport (TP-300's return) | the active link is on endpoint i > 0 and an earlier endpoint proved healthy for the proof | TP-300's ladder as built: proof rounds 2 s doubling to 60 s, ±25 %; a move that dies within 30 s is a strike, the next round waits 60 s doubled per strike to 16 min |
| **give up** | wait before the next dial | no link is up and a dial failed, or links keep dying young | 250 ms doubling to 5 s, now ±25 %; plus the **short-lived ladder**: a link that dies within 5 minutes of coming up is short-lived; from the second in a row, each next dial waits 5 s doubled per short-lived link in a row, up to 5 min, ±25 %; a link that lives 5 minutes clears it |

**Order when several apply:** a forced swap first; then a return, if one is eligible (it leaves a degraded fallback and reaches the preferred endpoint in one move); then a redial; then a voluntary swap. **One hand-over at a time:** a redial or swap stops a return's proof dials, closing their candidate without a strike, and they start over after (as built).

**Hysteresis and dwell.**
- A voluntary move needs its target up and `healthy` for the proof (3 s).
- No voluntary move within 30 s (the keep) of the last move; forced swaps aren't held back.
- A link moved away from stays as the fallback for the keep: a move that goes wrong costs a hand-back, not a dead link.
- `degraded` itself carries the transport's hysteresis (two windows in a row on `reality`; a quarter of 20 probes on `udp`).
- No voluntary move while the active link is suspect: liveness decides first.
- Hop failover (20 s, `select.go`) stays as it is: it chooses among neighbors; this policy among one neighbor's links.

**Uniform degradation.** Three redial tries in a row no better mark the endpoint **uniformly degraded** for an hour (today's "one an hour after three"): no redial of it, and, with `swap_on_degraded`, a swap to another transport. A return never targets an endpoint so marked, which stops a return → degraded → swap → return loop.

**Order of preference.** The map's endpoint order, filtered by each endpoint's **penalties**: recent dial failures (until a dial succeeds), strikes (the return ladder's wait), uniformly degraded (an hour), a failed cold proof (until the next proof). A death dials the first endpoint under no penalty, then the penalized ones in order, so a known-bad endpoint costs no dial timeout while a good one exists; if all are penalized, the map's order. Penalties live per neighbor, keyed by the endpoint itself (transport, address, credential), so a map change that keeps an endpoint keeps its record (today a map change that redials starts every ladder over).

### What maps where

| Today | Becomes |
|---|---|
| `hold` (`prefer.go:118`) | the policy's executor for one dialed neighbor |
| `prefer`, `tryPreferred` (`prefer.go:266`, `:291`) | the **prove** step: a dial held for the proof, for a return (every mode) or a backup (`cold`) |
| `returns.strikes`, `firstWait`, `moved` (`prefer.go:46–67`) | the return ladder, in the endpoint's penalties |
| `handOver` without a judge (`prefer.go:368`) | 7 → 10 with the keep as the trial |
| `handOver` with a judge, `judge` (`prefer.go:368`, `redial.go:364–434`) | 7 → 10/11/12 with `HealthAgainst` as the trial |
| `settle` (`prefer.go:446`) | 14's and 15's guard |
| `lossWatch`, `lossMeter` (`redial.go:145–167`, `:310–356`) | `reality`'s health check |
| `shouldTry` (`redial.go:202`) | split: two lossy windows → `reality`'s `degraded`; the waits and the cap → the redial ladder |
| `redials` (`redial.go:184–266`) | the redial ladder, numbers unchanged |
| `redialLossy` (`redial.go:442`) | the redial action |
| `retireShadows` (`redial.go:527`) | the accepting end's slot rule (20) |
| the dial loop's backoff (`link.go:849–897`) | give up, jittered, with the short-lived ladder |
| liveness's dead, then a redial from endpoint 0 (`liveness.go:313`, `link.go:864`) | a `down` event: a forced swap, to a standby or by the order of preference |
| the MTU follower (`mtu.go:52`) | unchanged: it follows `Active` |
| Failover's hold-down (`select.go:83`) | unchanged |

### What changes behaviour

1. **The dial loop's waits are jittered** ±25 % (today a fixed 250 ms → 5 s; a blocked device dials on a ~11 s beat).
2. **Links that die young in a row back off** (the short-lived ladder; today a fresh dial after every death, forever).
3. **A death skips penalized endpoints** (today endpoint 0 first, at the cost of its dial timeout if blocked).
4. **A degraded link on a fallback returns before it redials** (today it redials the fallback; the return's dials wait).
5. **`udp` links can be `degraded`** (probe loss, too-long refusals) and are redialed within the same ladder; a fresh socket is a fresh 5-tuple, which escapes per-flow throttling as it does for TCP. Too-long refusals don't get better on a fresh socket: three no-better tries, then the hour's pause; the remedy is the map's `link_mtu` or a swap.
6. **A transport's `down` closes a suspect link early** (`udp`'s refusals; `reality`'s stall), instead of at T.
7. **With `hot` or `cold`,** a death swaps without the dial order's timeouts; with `off`, as today but for 3.
8. **Penalties and ladders survive a map change that keeps the endpoint.**

Unchanged: liveness's rules and bounds; TP-303's threshold, windows, judge, waits and cap; TP-300's proof, keep, strikes and rounds; the pick; hop failover; the MTU follower.

## Configuration

Every knob the model needs. **Where each lives (map per link or per node, node.json, built-in) is to be settled by the configuration revision** (a separate note); the column says what this note suggests. The revision also applies configuration.md's narrowing: the map can only narrow what the node allows (a map may lower `standby` from `hot` to `cold` or `off`, never raise it past the node's), and a device toggle chooses within both.

| Knob | Values, bounds | Default | Suggested level |
|---|---|---|---|
| `standby` | `off`, `cold`, `hot` | devices `off`, servers `hot` | node; the map narrows per link |
| `cold_proof_every` | a range, 1 min to 24 h | 10–20 min | built-in |
| `return_to_preferred` | true, false | true | node (RR71's open choice) |
| `redial_on_degraded` (today `redial_on_loss`) | true, false | true | node |
| `redial_min_wait` | 10 s to 1 h | 2 min | node |
| `redial_max_per_hour` | 1 to 60 | 4 | node |
| `swap_on_degraded` | true, false | false | node |
| `reality` loss threshold (today `redial_loss_threshold`) | 0.5 to 50 % | 4 % | node, as a `reality` option |
| `reality` connect timeout (today `connect_timeout`) | 500 ms to under the dial timeout | 2 s | node, as a `reality` option |
| `reality` window, sample, window age | 512 KiB, 2 s, 1 min | as built | built-in |
| `reality` stall | max(2 s, 4 × srtt) | as stated | built-in |
| `udp` probe loss | a quarter of the last 20 probes | as stated | built-in |
| `udp` refused | 3 within 2 s | as stated | built-in |
| proof | 3 s | as built | built-in |
| keep (fallback kept, young window, dwell) | 30 s | as built | built-in |
| trial cap | 2 min | as built | built-in, shared by both ends with the slot rule's 3.5 min |
| return rounds, strike cap | 2 s–60 s, 16 min | as built | built-in |
| uniform degradation | 3 tries, 1 h | as built | built-in |
| give up | 250 ms–5 s; short-lived: 5 min, 5 s → 5 min | as stated | built-in |
| dial timeout | 6 s | as built | built-in |
| standby idle range | the transport's (8–24 s, 5–14 s) | as built | built-in (open question 8) |
| hop hold-down | 20 s | as built | built-in |

**TP-303's five keys.** Their meanings carry over: `redial_on_loss` becomes the redial on any transport's `degraded` (today only `reality` reports one, so the same behaviour); `redial_loss_threshold` and `connect_timeout` become `reality`'s own options; `redial_min_wait` and `redial_max_per_hour` are the redial ladder's, unchanged. Names, aliases for files that carry the old keys (an unknown key is an error, so a rename breaks them both ways) and the level are the configuration revision's to decide; this note recommends accepting the old names for one release.

## Status and API

`LinkStatus` and the local API's `Link` gain:
- `state`: the lifecycle state;
- `liveness`: answered or suspect;
- `health`: the combined state, its reason (path's `dead`, or the transport's), and since when;
- `metrics`: the transport's raw numbers, by name (`resent_share`, `srtt`, `unsent_bytes` on `reality`; `probe_loss`, `refused`, `too_long` on `udp`).

Today's `resent_share` stays and mirrors the metric.

`NeighborStatus` and `Neighbor` gain the policy:
- the standby mode;
- the last action (redial, swap, return, hand back, give up), its reason (the health reason that caused it), when, and how it ended;
- per action, tried, moved and kept (today's three redial counters are the redial row), strikes for returns, and the short-lived streak;
- the time before which each ladder starts nothing;
- each endpoint's penalties.

These are added fields: no `schema_version` bump (api-overview-reference: "An added field doesn't bump it").

`thinkpol status` shows each link's state and health, and one line for the policy's last action when there was one:

```
neighbors:
  2f6c8a01d4e9b730	up 2h13m	rtt 41ms	reality (dialed active up healthy), udp (dialed standby up healthy)
	last: redial 14:02 (degraded: resent_share 5.8%) moved; redials 3 (moved 1, kept 2), next after 14:31
```

A degraded or suspect link shows it in place of `healthy`, with its reason.

## Risks

| Row | Change |
|---|---|
| RR71 (changed) | In `cold` mode, each backup endpoint is dialed every 10–20 min while the link is healthy, not only while on a fallback: a censor sees the device reach for each endpoint of the map, a blocked one included, about four times an hour, each held 3 s. `off` (the device default) keeps today's row; `return_to_preferred` false stops the returns' attempts too, the choice RR71 left to the owner |
| RR73 (changed) | Redials follow any transport's `degraded`, so `udp` links redial too (a new source port, the old socket idle beside it during the trial); with `swap_on_degraded`, three no-better tries end in a transport switch, which a censor sees as the device's traffic moving from one connection to another of a different kind |
| RR74 (new) | **A hot standby is held open.** Two connections of the device to one node for the link's life, one silent but for its idle exchange; on a phone, about twice the radio wake-ups when idle and 0.1–0.35 MB an hour per standby; the standby's exchange is a second idle rhythm (RR65) tied to the active link by its endpoint. Why accepted: opt-in on devices, the default only between servers |
| RR75 (new) | **Standby slots for a credential holder.** The slot rule lets one link per transport stand beside the active one, plus a try's for 3.5 min: a holder of a neighbor's transport credential can keep one idle link of each transport the node's inbound map lists for that neighbor, using a connection and memory on the server; it can't take the server's send path while the device's own packets keep coming on the active link (the pick follows the far end's latest packet, so a holder that sends can draw it, as today with two transports). Why accepted: bounded by the transports listed per neighbor, the same as TP-300's, and the credential is the device's |
| RR76 (new) | **Churn a censor can still cause.** A censor that lets each connection live just over 5 minutes gets one new connection per ~5 minutes, forever; one that kills them sooner gets dials 5 s, 10 s, … up to 5 min apart, spread. Today: a fresh dial after every death, with no bound (a fix, not a new leak; recorded so the bound is written down) |

The transport's `down` is believed only with liveness's suspect (19), so a forged ICMP error or stall can shorten a death already under way, never end a working link.

## Migration plan

Each ticket keeps master working: the defaults equal today's behaviour until the ticket that changes it, and that ticket says so.

| Ticket | Size | Depends on | What | Proved by |
|---|---|---|---|---|
| **H1** health interface and trackers | M | — | `HealthChecker`, `HealthMetrics`, `PathView`; `reality` maps TP-303's windows (the meter moves out of path) and the stall; `udp` maps probe loss, refusals and too-long; a tracker per link; status shows health and metrics. The redial still fires as today, now on `reality`'s `degraded`; `udp`'s state is shown, not acted on | unit: TP-303's loss tests pass unchanged against `reality`'s check; table tests of each transport's mapping; mutations of every threshold. Lab: TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn, the send-queue labs |
| **H2** the lifecycle machine and one clock | L | H1 | the explicit machine (states, events, guards) drives `hold`, `handOver` and `settle`; every timer on the injectable clock; status shows the state. No behaviour change | unit: every transition and every refused event, on a fake clock; TP-300's and TP-303's path tests unchanged; their real-time waits gone. Lab: TestALinkReturnsToRealityAfterFallingBackToUDP, TestLinksUnderTraffic, TestALossyConnectionOlderThanTheShadowBoundMoves |
| **H3** the policy | L | H2 | one policy per dialed neighbor; behaviour changes 1–6 and 8 | unit: one test per rule (jitter, the short-lived ladder, skipping penalized endpoints, return before redial, early close only while suspect, penalties across a map change). Lab, new: a censor that kills every connection 5 s after it comes up (dials bounded by the ladder); a primary blackholed after the link died (the fallback up without a dial timeout); regressions as H2 |
| **H4** standby modes and the slot rule | M | H3 | `standby` `off`, `cold`, `hot`; the slot rule replaces `retireShadows`; the knobs | unit: each mode's transitions, the slot rule's cases (TP-303's shadow tests carried over). Lab, new: `hot` fails over within the busy bound with no dial; `cold` proofs spread; the idle matrix case with a hot standby beside an idle link passes the steady-exchange signal |
| **H5** voluntary swap | S | H4 | `swap_on_degraded`, after lab evidence that a lossy `reality` endpoint does better on `udp` | lab: uniform loss on `reality` swaps after three tries and doesn't swing back within the hour |

**TP-304 and TP-305** change `reality`'s write path and socket below the link, not its health. TP-305's `TCP_NOTSENT_LOWAT` bounds the unsent bytes `reality`'s stall rule reads, and with it the RR65 false death the stall rule could later veto (open question 6): H1 should land after TP-305, or take its stall rule after it. TP-304's coalescing changes records per packet, not the bytes `TCP_INFO` counts, so the loss windows are unaffected; the two only meet in `reality/link.go`, a merge. Both reuse the send-queue labs, which H1 re-runs.

## Open questions for the owner

1. **Standby defaults:** `off` on devices, `hot` on server-to-server links? *Recommended: yes.* `off` is today's behaviour and adds no tell or battery cost; servers gain a failover with no dial at the cost of one idle connection.
2. **`cold` proof period:** 10–20 min, spread? *Recommended: yes.* Shorter makes RR71's tell louder; longer makes the remembered result stale.
3. **`swap_on_degraded` default:** off until H5's lab shows another transport beats a uniformly lossy one? *Recommended: off.*
4. **A death's first dial:** the first endpoint under no penalty, or the endpoint that just died (it worked seconds ago)? *Recommended: the first unpenalized*, as today's "first endpoint first", minus the known-bad ones.
5. **The short-lived ladder:** 5 minutes to count as long-lived, waits 5 s → 5 min? *Recommended: yes.* It bounds a kill-after-N-seconds censor at one dial per 5 minutes.
6. **Veto RR65's false death with `reality`'s acked progress** (a link whose stream still moves isn't closed at T)? *Recommended: not now.* TP-305 should shrink the backlog first; then measure whether it's still needed. A veto lets a middlebox that acks and drops hold a dead link longer.
7. **The trial question in the interface** (`HealthAgainst`), beyond a pure state? *Recommended: yes.* Without it the half-baseline judge (TP-303's B2 fix) can't be kept, and near-threshold uniform loss churns again.
8. **A hot standby's idle range:** the transport's own (8–24 s, 5–14 s), or longer for backups? *Recommended: the transport's.* A longer range would push a dead standby's discovery past the chains' 26 s warm-backup bound.
9. **`return_to_preferred` as a switch** (RR71's pending choice)? *Recommended: yes, default on,* at the node level.
10. **The ladders' lifetime:** per neighbor, keyed by endpoint (surviving a map change that keeps the endpoint), instead of per dial loop? *Recommended: yes.* Otherwise an often-changing map resets the caps.
11. **Queue drops** stay shown and decide nothing? *Recommended: yes.* CoDel's drops are what a saturated link is supposed to do; acting on them would churn every busy link.
