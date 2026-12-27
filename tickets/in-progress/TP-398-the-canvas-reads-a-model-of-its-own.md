---
id: TP-398
title: "The canvas reads a model of its own"
milestone: M5
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-394]
refs: [docs/design/glossary.md#joining-and-the-map]
owner: agent-tp-398
branch: tp-398-canvas-read-model
---

## Goal
The two places where the admin app still leaves go-kernel's architecture docs are gone: queries that work on the aggregate, and adapters that make the domain's errors. The page stays as it is.

## Decisions
- **Queries read a read model through a reader** (the owner, 2026-12-27: "duplicate and separate, it's a small cost"). What the canvas shows and what a pulled line would do no longer go through `Space`. Where both sides need the same, it is written twice, unless it is a function of the domain's values (`Network`, `Node`, `Link`, `Pair`), which both may use.
- What only the page needs moves to the read side: the words of a change, a map's title, the texts on the cards.
- **An adapter's errors are not domain errors** (the owner, 2026-12-27). An adapter has error types of its own. One that a use case reacts to is part of the port and declared beside its interface; the use case or the space says what it means. The page still shows the reason of every failure.

## Won't handle
- The words device and server, which TP-395 takes out.
- Another place to keep the draft than the database.

## Done when
No query and nothing it calls takes a `Space`, no adapter makes a domain error, and the page's types, its test and a join by link in the lab pass with the page unchanged.

## Notes
- TP-397's checker finds both. It is pinned in the admin app after this is merged.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-tp-398, branch: tp-398-canvas-read-model
