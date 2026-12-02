# thinkpol-vpn — Link health and the link lifecycle

How a node judges each of its links and decides their fate: one health report per link, two explicit state machines (one per link, one per dialed neighbor for hand-overs), one policy per dialed neighbor. **Proposal (2026-12-02, revised after review), awaiting the owner's approval;** nothing here is built. It rebuilds what [path-liveness](path-liveness.md) (TP-080), TP-300 (return to the preferred endpoint) and TP-303 (loss-driven redial) built as separate machines, and keeps their rules and numbers unless a change is named. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**What changes for the owner**
1. **Redial on a health report.** Every reason a link is replaced today (silence, a lossy outer connection, a fallback endpoint) becomes a health report or a policy rule fed by one; the dial loop only executes what the policy asks.
2. **One shared health shape.** Each transport judges its own internals and reports `healthy`, `degraded` or `down`, with an optional reason; `unknown` is the zero value, before anything is judged. Path and the policy act on that state alone; raw numbers reach the status and logs, never a decision. The one comparison a state can't carry (TP-303's "is the new connection clearly cleaner") is a second, optional question a transport answers about two of its links.
3. **Every link is tracked in the background:** the carrier from its traffic, backups from liveness alone.
4. **Standby modes `hot`, `cold` and `off`.** The built-in default is `off`, today's behaviour; a server opts into `hot` by configuration.
5. **Two state machines,** written down state by state: a link's life (`Dialing`, `Proving`, `Up`, `Closing`, `Closed`) on both ends, and a dialed neighbor's hand-overs (`Seeking`, `Steady`, `Proving`, `Trial`, `Settling`). Which link is "active", "fallback" or "standby" is derived from them, for the status.
6. **Behaviour changes,** each a fix of today's code or opt-in, each in its own ticket: the dial loop's waits are jittered; links that die young in a row back off; a death skips endpoints known bad; a degraded link on a fallback finishes its return before it redials; `udp` links can be redialed (off until a lab proves it); a transport's `down` closes a suspect link early; a `hot` standby takes over at once. Listed in [Policy](#what-changes-behaviour).
7. **Configuration:** the knobs are listed with defaults, bounds and a class (a limit or a value); where each lives is left to the configuration revision (a separate note).

## Today, as built

Ten mechanisms judge a link or decide its fate. They grew one ticket at a time, and each keeps its own state, clock and caps.

| Mechanism | Signal | State | Action | Where |
|---|---|---|---|---|
| **Liveness** (TP-080) | acks in every frame, probe replies; the answer timer (busy: S + R after a frame, idle: I) | per link `liveness`: clock, `suspectAt`, `idleAt`, `probing`, `deadAt`, `closeAt`; srtt and rttvar of probes | suspect: a probe at once, a second at T/2, to the siblings too; dead after T: close notice, close; a never-answered link closes after `DialTimeout` (6 s); a far end that doesn't read acks: dead 6 s after its last answer; a hint (packets arriving on another link) makes a link silent for R suspect | `liveness.go:292` checkLocked, `:194` wroteLocked, `:218` suspectLocked, `:347` nudge, `:362` hint, `:450` siblings; `node.go:603` hint on a link move |
| **Dial loop** | the held link's outcome: never up, died, stopped; a failed dial | `backoff`, `next` endpoint, `failures` | dial `next`; on a failure, the next endpoint after a backoff doubling 250 ms → 5 s; after a link that came up and died, at once (250 ms) from endpoint 0, or from the fallback after a young move | `link.go:849` startDial, `:864` holdDied, `:889` the wait, `:892` doubling |
| **Return to the preferred endpoint** (TP-300) | the held link sits on endpoint i > 0; an earlier endpoint of another transport stays up for `PreferProof` (3 s) | `returns.strikes`, a `preferRun` | background proof dials, a round every 2 s doubling to 60 s, ±25 %; make before break (`handOver`, no judge); the fallback kept idle 30 s (`keepFallback`); a move that dies within 30 s is a strike: the next round waits 60 s, doubled per strike to 16 min; an orphaned candidate takes over at once | `prefer.go:85` preferred, `:118` hold, `:266` prefer, `:291` tryPreferred, `:60` moved, `:343` keepFallback, `:368` handOver, `:446` settle |
| **MTU follower** (TP-300) | each neighbor's active link while up, its budget | `raiseSince` | lower the overlay MTU at once, raise after 10 s | `internal/dataplane/mtu.go:52` followLinks, `overlay.go:133` upMTU |
| **Loss-driven redial** (TP-303) | the outer TCP's bytes sent and resent (`ResendReader`), read every 2 s while the link sends data | `lossMeter` windows of 512 KiB; `redials`: run, failed, notBefore, tries | two windows ≥ 4 % → a fresh connection to the same endpoint, proved 3 s, handed over with a judge (first window skipped, mean of two under 4 % and ≤ half the baseline); waits 2 min doubling, 1 h after three no-better tries, ±25 %, at most 4 an hour | `redial.go:155` meter, `:202` shouldTry, `:235` done, `:256` wait, `:418` judge, `:442` redialLossy |
| **Shadow retire** (TP-303, accepting end) | the newest accepted link of a transport up ≥ 3.5 min | none (recomputed every 500 ms) | keep the neighbor's active link of that transport if it is open and up, else the newest; retire every other accepted link of that transport | `redial.go:527` retireShadows, `:41` shadowAfter, `node.go:555` |
| **Send queue** (TP-302) | a lane full; CoDel's sojourn | per-link counters | drop the frame and count it (`queue_full`, `wg_control_queue_full`, `queue_expired`); **no fate decision** | `link.go:542` enqueue, `codel.go:61` dequeue |
| **Neighbor pick** | the leader's and follower's packets, `doubted()` | `active`, `pinned`, `carried`, `lastRecv` | which of a neighbor's links carries its traffic, recomputed per send | `link.go:124` pick, `:86` promote |
| **Hop failover** | each hop's `Up` and `UpFor` (carried across moves) | the peer's or route's current hop | stay while up; an earlier hop takes over once up 20 s; the follower follows | `select.go:68` Failover, `:83` hold-down, `node.go:177`; `bind.go:421` follow |
| **Transport-level** | reality: a connect unanswered within 2 s; the listener's third link of a credential; udp: a refused read | in the adapter | reality retries a fresh socket within the dial's 6 s, supersedes the oldest of three links; **udp swallows a refusal (ICMP) and waits** | `reality/dialer.go:49`, `reality/listener.go:416`, `udp/dialer.go:94` |

### Where they overlap or conflict

