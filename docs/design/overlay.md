# Overlay

The network inside the network: how a packet gets from one node to another, the addresses inside a space, direct links between homes, and the agent around it all. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Data plane

```
 TUN ──► router ──► WireGuard ──► path layer ──► transport ──► network
        (rules)    (per exit)     (first hop)    (per link)
```

| Layer | What it does |
|---|---|
| **TUN** | the network interface that programs send into: utun on macOS, tun on Linux, Wintun on Windows, the VPN interface on Android |
| **Router** | decides by a packet's destination: another node, a chain to an exit, or direct |
| **WireGuard** | encrypts from end to end, between two devices or a device and its exit. There is one WireGuard device for each exit, because WireGuard routes by address and two exits would both claim every address |
| **Path layer** | WireGuard sees one unchanging peer. Underneath, a peer can be reached by several first hops, and this layer picks one and switches |
| **Transport** | one link between two neighbours: checks who it is, frames the packets, and disguises them if it can |

**Relays, chains and traffic between devices are one mechanism.** A relay forwards encrypted packets by the id of the node they are for, and can't open them. Its part of the map has a table: for each destination, the next hops. A sender knows only its own first hops. So a device's map names a chain's entries and its exit, **not the servers between them**, and an exit doesn't learn the way either. A relay needs the ids of its neighbours and of both ends (RR49). A hop limit ends any loop that a map contains.

**A chain survives the loss of a server.** The entry, or a server in the middle, can be a list of nodes. They are used in the order written, or, for entries, the one with the shortest round trip to the exit first ([`path`](../../internal/dataplane/path/doc.go), "The fastest entry node"). WireGuard's session is with the exit, so switching the entry keeps open connections. Traffic isn't spread over several entries at once, because packets would arrive out of order and TCP would slow down. The exit is one node: when it is dead, the chain waits (RR48).

