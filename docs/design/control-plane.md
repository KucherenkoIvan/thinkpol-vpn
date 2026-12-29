# thinkpol-vpn — Control plane design

The control plane: the admin app on go-kernel, the signed map, joining, and the kernel usage. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Control plane (the admin app, on go-kernel)

Until a space has its admin app (or instead of one, by choice), it runs hand-operated: [docs/runbook-by-hand.md](../runbook-by-hand.md) is the operating model of that period — maps built with `tpol-admin map build`, copied to the nodes (when to all of them, the runbook says), restarts after reboots, binary updates, and chrony for the clock agreement the transports rely on.

**The admin app** (owner, 2026-12-24) is `tpol-admin`, a program of its own in a repository of its own, [thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin). Go on go-kernel with a React page, one binary. It holds the space's signing key, builds the maps and hands them to the `thinkpol` installed on the same machine. The contract between the two is the map format and the local API. `thinkpol`'s own commands then only talk to its service.

It runs on whichever machine the admin likes, while they use it: the network needs it only to change. For now it answers nobody but the admin's browser on that same machine, opened by a one-time link. Signing in from another device isn't designed (TP-186).

**Each admin runs their own**, for that admin's spaces. The signing key lives there and nowhere else, so no one can sign another admin's map.

The table is the plan from before the first release; what a ticket has decided since replaces its row.

Everything is space-scoped: every aggregate carries its space id.