- **Three clocks.** Liveness runs on the node's injectable timer (`afterFunc`); the dial loop on `time.After`; prefer, the loss watch, the judge and settle on `time.NewTimer` and tickers. Only liveness can be driven by a fake clock: the TP-300 and TP-303 tests wait in real time or steer the clock's reads by hand, and the races their reviews found (settle's time-up branch against the winner's close, a closing active link) sat between timers on different clocks.
- **Four notions of "young".** A link's `upSince`, the neighbor's `carriedSince` (Failover's 20 s), TP-300's `youngFor` (30 s after a move) and the accepting end's `shadowAfter` (3.5 min, the newest link's age). They are tuned apart; the last is derived from the dialer's internal constants (`lossTrial + maxKeep + 1 min`, `redial.go:41`), so a dialer whose trial or keep grows outlives the accepting end's bound without either end knowing.
- **Unbounded churn after a link that came up.** `holdDied` resets the backoff to 250 ms and the failures to 0 (`link.go:866`). A censor that lets each connection live a few seconds, then blackholes it, gets a fresh dial every few seconds forever: no strike, no cap, no jitter. TP-303's caps and TP-300's strikes bound only their own tries.
- **The dial loop has no jitter.** Its waits are 250 ms doubling to exactly 5 s; with a blackholed endpoint each round costs the 6 s dial timeout, so a blocked device dials on a fixed ~11 s beat. Prefer's rounds were jittered for RR71's reason; the dial loop's weren't.
- **A death forgets what health learned.** After a link on a fallback dies, the loop starts again at endpoint 0 (`prefer.go:154`), whatever its strikes say; a blackholed first endpoint costs the full 6 s dial timeout before the fallback is dialed. Only a move that died young resumes at the fallback.
- **A redial stops the return that would fix it.** A lossy link on a fallback starts a redial, which stops prefer's proof dials first (`prefer.go:182`), closing a candidate that may be one second from proved; prefer starts over, from its first wait, once the try ends. The two ladders are each bounded; their sum (RR71 plus RR73) is stated nowhere.
- **Signals counted and never acted on.** Queue drops (TP-302), a transport's too-long refusals (TP-300's warning) and udp's refused reads are known to some layer and decide nothing; the last is known to the transport within a round trip while path waits up to 4.5 s (busy) or 16 s (idle) for liveness.
- **Liveness can't tell a deaf far end from our own backlog.** A one-way upload over `reality` whose probe waits behind about 2 s of unsent data closes a working link (RR65, "Deep send buffers"); `TCP_INFO` would show the stream still moving.
- **The loss rule lives in path but is `reality`'s physics.** Windows of resent bytes, slow start's skipped window and the half-baseline judge are facts about TCP, coded in path against `ResendReader`; an out-of-process transport could never take part.
- **"Active" is not a state.** `nb.active` is a pointer `pick()` recomputes on every send (`link.go:124`); during a hand-over the follower's choice can flip per packet. The hand-over's real state (who is on trial, who is the fallback, who is settling) lives in `hold`'s and `handOver`'s local variables and in which channel fires first.
- **The waits' lifetime is the dial loop's:** a map change that changes the link's endpoints, or a restart, starts every ladder over (documented, path-liveness "Lifetime").

## Signals

Two kinds, kept apart: path computes the first on every link; each transport computes the second from its own internals and reports only a state.

**Common path signals,** the same on every transport, computed by path:

| Signal | From | Used for |
|---|---|---|
| The answer timer: answered, suspect, dead | liveness, as built | the link machine: dead closes the link; suspect holds every voluntary move |
| Probe round trip (srtt, rttvar) | liveness's probes | liveness's R, as built; the settle's quiet time; status. Never a verdict: a long path isn't a bad one |
| Missed frames and expired probes | the far end's seq in every frame; the probes awaited | handed to the transport's check (`PathView`, below); status |
| Queue drops: `queue_full`, `wg_control_queue_full`, `queue_expired` | the send lanes | status only |
| Bytes and packets in and out; data out since the last read | the reader and writer | the sampling gate (as TP-303's); status |

**Transport-private health,** each transport's own internals. Path never reads them; the transport maps them onto the shared state:

| Transport | Internals | `degraded` when | `down` when | Raw numbers shown |
|---|---|---|---|---|
| `reality` | `TCP_INFO` (Linux), `TCP_CONNECTION_INFO` (macOS): bytes sent, resent, acked, unsent, the kernel's srtt; none on Windows yet | its run holds two windows of 512 KiB in a row that resent the threshold (4 %) or more, as TP-303 judges them (read while the link sends data; a window older than a minute starts over); the run clears at a window under the threshold, and when a trial of the link starts (below) | unsent data, and no byte acked for max(2 s, 4 × the kernel's srtt): the stream is stalled | resent share, kernel srtt, unsent bytes |
| `udp` | refused reads (ICMP unreachable), too-long refusals of its own writes; the view's missed frames and expired probes | under data: two windows in a row of at least 1,000 of the far end's frames, each missing 4 % or more (a window older than a minute starts over); idle: 2 of the last 8 probes expired | three refused reads within 2 s | missed-frame share, expired probes, refused, too long |
| a future transport | its own | its own rule | its own rule | its own |

`udp`'s too-long refusals are shown, never a verdict: a fresh socket doesn't fix them, and path's MTU budget and the map's `link_mtu` already own them (TP-300).

Loss on a datagram link is the transport's to judge, so path hands it a view of what liveness saw, and the transport decides what it means: on `udp` it is loss; on `reality` a missed frame can't happen (TCP delivers in order) and an expired probe is a stall liveness already covers, so `reality` ignores the view.

**Combining them.** The link's health is the transport's report, read against liveness:

| Liveness | Transport reports | The link's health | What follows |
|---|---|---|---|
| dead | anything | `down` (`dead`) | the link closes (L9) |
| suspect | `down` | `down` (the transport's reason) | the link closes early (L10) |
| suspect | anything else | as reported | no voluntary move while suspect |
| answered | `down` | shown as `down`, reason marked unconfirmed (`refused (unconfirmed)`); the policy sees `unknown` | nothing: a forged ICMP burst or a transient stall must not end a working link, nor move its traffic (L11) |
| answered | `degraded` | `degraded` | the policy may act |
| answered | `healthy`, `unknown` | as reported | nothing |

Queue drops make no state: CoDel's drops are how a saturated link is supposed to behave, and acting on them would churn every busy link.

### The transport-side interface

```go
// package transport

// HealthState is a transport's verdict on one of its links. The zero
// value is HealthUnknown: nothing judged yet.
type HealthState uint8

const (
	HealthUnknown HealthState = iota
	Healthy
	Degraded
	Down
)

// Health is a verdict. Reason is a short code for the status and logs
// ("resent_share", "stalled", "refused", "missed_frames"); path never
// branches on it.
type Health struct {
	State  HealthState
	Reason string
}

// PathView is what path's liveness saw of the link since it was opened.
// Read-only, monotonic counters.
type PathView struct {
	// FramesIn counts the far end's frames read that carry a seq;
	// FramesMissed the seqs skipped between them that never arrived
	// within the reorder window: the far end's frames lost on the way.
	FramesIn, FramesMissed uint64
	// ProbesExpired counts probes forgotten unanswered: not answered
	// within T, or pushed out of the eight awaited.
	ProbesExpired uint64
}

// Metric is one raw number for the status and logs. Nothing decides on it.
type Metric struct {
	Name  string // "resent_share", "srtt", "unsent_bytes", ...
	Value float64
	Unit  string // "ratio", "s", "bytes", "count"
}

// LinkRef names one of a transport's live links to the transport itself:
// opaque to path, unique among the transport's open links.
type LinkRef uint64

// HealthChecker is a Link that judges its own health.
type HealthChecker interface {
	Ref() LinkRef
	Health(v PathView) Health
	Metrics() []Metric
}

// TrialVerdict answers whether a candidate link carrying another link's
// traffic is clearly better than it.
type TrialVerdict uint8

const (
	TrialUndecided TrialVerdict = iota
	TrialBetter
	TrialNoBetter
)

// TrialJudge is an optional part of a Transport: it compares two of its
// own links to the same far end. A transport without one is never
// redialed (its links can still return and swap).
type TrialJudge interface {
	// JudgeTrial judges cand, carrying old's traffic, against old; v is
	// cand's view. A new (old, cand) pair starts a trial: the transport
	// captures old's baseline then. Path calls it at the sample cadence
	// until it answers Better or NoBetter, or path's trial cap runs out.
	JudgeTrial(old, cand LinkRef, v PathView) TrialVerdict
}
```

(`Unknown` is taken in package `transport` by the packet router's `Verdict`, hence `HealthUnknown`.)

- **A report is a verdict, with raw numbers beside it for people.** The state is the contract; the reason and the metrics are display.
- **No "ok" flag:** a link not yet judged answers `HealthUnknown`, which the policy never acts on.
- **The trial question stays out of `Health`.** A pure state can't carry TP-303's judge: a candidate under 4 % but above half the baseline must not read as simply `healthy`, and the baseline is the old link's, which the candidate's own `Health` doesn't know. So the comparison is a separate, optional question on the `Transport`, about two `LinkRef`s, with the baseline kept inside the transport. `reality` answers it as TP-303's judge does: it skips the candidate's first window, then decides on the mean of the next two, `TrialBetter` if under the threshold and at most half the baseline; the baseline is the mean of the run that made the old link `degraded`, captured, and the old link's run cleared, when the trial starts. Path's trial cap (2 min) ends a trial still `TrialUndecided`: it counts no better (M5, below).
- **Cadence: pull, at path's pace.** The carrier and a candidate on trial are read every 2 s while they sent data since the last read (TP-303's gate: one system call per busy link per 2 s); every other link at each answer to an idle probe, at most once per I, adding no frame and no wake-up. The transport keeps its windows between reads. A transport without `HealthChecker` (`memory`, an old plugin) is judged by liveness alone and reads `HealthUnknown`.
- **Ready for plugins.** Every call crosses a process boundary as a small message (two refs, three counters, an enum, a short string, a list of named numbers), at most one call per link per 2 s; the plugin needs nothing from path but the view and the refs.
- `ResendReader` becomes `reality`'s internal. The "keeps two" rule it carried in the contract stays, moved to `TrialJudge`: a listener of a transport whose links path may redial keeps a credential's two newest links (transporttest's `KeepsTwo`).

## Health per link

A **tracker** per link holds the last report (state, reason, when), path's view, and the transport's metrics as last read, and tells the policy when the combined health changes. Every link has one from its first answer to its close:

- **The carrier** (and a candidate on trial) is judged from its traffic: liveness's busy rules, and the transport's check every 2 s while it sends data.
- **Backups** (a hot standby, a fallback in a trial, a proof candidate) are judged from liveness alone: their idle exchange, one per I, and the transport's check at each of its answers. On an idle link `reality` can only say `down` (a stall) or nothing; `udp` can say `degraded` from expired probes.
- **Accepted links** are tracked too: today's accepting end judges nothing but silence. A server's tracker shows what it sees; the policy runs only where a link is dialed, so the accepting end acts on health only through liveness and the shadow rule.

### Standby modes

What a dialed neighbor keeps beside its carrier, per neighbor (`standby`):

| Mode | What is kept | Failover when the carrier dies | Costs |
|---|---|---|---|
| `hot` | one backup link open and idle-probed: the first endpoint, in the order of preference, of a transport other than the carrier's; none if the neighbor's endpoints have one transport only | the busy bound (2.0–4.5 s), then a swap with no dial (N4); a dead standby is found within its idle bound (26 s on `reality`, 16 s on `udp`), within 5.5 s if it is a sibling of a suspect link | a second connection held for the link's life, at both ends. Its idle exchange: on `reality` about 270 an hour (the minimum of the two ends' 8–24 s draws), each a 512-byte record each way plus ACKs, about 270 KB an hour (6.5 MB a day); on `udp` 450 an hour, about 100 KB an hour. On a phone the standby's draws are independent of the carrier's, so an idle device wakes its radio about twice as often. A censor sees two long-lived connections of the device to one node, one silent but for its exchange: a second idle rhythm tied to the first (RR65; new RR74) |
| `cold` | nothing open; each backup endpoint proved by a dial every 11.25–18.75 min (15 min ±25 %), kept for the proof (3 s), closed; the result remembered as a penalty or its absence | the busy bound, then a dial of the first endpoint not penalized (no dial timeout spent on a known-bad one): one round trip to connect and two for the hello on `reality` | a dial per backup per 15 min on average, while the carrier is healthy too: about 8 KB each on `reality` (TLS handshake), 4 an hour per backup; RR71's tell, now also while on the preferred endpoint (changed RR71) |
| `off` | nothing kept, nothing proved | the busy bound, then dials in the order of preference, penalized endpoints last (behaviour change 3); each unreachable endpoint not yet known bad costs up to the 6 s dial timeout | none beyond today's |

**Default:** one built-in default, `off`, which is today's behaviour, adds no tell and costs no battery. A server opts into `hot` by configuration: server-to-server links aren't on battery, already hold many connections, and the chains' bounds assume a warm backup (path-liveness, "Chains"). `cold` is for a device whose operator values a faster failover over an occasional dial.

Returns to the preferred endpoint (TP-300) are not a standby: they run in every mode, as today, and can be turned off on their own (`return_to_preferred`). In `hot` mode a standby up on the return's target is the return's candidate, with no dial (N6b).

**Standby upkeep** runs only in `Steady`: a missing hot standby is dialed once the carrier has been steady for the keep (30 s), and again after a failure by the endpoint's penalty; a cold proof due while the neighbor is in a hand-over waits for `Steady`. A standby that turns `degraded`, or that liveness closes, is replaced the same way. A standby's link machine is the ordinary one; it isn't a state of the neighbor machine.

## The link lifecycle

Two machines, because a link's life and a neighbor's hand-overs are different things: a link is dialed, proved, used and closed whatever the neighbor does with it, and a hand-over is a relation between two links of one neighbor. Every timer of both machines, the trackers and the policy runs on the node's injectable clock (H2a), so every transition is testable on a fake clock.

### The link machine

One per link, on both ends. It replaces the flags `upCh`, `done`, `closeAt` and their checks spread over `hold`, `tryPreferred` and liveness.

| State | Meaning | Ends |
|---|---|---|
| `Dialing` | a dial in flight | dialer only |
| `Proving` | open, reader and writer running, no answer yet | both |
| `Up` | answered at least once; two regions inside: liveness (`answered` ⇄ `suspect`) and health (the tracker's state) | both |
| `Closing` | a close notice queued; closed once it is written, or after `closeGrace` (50 ms) | both |
| `Closed` | terminal, with a reason: `dial_failed`, `never_up`, `dead`, `down`, `far_end`, `transport`, `retired`, `shadow`, `not_needed`, `stopped` | both |

```mermaid
stateDiagram-v2
    [*] --> Dialing: L1 neighbor asks (dialer)
    [*] --> Proving: L4 accepted (listener)
    Dialing --> Proving: L3 dial returned a link
    Dialing --> Closed: L2 dial failed or timed out
    Proving --> Up: L5 first answer
    Proving --> Closed: L6 no answer within the dial timeout
    state Up {
        [*] --> answered
        answered --> suspect: L7 deadline missed, hint, sibling's probe
        suspect --> answered: L8 an answer
        answered --> answered: L11 transport down (unconfirmed), nothing
    }
    Up --> Closing: L9 dead (T after suspect)
    Up --> Closing: L10 transport down while suspect
    Up --> Closing: L12 retired by the neighbor or the shadow rule
    Up --> Closed: L13 dead under the old rule (far end reads no acks)
    Proving --> Closed: L14 far end's notice, transport closed, stopped
    Up --> Closed: L14 far end's notice, transport closed, stopped
    Closing --> Closed: L15 notice written, or 50 ms
    Closed --> [*]
```

| # | From | Event | Guard | To | Action | Ends | Today |
|---|---|---|---|---|---|---|---|
| L1 | — | the neighbor machine asks for a link (N1, N6, N7, standby upkeep) | — | `Dialing` | dial with the dial timeout (6 s) | D | `link.go:857`, `prefer.go:292` |
| L2 | `Dialing` | the dial failed or timed out | — | `Closed` (`dial_failed`) | the neighbor gets `DialFailed(endpoint)` | D | `link.go:871` |
| L3 | `Dialing` | the dial returned a link | — | `Proving` | added to the neighbor; reader and writer start; a probe at once | D | `link.go:860`, `:274` addLink |
| L4 | — | accepted | the peer's identity is in the node's space, not the node itself | `Proving` | as L3 | A | `node.go:482` |
| L5 | `Proving` | the first answer | — | `Up`/`answered` | `upSince`; the tracker starts at `unknown`; the neighbor gets `LinkUp` | both | `liveness.go:174` answeredLocked |
| L6 | `Proving` | the dial timeout since it was opened, unanswered | — | `Closed` (`never_up`) | no notice | both | `liveness.go:301` |
| L7 | `Up`/`answered` | a deadline missed (busy or idle), a hint while silent for R, a sibling's second probe | the far end reads acks | `Up`/`suspect` | probe at once, again at T/2, to the siblings too | both | `liveness.go:218`, `:319`, `:362` |
| L8 | `Up`/`suspect` | an answer | — | `Up`/`answered` | S and I drawn afresh | both | `liveness.go:174` |
| L9 | `Up`/`suspect` | T since it turned suspect | — | `Closing` (`dead`) | close notice | both | `liveness.go:312` |
| L10 | `Up`/`suspect` | the transport reports `down` | — | `Closing` (`down`) | close notice | both | **new** (behaviour change 6) |
| L11 | `Up`/`answered` | the transport reports `down` | — | `Up`/`answered` | status shows it unconfirmed; the policy sees `unknown`; nothing else | both | **new**, status only |
| L12 | `Up` | retired: the neighbor machine (N9, N12, N15–N18, standby upkeep) or the shadow rule | — | `Closing` (`retired`, `shadow`, `not_needed`) | close notice | both | `liveness.go:429` retire |
| L13 | `Up` | no answer for 6 s, the far end reading no acks (the old rule) | — | `Closed` (`dead`) | no notice | both | `liveness.go:305` |
| L14 | `Proving`, `Up` | the far end's close notice; the transport closed the link (a read or write error, superseded, revoked); the neighbor machine closed it unproved; the node stopped or the table dropped the endpoint | — | `Closed` (`far_end`, `transport`, `not_needed`, `stopped`) | no notice | both | `node.go:577`, `link.go:366` close, `prefer.go:303`, `:311` |
| L15 | `Closing` | the notice written, or `closeGrace` | — | `Closed` | | both | `liveness.go:298`, `:416` sendNotice |

On entering `Closed` the link leaves its neighbor (`link.go:58` remove), and the neighbor machine gets `LinkClosed(link, reason, upFor, lastAnswer)`.

### The neighbor machine

One per dialed neighbor: the hand-over machine. It replaces `hold`'s and `handOver`'s control flow (`prefer.go:118`, `:368`, `:446`) and the dial loop's own decisions (`link.go:849`); it decides which link carries the neighbor's traffic and when to dial, and the link machines execute. Its states:

| State | Meaning |
|---|---|
| `Seeking` | no link carries the traffic: dialing in the order of preference, with the give-up wait between dials |
| `Steady{carrier}` | one link carries; no hand-over in flight. Standby upkeep and cold proofs run only here |
| `Proving{carrier, cand, purpose}` | the carrier carries; a candidate for a return, redial or swap is dialing or proving (up for the proof, 3 s) |
| `Trial{cand, fb, purpose}` | the candidate carries; the old carrier, the fallback, stays open, idle, probed, reading, ready to take the traffic back |
| `Settling{winner, loser}` | a judged trial is over: the winner carries, the loser stays open and reading until the far end follows |

Beside the state, the machine keeps: the standby link (`hot`), the young move (`movedAt`, `from`), the ladders (give-up backoff and short-lived streak, the return's strikes, the redial's `failed`, `notBefore` and tries this hour) and each endpoint's penalties.

```mermaid
stateDiagram-v2
    [*] --> Seeking: N0 started
    Seeking --> Seeking: N1 wait over, dial / N2 dial failed or never up
    Seeking --> Steady: N3 its link came up
    Steady --> Steady: N4 carrier closed, hot standby up
    Steady --> Seeking: N5 carrier closed, no standby
    Steady --> Proving: N6 return due / N7 redial / N8 swap
    Steady --> Trial: N6b return, the hot standby is the candidate
    Proving --> Trial: N9 candidate up for the proof
    Proving --> Steady: N10 candidate failed / N11 carrier closed, candidate up
    Proving --> Seeking: N11 carrier closed, candidate not up
    Trial --> Steady: N12 keep ran out / N13 candidate closed, hand back / N14 fallback closed
    Trial --> Settling: N15 better / N16 no better / N17 trial cap, unjudged
    Trial --> Seeking: N21 both closed
    Settling --> Steady: N18 settled or keep / N19 winner closed, hand back / N20 loser closed
    Settling --> Seeking: N21 both closed
    Seeking --> [*]: N22 stopped
    Steady --> [*]: N22 stopped
    Proving --> [*]: N22 stopped
    Trial --> [*]: N22 stopped
    Settling --> [*]: N22 stopped
```

| # | From | Event | Guard | To | Action | Today |
|---|---|---|---|---|---|---|
| N0 | — | the table names a dialed neighbor | — | `Seeking` | the endpoint records are looked up by endpoint, so a kept endpoint keeps its penalties | `link.go:849`; records **new** (change 8) |
| N1 | `Seeking` | the give-up wait is over | — | `Seeking` | dial the next endpoint in the order of preference (L1) | `link.go:856` |
| N2 | `Seeking` | `DialFailed` or `LinkClosed(never_up)` of its dial | — | `Seeking` | the endpoint is penalized (dial failed); the next endpoint; the wait doubles, 250 ms → 5 s, ±25 % | `link.go:884`, `:892`; jitter and penalty **new** (changes 1, 3) |
| N3 | `Seeking` | `LinkUp(l)` of its dial | — | `Steady{l}` | l carries (`promote`, a follower pins it); the dial's penalty cleared | `prefer.go:120` |
| N4 | `Steady{c}` | `LinkClosed(c)` | a hot standby s is up | `Steady{s}` | s carries; the short-lived ladder counts c (below); upkeep replaces the standby | **new** (change 7) |
| N5 | `Steady{c}` | `LinkClosed(c)` | no standby up | `Seeking` | a young move (c took over in a return less than 30 s ago): a strike on c's endpoint, and the fallback's endpoint first; otherwise the first endpoint not penalized; the wait is the give-up's base (250 ms) or the short-lived ladder's | `prefer.go:151`, `:154`, `link.go:866`; ladder and skip **new** (changes 2, 3) |
| N6 | `Steady{c}` | a return round is due for endpoint j (earlier, of another transport) | `return_to_preferred`; j under no penalty; c not suspect; 30 s since the last move | `Proving{c, cand@j, return}` | dial j (L1); the round's other endpoints follow in order if j fails (N10) | `prefer.go:266`, `:275`; dwell **new** (change 9) |
| N6b | `Steady{c}` | a return round is due for j | as N6; the hot standby s is j's and up for the proof | `Trial{s, c, return}` | as N9, with no dial; the standby slot is empty until N12 | **new** (change 7) |
| N7 | `Steady{c}` | c's health turns `degraded` (or is still `degraded` when the redial's wait ends) | `redial.on_degraded` (and the transport's own switch for `udp`); the transport has a `TrialJudge`; c not suspect; c's endpoint not uniformly degraded; `notBefore` passed, under the hour's cap; **no return eligible** (an earlier endpoint of another transport under no penalty: then N6 starts at once instead, cutting the round's wait) | `Proving{c, cand@c's endpoint, redial}` | dial c's endpoint (L1); the try's start is noted | `redial.go:202`, `prefer.go:174`; the return-first guard **new** (change 4) |
| N8 | `Steady{c}` | c's endpoint is marked uniformly degraded | `swap_on_degraded`; an endpoint of another transport under no penalty | `Proving{c, cand, swap}` | dial it (L1) | **new** (H5) |
| — | `Proving{c, cand, return}` | c's health turns `degraded` | — | (stays) | nothing: the proof finishes first; a redial waits for `Steady` | today the redial stops the proof (`prefer.go:182`): change 4 |
| N9 | `Proving{c, cand, p}` | cand up for the proof (3 s) | cand open and not `down`; c not suspect, else the proof waits for its answer | `Trial{cand, c, p}` | cand carries (`promote(cand, c)`): both ends send on it at once; a return or swap starts the keep (30 s); a redial starts the trial cap (2 min) and asks the `TrialJudge` every 2 s while cand sends data | `prefer.go:159`, `:368`, `redial.go:476`; suspect guard **new** (change 10) |
| N10 | `Proving{c, cand, p}` | `LinkClosed(cand)` or `DialFailed`, before the proof | — | `Steady{c}` | return: the round goes on to its next endpoint, or the next round waits, doubling 2 s → 60 s, ±25 % (from 60 s × 2^(strikes−1) after a strike); the endpoint is penalized (dial failed); redial: a no-better try (`failed`+1, the hour's cap, the gap) | `prefer.go:276`, `:283`, `redial.go:470` |
| N11 | `Proving{c, cand, p}` | `LinkClosed(c)` | — | cand up: `Steady{cand}`; else `Seeking` (cand closed) | cand up takes over at once; return: a young move from c's endpoint; redial: not a try (the hour's cap and the gap, `failed` unchanged). cand not up: closed (`not_needed`), then as N5 | `prefer.go:143`, `:237`, `redial.go:461` |
| N12 | `Trial{cand, fb, return or swap}` | the keep (30 s) ran out | — | `Steady{cand}` | fb retired (L12), or, in `hot` mode, kept as the standby if it is the endpoint the standby rule names now; the move stays young until the keep after it | `prefer.go:383`; the standby kept **new** (change 7) |
| N13 | `Trial{cand, fb, p}` | `LinkClosed(cand)` | fb open | `Steady{fb}` | **hand back**: fb carries again, no settle; return or swap: a strike on cand's endpoint; redial: a no-better try | `prefer.go:391` |
| N14 | `Trial{cand, fb, p}` | `LinkClosed(fb)` | cand open | `Steady{cand}` | return or swap: the move goes on, young; redial: not a try, counted in the hour's cap and setting the gap, `failed` unchanged | `prefer.go:386`, `redial.go:235` |
| N15 | `Trial{cand, fb, redial}` | `TrialBetter` | cand not suspect, else held until its answer | `Settling{cand, fb}` | the try is better (`failed` = 0) | `prefer.go:410`; guard **new** (change 10) |
| N16 | `Trial{cand, fb, redial}` | `TrialNoBetter` | as N15 | `Settling{fb, cand}` | fb carries again (`promote(fb, cand)`); a no-better try | `prefer.go:419` |
| N17 | `Trial{cand, fb, redial}` | the trial cap (2 min) ran out, `TrialUndecided` | — | `Settling{cand, fb}` | cand keeps the traffic; the try counts no better (`failed`+1) | `prefer.go:402` |
| N18 | `Settling{w, l}` | settled: the far end seen sending on w, none of its packets on l for max(2 × w's RTT, 50 ms) since, l's lanes drained; or the keep (30 s) since the move ran out | w open (checked first, before the keep: TP-303 round 3's fix) | `Steady{w}` | l retired (L12); the try recorded: the hour's cap, the gap, moved or kept | `prefer.go:457`, `:465`, `redial.go:487` |
| N19 | `Settling{w, l}` | `LinkClosed(w)` | l open | `Steady{l}` | **hand back**: l carries; a winner judged better that closed here makes the try no better | `prefer.go:412`, `:473` |
| N20 | `Settling{w, l}` | `LinkClosed(l)` | w open | `Steady{w}` | the try recorded as N18 | `prefer.go:471` |
| N21 | `Trial`, `Settling` | both links closed | — | `Seeking` | the try recorded (not a try if fb or l closed first); then as N5 | `prefer.go:152`, `:154` |
| N22 | any | the table dropped the neighbor or changed its endpoints, or the node stopped | — | ends | every link it dialed closed (`stopped`, no notice); the endpoint records survive in the node, by endpoint | `prefer.go:155`, `:400`, `link.go:862`; records **new** (change 8) |

**Make before break** is N9 → N12 or N9 → N15/N17 → N18: both ends send on the new link while the old one is open. **Hand-back** is N13, N16 and N19: the old link never closed, so the traffic returns with no redial; a dead candidate keeps the fallback, and never also counts as a death of the neighbor. **Settle** is N18's guard, as built. **One hand-over at a time** is the machine itself: N6–N8 start only from `Steady`.

**Guards for what moves underneath:**
- *A verdict while the carrier or candidate is suspect* (N7, N9, N15, N16): held until liveness answers or closes the link; liveness decides first.
- *A map change mid-hand-over:* any change to the neighbor's endpoint list ends the machine (N22) as today, closing the hand-over's links; a new machine starts from `Seeking` with the surviving endpoints' records. Reordering alone is a change: a hand-over chosen by the old order must not finish under the new one.
- *A hot standby consumed by a return* (N6b): the slot stays empty through the trial; N12 may keep the old carrier as the new standby; after a hand-back (N13) the return's endpoint carries a strike, so upkeep dials the next endpoint the standby rule names, after the keep.

### The pick and the derived roles

`pick()` stays what it is (`link.go:124`), a function from the neighbor's links and the far end's latest packet to the link to send on, with no hand-over state of its own. On the dialing end it reads the neighbor machine's carrier where today it reads `active`; the follower's per-packet choice during a trial is the pick's, not the machine's. The leader is the lower node id; the follower pins the link it promoted until the leader's packets come on it.

What the status calls a link's **role** is derived, never stored: `carrier` (the machine's carrier, or on the accepting end the pick's), `candidate` (proving or on trial), `fallback` (a trial's old carrier), `loser` (settling), `standby` (`hot`), `proof` (a cold proof), `accepted` (an accepted link the pick doesn't send on).

### The accepting end

The accepting end dials nothing and runs no neighbor machine: its links move by the far end's packets (the pick), close by the far end's notice, by liveness or by the transport. Its one rule of its own is **the shadow rule, as built** (`redial.go:527`): once the newest accepted link of a transport has been up 3.5 min, keep the neighbor's active link of that transport if it is open and up, else the newest, and retire every other accepted link of that transport. A hot standby on another transport is unaffected; one on the same transport can't exist (the standby rule picks another transport).

The 3.5 minutes are the dialer's trial cap (2 min) plus the keep (30 s) plus a minute. Today they are derived in path from the dialer's private constants (`redial.go:41`); they move to one shared place, read by the dialing end's trial and keep and by the accepting end's shadow rule, so the two can't drift apart (H2b).

## Policy

One policy per dialed neighbor decides the neighbor machine's voluntary events (N6–N8) and the waits of its forced ones (N2, N5). It replaces `hold`, `prefer`, `redialLossy` and the dial loop's own decisions; the dial loop becomes the executor of L1. Four actions:

| Action | What | When | Bounds |
|---|---|---|---|
| **redial** | a fresh connection to the same endpoint and transport, proved, then a trial judged by the transport's `TrialJudge` (N7) | the carrier is `degraded` and `redial.on_degraded` is on (for `udp`, also its own switch) | TP-303's ladder as built: the gap 2 min after a try, doubled per no-better try in a row, 1 h after three, ±25 %; at most 4 tries started an hour. **Every try counts in the hour's cap and sets the gap wait**; a not-a-try (the old link closed first) leaves `failed` as it was; a no-better or unjudged try advances it; only a better one resets it (`redial.go:235`). Half-baseline judging, the skipped first window and the minute-old window discarded stay `reality`'s, inside its judge |
| **swap** | the traffic to another endpoint or transport | forced: the carrier closed: to an up hot standby at once (N4), else `Seeking` (N5); voluntary (N8): the carrier's endpoint is uniformly degraded and `swap_on_degraded` is on: to the first endpoint of another transport under no penalty, proved, on trial for the keep | a voluntary swap is the action at the uniform mark (below), so at most one per mark, an hour |
| **return** | the traffic back to an earlier endpoint of another transport (TP-300's return, N6) | the carrier is on endpoint i > 0 and `return_to_preferred` is on | TP-300's ladder as built: proof rounds 2 s doubling to 60 s, ±25 %; a move that dies within 30 s is a strike, the next round waits 60 s doubled per strike to 16 min |
| **give up** | the wait before the next dial in `Seeking` | a dial failed, or the carrier closed with nothing to take over | 250 ms doubling to 5 s, now ±25 %; plus the **short-lived ladder**: a link that closes within 5 min of coming up is short-lived; from the second in a row, the next dial waits 5 s doubled per short-lived link in a row, up to 5 min, ±25 %. A link that lives 5 min clears the streak; so does a local network change (the platform's network-change event, new in H3b): a phone moving between networks kills its links young, and that is no censor's doing |

**Order when several apply:** a forced swap first; then a return, if one is eligible (it leaves a degraded fallback and reaches the preferred endpoint in one move); then a redial; then a voluntary swap. **A redial never stops a return's proof:** while an earlier endpoint of another transport is under no penalty, a degraded carrier starts or finishes the return first (N7's guard and the `Proving` row), and a redial follows only if the return fails and the carrier is still degraded. This is today's overlap fixed (`prefer.go:182`).

**Hysteresis and dwell.**
- A voluntary move needs its target up for the proof (3 s), not `down`, and the source not suspect.
- No voluntary move within 30 s (the keep) of the last move (N6's guard; new); forced swaps aren't held back.
- A link moved away from stays as the fallback for the keep or the trial: a move that goes wrong costs a hand-back, not a dead link.
- `degraded` itself carries the transport's hysteresis: two windows in a row on `reality` and `udp`, cleared by a window under the threshold.
- No voluntary move while the carrier is suspect: liveness decides first.
- Hop failover (20 s, `select.go`) stays as it is: it chooses among neighbors; this policy among one neighbor's links.

**Uniform degradation.** The third redial try in a row judged no better marks the endpoint **uniformly degraded** for an hour (today's "one an hour after three"): no redial of it in that hour. With `swap_on_degraded`, the swap (N8) is the action at that mark, at once, not a fourth try an hour later. A return never targets an endpoint so marked, which stops a return → degraded → swap → return loop.

**Order of preference.** The map's endpoint order, filtered by each endpoint's **penalties**: a recent dial failure (until a dial to it succeeds), a strike (the return ladder's wait), uniformly degraded (an hour), a failed proof, cold or a return's (until its next proof). A death dials the first endpoint under no penalty, then the penalized ones in the map's order, so a known-bad endpoint costs no dial timeout while a good one exists; if every one is penalized, the map's order. Penalties live per neighbor, **keyed by the endpoint itself** (transport, address, credential), so a map edit that keeps an endpoint keeps its record and its caps (today a map change that redials starts every ladder over).

**Short-lived deaths and roaming.** A death counts toward the streak unless a local network change came between the link's first answer and its close. The review also proposed counting a death only when liveness's last answer came more than T before it (a death by silence, not by a notice or a transport error); this note doesn't adopt it, because a censor that resets each connection after a few seconds kills by transport error with a fresh answer, and would escape the ladder, reopening today's unbounded churn (open question 13).

### What maps where

| Today | Becomes |
|---|---|
| `startDial`'s loop (`link.go:849–897`) | `Seeking` (N1, N2) and the executor of L1 |
| `hold` (`prefer.go:118`) | `Steady` and its events (N4–N8) |
| `prefer`, `tryPreferred` (`prefer.go:266`, `:291`) | `Proving` for a return (N6, N9, N10), and the cold proof |
| `returns.strikes`, `firstWait`, `moved` (`prefer.go:46–67`) | the return ladder, in the endpoint's penalties |
| `preferRun.orphaned` (`prefer.go:237`) | N11 |
| `handOver` without a judge (`prefer.go:368`) | `Trial{…, return}`: N12, N13, N14 |
| `handOver` with a judge, `judge` (`prefer.go:368`, `redial.go:364–434`) | `Trial{…, redial}`: N13–N17, with `TrialJudge` as the judge |
| `settle`, `settled` (`prefer.go:427`, `:446`) | `Settling`: N18–N20 |
| `lossWatch`, `lossMeter` (`redial.go:145–167`, `:310–356`) | `reality`'s `Health` |
| `shouldTry` (`redial.go:202`) | split: two lossy windows → `reality`'s `degraded`; the gap and the cap → the redial ladder (N7's guard) |
| `redials` (`redial.go:184–266`) | the redial ladder, numbers and counting unchanged |
| `redialLossy` (`redial.go:442`) | N7 → N9 → `Trial{…, redial}` |
| `retireShadows` (`redial.go:527`) | unchanged; its bound moves to the shared place |
| liveness's dead, then a redial from endpoint 0 (`liveness.go:312`, `link.go:864`) | L9, then N4 or N5 |
| `nb.active` set by `promote` (`link.go:86`) | the neighbor machine's carrier; `pick()` reads it |
| the MTU follower (`mtu.go:52`) | unchanged: it follows the carrier |
| Failover's hold-down (`select.go:83`) | unchanged |

### What changes behaviour

Each change lands in its own ticket ([Migration](#migration-plan)); until then the code behaves as today.

1. **The dial loop's waits are jittered** ±25 % (today a fixed 250 ms → 5 s; a blocked device dials on a ~11 s beat). H3b.
2. **Links that die young in a row back off** (the short-lived ladder; today a fresh dial after every death, forever). H3b.
3. **A death skips penalized endpoints** (today endpoint 0 first, at the cost of its dial timeout if blocked). H3c.
4. **A degraded carrier on a fallback returns before it redials,** and a redial never stops a return's proof (today the redial stops it, `prefer.go:182`). H3d.
5. **`udp` links can be `degraded`** (missed frames, expired probes) **and redialed** within the same ladder, behind `udp`'s own switch, off until a lab proves it: a fresh socket is a fresh 5-tuple, which escapes per-flow throttling as it does for TCP. H3e.
6. **A transport's `down` closes a suspect link early** (`udp`'s refusals; `reality`'s stall), instead of at T. A `down` on an answered link changes nothing. H3f.
7. **`hot` and `cold`:** a death swaps to a hot standby with no dial, or dials the endpoint a cold proof found good; a hot standby is a return's candidate, and an old carrier can stay on as the standby. With `off`, as today but for 3. H4.
8. **Penalties and ladders survive a map change that keeps the endpoint.** H3c.
9. **30 s between voluntary moves** (today a redial can start seconds after a return's move). H3d.
10. **No verdict acts on a suspect link** (today a lossy suspect link can start a redial, and a suspect candidate can be judged). H3d.

Unchanged: liveness's rules and bounds; TP-303's threshold, windows, judge, waits, cap and counting; TP-300's proof, keep, strikes and rounds; the pick; the shadow rule; hop failover; the MTU follower.

## Configuration

Every knob the model needs. **Where each lives (map per link, space policy, node, built-in) is to be settled by the configuration revision** (a separate note); the column says what this note suggests. Names follow the revision's nesting (`redial.on_degraded`, not `redial_on_degraded`).

Each knob has a **class**:
- a **limit** bounds what a lower level may set: a lower level may only narrow it, in the direction the table names, the one that adds no traffic, tell or held connection (configuration.md's narrowing);
- a **value** is a plain setting at one level, with nothing to narrow: an operator's fact about the machine, or a built-in.

| Knob | Values, bounds | Default | Class (narrower is) | Suggested level |
|---|---|---|---|---|
| `standby` | `off`, `cold`, `hot` | `off` | limit (`off` < `cold` < `hot`) | node, a ceiling; the map narrows per link; servers opt into `hot` |
| `return_to_preferred` | true, false | true | limit (false) | node; the config revision proposes space policy, the node narrowing |
| `redial.on_degraded` (today `redial_on_loss`) | true, false | true | limit (false) | as above |
| `redial.min_wait` | 10 s to 1 h | 2 min | limit (longer) | as above |
| `redial.max_per_hour` | 1 to 60 | 4 | limit (lower) | as above |
| `swap_on_degraded` | true, false | false | limit (false) | as above |
| `udp`'s redial switch (`transports.udp.redial_on_degraded`, new) | true, false | false until H3e's lab, then the owner decides | limit (false) | as above, in `udp`'s section |
| `reality` loss threshold (today `redial_loss_threshold`; `loss_threshold_percent`) | 0.5 to 50 % | 4 % | limit (higher) | `reality`'s section |
| `reality` connect timeout (today `connect_timeout`) | 500 ms to under the dial timeout | 2 s | value | node, `reality`'s section |
| cold proof period | 1 min to 24 h | 15 min ±25 % (11.25–18.75 min) | value | built-in |
| `reality` window, sample, window age | 512 KiB, 2 s, 1 min | as built | value | built-in |
| `reality` stall | max(2 s, 4 × srtt) | as stated | value | built-in (derived) |
| `udp` missed frames | 4 % over two windows of ≥ 1,000 frames; 2 of 8 probes idle | as stated | value | built-in |
| `udp` refused | 3 within 2 s | as stated | value | built-in |
| proof | 3 s | as built | value | built-in |
| keep (fallback kept, young window, dwell) | 30 s | as built | value | built-in |
| trial cap | 2 min | as built | value | built-in, in the shared place with the shadow bound (both ends read it) |
| shadow bound | trial cap + keep + 1 min (3.5 min) | as built | value | built-in, shared |
| return rounds, strike cap | 2 s–60 s, 16 min | as built | value | built-in |
| uniform degradation | 3 tries, 1 h | as built | value | built-in |
| give up | 250 ms–5 s | as built, now ±25 % | value | built-in |
| short-lived ladder | 5 min to count as long-lived; waits 5 s → 5 min | as stated | value | built-in |
| dial timeout | 6 s | as built | value | built-in |
| standby idle range | the transport's (8–24 s, 5–14 s) | as built | value | built-in (open question 8) |
| hop hold-down | 20 s | as built | value | built-in |

**TP-303's five keys.** `redial_on_loss` becomes `redial.on_degraded`, which redials on a transport's `degraded`; that keeps `reality`'s behaviour exactly (its `degraded` is TP-303's two lossy windows), and `udp` redials only once its own switch is on (H3e). `redial_loss_threshold` and `connect_timeout` become `reality`'s own options; `redial_min_wait` and `redial_max_per_hour` become the redial ladder's, unchanged. Names, aliases for files that carry the old keys (an unknown key is an error, so a rename breaks them both ways) and the level are the configuration revision's to decide; this note recommends accepting the old names for one release.

## Status and API

`LinkStatus` and the local API's `Link` gain:
- `state`: the link machine's state (`dialing`, `proving`, `up`, `closing`);
- `role`: the derived role (`carrier`, `candidate`, `fallback`, `loser`, `standby`, `proof`, `accepted`);
- `liveness`: `answered` or `suspect`;
- `health`: the combined state, its reason (path's `dead`, or the transport's, marked `unconfirmed` for a `down` on an answered link), and since when;
- `metrics`: the transport's raw numbers, by name, value and unit (`resent_share`, `srtt`, `unsent_bytes` on `reality`; `missed_frames`, `probes_expired`, `refused`, `too_long` on `udp`).

Today's `resent_share` stays and mirrors the metric.

`NeighborStatus` and `Neighbor` gain the policy:
- the neighbor machine's state, and the standby mode;
- the last action (redial, swap, return, hand back, give up), its reason (the health reason that caused it), when, and how it ended;
- per action, tried, moved and kept (today's three redial counters are the redial row), strikes for returns, and the short-lived streak;
- the time before which each ladder starts nothing;
- each endpoint's penalties.

These are added fields: no `schema_version` bump (api-overview-reference: "An added field doesn't bump it").

`thinkpol status` shows each link's role and health, and one line for the policy's last action when there was one:

```
neighbors:
  2f6c8a01d4e9b730	up 2h13m	rtt 41ms	steady	reality (dialed carrier healthy), udp (dialed standby healthy)
	last: redial 14:02 (degraded: resent_share 5.8%) moved; redials 3 (moved 1, kept 2), next after 14:31
```

A degraded or suspect link shows it in place of `healthy`, with its reason; an unconfirmed `down` shows as `refused (unconfirmed)`.

## Risks

| Row | Change |
|---|---|
| RR71 (changed) | In `cold` mode, each backup endpoint is dialed every 11.25–18.75 min while the carrier is healthy, not only while on a fallback: a censor sees the device reach for each endpoint of the map, a blocked one included, about four times an hour, each held 3 s. `off` (the default) keeps today's row; `return_to_preferred` false stops the returns' attempts too, the choice RR71 left to the owner |
| RR73 (changed) | Redials follow a transport's `degraded`; with `udp`'s switch on, `udp` links redial too (a new source port, the old socket idle beside it during the trial); with `swap_on_degraded`, the third no-better try ends in a transport switch, which a censor sees as the device's traffic moving from one connection to another of a different kind |
| RR74 (new) | **A hot standby is held open.** Two connections of the device to one node for the link's life, one silent but for its idle exchange; on a phone, about twice the radio wake-ups when idle and about 270 KB an hour on `reality` (100 KB on `udp`) per standby; the standby's exchange is a second idle rhythm (RR65) tied to the carrier by its endpoint. Why accepted: opt-in, by configuration; the default is `off` |
| RR75 (new) | **Idle links beside the active one for a credential holder.** The shadow rule keeps one accepted link per transport: a holder of a neighbor's transport credential can keep one idle link of each transport the node's inbound map lists for that neighbor, using a connection and memory on the server; it can't take the server's send path while the device's own packets keep coming on the active link (the pick follows the far end's latest packet, so a holder that sends can draw it, as today with two transports). Not new in kind: true of today's shadow rule; `hot` standby makes such a link look ordinary. Why accepted: bounded by the transports listed per neighbor, and the credential is the device's |
| RR76 (new) | **Churn a censor can still cause.** One that kills each connection sooner than 5 minutes after it comes up gets dials 5 s, 10 s, … up to 5 min apart, spread. **The cliff:** one that lets each connection live just over 5 minutes clears the streak each time, and gets one new connection per ~5 minutes, forever, each redialed at once (250 ms). A local network change also clears it, so a censor that can make the device see one (rare: it would have to drop the device's own link) resets it too. Today: a fresh dial after every death, with no bound (a fix, not a new leak; recorded so the bound is written down) |
| RR77 (new) | **A forged refusal can shorten a death already under way.** A transport's `down` closes a link only while liveness has it suspect (L10); while it is answered, `down` changes nothing (L11). So a forger of ICMP errors (or anyone who can stall a TCP stream) can't end a working link, but can turn a transient suspect, one that would have answered within T, into a close and a redial. Why accepted: it needs an on-path attacker already dropping the link's packets, who could kill it anyway |

## Migration plan

Each ticket keeps master working: the defaults equal today's behaviour until the ticket that changes it, and that ticket says so. H1a, H1b, H2a and H2b change no behaviour; each H3 ticket changes one numbered behaviour; H3–H4 need the configuration revision to have landed (their knobs' names and levels).

| Ticket | Size | Depends on | What | Proved by |
|---|---|---|---|---|
| **H1a** `reality` judges itself | S | — | `HealthChecker` and `TrialJudge` on `reality`: TP-303's meter, run and judge move out of path into `reality`, behind the interface; path's redial asks them. A pure refactor: the trigger is still two lossy windows | TP-303's unit tests unchanged, now against `reality`'s check; mutations of the threshold, the skipped window, the half-baseline; lab: TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn |
| **H1b** trackers, the view and status | M | H1a | `PathView` (missed frames from the far end's seq, expired probes), a tracker per link, `udp`'s mapping, `reality`'s stall (after TP-305), the link status fields. No behaviour change: the policy still acts only on `reality`'s loss windows; the stall and `udp`'s states are shown, not acted on | unit: each transport's mapping as table tests, with a mutation per threshold; the view's counters under reordering and the eight-probe window; lab: the send-queue labs, a `udp` link under netem loss shows `degraded` and isn't redialed |
| **H2a** one clock | M | H1a | every timer of the dial loop, prefer, the loss watch, the judge and settle on the node's injectable clock. No structural change | TP-300's and TP-303's path tests drop their real-time waits and pass on the fake clock; the race tests of TP-303 rounds 2–3 rerun under `-race` |
| **H2b** the two machines | L | H1b, H2a | the link machine and the neighbor machine as explicit tables driving today's code; `pick()` reads the carrier; derived roles and machine states in the status; the shadow bound and the trial cap in one shared place. No behaviour change | unit: every row of both tables, and every refused event (an event a state doesn't take), on the fake clock; TP-300's and TP-303's tests unchanged; lab: TestALinkReturnsToRealityAfterFallingBackToUDP, TestLinksUnderTraffic, TestALossyConnectionOlderThanTheShadowBoundMoves |
| **H3a** the policy skeleton | M | H2b, the config revision | one policy per dialed neighbor deciding N6–N8 and the waits of N2 and N5, with today's rules exactly; TP-303's keys under their new names, old names accepted | the H2b suite unchanged; the policy's decisions as table tests |
| **H3b** jitter and the short-lived ladder | S | H3a | changes 1 and 2, with the network-change reset | unit: the waits' spread; the ladder's growth, its clearing at 5 min and at a network change; lab, new: a censor that kills every connection 5 s after it comes up (dials bounded by the ladder) |
| **H3c** penalties by endpoint | M | H3a | changes 3 and 8 | unit: a death skips a penalized endpoint; records across a map edit that keeps, reorders or drops the endpoint; lab, new: the primary blackholed after the link died (the fallback up with no dial timeout) |
| **H3d** return before redial | S | H3a | changes 4, 9 and 10 | unit: a degraded carrier on a fallback proves the return first; a redial waits for `Steady`; the dwell; no verdict on a suspect link; lab: TP-300's and TP-303's labs, plus a lossy fallback that returns |
| **H3e** `udp` redial | M | H3a, H1b | `udp`'s `TrialJudge` (the half-baseline rule on its missed-frame share) and its switch, off; change 5 | unit: the judge's cases as `reality`'s; lab, new: a `udp` link under per-flow loss redials and moves, under uniform loss stops after three; the owner decides the switch's default from it |
| **H3f** early close | S | H3a, H1b (TP-305 for `reality`'s stall) | change 6 | unit: a `down` closes only a suspect link; a `down` on an answered link changes nothing (the forged-ICMP case); lab: refusals from a closed far port close the link before T |
| **H4** standby modes | M | H3c, the config revision | `standby` `off`, `cold`, `hot`; standby upkeep; N4, N6b, N12's kept standby; change 7 | unit: each mode's rows; a hot standby consumed by a return and replaced; lab, new: `hot` fails over within the busy bound with no dial; `cold` proofs spread; the idle matrix with a hot standby beside an idle link passes the steady-exchange check |
| **H5** voluntary swap | S | H4 | `swap_on_degraded` (N8), after lab evidence that a lossy `reality` endpoint does better on `udp` | lab: uniform loss on `reality` swaps at the third no-better try and doesn't swing back within the hour |

**TP-304 and TP-305** change `reality`'s write path and socket below the link, not its health. TP-305's `TCP_NOTSENT_LOWAT` bounds the unsent bytes `reality`'s stall rule reads, and with it the RR65 false death the stall rule could later veto (open question 6): H1b takes the stall rule only after TP-305, and H3f acts on it only after both. TP-304's coalescing changes records per packet, not the bytes `TCP_INFO` counts, so the loss windows are unaffected; the two only meet in `reality/link.go`, a merge. Both reuse the send-queue labs, which H1b re-runs.

## Open questions for the owner

1. **Standby default:** one built-in default, `off`, with servers opting into `hot` by configuration? *Recommended: yes.* `off` is today's behaviour and adds no tell or battery cost; a server gains a failover with no dial at the cost of one idle connection per neighbor.
2. **`cold` proof period:** 15 min ±25 % (11.25–18.75 min)? *Recommended: yes.* Shorter makes RR71's tell louder; longer makes the remembered result stale.
3. **`swap_on_degraded` default:** off until H5's lab shows another transport beats a uniformly lossy one? *Recommended: off.*
4. **A death's first dial:** the first endpoint under no penalty, or the endpoint that just died (it worked seconds ago)? *Recommended: the first unpenalized,* as today's "first endpoint first" minus the known-bad ones, with failed proofs (cold and return) counting as penalties.
5. **The short-lived ladder:** 5 minutes to count as long-lived, waits 5 s → 5 min, cleared by a local network change? *Recommended: yes.* It bounds a kill-after-N-seconds censor at one dial per 5 minutes; the just-over-5-minutes cliff stays (RR76).
6. **Veto RR65's false death with `reality`'s acked progress** (a link whose stream still moves isn't closed at T)? *Recommended: not now.* TP-305 should shrink the backlog first; then measure whether it's still needed. A veto lets a middlebox that acks and drops hold a dead link longer.
7. **The trial question in the interface:** a separate, optional `TrialJudge` on the transport, with the baseline kept inside it, beside a pure `Health`? *Recommended: yes* (the reviews agreed on this shape). Without it the half-baseline judge (TP-303's fix for near-threshold churn) can't be kept.
8. **A hot standby's idle range:** the transport's own (8–24 s, 5–14 s), or longer for backups? *Recommended: the transport's.* A longer range would push a dead standby's discovery past the chains' 26 s warm-backup bound.
9. **`return_to_preferred` as a switch** (RR71's pending choice)? *Recommended: yes, default on;* its level is the configuration revision's.
10. **The ladders' lifetime:** per neighbor, keyed by endpoint (surviving a map edit that keeps the endpoint), instead of per dial loop? *Recommended: yes.* Otherwise an often-changing map resets the caps.
11. **Queue drops** stay shown and decide nothing? *Recommended: yes.* CoDel's drops are what a saturated link is supposed to do; acting on them would churn every busy link.
12. **`udp` redial:** behind its own switch, off, until H3e's lab shows a fresh socket helps? *Recommended: yes.* Today no `udp` link is ever redialed for loss; turning it on changes what a censor sees (RR73).
13. **Which young deaths count:** every death without a local network change between the first answer and the close, or only deaths by silence (the last answer more than T before the close)? *Recommended: every death.* Counting only silence lets a censor that resets connections escape the ladder.
14. **A return's old carrier as the hot standby** (N12), instead of retiring it and dialing a new one? *Recommended: yes.* It saves a connection and a dial at the moment the censor is watching the move; the standby rule already names that endpoint in the common two-transport map.
