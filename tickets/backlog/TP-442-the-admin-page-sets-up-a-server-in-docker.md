---
id: TP-442
title: "The admin page sets up a server in Docker"
milestone: M5
area: thinkpol-admin
stream: isolation
repo: thinkpol-vpn
size: M
depends_on: [TP-297, TP-038]
refs: [docs/design/server-agent.md#container-mode]
owner:
branch:
---

## Goal
Whoever has a server that is used for other things too sets up a node on it in Docker from the admin page, as easily as a bare one. Today it is done by hand, after the runbook's "Running a relay in a container".

## Decisions
- Owner, 2026-12-29: Docker is a first-class way to run a node. This ticket is only filed: it starts on the owner's word.

## Settle first
One page before any code, for the owner:
- where the image comes from: published, or built on the server from the binary the app sends;
- what the page asks and does over SSH, and what it gives to somebody who would rather run the command by hand;
- how such a node gets a new version, more rights (`config allow`) and a new port, which on a bare server are the app's own steps;
- what the node needs of the server: a Docker network of its own, a free port.

## Done when
In the lab, a server with Docker and something else running on it becomes a relay and an exit node from the page, is updated and removed again, and what else runs there never notices.

## Log
- 2026-12-29 created in backlog, at the owner's word; not to be started yet
