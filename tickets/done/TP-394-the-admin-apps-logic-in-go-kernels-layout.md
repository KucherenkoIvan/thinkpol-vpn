---
id: TP-394
title: "The admin app's logic in go-kernel's layout"
milestone: M5
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-393]
refs: [docs/design/glossary.md#joining-and-the-map]
owner: agent-tp-394
branch: tp-394-go-kernel-layout
---

## Goal
The admin app follows go-kernel's architecture docs all the way, before its pages are designed further. The page, `spec.yaml` and the commands' output stay as they are.

## Decisions
- The owner, 2026-12-27: the app follows go-kernel's ports and adapters, clean-up "all of them", and what was found goes into the paused redesign before it goes on.
- **The aggregate keeps its state to itself.** `Space` has unexported fields and `Snapshot`/`Restore`; what it decides is in its methods, in files under the kernel's limit. The page's `View` and the canvas' layout constants leave the domain: they are a read model.
- **Rules are the domain's.** "spec.yaml was changed, look again", "publish it first" and "that key is another machine's" are domain errors with a code and details. An adapter reports what it saw, the logic says what that means.
- **Only a refusal is a refusal.** A disk that can't be written, a broken database or a map that can't be sent reaches the page as a failure of its own, not as if the admin had asked for something impossible.
- **Events are recorded by the aggregate,** not made in the use cases.
- **The commands that change a space's folder** (`link new`, `link approve`, `link decline`, `map build`) and the app go through the same use cases, if that makes the code smaller. The commands without a space's state (`space keygen`, `map inspect`, `map spec`, `lists build`) stay plain tools over `devmap`.
- `Place` is a seat in the map; a spot on the canvas is a `Position`.

## Won't handle
- New looks, new buttons, new settings on the page.
- The words in `spec.yaml` and the kinds of nodes: TP-383 and the open question about them.
- `devmap`, the library that reads and writes `spec.yaml` and builds maps, beyond what the use cases need.
- Whose a public key file is stays worked out in the folder's adapter, from the files; the refusal is the domain's.
- `link new`, `link approve`, `link decline` and `map build` stay over `links` and `devmap`, which the app uses too: the use cases need the app's database, a published map and the folder to themselves, so sharing them makes more code.

## Done when
The rules above hold, a linter keeps the domain and the use cases from importing an adapter, and the app's tests, the page's test and a join by link in the lab pass with the page unchanged.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-tp-394, branch: tp-394-go-kernel-layout
- 2026-12-27 in-progress → review. `Space` keeps its state, the view and the canvas' layout are in the use cases, refusals have codes, and a disk, a database or a thinkpol that fails is a failure with its reason on the page, on an edit too. Two refusals of a spec that changed have one text now, "spec.yaml was changed, look again". The page's types are the same byte for byte, its test passes, and a database written by the app before is read whole. A machine joins by a link in the lab over udp and reality, with the lab pinned to the branch; the pin is out again. The code grew by about 190 lines, tests aside: the state, the view and the saved row are types of their own now. Reviewed by two. Not checked: a real space, and the app on Linux or Windows outside the lab.
- 2026-12-27 review → done, merged into thinkpol-admin (28b54b0). The old and the new app did the same 54 things on two copies of a real space: every view and every written file was the same, and two answers have a finer error code.
