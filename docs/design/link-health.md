# thinkpol-vpn — Link health and the link lifecycle

How a node judges each of its links and decides their fate: one health report per link, two explicit state machines (one per link, one per dialed neighbor for hand-overs), one policy per dialed neighbor. **Proposal (2026-12-02, revised after two reviews), awaiting the owner's approval;** nothing here is built. It rebuilds what [path-liveness](path-liveness.md) (TP-080), TP-300 (return to the preferred endpoint) and TP-303 (loss-driven redial) built as separate machines, and keeps their rules and numbers unless a change is named. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

**What changes for the owner**
1. **Redial on a health report.** Every reason a link is replaced today (silence, a lossy outer connection, a fallback endpoint) becomes a health report or a policy rule fed by one; the dial loop only executes what the policy asks.
2. **One shared health shape.** Each transport judges its own internals and reports `healthy`, `degraded` or `down`, with an optional reason; `unknown` is the zero value, before anything is judged. Path and the policy act on that state alone; raw numbers reach the status and logs, never a decision. The one comparison a state can't carry (TP-303's "is the new connection clearly cleaner") is a second, optional question a transport answers about two of its links.
3. **Every link is tracked in the background:** the carrier from its traffic, backups from liveness alone.
4. **Standby modes `hot`, `cold` and `off`.** The effective default is `off`, today's behaviour; a server's operator or a device's member opts in by configuration.
5. **Two state machines,** written down state by state: a link's life (`Dialing`, `Proving`, `Up`, `Closing`, `Closed`) on both ends, and a dialed neighbor's hand-overs (`Seeking`, `Steady`, `Proving`, `Trial`, `Settling`). Which link is "active", "fallback" or "standby" is derived from them, for the status.
6. **Behaviour changes,** each a fix of today's code or opt-in, each in its own ticket: the dial loop's waits are jittered; links that die young in a row back off; a death skips endpoints known bad; a degraded link on a fallback finishes its return before it redials; `udp` links can be redialed (off until a lab proves it); a transport's `down` closes a suspect link early; a `hot` standby takes over at once. Listed in [Policy](#what-changes-behaviour).
7. **Configuration:** the knobs are listed with defaults, bounds, a class and the place the configuration revision (a separate note) gives each.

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
| `reality` | `TCP_INFO` (Linux), `TCP_CONNECTION_INFO` (macOS): bytes sent, resent, acked, unsent, the kernel's srtt; none on Windows yet | its run holds two windows of 512 KiB in a row that resent the threshold (4 %) or more, as TP-303 judges them (read while the link sends data; a window older than a minute starts over); the run clears at a window under the threshold, and when a trial of the link starts; its baseline stays (below) | unsent data, and no byte acked for max(2 s, 4 × the kernel's srtt): the stream is stalled | resent share, kernel srtt, unsent bytes |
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

