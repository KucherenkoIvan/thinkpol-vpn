# Running the board

How work on thinkpol-vpn is planned, built and merged. The ticket format and moves are in [README.md](README.md), the hard rules in [AGENTS.md](../AGENTS.md). Rewritten 2026-12-22 (owner); the earlier rounds of decisions are in this file's git history, and design decisions are in `docs/design/`.

## How a feature gets built

1. **Questions first.** Before building, the owner gets the feature's design questions together: product behaviour, architecture, dependencies and tradeoffs, each with options, costs and a recommendation, plus the cases the first version won't handle. Reversible work may start on a confident pick; the owner is told what was picked.
2. **One feature, one ticket, one agent,** from start to finish. A ticket has to fit in one agent's context. It is split only for that, or when two agents can really work at the same time, and then each part works on its own.
3. **Nothing is pushed to another ticket** if it can be done within the current one. The exceptions are a decision that is the owner's, a device the agent doesn't have, and work that would no longer fit in one context. They are raised before the ticket closes. Agents don't file tickets.
4. **One review, at the end,** on the whole change, always by two reviewers from two model families: what breaks, and what can go. The author answers each finding with "fixed", "real, but not worth it" or "wrong".
5. **Merge** into `master`, one ticket at a time, moving the ticket to `done/` in the merge commit.
6. **Afterwards** the owner gets a demo, and the product page shows what changed.

## Small code

The least code that does the job.

- Rare cases get the simplest safe behaviour, such as reconnecting or stopping. Leaks are always handled fully.
- No new setting until someone needs to change it.
- Each feature first simplifies the code it touches. There are no separate cleanup phases.

## Streams

| Stream | `stream:` | What it covers |
|---|---|---|
| VPN core | `core` | agent, data plane, paths, kill switch, config, per-OS network code, the local API's server side |
| Isolation | `isolation` | what keeps spaces, strangers and members' traffic away from each other and from the machine: the supervisor and its workers, the gate, the exit, nodes in containers |
| Transports | `transports` | what goes over the wire, and hiding it |
| Lab | `verification` | labs, device tests, test tooling, releases, measurements |
| Control plane | `administration` | controller, the network map, spaces, invites, provisioning, the admin panel |
| Clients | `clients` | what a member uses: the CLI's surface, tray, installers |

- Streams run in parallel where their files allow it. Two agents never edit the same files at once.
- Streams meet at three contracts: the local API (core and clients), the network map (control plane and core) and the transport contract (transports and core). A change to one is agreed before either side builds on it.
- `go.mod` and the map schema are where merges collide: merge schema changes one at a time.

## Standing decisions

- **Push everything.** `master` and every ticket branch are on origin. Ticket branches get their own worktree at `../.worktrees/<repo>/<branch>`; the main checkout is for board ops and merges.
- **go-kernel:** minor tags for `KRN-` tickets may be pushed after review.
- **MVP cut** (owner, 2026-11-07): until v1.0.0, only tickets on the way to it and safety fixes start. The rest is milestone `later` and starts on the owner's go.
- **UX** (owner, 2026-10-15): invites, the admin panel and the tray get their own design round once the mechanics are built. Until then, UX details in tickets are provisional.
- **Milestone tags:** the owner looks over the code before each tag, with a short code tour as the starting point.

## Device tests

- Agents build and test everything the lab can reach, then hand the owner a short checklist. One device run per ticket, after its review.
- **Record, don't judge.** Device scripts do a step and save evidence: `thinkpol diag`, a capture, logs, timestamps. The judging happens after the run.
- A ticket's device tooling is never bigger than its own change.
- Changes to macOS or Windows code end with that platform's checklist; the lab covers Linux only.

## Environment

- `make` exports `GOTOOLCHAIN` from `go.mod`'s toolchain line. A bare `go` command follows `GOTOOLCHAIN=auto`, where a newer local Go wins.
- Linux networking code (network namespaces, netlink, nftables, NFQUEUE) runs only inside lab containers.