- **A link counts as up only while the other end answers** ([path liveness](path-liveness.md)). A node sees only its own links. A break further on is found by asking through to the other end, only when traffic goes unanswered.
- **Within one link** the addresses and transports are a list in order too. A link that died is dialled on the next one, and moves back when the earlier one works again ([link health](link-health.md#the-endpoint-rule-and-cooldowns)).

**A busy link stays responsive.** WireGuard's handshakes and thinkpol's own checks go ahead of ordinary packets, and those wait in a short queue (CoDel) that drops early instead of growing. A `reality` link runs over TCP, whose send buffer could hold a second of traffic below that queue. So the link lets only a little wait there: a quarter of what is on its way at a time, measured for each link, because no fixed size suits both slow and fast networks. `unsent_limit_bytes` sets a fixed one. Windows has no such limit ([`path`](../../internal/dataplane/path/doc.go), "Send queue").

## Addresses

Each space has IPv4 from `100.64.0.0/10`, a /24 that follows from its random id or the network its admin names, and a random IPv6 /48 (ULA, RFC 4193). Where the overlay's packet size is below IPv6's minimum of 1280, it carries IPv4 only, and the status says so.

## Broadcasts

Games, chats and file sharing find each other by sending to everybody on the network, or to a group. With `broadcasts` under `space` in the [spec](glossary.md#the-space), off unless set, the members' computers hear each other's: every two with LAN on that may talk to each other, on Linux and Windows. Mechanism: [`router`](../../internal/dataplane/router/doc.go), "Broadcasts".

- **The sender makes the copies,** one for each hearer, and encrypts them as any packet between two nodes. A relay can't tell what they are, and no node passes one on.
- **The destination decides, not the protocol,** so an unknown game works. One list names what isn't carried, and why: what could change a hearer's addresses, routes or names.
- **The hearer trusts no sender.** It checks the same list, that the packet has its sender's own address, and the limit. Then only its own programs get it: never its local network, an exit or another node.
- **The map says who hears whom,** for each pair. Phones don't, as their links would never rest, nor servers.
- **All of a node's copies take 1 Mbit/s at most,** and so do all that it hears.
- **The member's local network hears them too,** once, from the computer's own address there ([`repeater`](../../internal/dataplane/repeater/doc.go)), since the system gives such a packet to one interface. In mode `tunnel` only a network that the member allows gets it.

What others learn by it is RR118; what doesn't work, RR119 to RR122.

## Direct links between homes

The transport `p2p` ([mechanism](../../internal/dataplane/transport/p2p/doc.go)) opens a way between two nodes behind home routers, over IPv4 only. It is one more transport in a link's list, so the others remain the fallback. The space's admin turns it on for each link.

- **The two ends agree through the tunnel.** One sends its addresses and a one-time secret inside the space, by a way that already works, and gets the other's back. Nobody in between can read them. What runs over the new way is `udp`.
- **A node learns its public address from the space's own servers.** Only where none of them answers, or those that do are on its own side of the router, does it ask the STUN servers that the space names.
- **It asks its own router to open a port** by UPnP, for as long as the link lives.
- **No way opens** where both routers use another port for every destination. Attempts then get rarer, up to half an hour apart, until the network changes.
- **An address learned from the other end is believed narrowly.** Only that attempt's own socket may send there, never to ports below 1024 or into the space itself. A server also refuses the networks it is on. A device doesn't, because two devices in one house meet there (RR105).
- **Two devices without ingress have a link only while they have something to say.** Their traffic goes by the servers at once and wakes the link; after 3 minutes without any it is closed ([`path`](../../internal/dataplane/path/doc.go), "Suspended links"). A device with ingress on keeps its links. The map can say otherwise for a link.
- **It leaves by the physical network,** beside another VPN too, and on a server whose members leave by an egress interface.
- **Each end learns the other's address at home** (RR104), and the network sees encrypted UDP between two homes.

### When the space's servers can't be reached

A device away from home can still find its server at home. It tries the tunnel, then the last way that worked, then a meeting place.

- **The last way.** For a day after a `p2p` link closed, both nodes can use its ports, its secret and the other's address again, also after a restart. A listening server sends a packet every 16 to 24 s so that its router goes on letting the other in (RR107).
- **A meeting place** ([mechanism](../../internal/dataplane/meeting/doc.go)) is a public Nostr relay where the two leave notes for each other. The notes are encrypted and named with keys that only the two have. The relay can lose, repeat or invent notes; that costs time and opens nothing. What it and others learn is in RR106.
- **Both are the space's settings,** `stun` and `nostr` under `space` in the [spec](glossary.md#the-space), and off unless set. Each is a list of the admin's own, or `on` for a list of public ones that comes with the [admin app](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/outside.go). With both off, a node sends nothing to anybody outside its space for this.
- **They are asked only when needed.** STUN servers are asked when a link is to open and no server of the space tells the public address. The dialling end turns to the Nostr relays once there has been no working tunnel for 15 s, then ever more rarely, up to half an hour apart. A server, or a device with ingress on, listens there only while a node that could come this way is missing. So a new meeting can take about 4 minutes.
- **A machine can join this way too,** by a join link to a home computer. In a space without a server its first map comes the same way.
- **It doesn't** cross a network that blocks UDP between homes, nor bring two devices without ingress together, as neither listens.

## Node agent

The data plane is configured by one call for each map. Everything around it is the agent's: following the space's maps, building the transports, and putting the computer's routes, DNS and firewall in order.

- **One agent on a computer.** It takes a lock before it touches anything, because a second one's clean-up at the start would undo the first one's routes.
- **On Android the agent is a library in an app** ([package mobile](../../mobile/core.go)) with three processes: the *window* shows and asks and is given no key; the *holder* has Android make the VPN and keeps it open while the core is away; the *core* is the agent, with adapters of its own for what Android doesn't let an app do ([package android](../../mobile/internal/android/phone.go)).
- **A node that is left out of the map idles.** It stops its data plane, goes on following the space's maps, and starts again when one includes it. So does one whose map asks for [what it can't run](nodes.md#what-cant-run).
- **A connection is one state with its transitions** ([package domain](../../internal/agent/domain/doc.go)). A move that its state can't make is refused and logged as a bug.
- **The node's own `config.json` is a ceiling over the map** ([configuration](configuration.md#map-against-config)). What a machine may do is allowed on the machine, by whoever runs it: its transports, ingress, relay and egress. The map can never widen that, and the node says what it left out. Each node enforces it itself, as an admin app can be taken over too. A relay whose `config.json` refuses to relay still takes links and drops what it should pass on, so change the map first.
