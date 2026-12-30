# Transports

How packets get from one node to the next: what a link looks like on the wire, and who decides it. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Transports

| Transport | What it is | Where it fits |
|---|---|---|
| `reality` | TLS over TCP, with REALITY's handshake: whoever isn't a member is passed on to a real website | from a device to an entry node, where a disguise is needed |
| `udp` | sealed datagrams, without a disguise (RR30) | everywhere else; the fastest |
| `p2p` | `udp` on a way that two nodes behind NATs open to each other | [direct links between homes](overlay.md#direct-links-between-homes) |
| a [plugin's](#transport-plugins) | a program of its own | whatever its author made it for |

A stream transport such as `reality` carries TCP inside TCP, so it slows down when packets are lost. Datagram transports don't, but some networks slow them down or drop them. So **the transport is chosen per link**, and a link can have several in order ([link health](link-health.md)).

How a listener authenticates and refuses replays is in [`transport`](../../internal/dataplane/transport/doc.go) and in each transport's own package.

**`reality` borrows a real site's TLS** ([`reality`](../../internal/dataplane/transport/reality/doc.go)).

- **The handshake is REALITY's.** The server side is [`github.com/xtls/reality`](https://github.com/XTLS/REALITY), used as an unmodified module under its own licence (MPL-2.0); none of its files are in this repository. The dialing side is thinkpol's own, on uTLS: it sends a browser's hello that has the link's credential sealed into it, and refuses a real certificate.
- **A stranger meets the real site.** The server opens the seal before it answers anything. What fails, for whatever reason, is passed on to the site, whole and as it arrives. How this still differs from the site itself is RR31.
- **It withstands** somebody who looks for WireGuard's packets, reads the handshake, or connects to the server to see what it is.
- **It doesn't withstand** somebody who studies the sizes, counts and times of the packets (RR65), knows that the address is a private server's, or blocks every address but listed ones.
- **The server checks the site as it starts**, and refuses one whose certificate it can't verify. While the site is out of reach it asks again at growing, uneven intervals (RR66).
- **The admin picks the site**, per node; the map has its address, so no node looks it up.
- **On a server that runs closed off** the [supervisor](server-agent.md) opens the seal and hands the connection to the worker, which finishes the handshake.

**A `udp` link's seal authenticates the link, not which end sent it.** Its secret is held by both ends, and WireGuard authenticates the peer inside. A signature on every datagram would cost many times the seal's CPU and 64 bytes of each packet, and wouldn't stop somebody who holds a stolen device's key (RR33).

**The map says, the engine converts, the transport decides.** Each transport's settings are protobuf messages of its own. The admin app encodes them, the transport decodes them, and the map and everything between carry them as opaque bytes. The engine has the transport check each entry before it is used. Addresses in the map are IP literals, or absent where a transport needs none: nodes never ask DNS as they dial. Nodes' clocks must agree within five minutes.

## Transports own traffic shape

WireGuard's fixed packet sizes and its rhythm (a new key every 2 minutes, keepalives) would show through any wrapper, and only the transport knows what it should look like. So padding, batching, timing and cover traffic are part of the transport's contract, and the layers above never pad. They only mark the packets that keep a link warm, so that a transport can treat them apart.

- **Per end, from the map, never negotiated.** Each end shapes what it sends; a receiver undoes it from the wire format alone.
- **Refuse, never weaken.** A transport refuses a link whose shaping it can't do, and a node refuses a shaping field it doesn't know, rather than shape less than the map asks.
- **What is built:** `reality` pads its records, to at least 512 bytes when the map asks for nothing. It refuses the batching window, jitter and cover traffic. `udp` pads only if the map asks for it.

## MTU

A datagram link neither splits packets nor learns what the path can carry. A datagram that is too long is lost without a word, so each link counts on a size that is known or safe.

- **A datagram link counts on** the map's `link_mtu` for it, which both ends get, else on 1460. The node's own `max_send_mtu` lowers either for what this node sends, and never raises it. A path with less than that is RR70.
- **`link_mtu` is in IPv6 terms:** the largest IPv6 packet the network under the link carries. For a path measured over IPv4 add 20: 1440 is `link_mtu` 1460.
- **A stream link counts on 1500,** whatever the map says: TCP cuts its packets to fit.
- **What is left for the space's own packets:** 1280 on an unpadded `udp` link, which is the least IPv6 needs, and 1370 on `reality`.
- **A node uses the smallest of its links that carry traffic.** A link that is only a fallback doesn't lower it. Going down takes effect at once, going up after 10 s, so that a link that comes and goes doesn't move it all the time. Below 1280 the space's IPv6 is dropped, and the status says so.
- **A failed map never raises it.** The MTU can go down for the section in force, and up only once a map was applied whole.
- **Links further on** are out of a node's sight, so the map says what the paths across servers carry (`max_overlay_mtu`). Two devices on different links may still run different sizes (RR72).

A packet that a transport refuses as too long is counted (`path.too_large`) and logged once per link.

## Writing what is already queued

A stream link that writes each packet by itself spends most of a processor core on system calls once it is fast. So `reality` writes the packets that are already queued as full TLS records, and **nothing waits for a packet that hasn't come**. It is on by default; `transports.reality.options.coalesce` turns it off. The mechanism is in [`path`](../../internal/dataplane/path/doc.go) and [`reality`](../../internal/dataplane/transport/reality/doc.go).

- **Only what is queued.** The writer hands over a frame and says whether more wait. While they do, the transport fills a record; when the queue is empty, it writes what it holds. There is no timer.
- **A record's size follows the link's rate.** The far end can read a frame only once the whole record has arrived. So a record holds no more than the link sends in 5 ms, and at least one packet. From about 26 Mbit/s records are full (16 KiB).
- **The control packets of a link stand alone** (a check, its answer, a WireGuard handshake) until the writer has fallen behind by a record; from then on they ride with the rest. Ending a record early for a handshake is limited to ten a second, so another node can't slow a link by sending many.
- **Padding is per record,** not per packet in it.
- **It isn't the map's batching window,** which would hold packets back to fill a record. That one adds delay and a rhythm of its own, and `reality` refuses it.
- **Each transport decides.** The path layer batches only for one that says it can. `udp` sends a datagram per packet, and only hands the kernel several in one call.

What `reality` has written and the network hasn't taken yet is bounded (`unsent_limit_bytes`), so that packets wait where they can still be reordered and dropped. Windows has no such bound.

## Transport plugins

A transport can be a program of its own, in any language with gRPC: [how to write one](../writing-a-transport.md). `udp`, `reality` and `p2p` are compiled in. All of them use the public contract alone ([`transport`](../../internal/dataplane/transport/doc.go)) and pass the same conformance suite.

**The transport boundary counts as the wire.** The core trusts what a transport hands it no more than a packet from the internet: sizes and counts are bounded, queues drop, and WireGuard authenticates every packet. So a plugin can lose, delay or flood, but not read or forge.

- **What the program does on the machine is for whoever installs it.** There are no hashes, signatures or sandbox. thinkpol sees to it that no other program gets around the kill switch because of a plugin, and that a plugin can't stop thinkpol or another link. So the program isn't started unless only root can change its file: anybody else who could would have the plugin's way out.
- **The contract is one versioned file,** [plugin.proto](../../proto/thinkpol/plugin/v1/plugin.proto), over hashicorp/go-plugin's handshake. The core refuses a version it doesn't know. Packets go over a gRPC stream too, many in one message. The socket lies in a directory that only root and the plugin's user can enter. Settings and keys come over it, never on the command line.
- **A plugin opens its own connections,** so any library works. It runs as a user of its own, without capabilities. On a device a route rule and a firewall mark by that user take its traffic around the tunnel, only while it runs (RR102). Where a strict `rp_filter` would drop the answers it isn't started, and the log names the setting.
- **One process per transport.** It ends with thinkpol, however that ends. One that crashes or hangs is stopped, its links go down, the status says why, and it is started again after growing pauses.
- **On a server, in container mode only.** The supervisor starts the plugin, and hands the worker connections to it ([server agent](server-agent.md#container-mode)).
- **`thinkpol plugin add`, `list` and `remove`** manage them. `add` copies the program into `plugins/` in the data directory, starts the copy once with the user and the limits it has in service, and names it in `config.json` once it has said what it is. The node takes either with its next start.
- **Linux only.** Elsewhere, in supervisor mode and on phones a config that names a program is refused.