| Feature | Aggregates / responsibility |
|---|---|
| `spaces` | **Space**: name, signing public key, recovery public key, telemetry public key, IPv4 range, IPv6 ULA prefix |
| `members` | **Member**: role (`admin`, `member`), grants (which chains they may use, whether their devices are reachable space-wide) |
| `nodes` | **Node**: opaque id, display name (admin app only), owner member, the [five switches](nodes.md), overlay addresses, WireGuard public key, offered transports and their credentials, camouflage target; **own** or **shared** (another space's node, used through a grant) |
| `hosting` | **HostingGrant**: shared node, guest space's public key, bandwidth cap, ingress and egress granted (at most what the node allows), state (`offered`, `accepted`, `revoked`). Offered and accepted as signed tokens passed out of band between the two admins, like invites |
| `topology` | **HopGroup**: members + selection policy. **Chain**: ordered hops (nodes or hop groups); invariants: hops distinct, first hop allows ingress, last hop allows egress (for a shared node: as granted to this space), and for a hop group every member does |
| `policy` | **RuleSet**: the space's default routing rules |
| `invites` | **Invite**: single-use, expiring join token carrying the space public key and the first node to contact; rendered as link and QR code. Redeeming one creates a **pending device**, not an active one (see Joining) |
| `provisioning` | Turning a fresh Linux box into a node over SSH, hardening included (volatile journald, no on-disk logs) |
| `publishing` | A projector: on any change, rebuild the space's map, bump its version, seal each node's part, sign, push out |
| `telemetry` | Opens the nodes' sealed telemetry records; 24 h rolling retention; node owners see per-space volume on their nodes, guests see only their own slice |

Events (`NodeJoined`, `NodeRemoved`, `MemberRemoved`, `GrantAccepted`, `GrantRevoked`, `ChainChanged`, `PolicyChanged`, `MapPublished`, `PathDegraded`, `TransportBlocked`) drive publishing and the dashboards.

## The signed map

One per space: a signed envelope with a header (space id, key epoch, version, the space's signing and recovery public keys, hashes of list files) and **one sealed section per node**, sealed to that node's own map key. Each section holds only what its node needs: a server, its switches (ingress, relay, egress, each off unless set) and listeners; an entry node, the devices it accepts with their credentials' verifiers and its links' settings; a relay, its forwarding table; an exit node, the WireGuard keys and overlay addresses of devices allowed to use it; a device, its rules, chains, reachable peers with their candidate first hops, and the entry nodes' endpoints.

- **The envelope links nothing to a node.** Sections carry no recipient id, and their count and length are padded and their order shuffled, so the envelope reveals neither which section is whose, nor a relay's from a device's or a dummy, nor how many nodes a space has (S6) beyond a size bucket (RR45).
- **Maps only move forward.** Versions only go up, ordered by **(key epoch, version)**; nodes accept a valid envelope with a higher version from anyone, including other nodes, but each can open only its own section. Rollback is impossible, and there is no expiry, so offline networks keep working. Revocation is a new version without the node.
- **A new map spreads by itself** (TP-037). Put on any one node, it goes from device to server and server to device until every node has it, with no timer of its own and no extra message on an idle link. Neighbors tell each other their map's version in the links' probes ([path-liveness](path-liveness.md#acks-in-the-frames)). On a difference the device connects to the server inside the tunnel, on the port lists use, and whichever has the newer map sends it whole ([`blobs`](../../internal/dataplane/blobs/doc.go), "Maps"). A device with ingress on answers here as a server does, and asks as a device. Servers aren't always each other's peers, so devices carry it: one that took a map offers it to every server among its peers. Only a WireGuard peer gets a map or hands one in. A received map is checked and written over `map.bin`, and goes from there as a copied file would, so a map has one way into a node; on a server the worker that received it only passes it on, and the supervisor checks it as a stranger's ([`agent`](../../internal/agent/doc.go), "Taking a new map"). It doesn't reach a server that is no device's peer (one only passed through), a server behind another that was down until every device had reconnected, or a node that no longer links to any on the new map: those get it by hand.
- **A new map keeps the links it doesn't change** (owner, TP-356). The builder keeps each link's secret, and each `reality` listener's key, from map to map. It replaces all of them together, with the first map built 30 days after the last change or when told to. The old ones work for 30 more days, which the map tells both ends, so there are never more than two; both ends then drop them without a new map. A dialer whose new secret is refused tries the old one at the same address, before the link's next transport; one that hears nothing, as `udp` does then, tries the link's other endpoints first. So a node that has missed a map keeps its links, though one that prefers `udp` may run over `reality` meanwhile. Secrets go by node id: nothing of a removed node, or of one with new keys, is accepted. Mechanism: [`devmap`](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/doc.go), "Link secrets".
- **A map that would cut a node off isn't built** (owner, TP-357), unless forced: one after which the network could bring a node neither this map nor the next. Mechanism: [`devmap`](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/doc.go), "A map that would cut nodes off". A path over `p2p` alone isn't counted, so in a space without a server nothing is checked.
- **Format changes never strand a node.** The format number and the header stay where format 1 has them, so any node can tell which space and version a newer envelope is; new fields are ignored by older nodes; fields they must not ignore roll out per section, each naming the lowest reader that understands it; **the format number is bumped only after the release that reads the new format has rolled out through format-1 maps**. One exception, taken knowingly: section reader 2 (the configuration revision, [config-revision](config-revision.md)) is a new section layout with no rollout; reader-1 and reader-2 nodes refuse each other's maps, and a node moves across by a cutover, its binary and map replaced together.
- **Recovery key.** Created with the space and kept offline by the admin (printed, or a file on another computer); never in the admin app. It can sign exactly one kind of record: "from key epoch N, the signing key is X", so a lost or stolen admin app is recovered by going over to a new key instead of re-creating the space. The record travels inside every map of its epoch, so a node that was off follows from whatever map it hears of next, and a node's `space.pub` stays as it was. The epoch changes only that way, so a stolen signing key can't freeze the space by signing the highest possible version (neighbors compare the epoch first too), and an old record can't roll the key back. Until the record arrives the stolen key signs on (RR47).
- **Backups and a restore** (owner, TP-036). After every map the admin app writes a backup into one folder its admin picked, sealed to the recovery key, and keeps the last ten: what the last map was built from, the links' secrets, how machines are reached over SSH. No signing key, no node's private key. A restore needs a backup and the recovery key, begins in an empty folder on any computer, and always makes a new signing key. Its epoch is the time, as a map's version is, so its map is newer than all others however old the backup; a computer whose clock is behind the backup refuses. The computer it runs on becomes a node, the old one is up for removal, and Publish brings the map over SSH to the machines the app knows. One that the computer is linked to is enough: the others hear of it from there. Mechanism: [`devmap`](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/doc.go), "Backups".

**Shared nodes and maps.** The node owner's map tells the node which guest spaces it serves: each guest's space id, signing and recovery keys, cap, and the ingress and egress granted. The node then accepts the guest space's envelopes as well, but only for that guest's worker. Only the owner space's listeners are honored on a shared node; the supervisor reads each guest's inbound links from that guest's map to authenticate its connections. To the guest's admin app, the shared node is an endpoint plus the grant, with nothing to provision.

## Joining

- Server: set up from the admin app; [A machine set up over SSH](#a-machine-set-up-over-ssh) below.
- Device: `tpol join <join link>`; [A device joins by a link](#a-device-joins-by-a-link) below.
- Sharing: the node owner runs `thinkpol grant offer <node> --ingress --cap 50mbit`, and the guest admin runs `thinkpol grant accept <token>`.
- Updates: signed release binaries, distributed through the network like list files. The update signing key is pinned on a server when it is provisioned over SSH, which is the anchor; a node whose update fails the signature check keeps running its current binary and never bricks.

## A device joins by a link

Approved by the owner on 2026-12-24 as a first version; a richer process may follow. TP-039, TP-362 and TP-363 build it.

**In short:** a join link reserves a place for one machine on one server, or on a home computer with ingress on. The machine makes its own keys, connects to that place and leaves a join request. When the admin approves, the machine gets a secret of its own and its first map inside the tunnel, as every machine does, and the place ends.

- **The join link**, `thinkpol://join/…`, about 250 characters, holds: the server's address, camouflage name and public key; the secret of this one place; the space's id and signing key, so the machine takes only a map signed by this admin; the admin app's public key, which the join request is sealed to; the end date. One to a home computer holds, in place of an address, what a [`p2p` link](overlay.md#when-the-spaces-servers-cant-be-reached) opens by: that computer's WireGuard key, STUN servers and Nostr relays, so the space needs both turned on. It lives 7 days (owner, 2026-12-24). It is given to the installed thinkpol: with `tpol join <join link>`, and by opening it once the tray app is there, since macOS lets only an app register a kind of link.
- **The place** is in the map, inside that server's sealed section: "a machine may connect with this secret until this date". No keys, no overlay address, no route, so whoever has the link can only ask. It already has the id of the future machine. Without a valid secret the server answers as its camouflage site. A server restart keeps the place. Two things end it with no new map: the end date, and the approved machine coming in with its own secret and a map. From then on the link opens nothing.
- **The join request** is sealed to the admin app and always 512 bytes. The machine that opened the link is the one that joins, and its installed thinkpol fills the join request in and sends it (owner, 2026-12-24). In it: the machine's public keys (the join code covers both, and nothing else in it); what it is: host name, system, thinkpol's version; and what its member would like: another name, and two switches, one independent of the other: **lan** (reach the space's nodes and be reached by them) and **tunnel** (internet traffic through the space). Both off is refused on the machine. The admin sees all of it filled in, and can change the name and the switches. Fields can be added later; an older app skips what it doesn't know. The server can't read a join request, keeps the first one per place in memory only, and tells a second machine that the link was used.
- **The join code.** Both sides compute six digits (`417 702`) from the machine's public keys, the space and the place, and the server never passes them on. Computing it takes about a second on purpose, so a server in the wrong hands can't quickly find keys that give the same code. The two people compare it by voice.
- **Approving** publishes a map with the machine in it, beside its place, which stays for up to 7 more days so that a machine that was off hears of it. The answer there has the machine's own secret, sealed to its key; the link's never connects a node (what somebody else with the link can do: [RR101](../../RESIDUAL-RISKS.md)). Making a link, approving and declining send a map at once, with only that change in it; the admin's other changes wait for Publish (owner, 2026-12-24). The server tells the waiting machine, which opens the tunnel and fetches the map from it, now as a WireGuard peer: a map never travels outside the tunnel. At a home computer both ends keep the way that the question came by, and go on there with the machine's own secret (TP-453).
- **What the section gives.** A machine that asked for the tunnel and is approved without it starts in mode lan. Its member can pick the tunnel once a map gives it, and the kill switch that was asked for is on then (TP-453).
- **Stopping** withdraws the join request, if the server is reached at that moment. **A join link stays with the first machine that used it:** the place keeps that machine's tag and tells every other that the link was used. The machine keeps its keys for the link until that ends, it opens another, begins a space or joins, so the same link goes on there, with the same join code. After an approval the machine is in the map until the admin removes it.
- **Declining** ends the place, and the machine is told (owner, 2026-12-24). The map keeps the place marked as declined until its end date, so a machine that was off is told too.
- **A machine that is in another space** leaves it for none as its member accepts the link, and has it [in its list](desktop-client.md#desktop-client) still (owner, 2026-12-28).
- **The admin app may be off** for days: the join request waits on the server, and the machine sends it again if the server restarted.
- **Not handled:** the link's server is blocked (make a link through another one); somebody else used the link first (decline, make a new one); somebody has taken over the member's chat account (only a voice shows it).

Mechanism: [`join`](../../join/doc.go), and [`netmap`](../../netmap/doc.go) for the place.

A server joins the same way later. It also has to be told on the machine itself that it is a server, and the first server of a space can't join by a link.

## A new space

Approved by the owner on 2026-12-27; TP-408 builds it. A space begins in the admin app, not in a file written by hand.

- The admin names the space, and the app makes its keys.
- **The recovery key is shown once,** to save or to print, and the app doesn't keep it. There is no going on without one of the two: nobody comes back for it later.
- **The computer the app runs on is the first node** and joins without a link: the admin sits at it, so there is nobody to compare a code with. The local API gets two calls for that, "make keys and tell me the public ones" and "this is your first map". Whoever may use them could join by a link before.
- **The first Publish goes to this computer last,** once every machine set up over SSH has the map: from then on the computer's traffic may go nowhere but through them, `ssh` included.
- **It needs no server** (TP-428). Its first map may have this computer alone, which then takes no tunnel, as nothing would carry it. Others join at this computer once it has ingress in a map, its own `config.json` allows that, and the space's STUN servers and Nostr relays are on; the app makes no link before, and says what is missing.

## A machine set up over SSH

Approved by the owner on 2026-12-27; TP-038 builds it.

**In short:** the admin drags a machine onto the canvas and gives its SSH address. The app looks at it, asks for its switches and which site it should look like, and sets it up as a node. The next Publish sends its first map.

- **Through the computer's own `ssh`,** with the admin's keys and settings. The app never sees a key or a password. A machine that only knows a password needs one command first, which the window shows.
- **It looks before it changes anything:** the system, the rights, the clock, whether the port is free.
- **The five switches** ([one rank of nodes](nodes.md)) are one list in the same window: ingress, relay, egress, LAN, tunnel (owner, 2026-12-27). On beforehand are those that [the space's defaults](configuration.md#defaults-from-the-space) turn on, without LAN beside ingress, relay or egress, which make it a server, and `Set up` waits until one is. The address, the port and the site are asked for only with ingress on. The machine's `config.json` allows ingress, relay and egress exactly as picked, so a stolen signing key can't make it an exit. Another one later is picked in the app too, which changes both the machine and the map. One turned off leaves the map first, and `config.json` once that map is out and the machine is reached.
- **The admin types the site,** and the machine checks from where it stands that the site fits. The app offers no list: the same few sites on many nodes would give them away.
- **Set up** installs thinkpol as a system service, never in a container, has the machine make its own keys, keeps the system's journal in memory, and starts thinkpol with the system.
- **Every step can run again.** After a connection that broke half way `Go on` continues, and the same button repairs the node later. Keys that are there stay.
- **The first map goes over SSH,** since the node is nobody's peer yet. The next ones come by themselves.
- **Until thinkpol comes as a download** (TP-360) the app brings the Linux build along.
- **Not in the first version:** tunnel (the answers to the admin's `ssh` would go through the space, and the app would lose the machine), updating thinkpol on a node, `sudo` with a password, moving a node to another machine with its keys, anything but Linux, ingress on a machine without a public address.

## Kernel usage

`config`, `app`, `httpapi` and `sqlite` for the admin app. The node agent uses `config`, `app`, `grpckit`, `ddd` (the local API's refusals) and `observability`. There is no DDD in the packet path, which is plain ports and adapters: packets aren't domain events.

**Protobuf contracts live in this repo** under `proto/`, buf-managed (the map format, the local service API, the admin app's node API), never in go-kernel's `contracts/`. This is a deliberate thinkpol-only exception to the kernel convention of hosting consumers' contracts: these schemas are wire formats between thinkpol's own binaries, not contracts between separate services.