// LinkRef names one of a transport's links to the transport itself:
// opaque to path, drawn from a counter and never reused for the
// transport's lifetime, so a ref of a closed link names no other.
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
	// The transport drops a trial's state when either link closes.
	JudgeTrial(old, cand LinkRef, v PathView) TrialVerdict
}
```

(`Unknown` is taken in package `transport` by the packet router's `Verdict`, hence `HealthUnknown`.)

- **A report is a verdict, with raw numbers beside it for people.** The state is the contract; the reason and the metrics are display.
- **No "ok" flag:** a link not yet judged answers `HealthUnknown`, which the policy never acts on.
- **The trial question stays out of `Health`.** A pure state can't carry TP-303's judge: a candidate under 4 % but above half the baseline must not read as simply `healthy`, and the baseline is the old link's, which the candidate's own `Health` doesn't know. So the comparison is a separate, optional question on the `Transport`, about two `LinkRef`s, with the baseline kept inside the transport. `reality` answers it as TP-303's judge does: it skips the candidate's first window, then decides on the mean of the next two, `TrialBetter` if under the threshold and at most half the baseline. **The baseline is kept per link:** the mean of the last two windows of the lossy run that made the link `degraded` (what `redials.baseline` reads today, `redial.go:224`). A clean window clears the run, and with it `degraded`, but not the baseline; the next lossy run replaces it. A trial captures old's baseline when it starts. While a redial's candidate is dialing and proving, path doesn't read the carrier's `Health` (today's hold loop doesn't read the loss watch during a try, `prefer.go:174`; liveness runs on), so the baseline the trial captures is the one of the run that started the try, as today. Path's trial cap (2 min) ends a trial still `TrialUndecided`: it counts no better (M5, below).
- **How path reaches the judge.** Path holds an `Endpoint`'s `Dialer`, not its `Transport` (`registry.go:31`). `Endpoint` gains `Judge transport.TrialJudge`, filled where the table is built (`pathEndpoint`, `internal/dataplane/paths.go:142`) from the registry's `Transport` if it implements `TrialJudge`; nil means the endpoint's links are never redialed.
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
| `cold` | nothing open; each backup endpoint proved by a dial every 11.25–18.75 min (15 min ±25 %), kept for the proof (3 s), closed; the result remembered as the endpoint's `unreachable` penalty or its absence | the busy bound, then a dial of the first endpoint without `unreachable` (no dial timeout spent on a known-bad one): one round trip to connect and two for the hello on `reality` | a dial per backup per 15 min on average, while the carrier is healthy too: about 8 KB each on `reality` (TLS handshake), 4 an hour per backup; RR71's tell, now also while on the preferred endpoint (changed RR71) |
| `off` | nothing kept, nothing proved | the busy bound, then dials in the order of preference, `unreachable` endpoints last (behaviour change 3); each unreachable endpoint not yet known bad costs up to the 6 s dial timeout | none beyond today's |

**Default:** the effective default is `off` on servers and devices alike: today's behaviour, no tell, no battery. A server's operator opts into `hot` by its ceiling (`links.max_standby`): server-to-server links aren't on battery, already hold many connections, and the chains' bounds assume a warm backup (path-liveness, "Chains"). On a device the member chooses, within any ceiling the operator sets: `cold` for a faster failover at the cost of an occasional dial. How the levels combine is under [Configuration](#configuration).

Returns to the preferred endpoint (TP-300) are not a standby: they run in every mode, as today, and can be turned off on their own (`return_to_preferred`). In `hot` mode a standby up on the return's target is the return's candidate, with no dial (N6b).

**Standby upkeep** runs only in `Steady`, and is bounded by the same ladders as `Seeking`, so a standby can't bring back the churn the short-lived ladder removes:
- a missing hot standby is dialed once the carrier has been steady for max(the keep (30 s), the short-lived ladder's current wait);
- a standby that closes within 5 min of coming up counts in the short-lived streak, as a carrier does (a censor that kills every connection young then sees the standby redialed 5 s, 10 s, … up to 5 min apart, not every 30 s);
- after a standby dial that fails, or a link that closes before the proof, the next waits 30 s doubled per failure in a row, up to 16 min, ±25 %; a standby up for the proof clears the count;
- a standby that turns `degraded`, or that liveness closes, is replaced the same way;
- a cold proof due while the neighbor is in a hand-over waits for `Steady`.

A standby's link machine is the ordinary one; it isn't a state of the neighbor machine.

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
| L1 | — | the neighbor machine asks for a link (N1, N6, N7, N8, N10a, standby upkeep, a cold proof) | — | `Dialing` | dial with the dial timeout (6 s) | D | `link.go:857`, `prefer.go:292` |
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
| L12 | `Up` | retired: the neighbor machine (N12, N18, standby upkeep replacing a degraded standby) or the shadow rule | — | `Closing` (`retired`, `shadow`, `not_needed`) | close notice | both | `liveness.go:429` retire |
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

Beside the state, the machine keeps: the standby link (`hot`) and its upkeep's failures in a row; the young move (`movedAt`, `from`); the ladders: the give-up backoff, the short-lived streak, the return's strikes, the redial's `failed`, `notBefore` and tries this hour; and the endpoint records.

**Strikes stay one counter per neighbor, as today** (one `returns` per dial loop, `prefer.go:46–67`). A return (or swap) whose moved link dies within the young window (10 × the proof, 30 s), or whose candidate hands back (`prefer.go:167`), adds a strike; only a moved link that dies older clears them (`returns.moved`, `prefer.go:60`). They delay every return round, whatever its target: the first round after a strike waits 60 s × 2^(strikes−1), up to 16 min (`firstWait`, `prefer.go:51`). They skip no endpoint.

**Endpoint records (new, H3c).** Per neighbor, keyed by the endpoint itself (transport, address, credential), so a map edit that keeps an endpoint keeps its record. Two penalties, and nothing else in them:

| Penalty | Set when | Cleared when | What it changes |
|---|---|---|---|
| `unreachable` | a dial to the endpoint fails, or a link to it closes before it has been up for the proof (3 s): `Seeking`'s dial (N2, N5), a return's or swap's candidate (N10a, N10b), a standby or cold proof | a link to it stays up for the proof | dialed after every endpoint without it, in `Seeking` (N1) and on a `cold` failover; a redial isn't held back for a return round aimed at it (N7). **It never stops a return round:** the round ladder bounds those dials, as today (`prefer.go:283`) |
| `uniform` | the third redial try in a row on it judged no better or unjudged | an hour later | no redial of it (today's hour's pause, `redial.go:256`); never a return's or swap's target |

**One serialized event loop.** The neighbor machine takes one event at a time from one queue; the link machines, the trackers, the timers and the trial judge only post to it. Events due at the same instant (one fake-clock step) are taken in a fixed order: `LinkClosed` first, then the other link events (`LinkUp`, `DialFailed`), then timers, then health and trial verdicts. So a link that has closed is never moved to, kept or judged in the instant it closed, and a run on the fake clock is reproducible. This generalizes TP-303 round 3's fix, settle looking at the winner's close before the keep's deadline (`prefer.go:457`).

**The first up link** below means: among the neighbor's links that are up (a candidate, the hot standby, a cold proof's link), the first in the map's endpoint order.

```mermaid
stateDiagram-v2
    [*] --> Seeking: N0 started
    Seeking --> Seeking: N1 wait over, dial / N2 its dial failed or closed before up
    Seeking --> Steady: N3 its dial came up / N3b another link came up
    Steady --> Steady: N4 carrier closed, another link up
    Steady --> Seeking: N5 carrier closed, none up
    Steady --> Proving: N6 return round due / N7 redial / N8 swap
    Steady --> Trial: N6b return, the hot standby is the candidate
    Proving --> Proving: N10a candidate failed, the round's next target
    Proving --> Trial: N9 candidate up for the proof
    Proving --> Steady: N10b candidate failed, nothing left to try / N11 carrier closed, a link up
    Proving --> Seeking: N11 carrier closed, none up
    Trial --> Steady: N12 keep ran out / N13 candidate closed, hand back / N14 fallback closed
    Trial --> Settling: N15 better / N16 no better / N17 trial cap, unjudged
    Trial --> Steady: N21 both closed, another link up
    Trial --> Seeking: N21 both closed, none up
    Settling --> Steady: N18 settled or keep / N19 winner closed, hand back / N20 loser closed
    Settling --> Steady: N21 both closed, another link up
    Settling --> Seeking: N21 both closed, none up
    Seeking --> [*]: N22 stopped
    Steady --> [*]: N22 stopped
    Proving --> [*]: N22 stopped
    Trial --> [*]: N22 stopped
    Settling --> [*]: N22 stopped
