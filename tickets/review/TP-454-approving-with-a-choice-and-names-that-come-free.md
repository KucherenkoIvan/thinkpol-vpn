---
id: TP-454
title: "Approving with a choice, and names that come free"
milestone: M5
area: admin
stream: administration
repo: thinkpol-admin
size: M
depends_on: []
refs: [docs/design/control-plane.md#a-device-joins-by-a-link]
owner: "agent-approve"
branch: "tp-454-approving-with-a-choice"
---

## Goal
Whoever approves a device sees what it asks for and gives it what they want to. A removed device leaves nothing behind that stands in the way of the next one, and a device can be given another name without knowing the trick.

## Decisions
- The card that asks has the switches LAN and Tunnel, as asked, for the admin to change before Approve (decided 2026-12-24, never built). Tunnel is there only where the space has a way out.
- **A name is free once its device is out of the space.** Today its public key's file stays in `keys/`, and a new device of that name is refused. The removed machine's key must not get back in by it.
- A device's menu has "Rename", and its name in the window's title looks like something to edit (it is today, and nobody finds it).
- Where this computer isn't connected, the app says that. Today a line pulled then is refused with "a map is on its way".
- The rest of the canvas and the menus waits for the owner's walkthrough.

## Won't handle
- A device removed but not yet published: its name is still taken, and the refusal says so. Until Publish it is in the space, and the removal can be undone.
- A key file whose machine was never in a published map, such as one set up over SSH and then dropped: it is kept, and its name is refused. Nothing says that machine is gone.
- Several nodes let traffic out and none is the default: Approve with Tunnel asks to set the device's Internet through first.
- A node written back into `spec.yaml` by hand under a removed one's name, with the old key file still in `keys/`: it is the removed machine again, as before this ticket. A node added by hand needs its own key file put there. Join links, Rename and SSH setup replace the file.
- Declining, and removing a device with an open invite, are refused while this computer isn't connected, as Publish is: the servers have to hear of both.

## Done when
In the browser: a device asks for LAN and Tunnel and is approved without Tunnel; it is removed, and another one joins by the same name; one is renamed from its menu; with thinkpol disconnected on this computer the app says so, and every action that needs it says so too.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-approve, branch: tp-454-approving-with-a-choice
- 2026-12-29 in-progress → review — two reviews answered; Tunnel is offered wherever a node lets traffic out, not only with a default exit node
- 2026-12-29 merged in thinkpol-admin (072e72b); stays in review until the owner approved a real device with it
