---
id: TP-344
title: "`udp` costs a relay far less CPU"
milestone: M3
area: dataplane/transport/udp
stream: transports
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/transports.md#transports]
owner: agent-tp-344
branch: tp-344-udp-cpu
---

## Goal
A relay carries two to three times more `udp` traffic per core than today's 55–82 Mbit/s.

## Decisions
- Datagrams already waiting are read together, handed over together and written together: `recvmmsg`/`sendmmsg` with UDP_GRO and UDP_SEGMENT on Linux, one IPC message for each run of one space's datagrams. Nothing waits for more to come. Other systems read and write one datagram at a time, as before.
- `udp` implements `transport.BatchWriter`, so the path layer's queue feeds it without a change there. Its unit is one call's datagrams, at most 64.
- A run the kernel won't split goes out datagram by datagram, tried again for every run: no state remembers the refusal. A kernel that doesn't know UDP_SEGMENT (before 4.18) gets no runs: it would send one as a single datagram.
- Linux leaves DF off the datagrams of a run unless the socket asks for path MTU discovery outright (`IP_PMTUDISC_DO`), so the socket asks for it, and what is refused as too long for the path is sent again the default way, in fragments, as before.
- A datagram the socket refuses is lost alone, as on the network. Only the last one's error reaches the path layer, which takes an error for its newest frame's.
- wireguard-go's batching socket wasn't used: it opens its own socket from a port alone, so it takes no address, no connected socket and no socket options. `x/net`'s batches are used, with the control message built here.
- The supervisor still hands datagrams to workers over the IPC socket. A worker reading and writing the public socket itself would weaken the isolation between spaces: see Notes.

## Won't handle
- Faster encryption or a different wire format: the gain is in how packets are read, handed over and written.
- A full worker socket or public socket drops up to a whole run (64 KiB) at once, where it dropped one datagram.
- On a node with `net.ipv4.ip_no_pmtu_disc` set, `udp` sets DF all the same.
- Where part of a run fails to go out, the reply counters call only its last datagram an error.
- A V1 packet refused as too long with seq and ack isn't tried again without them when it is written in a batch, as with `reality`: `udp` refuses nothing a node's MTU lets through.
- `FairShare` is charged once per message, so a space can pass its share by one message (64 KiB). Nothing implements it yet.
- Each `udp` socket keeps 512 KiB of read buffers.

## Done when
The same relay, before and after, with the same load: CPU per packet and Mbit/s per core. Behaviour on a bad network is unchanged.

## Notes
- Measured: most of the cost is one system call per packet, the hop between the supervisor and the worker, and an allocation per packet in `serverLink.deliver`. The expected 150–200 Mbit/s per core is an estimate.
- `TestUDPRelayCPU` (`THINKPOL_LAB_UDPCPU=1`) is the measurement: device → relay → device over `udp`, at 50 Mbit/s, at full rate, and on a link of 30 Mbit/s, 40 ms and 0.2 % loss.
- Measured, the relay's CPU, two runs each, before → after: 159 and 149 → 76 and 83 µs per packet at full rate (62 and 66 → 129 and 118 Mbit/s per core), 163 and 157 → 127 and 95 at 50 Mbit/s. That is with one datagram per skb between the nodes and the receiving card joining them (GRO). Where whole runs cross between the nodes it was 142 → 56 to 66 at full rate; with nothing joined on the way in, 145 → 90. So 1.6 to 2.5 times, about 2 in the case closest to a real network card; no physical card was measured.
- On the link with delay, loss and a rate limit: TCP 2.4 and 2.3 → 3.4 and 3.4 Mbit/s, an idle ping 81.9 → 82.5 and 82.2 ms, within the noise. An idle ping on the LAN stayed at 1.0 to 2.0 ms.
- What is left on the relay: three passes of XChaCha20-Poly1305 per packet (the supervisor's check, the worker's, the seal). The worker decrypting again could go, at the price of the worker no longer checking for itself.
- Why no socket in the worker: the public socket shared with a worker lets it read other spaces' datagrams and send to anyone from the public address. A socket of its own per remote end, connected and handed over, can be connected again elsewhere, lives outside the space's network namespace, skips the supervisor's replay memory across a worker restart, and takes datagrams from anyone who forges the address.

## Log
- 2026-12-22 created in backlog
- 2026-12-22 backlog → in-progress — owner: agent-tp-344, branch: tp-344-udp-cpu
- 2026-12-23 in-progress → review. The goal is about met at its lower end at full rate (1.9 times), not at 50 Mbit/s (1.4 times). Not checked: a physical network card, a kernel without UDP_SEGMENT, Android.
- 2026-12-23 review → done — merged into master. On 7040e007 (with TP-312, 313, 340 and 345): lint, unit tests and the full lab pass, but for one lab that Docker was too slow to take down
