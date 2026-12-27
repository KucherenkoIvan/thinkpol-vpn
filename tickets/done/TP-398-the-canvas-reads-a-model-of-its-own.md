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
- 2026-12-27 in-progress → review. The page is drawn from `CanvasReadModel`, what was saved beside what the folder says now, through a reader; no query sees `Space`. What differs between two networks, what a pulled line would do and what became of an invite are functions of networks that both sides use. The words of a change, a map's title and a pull's text are the page's alone. Written twice: which draft counts after a hand edit, a broken spec or a join, about 15 lines, and the tests compare both sides in every state they pass. The folder and thinkpol fail with errors declared beside the ports, and the use cases say what those mean. Map titles are worked out for each view: 2.5 ms with 300 maps. The page's types are the same byte for byte, its test passes, the app before and after shows the same through edits, a restart, a hand edit and a broken spec, and a machine joins by a link in the lab over udp and reality, with the lab pinned to the branch; the pin is out again. go-kernel's checker, not released yet, only names `devmap`, `links` and the page's folder, which stand outside the layers. Reviewed by two. Not checked: a real space.
- 2026-12-27 review → done. Merged (admin app b7f8e90). Old and new app compared on two copies of a real space: 54 actions, 195 comparisons, none differs.