```

| # | From | Event | Guard | To | Action | Today |
|---|---|---|---|---|---|---|
| N0 | — | the table names a dialed neighbor | — | `Seeking` | the endpoint records are looked up by endpoint, so a kept endpoint keeps them | `link.go:849`; records **new** (change 8) |
| N1 | `Seeking` | the give-up wait is over | — | `Seeking` | dial the next endpoint in the order of preference (L1): those without `unreachable` first | `link.go:856`; the order **new** (change 3) |
| N2 | `Seeking` | its dial's `DialFailed`, or `LinkClosed` of its dial before `LinkUp`, for any reason (never answered, the far end's notice, the transport) | — | `Seeking` | the endpoint `unreachable`; the next endpoint; the wait doubles, 250 ms → 5 s, ±25 % | `prefer.go:121`, `link.go:867`, `:884`, `:892`; jitter **new** (change 1), penalty **new** (change 3) |
| N3 | `Seeking` | `LinkUp(l)` of its dial | — | `Steady{l}` | l carries (`promote`, a follower pins it); once l has been up for the proof, its endpoint's `unreachable` clears | `prefer.go:120`; the clearing **new** (change 3) |
| N3b | `Seeking` | `LinkUp(l)` of another of the neighbor's links: a hot standby or cold proof dialed before the carrier closed | — | `Steady{l}` | l carries; `Seeking`'s own dial, if any, closed (`not_needed`) | **new** (change 7) |
| N4 | `Steady{c}` | `LinkClosed(c)` | another of the neighbor's links is up | `Steady{the first up link}` | it carries, no dial; c counts in the short-lived streak; a young move: a strike; upkeep replaces the standby (above) | **new** (change 7) |
| N5 | `Steady{c}` | `LinkClosed(c)` | no other link up | `Seeking` | a young move (c took over in a return or swap within 10 × the proof, 30 s): a strike, and the fallback's endpoint first; a moved link older than that clears the strikes; otherwise the first endpoint without `unreachable`. c's endpoint `unreachable` if c lived under the proof. The wait: the give-up's base (250 ms), or the short-lived ladder's | `prefer.go:151`, `:154`, `link.go:866`; the skip **new** (change 3), the ladder **new** (change 2) |
| N6 | `Steady{c}` | the return round's wait is over | `return_to_preferred`; c on endpoint i > 0 with earlier endpoints of another transport; c not suspect; 30 s since the last move | `Proving{c, cand@j, return}`, j the round's first target not `uniform` | dial j (L1). The round's wait: 2 s, or 60 s × 2^(strikes−1) up to 16 min after a strike; then doubling to 60 s; ±25 % | `prefer.go:266`, `:275`; suspect and dwell **new** (changes 9, 10), the `uniform` skip **new** (change 3) |
| N6b | `Steady{c}` | as N6 | as N6; the hot standby s is on j and up for the proof | `Trial{s, c, return}` | as N9, with no dial; the standby slot is empty until N12 | **new** (change 7) |
| N7 | `Steady{c}` | c's health turns `degraded`, or is still `degraded` when the redial's wait ends | `redial.on_degraded` (for `udp`, also its own switch); the endpoint has a `Judge`; c not suspect; c's endpoint not `uniform`; `notBefore` passed, under the hour's cap; 30 s since the last move; no return round due now at a target without `unreachable` (if one is, N6 takes the instant: a return first) | `Proving{c, cand@c's endpoint, redial}` | dial c's endpoint (L1); the try's start noted; c's `Health` not read until N9 or N10b (its baseline stays the try's) | `redial.go:202`, `prefer.go:174`; suspect, dwell and return-first **new** (changes 4, 9, 10) |
| N8 | `Steady{c}` | c's endpoint is marked `uniform` | `swap_on_degraded`; an endpoint of another transport with no penalty; c not suspect; 30 s since the last move | `Proving{c, cand, swap}` | dial it (L1) | **new** (H5) |
| — | `Proving{c, cand, p}` | c's health changes | — | (stays) | nothing: a return's or swap's proof finishes first, and a redial waits for `Steady`; a redial's try, once started, runs to its verdict whatever c does short of closing (N11), as today | today a redial stops a return's proof (`prefer.go:182`): change 4 |
| N9 | `Proving{c, cand, p}` | cand up for the proof (3 s) | cand not suspect, else held until its answer | `Trial{cand, c, p}` | cand's endpoint's `unreachable` clears; cand carries (`promote(cand, c)`): both ends send on it at once; a return or swap starts the keep (30 s); a redial starts the trial cap (2 min) and asks the `Judge` every 2 s while cand sends data | `prefer.go:159`, `:368`, `redial.go:476`; the suspect guard **new** (change 10) |
| N10a | `Proving{c, cand@j, return}` | `DialFailed`, or `LinkClosed(cand)` before the proof | the round has a further target j′ (not `uniform`) | `Proving{c, cand@j′, return}` | j `unreachable`; dial j′ (L1) | `prefer.go:275`; the penalty **new** (change 3) |
| N10b | `Proving{c, cand, p}` | as N10a | a return with no further target in the round; a redial or a swap | `Steady{c}` | return: cand's endpoint `unreachable`; the next round waits double the last, up to 60 s, ±25 %. Redial: a no-better try (`failed`+1, the hour's cap, the gap); no penalty (c's endpoint carries c). Swap: cand's endpoint `unreachable`; no other swap until the next `uniform` mark | `prefer.go:283`, `redial.go:470`; penalties **new** (change 3); swap **new** (H5) |
| N11 | `Proving{c, cand, p}` | `LinkClosed(c)` | — | the first up link (cand if up, a hot standby): `Steady{it}`; none: `Seeking` | it takes over at once; return: a young move from c's endpoint; redial: not a try (the hour's cap and the gap, `failed` unchanged). A cand not up is closed (`not_needed`); with no link up, then as N5 | `prefer.go:143`, `:237`, `redial.go:461`; the standby **new** (change 7) |
| N12 | `Trial{cand, fb, return or swap}` | the keep ran out: min(10 × the proof, 30 s) | — | `Steady{cand}` | fb retired (L12), or, in `hot` mode, kept as the standby if it is the endpoint the standby rule names now. The move counts young until 10 × the proof after it: at the defaults that ends with the keep, but the two are separate (`keepFallback` caps the keep at 30 s, `prefer.go:343`) | `prefer.go:383`; the standby kept **new** (change 7) |
| N13 | `Trial{cand, fb, p}` | `LinkClosed(cand)` | fb open | `Steady{fb}` | **hand back**: fb carries again, no settle; return or swap: a strike; redial: a no-better try | `prefer.go:391`, `:167` |
| N14 | `Trial{cand, fb, p}` | `LinkClosed(fb)` | cand open | `Steady{cand}` | return or swap: the move goes on, young; redial: not a try, counted in the hour's cap and setting the gap, `failed` unchanged | `prefer.go:386`, `redial.go:235` |
| N15 | `Trial{cand, fb, redial}` | `TrialBetter` | cand not suspect, else held until its answer | `Settling{cand, fb}` | the try is better (`failed` = 0) | `prefer.go:410`; guard **new** (change 10) |
| N16 | `Trial{cand, fb, redial}` | `TrialNoBetter` | as N15 | `Settling{fb, cand}` | fb carries again (`promote(fb, cand)`); a no-better try | `prefer.go:419` |
| N17 | `Trial{cand, fb, redial}` | the trial cap (2 min) ran out, `TrialUndecided` | — | `Settling{cand, fb}` | cand keeps the traffic; the try counts no better (`failed`+1) | `prefer.go:402` |
| N18 | `Settling{w, l}` | settled: the far end seen sending on w, none of its packets on l for max(2 × w's RTT, 50 ms) since, l's lanes drained; or the keep (30 s) since the move ran out | — (a `LinkClosed(w)` due in the same instant is taken first: N19) | `Steady{w}` | l retired (L12); the try recorded: the hour's cap, the gap, moved or kept | `prefer.go:457`, `:465`, `redial.go:487` |
| N19 | `Settling{w, l}` | `LinkClosed(w)` | l open | `Steady{l}` | **hand back**: l carries; a winner judged better that closed here makes the try no better | `prefer.go:412`, `:473` |
| N20 | `Settling{w, l}` | `LinkClosed(l)` | w open | `Steady{w}` | the try recorded as N18 | `prefer.go:471` |
| N21 | `Trial`, `Settling` | both links closed | — | the first up link (a hot standby): `Steady{it}`; none: `Seeking` | the try recorded (not a try if fb or l closed first); then as N4 or N5 | `prefer.go:152`, `:154`; the standby **new** (change 7) |
| N22 | any | the table dropped the neighbor or changed its endpoints, or the node stopped | — | ends | every link it dialed closed (`stopped`, no notice); the endpoint records survive in the node, by endpoint | `prefer.go:155`, `:400`, `link.go:862`; records **new** (change 8) |

**Make before break** is N9 → N12 or N9 → N15/N17 → N18: both ends send on the new link while the old one is open. **Hand-back** is N13, N16 and N19: the old link never closed, so the traffic returns with no redial; a dead candidate keeps the fallback, and never also counts as a death of the neighbor. **Settle** is N18's event, as built. **One hand-over at a time** is the machine itself: N6–N8 start only from `Steady`.

**Guards for what moves underneath:**
- *A verdict while the carrier or candidate is suspect* (N7, N9, N15, N16): held until liveness answers or closes the link; liveness decides first.
- *A map change mid-hand-over:* any change to the neighbor's endpoint list ends the machine (N22) as today, closing the hand-over's links; a new machine starts from `Seeking` with the surviving endpoints' records. Reordering alone is a change: a hand-over chosen by the old order must not finish under the new one.
- *A hot standby consumed by a return* (N6b): the slot stays empty through the trial; N12 may keep the old carrier as the new standby; after a hand-back (N13) the old carrier carries on, the strikes grow by one, and upkeep dials a new standby after max(the keep, the short-lived ladder's wait): the candidate closed young, so it counts in the streak.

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
| **swap** | the traffic to another endpoint or transport | forced: the carrier closed: to an up hot standby at once (N4), else `Seeking` (N5); voluntary (N8): the carrier's endpoint is uniformly degraded and `swap_on_degraded` is on: to the first endpoint of another transport with no penalty, proved, on trial for the keep | a voluntary swap is the action at the uniform mark (below), so at most one per mark, an hour |
| **return** | the traffic back to an earlier endpoint of another transport (TP-300's return, N6) | the carrier is on endpoint i > 0 and `return_to_preferred` is on | TP-300's ladder as built: proof rounds 2 s doubling to 60 s, ±25 %, each trying the round's targets in order; one strike counter per neighbor: a move that dies within 10 × the proof (30 s), or hands back, is a strike, and the first round after it waits 60 s doubled per strike to 16 min; a moved link that dies older clears them. An `unreachable` target is still tried each round; only a `uniform` one is skipped |
| **give up** | the wait before the next dial in `Seeking` | a dial failed, or the carrier closed with nothing to take over | 250 ms doubling to 5 s, now ±25 %; plus the **short-lived ladder**: a link that closes within 5 min of coming up is short-lived; from the second in a row, the next dial waits 5 s doubled per short-lived link in a row, up to 5 min, ±25 %. A hot standby that closes young counts as a carrier does, and its upkeep waits for the ladder too. A link that lives 5 min clears the streak; so does a local network change (the platform's network-change event, new in H3b): a phone moving between networks kills its links young, and that is no censor's doing. A link closed by the far end's close notice (`far_end`) doesn't count (below) |

**Order when several apply:** a forced swap first; then a return whose round is due now (it leaves a degraded fallback and reaches the preferred endpoint in one move); then a redial; then a voluntary swap. **A redial never stops a return's proof:** a return in `Proving` finishes first, and a redial waits for `Steady` (the `Proving` row); a return round due in the same instant as a redial goes first unless its target is `unreachable` (N7's guard). A return round still waiting doesn't hold a redial back: the round ladder can wait up to 16 min after strikes, and a degraded carrier shouldn't wait that long for a return that may fail. A return round that comes due while a redial is in flight waits for `Steady`. This is today's overlap fixed (`prefer.go:182`).

**Hysteresis and dwell.**
- A voluntary move needs its target up for the proof (3 s) and not suspect, and the source not suspect.
- No voluntary move within 30 s (the keep) of the last move (N6's, N7's and N8's guard; new); forced swaps aren't held back.
- A link moved away from stays as the fallback for the keep or the trial: a move that goes wrong costs a hand-back, not a dead link.
- `degraded` itself carries the transport's hysteresis: two windows in a row on `reality` and `udp`, cleared by a window under the threshold.
- No voluntary move while the carrier is suspect: liveness decides first.
- Hop failover (20 s, `select.go`) stays as it is: it chooses among neighbors; this policy among one neighbor's links.

**Uniform degradation.** The third redial try in a row judged no better marks the endpoint **uniformly degraded** for an hour (today's "one an hour after three"): no redial of it in that hour. With `swap_on_degraded`, the swap (N8) is the action at that mark, at once, not a fourth try an hour later. A return never targets an endpoint so marked, which stops a return → degraded → swap → return loop.

**Order of preference.** The map's endpoint order, with the endpoint records' two penalties (`unreachable`, `uniform`; the table under [the neighbor machine](#the-neighbor-machine)) applied where that table says: a death dials the endpoints without `unreachable` first, then the rest in the map's order, so a known-bad endpoint costs no dial timeout while a good one exists. Returns are bounded by their round ladder and the strikes, not by `unreachable`; today's rounds retry a failed target every round, and a penalty that skipped it until a dial succeeded would leave the link on its fallback for good after one failed dial. Records live per neighbor, **keyed by the endpoint itself** (transport, address, credential), so a map edit that keeps an endpoint keeps its record (today a map change that redials starts every ladder over). The strikes and the redial ladder are per neighbor and survive such an edit too (change 8).

**Short-lived deaths and roaming.** A death counts toward the streak unless a local network change came between the link's first answer and its close, or the link closed on the far end's close notice (`far_end`). The notice travels inside the seal (path-liveness, "Seq and ack"), so only the far node can send it: a censor can't forge one to escape the ladder, and the far node closing young (a restart, a superseded third link) is no censor's doing. The first review also proposed counting a death only when liveness's last answer came more than T before it (a death by silence); this note doesn't adopt it, because a censor that resets each connection after a few seconds kills by transport error with a fresh answer, and would escape the ladder, reopening today's unbounded churn (open question 13).

### What maps where

| Today | Becomes |
|---|---|
| `startDial`'s loop (`link.go:849–897`) | `Seeking` (N1–N3) and the executor of L1 |
| `hold` (`prefer.go:118`) | `Steady` and its events (N4–N8) |
| `prefer`, `tryPreferred` (`prefer.go:266`, `:291`) | `Proving` for a return (N6, N9, N10a, N10b), and the cold proof |
| `returns.strikes`, `firstWait`, `moved` (`prefer.go:46–67`) | the return ladder: one strike counter on the neighbor machine, as today |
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
2. **Links that die young in a row back off** (the short-lived ladder; today a fresh dial after every death, forever). Deaths on the far end's close notice and across a local network change don't count. H3b.
3. **Endpoint records (new):** a death dials the endpoints without `unreachable` first (today endpoint 0 first, at the cost of its dial timeout if blocked), and a return skips a `uniform` endpoint (today a return may target an endpoint whose redials just paused for the hour). A return round still tries an `unreachable` target, as today. H3c.
4. **A redial never stops a return's proof,** and a return round due in the same instant as a redial goes first (today the redial stops the proof and prefer starts over, `prefer.go:182`). H3d.
5. **`udp` links can be `degraded`** (missed frames, expired probes) **and redialed** within the same ladder, behind `udp`'s own switch, off until a lab proves it: a fresh socket is a fresh 5-tuple, which escapes per-flow throttling as it does for TCP. H3e.
6. **A transport's `down` closes a suspect link early** (`udp`'s refusals; `reality`'s stall), instead of at T. A `down` on an answered link changes nothing. H3f.
7. **`hot` and `cold`:** a death swaps to the first link up (a hot standby, a cold proof's link) with no dial, also from `Seeking`, `Proving`, `Trial` and `Settling`; or dials the endpoint a cold proof found good; a hot standby is a return's candidate, and an old carrier can stay on as the standby; standby upkeep waits for the short-lived ladder, and a standby that dies young counts in it. With `off`, as today but for 3. H4.
8. **Penalties and ladders survive a map change that keeps the endpoint.** H3c.
9. **30 s between voluntary moves**, for returns, redials and swaps (today a redial can start seconds after a return's move, and the next return round 2 s after one). H3d.
10. **No verdict acts on a suspect link** (today a lossy suspect link can start a redial, a return can start from a suspect carrier, and a suspect candidate can be moved to or judged). H3d.

Unchanged: liveness's rules and bounds; TP-303's threshold, windows, judge, baseline, waits, cap and counting; TP-300's proof, keep, strikes (one counter, cleared only by a moved link that dies old) and rounds; the pick; the shadow rule; hop failover; the MTU follower. The serialized event loop's fixed order (LinkClosed, then link events, then timers, then verdicts) picks, for events due together, one of the outcomes today's `select` could already pick at random; it changes no rule, and makes the outcome reproducible (H2b).

## Configuration

Every knob the model needs. **Where each lives is settled by the configuration revision** (a separate note, its §4, "The link-health knobs"); this table follows it, and names the node key and the map field it places. Its classes:
- a **ceiling** is what this node (and, for `standby`, the member) allows; the map asks within it;
- a **limit** is space policy with a safe direction: the map sets it per link, and a node may set it too, as a limit: the effective value is the narrower of the two, in the direction the table names (the one that adds no traffic, tell or held connection); while the map is silent, the node's limit, else the default;
- a **space value** is space policy with no safe direction: set by the map only;
- **local** is a fact about this machine, set by the node only;
- **built-in** is a constant; one both ends read lives in one shared place and is never a node key.

| Knob | Values, bounds | Default | Class (narrower is) | Node key; map field |
|---|---|---|---|---|
| `standby` | `off`, `cold`, `hot` | `off` (effective, both modes) | ceiling and member, **a value toward `off` only** (below) | node ceiling `links.max_standby` (a server's built-in `off`; a device's unset, no cap); the member's toggle `device.json` `standby`, default `device.defaults.standby`, else `off`; the map narrows per link, `LinkPolicy.standby` |
| `return_to_preferred` | true, false | true | space value | map only, `LinkPolicy.return_to_preferred`; until the map's link policy ships, the built-in default, switchable in the lab only (`THINKPOL_LAB_RETURN_TO_PREFERRED`) |
| `redial.on_degraded` (today `redial_on_loss`) | true, false | true | limit (false) | `links.redial.on_degraded`; `LinkPolicy.redial` |
| `redial.min_wait` (today `redial_min_wait`) | 10 s to 1 h | 2 min | limit (longer) | `links.redial.min_wait`; `LinkPolicy.redial` |
| `redial.max_per_hour` (today `redial_max_per_hour`) | 1 to 60 | 4 | limit (lower) | `links.redial.max_per_hour`; `LinkPolicy.redial` |
| `swap_on_degraded` | true, false | false | space value | map only, `LinkPolicy.swap_on_degraded`; until the map's link policy ships, lab only (`THINKPOL_LAB_SWAP_ON_DEGRADED`) |
| `udp`'s redial switch (new) | true, false | false until H3e's lab, then the owner decides | limit (false), `udp`'s own | `transports.udp.redial_on_degraded`; `udp`'s dial settings |
| `reality` loss threshold (today `redial_loss_threshold`) | 0.5 to 50 % | 4 % | limit (higher), `reality`'s own | `transports.reality.loss_threshold_percent`; `reality`'s own dial settings (`RealityDialSettings.loss_threshold_percent`), never the generic link policy |
| `reality` connect timeout (today `connect_timeout`) | 500 ms to under the dial timeout | 2 s | local | `transports.reality.connect_timeout`; — |
| cold proof period | 1 min to 24 h | 15 min ±25 % (11.25–18.75 min) | built-in (if ever exposed: a limit, longer) | — |
| `reality` window, sample, window age | 512 KiB, 2 s, 1 min | as built | built-in | — |
| `reality` stall | max(2 s, 4 × srtt) | as stated | built-in (derived) | — |
| `udp` missed frames | 4 % over two windows of ≥ 1,000 frames; 2 of 8 probes idle | as stated | built-in | — |
| `udp` refused | 3 within 2 s | as stated | built-in | — |
| proof | 3 s | as built | built-in | — |
| keep (the fallback kept, the dwell) | min(10 × the proof, 30 s) = 30 s | as built | built-in | — |
| young window (a move that dies within it is a strike) | 10 × the proof = 30 s | as built | built-in | — |
| trial cap | 2 min | as built | built-in, in the shared place with the shadow bound (both ends read it) | — |
| shadow bound | trial cap + keep + 1 min (3.5 min) | as built | built-in, shared | — |
| return rounds, strike cap | 2 s–60 s, 16 min | as built | built-in | — |
| uniform degradation | 3 tries, 1 h | as built | built-in | — |
| give up | 250 ms–5 s | as built, now ±25 % | built-in | — |
| short-lived ladder | 5 min to count as long-lived; waits 5 s → 5 min | as stated | built-in | — |
| standby upkeep after a failure | 30 s doubling to 16 min, ±25 % | as stated | built-in | — |
| dial timeout | 6 s | as built | built-in | — |
| standby idle range | the transport's (8–24 s, 5–14 s) | as built | built-in (open question 8) | — |
| hop hold-down | 20 s | as built | built-in | — |

**`standby` narrows toward `off` only.** `cold` isn't a narrowing of `hot`: it adds dials while the carrier is healthy (RR71), which `hot` doesn't, and `hot` holds a connection (RR74), which `cold` doesn't. Neither costs less on every axis; only `off` does. So the levels combine without an order: each level that speaks names a mode (the node's `links.max_standby` if set, the member's toggle on a device, the map's value for the link once it carries one); the effective mode is the one they all name, and `off` if any names `off` or two name different modes. An unset ceiling is no cap (a device's built-in); a server's built-in ceiling is `off`, so a server opts in by setting it, and a map alone can't put a link on `cold` or `hot`.

**TP-303's five keys.** `redial_on_loss` becomes `redial.on_degraded`, which redials on a transport's `degraded`; that keeps `reality`'s behaviour exactly (its `degraded` is TP-303's two lossy windows), and `udp` redials only once its own switch is on (H3e). `redial_loss_threshold` and `connect_timeout` become `reality`'s own options; `redial_min_wait` and `redial_max_per_hour` become the redial ladder's, unchanged. Their new names and levels are the configuration revision's (above), which also accepts the old names as aliases for a window: an unknown key is an error, so a rename alone would break files both ways.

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
- each endpoint's penalties (`unreachable`, `uniform`) and since when.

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
| RR76 (new) | **Churn a censor can still cause.** One that kills each connection sooner than 5 minutes after it comes up gets dials 5 s, 10 s, … up to 5 min apart, spread; with a hot standby, the standby's redials share the same streak and waits, so `hot` adds no second ladder (a standby dialed every 30 s would have been one). A failed standby dial backs off on its own, 30 s to 16 min. Deaths on the far end's close notice don't count, and can't be forged (inside the seal). **The cliff:** one that lets each connection live just over 5 minutes clears the streak each time, and gets one new connection per ~5 minutes, forever, each redialed at once (250 ms). A local network change also clears it, so a censor that can make the device see one (rare: it would have to drop the device's own link) resets it too. Today: a fresh dial after every death, with no bound (a fix, not a new leak; recorded so the bound is written down) |
| RR77 (new) | **A forged refusal can shorten a death already under way.** A transport's `down` closes a link only while liveness has it suspect (L10); while it is answered, `down` changes nothing (L11). So a forger of ICMP errors (or anyone who can stall a TCP stream) can't end a working link, but can turn a transient suspect, one that would have answered within T, into a close and a redial. Why accepted: it needs an on-path attacker already dropping the link's packets, who could kill it anyway |

## Migration plan

Each ticket keeps master working: the defaults equal today's behaviour until the ticket that changes it, and that ticket says so. H1a, H1b, H2a and H2b change no behaviour; each H3 ticket changes one numbered behaviour; H3–H4 need the configuration revision to have landed (their knobs' names and levels).

| Ticket | Size | Depends on | What | Proved by |
|---|---|---|---|---|
| **H1a** `reality` judges itself | S | — | `HealthChecker` and `TrialJudge` on `reality`: TP-303's meter, run and judge move out of path into `reality`, behind the interface; path's redial asks them. `Endpoint` gains `Judge`. A pure refactor: the trigger is still two lossy windows, and the baseline is still read at the try's start | path's TP-303 tests (the hand-over, settle, cap and shadow tests in `redial_test.go`) unchanged; the meter's and judge's unit tests (`TestLossMeterJudgesWindowsOfBytesSent`, `TestARedialNeedsTwoLossyWindowsInARow`, `TestTheBaselineIsTheMeanOfTheLossyRun`, `TestAJudgeSkipsTheFirstWindowAndKeepsOnlyAClearlyCleanerCandidate`) move verbatim into `reality`; new: the baseline survives a clean window; mutations of the threshold, the skipped window, the half-baseline; lab unchanged: TestALossyConnectionMovesToACleanOne, TestUniformLossDoesNotChurn |
| **H1b** trackers, the view and status | M | H1a | `PathView` (missed frames from the far end's seq, expired probes), a tracker per link, `udp`'s mapping, `reality`'s stall (after TP-305), the link status fields. No behaviour change: the policy still acts only on `reality`'s loss windows; the stall and `udp`'s states are shown, not acted on | unit: each transport's mapping as table tests, with a mutation per threshold; the view's counters under reordering and the eight-probe window; lab: the send-queue labs, a `udp` link under netem loss shows `degraded` and isn't redialed |
| **H2a** one clock | M | H1a | every timer of the dial loop, prefer, the loss watch, the judge and settle on the node's injectable clock. No structural change | TP-300's and TP-303's path tests drop their real-time waits and pass on the fake clock; the race tests of TP-303 rounds 2–3 rerun under `-race` |
| **H2b** the two machines | L | H1b, H2a | the link machine and the neighbor machine as explicit tables driving today's code, the neighbor machine one serialized event loop with the fixed same-instant order; `pick()` reads the carrier; derived roles and machine states in the status; the shadow bound and the trial cap in one shared place. No behaviour change | unit: every row of both tables, and every refused event (an event a state doesn't take), on the fake clock; each same-instant pair (a close and a timer, a close and a verdict) taken in the fixed order; TP-300's and TP-303's tests unchanged; lab: TestALinkReturnsToRealityAfterFallingBackToUDP, TestLinksUnderTraffic, TestALossyConnectionOlderThanTheShadowBoundMoves |
| **H3a** the policy skeleton | M | H2b, the config revision | one policy per dialed neighbor deciding N6–N8 and the waits of N2 and N5, with today's rules exactly; TP-303's keys under their new names, old names accepted | the H2b suite unchanged; the policy's decisions as table tests |
| **H3b** jitter and the short-lived ladder | S | H3a | changes 1 and 2, with the network-change reset and the `far_end` exclusion | unit: the waits' spread; the ladder's growth, its clearing at 5 min and at a network change; a `far_end` death not counted; lab, new: a censor that kills every connection 5 s after it comes up (dials bounded by the ladder) |
| **H3c** penalties by endpoint | M | H3a | changes 3 and 8 | unit: each penalty's set and clear rule; a death dials past an `unreachable` endpoint; a return round still tries an `unreachable` target and skips a `uniform` one; records, strikes and the redial ladder across a map edit that keeps, reorders or drops the endpoint; lab, new: the primary blackholed after the link died (the fallback up with no dial timeout) |
| **H3d** return before redial | S | H3a | changes 4, 9 and 10 | unit: a return round and a redial due together: the return first, unless its target is `unreachable`; a redial waits for a return's proof in `Proving`; a waiting return round doesn't hold a redial back; the dwell on N6, N7 and N8; no verdict on a suspect link; lab: TP-300's and TP-303's labs, plus a lossy fallback that returns |
| **H3e** `udp` redial | M | H3a, H1b | `udp`'s `TrialJudge` (the half-baseline rule on its missed-frame share) and its switch, off; change 5 | unit: the judge's cases as `reality`'s; lab, new: a `udp` link under per-flow loss redials and moves, under uniform loss stops after three; the owner decides the switch's default from it |
| **H3f** early close | S | H3a, H1b (TP-305 for `reality`'s stall) | change 6 | unit: a `down` closes only a suspect link; a `down` on an answered link changes nothing (the forged-ICMP case); lab: refusals from a closed far port close the link before T |
| **H4** standby modes | M | H3c, the config revision | `standby` `off`, `cold`, `hot`; standby upkeep; N4, N6b, N12's kept standby; change 7 | unit: each mode's rows; the first up link taking over from `Seeking`, `Proving`, `Trial` and `Settling` (N3b, N4, N11, N21); a hot standby consumed by a return and replaced; upkeep after a young death waits for the ladder, and a standby dying young counts in it; lab, new: `hot` fails over within the busy bound with no dial; `cold` proofs spread; the idle matrix with a hot standby beside an idle link passes the steady-exchange check |
| **H5** voluntary swap | S | H4 | `swap_on_degraded` (N8), after lab evidence that a lossy `reality` endpoint does better on `udp` | lab: uniform loss on `reality` swaps at the third no-better try and doesn't swing back within the hour |

**TP-304 and TP-305** change `reality`'s write path and socket below the link, not its health. TP-305's `TCP_NOTSENT_LOWAT` bounds the unsent bytes `reality`'s stall rule reads, and with it the RR65 false death the stall rule could later veto (open question 6): H1b takes the stall rule only after TP-305, and H3f acts on it only after both. TP-304's coalescing changes records per packet, not the bytes `TCP_INFO` counts, so the loss windows are unaffected; the two only meet in `reality/link.go`, a merge. Both reuse the send-queue labs, which H1b re-runs.

## Open questions for the owner

1. **Standby default:** effectively `off` everywhere, a server's operator opting in by `links.max_standby` and a device's member by the toggle? *Recommended: yes.* `off` is today's behaviour and adds no tell or battery cost; a server gains a failover with no dial at the cost of one idle connection per neighbor.
2. **`cold` proof period:** 15 min ±25 % (11.25–18.75 min)? *Recommended: yes.* Shorter makes RR71's tell louder; longer makes the remembered result stale.
3. **`swap_on_degraded` default:** off until H5's lab shows another transport beats a uniformly lossy one? *Recommended: off.*
4. **A death's first dial:** the first endpoint without `unreachable`, or the endpoint that just died (it worked seconds ago)? *Recommended: the first without `unreachable`,* as today's "first endpoint first" minus the known-bad ones, with failed proofs (cold, return, standby) setting it.
5. **The short-lived ladder:** 5 minutes to count as long-lived, waits 5 s → 5 min, cleared by a local network change? *Recommended: yes.* It bounds a kill-after-N-seconds censor at one dial per 5 minutes; the just-over-5-minutes cliff stays (RR76).
6. **Veto RR65's false death with `reality`'s acked progress** (a link whose stream still moves isn't closed at T)? *Recommended: not now.* TP-305 should shrink the backlog first; then measure whether it's still needed. A veto lets a middlebox that acks and drops hold a dead link longer.
7. **The trial question in the interface:** a separate, optional `TrialJudge` on the transport, with the baseline kept inside it, beside a pure `Health`? *Recommended: yes* (the reviews agreed on this shape). Without it the half-baseline judge (TP-303's fix for near-threshold churn) can't be kept.
8. **A hot standby's idle range:** the transport's own (8–24 s, 5–14 s), or longer for backups? *Recommended: the transport's.* A longer range would push a dead standby's discovery past the chains' 26 s warm-backup bound.
9. **`return_to_preferred` as a switch** (RR71's pending choice)? *Recommended: yes, default on;* its level is the configuration revision's.
10. **The ladders' lifetime:** the strikes and the redial ladder per neighbor, and the new endpoint records (`unreachable`, `uniform`) keyed by endpoint, all surviving a map edit that keeps the endpoint, instead of per dial loop? *Recommended: yes.* Otherwise an often-changing map resets the caps. The strikes stay one counter, as today: strikes per endpoint would be another behaviour change, with no evidence yet that it helps.
11. **Queue drops** stay shown and decide nothing? *Recommended: yes.* CoDel's drops are what a saturated link is supposed to do; acting on them would churn every busy link.
12. **`udp` redial:** behind its own switch, off, until H3e's lab shows a fresh socket helps? *Recommended: yes.* Today no `udp` link is ever redialed for loss; turning it on changes what a censor sees (RR73).
13. **Which young deaths count:** every death except across a local network change or on the far end's close notice, or only deaths by silence (the last answer more than T before the close)? *Recommended: every death but those two.* The notice is sealed, so a censor can't forge one to escape the ladder; counting only silence would let a censor that resets connections escape it.
14. **A return's old carrier as the hot standby** (N12), instead of retiring it and dialing a new one? *Recommended: yes.* It saves a connection and a dial at the moment the censor is watching the move; the standby rule already names that endpoint in the common two-transport map.
15. **`standby` combined toward `off` only:** where the node's ceiling, the member and the map name different modes (one `cold`, another `hot`), the effective mode is `off`, not one of the two? *Recommended: yes.* Neither mode costs less than the other on every axis (RR71 against RR74), so no level can stand in for another's consent; only `off` is safe for all.
16. **A redial while a return round waits:** a degraded carrier redials at once even if a return round is due within minutes, and only a round due in the same instant goes first? *Recommended: yes.* After strikes a round can be 16 min away; holding the redial for it would leave a lossy link alone that long.
