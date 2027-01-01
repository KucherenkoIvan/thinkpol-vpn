# Control plane

What decides how a space looks: the admin app, the signed map, and how a machine gets in. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## The admin app

`tpol-admin` is a program of its own, in the repository [thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin). It holds the space's signing key, builds the maps and hands them to the `thinkpol` installed on the same computer. The two share nothing but the map's format and the local API, and `thinkpol`'s own commands talk only to its service.

It runs on whichever computer the admin likes, while they use it: the network needs it only to change. It answers nobody but the admin's browser on that same computer. There is no signing in from another device. Each admin runs their own, so nobody else can sign a map for their space.

A space can also be [run by hand](../runbook-by-hand.md), with maps built by `tpol-admin`'s commands and copied to the nodes.

## The signed map

There is one for each space. Outside it has a header: the space's id, a version, the space's public keys, and the names of its lists by hash. Inside is **one sealed section for each node**, which only that node can open. It holds what the node needs and nothing else:

| Node | Its section has |
|---|---|
| one that others connect to | its listeners, and what each neighbour proves itself with |
| a relay | for each destination, the next hops |
| an exit | the WireGuard keys and addresses of the devices that may use it |
| a device | its rules and chains, the nodes it may reach with the first hops to them, and its servers' addresses |

- **It doesn't say who a section is for.** Their number and sizes are padded and their order is shuffled, so an outsider learns the size of the space only roughly (RR45).
- **Maps only move forward.** A node takes a valid map with a higher version from anybody, other nodes included, and no older one. There is no expiry, so a network that is cut off goes on. To take a node out is to publish a map without it.
- **A removed node is told.** A node that takes a map that ends its link with a neighbour first hands the neighbour that map over the link, and applies it once the neighbour has it, or after 3 s whatever happened ([`blobs`](../../internal/dataplane/blobs/doc.go), "Those a map leaves out"). One that was away isn't told, and in a few other cases (RR117).
- **A new map spreads by itself.** Neighbours tell each other their map's version in the checks that links make anyway ([path liveness](path-liveness.md#acks-in-the-frames)). On a difference, the one with the newer map sends it, whole and inside the tunnel ([`blobs`](../../internal/dataplane/blobs/doc.go), "Maps"). The receiver checks it as a stranger's. Some nodes it can't reach: a server that no device talks to, or a node that has no link to any with the new map. Those get it [by hand](../runbook-by-hand.md#rotating-and-distributing-the-map).
- **A new map keeps the links it doesn't change.** The builder keeps each link's secrets from map to map. It replaces all of them with the first map built 30 days after the last change, or when told to, and the old ones work for 30 more days. So a node that missed a map can still connect. Nothing of a removed node is accepted ([`devmap`](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/doc.go), "Link secrets").
- **A map that would cut a node off isn't built,** unless forced: one after which neither it nor the next map could reach the node through the network. In a space without a server this isn't checked.
- **Formats.** Any node can read the header of a newer format. New fields are ignored by older nodes, and a section that a node must not misread names the lowest version that understands it.
- **The recovery key** is made with the space and kept offline by the admin, never in the app. It can sign one thing only: that the signing key is another one from now on. So a stolen or lost admin computer is recovered from without making the space anew. That statement travels in every later map, and a thief can't outrun it with a higher version. Until it arrives, the stolen key goes on signing (RR47).
- **Backups.** After each map the app writes a backup into a folder the admin picked, encrypted to the recovery key. It has what the next map is made of, but no signing key and no node's private key. A restore always makes a new signing key ([`devmap`](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/internal/devmap/doc.go), "Backups").

## A device joins by a link

A join link reserves a place for one machine, at a server or at a home computer with ingress on. The machine makes its own keys, connects to that place and leaves a join request. When the admin approves, the machine gets a secret of its own and its first map inside the tunnel, and the place ends.

- **The join link,** `thinkpol://join/…`, holds the server's address, the secret of this one place, the space's id and signing key, so that the machine takes only this admin's map, and the admin app's public key. A link to a home computer has what a [`p2p` link](overlay.md#when-the-spaces-servers-cant-be-reached) opens by in place of an address. It lives for 7 days. `tpol join <join link>` takes it, or the desktop app when the link is opened.
- **The place** is in the server's section of the map: a machine may connect with this secret until this date. It gives no address in the space and no route, so whoever has the link can only ask.
- **The join request** is sealed to the admin app; the server can't read it. It has the machine's public keys, its name, system and version, and what its member would like: a name, and the two switches LAN and tunnel. The admin sees all of it and can change it.
- **The join code.** Both sides work out six digits from the machine's keys, the space and the place. The two people compare them by voice. This is what tells the invited machine from one that somebody else opened the link on. Working them out is slow on purpose, so nobody can quickly find keys with the same code.
- **Approving** publishes a map at once, with only this change in it. The machine then opens the tunnel and fetches the map through it: a map's sections never travel outside. If it was approved without the tunnel, it starts in mode `lan`.
- **A join link stays with the first machine that used it.** Others are told that it was used. What somebody else can do with the link is in RR101.
- **Declining** ends the place, and the machine is told. So is one that was off meanwhile, until the link's end date.
- **A machine that is in another space** leaves it for none as its member accepts the link, and still has it [in its list](desktop-client.md#desktop-client).
- **The admin app may be off.** The request waits on the server, and the machine sends it again if the server restarted.

If the link's server is blocked, make a link through another one. Mechanism: [`join`](../../join/doc.go), and [`netmap`](../../netmap/doc.go) for the place.

## A new space

A space begins in the admin app.

- The admin names the space, and the app makes its keys.
- **The recovery key is shown once,** to save or to print, and the app doesn't keep it.
- **The computer that the app runs on is the first node.** It joins without a link, as the admin sits at it: over the local API the app has thinkpol make its keys, and hands it the first map.
- **The first Publish goes to this computer last,** once every machine set up over SSH has the map. From then on this computer's traffic may go nowhere but through them, `ssh` included.
- **A space needs no server.** Others can join at this computer if the map and its own `config.json` give it ingress, and the space's STUN servers and Nostr relays are on.

## A machine set up over SSH

The admin gives a machine's SSH address, and the app sets it up as a node. The next Publish sends its first map.

- **By the computer's own `ssh`,** with the admin's keys and settings. The app never sees a key or a password.
- **It looks before it changes anything:** the system, the rights, the clock, whether the port is free.
- **The admin picks the [switches](nodes.md).** The machine's `config.json` then allows exactly those of ingress, relay and egress, so a stolen signing key can't turn on another. A switch that is turned off later leaves the map first and `config.json` after.
- **The admin types the site that the server imitates,** and the machine checks from where it stands that the site fits. The app suggests none: the same few sites on many servers would give them away.
- **Set up** installs thinkpol as a system service, has the machine make its own keys, and keeps the system's journal in memory. Each step can run again, after a broken connection or to repair the node.
- **It can't** set up anything but Linux, give a server's own traffic to the tunnel (the app would lose the machine), update thinkpol on a node, or move a node to another machine with its keys.

## Kernel usage

The admin app and the agent are built with [go-kernel](https://github.com/KucherenkoIvan/go-kernel) and follow its architecture docs. The packet path uses none of it: it is plain ports and adapters, and imports neither the kernel nor the agent.

**The protobuf contracts live in this repository** under `proto/`: the map's format, the local API, the plugins' contract. They are never in go-kernel's `contracts/`, where the kernel would have a consumer's contracts, because they are formats between thinkpol's own programs.
