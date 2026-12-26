---
id: TP-366
title: "A storage bucket as a transport, for mobile networks in whitelist mode"
milestone: later
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: L
depends_on: [TP-187]
refs: [docs/design/transports.md#plugins-after-the-mvp, docs/design/security.md#threat-model]
owner: ""
branch: ""
---

## Goal
A phone whose mobile network only lets listed sites through still reaches its space, slowly. Both ends write small encrypted files into one bucket of an object storage that the whitelist lets through, and read each other's. Neither end needs an address the other can reach. Enough for messages, mail, files and video; not for browsing or calls.

## Decisions
- After the MVP (owner). Tried before a transport over calls: a plain, stable interface and one account, against a join flow that has to be reverse-engineered.
- **A design note comes first, approved by the owner before any code.** The points below are proposals for it.
- **Everything is encrypted before it leaves the machine.** The bucket's own encryption is the provider's and hides nothing from it.
- **It looks like a folder kept in sync between two devices:** both ends write and read, random-looking names, files kept for some days and removed by a rule of the bucket. Not like a backup: that is one device, at night, almost only writes.
- **One index object says what is new,** asked for by its name with a condition ("only if changed"). No asking for files that don't exist yet, and no listing: a new file seemed to appear late in the list.
- **The bucket's name stays out of the host name,** or everybody on the path reads it.
- **Asks often only while something is happening,** rarely when idle.

## Won't handle
- Browsing: hundreds of small files within minutes look like no sync tool, and each answer takes about a second.
- Hiding from the provider who connected and when. It sees both ends' addresses.
- A provider that holds files back for seconds or closes the account.

## Done when
To be settled in the design note. At least: with the lab's whitelist mode on and only the storage listed, a device reaches a machine of its space through the bucket, and the provider's side holds nothing readable.

## Notes
- **Measured on a phone on 2026-12-26, whitelist on,** one operator, one run of 20 messages: 0.8 s for a message and its answer (slowest tenth 1.7 s or more, worst 3.2 s), nothing lost, 10 Mbit/s down, 1 Mbit/s up, a 2.5 Mbit/s video starts after 2.7 s and stopped once for 2 s. Whitelist off, the same morning: 1.0 s, 21 and 3 Mbit/s, no stop. Plain test files, nothing of thinkpol in between. Not known: other operators and places, and what a provider does about a bucket that is busy for days.
- **What the code assumes today and a bucket breaks:** an endpoint is an IP and a port, one side dials and the other listens, and a link that is silent for 2 to 4.5 s is dead.
- **Webhooks:** some storages call an address when a file arrives. That spares the asking on an end with a public address, never on the phone. An option, not the base.
- **Battery:** the phone has to keep asking for what is meant for it.
- **Several files at once** hide part of the delay; not measured for messages.
- **Cost:** some storages charge per request, others only for traffic out.
- TP-177 has the lab's whitelist mode.

## Log
- 2026-12-26 created in later, at the owner's request, after the phone test
