# Glossary

One word has one meaning, in the code, the commands, the apps and the docs. The last column is what the thing isn't called.

A new business word enters this page in the commit that brings it into the code. A second word for a thing, or a second meaning of a word, is a mistake.

## The space

| Word | Means | Not |
|---|---|---|
| **Space** | an isolated network with its own admin, members, nodes, rules, addresses and signing key | mesh, organization |
| **Machine** | any computer, phone or rented server, in a space or not | |
| **This computer** | in the admin app: the machine that the app runs on, whose thinkpol gives it the space's state and takes its maps | this machine |
| **Bare** | of a machine: on the admin app's canvas, to be set up over SSH, and no node yet | |
| **Node** | a machine that is part of a space, whatever its switches | |
| **Switch** | one of the five things the map turns on for a node: [ingress, relay, egress, LAN, tunnel](nodes.md). It lets nodes in, passes on their traffic, lets it out to the internet, reaches the space's nodes and they reach it, sends its own internet traffic through the space | role, kind |
| **Report** | what a member saves and sends by hand to whoever helps them: one text from `thinkpol report` | telemetry, which goes to the admin app by itself; what a worker answers its supervisor, which the code calls a report too |
| **Telemetry**, **record** | what a node with ingress, relay or egress on tells the admin app of its links and problems, and all of it at one moment, sealed to the app | report |
| **Closed off** | how a node runs that only serves: apart from the rest of its machine, in a container or in network namespaces of its own. Its `config.json` says so (`isolation`). In the docs and the admin app such a node is a *server*, one that a member uses a *device*; both are only words, and neither the map nor `config.json` has them | server mode |
| **Isolation** | what a closed off node is kept apart by: `container`, the container that it runs in, or `supervisor`, network namespaces that thinkpol makes. The docs also say *container mode* and *supervisor mode* | a mode of the service |
| **Gate** | on a server and on a member's Linux machine, the process that reads what strangers send to its public ports, with no rights on the machine | gatekeeper |
| **Outlet** | on a member's Linux machine that is an exit node, the process that opens the members' connections to the internet, with no rights on the machine | exit process, proxy |
| **Admin** | runs a space and holds its signing key | operator, administrator |
| **Member** | uses a space from their nodes | user |
| **Node's owner** | whose machine it is; may lend it to a space | operator |
| **User** | only an account on a computer | member |
| **Admin app** | the program an admin builds and publishes the map with | controller, control plane |
| **Map** | the space's whole configuration, signed by its admin | network map |
| **Spec** | the file that a map is built from, `spec.yaml`. The admin app writes it by itself; without the app, the [admin does](../runbook-by-hand.md) | |
| **Section** | the part of the map sealed for one node, the only one it can read | |
| **Default** | what an option is until the member chooses: `config.json`'s, else the space's, from the map, else the built-in one | policy, which a member couldn't change |

## How traffic goes

| Word | Means | Not |
|---|---|---|
| **Overlay** | the space's own WireGuard network: its addresses, and who reaches whom. In the admin app, the layer where it is configured | a mode |
| **Tunnel** | WireGuard's encrypted way from one node to another, over whatever links lie between; also the network interface on the machine by which traffic enters it | link |
| **Chain** | an ordered list of hops that internet traffic takes through the space | route |
| **Hop**, **hop group** | one step of a chain; nodes that can stand in for each other there | |
| **Entry node** | the node of a space that another connects to first | entry server |
| **Exit node** | the last node of a chain, where traffic reaches the internet | exit server |
| **Exit** | what a member picks to leave by: a chain, by its name | the node at its end |
| **Path** | the way from one node to another inside the space, over one link or several | |
| **Rule** | `match -> action`, for an address or a name. The actions are a chain, *direct* and *block* | policy |
| **Direct** | around the space, by the ordinary internet | `p2p` |
| **List** | a set of addresses with a name, such as a country's | geo database |
| **Broadcast** | what a program sends to everybody on the network or to a group, by whatever protocol | |
| **Hearer** | of a node: one whose programs get its broadcasts, as its own programs get theirs | |
| **Copy** | a broadcast on its way to one hearer | |
| **Repeat** | the same broadcast sent out on the sender's local network | |
| **Site address** | an address of the device's own that stands for one site there, so that a rule by name decides a connection | fake IP |

## Between two nodes

| Word | Means | Not |
|---|---|---|
| **Link** | the connection between two neighbours | a join link |
| **Link on demand** | a link that is open only while there is traffic for it, as every link by `p2p` to a device with ingress off is | sleeping link |
| **Suspended** | what a link is that was closed because nobody had anything to say, until the next packet opens it again: a link on demand, any link of a device with `suspend_idle_links` on, or one that the map says it of. `thinkpol status` and the apps say "at rest" | down, idle |
| **Never used** | what a link on demand is until its first packet: nobody knows yet whether it can be had | suspended |
| **Connecting** | what a link is while it is dialed for the first time, or for the first time after it was suspended | down, which it is while it is dialed again after a failure |
| **Down** | what a link is that broke, or whose latest dial failed. `thinkpol status` and the apps say "no answer", whatever the reason | suspended |
| **Rest** | what a machine does while nobody uses it, as a phone with its screen off: its idle links are suspended sooner | sleep, which stops the machine |
| **Neighbour** (in code *neighbor*) | a node there is a link to | peer |
| **Peer** | a node encrypted traffic is exchanged with, however many nodes lie between | neighbor |
| **Transport** | how a link looks on the wire: `udp`, `reality`, `p2p`, or a plugin's | protocol |
| **`p2p`** | the transport between two nodes behind home routers, with no node between them | direct |
| **Last way** | the ports, addresses and secret that a pair's last `p2p` link had, used for a day to open it again without asking through the tunnel | |
| **Meeting place** | where two nodes leave sealed *notes* for each other once none of the space's servers can be reached: Nostr relays, public or the space's own | relay, which is a node |
| **Fallback** | a transport used only while the others fail, and only in automatic | |
| **Automatic**, **order**, **off** | what a member picks for one server: the space's order of transports, an order of their own and nothing else, or no link to it | list |
| **Plugin** | a transport that comes as a program of its own. *Program* is only the file it runs from | |
| **Endpoint** | the address and transport a link is dialed at | |
| **Camouflage** | the ordinary site that strangers see at a node's address | decoy |

## A member's node

| Word | Means | Not |
|---|---|---|
| **Service** | thinkpol running in the background; the app and the command only talk to it | daemon |
| **Setup** | the one file that installs thinkpol on a Windows PC, and updates it | installer |
| **Mode** | what the service takes into the space: `tunnel`, the internet too, or `lan`, only what goes to the space's nodes | network, overlay |
| **Local network** | the network around the machine: printer, router | LAN |
| **Split tunnel** | which internet traffic goes into the space in mode `tunnel`: what the space's rules say, everything, or all but domestic | |
| **Domestic** | in the list of addresses that the admin chose for this, usually those of the country that the members live in | |
| **Apps** | on a phone, the only ones that use the tunnel; the others stay outside | |
| **Kill switch** | while it is on and the node isn't connected, nothing leaves the machine but thinkpol's own traffic | leak guard |
| **Leak guard** | while the node is connected, no program gets around the tunnel | kill switch |
| **Crash trace** | what the last run wrote as it crashed, or the error it ended with; only a member's node keeps one | log |
| **Connect**, **disconnect** | turn the connection on and off; the service keeps running | start, quit |
| **Refresh** | ask every link how it is now, rather than wait for its next probe or dial | reload |
| **Start**, **quit** | start and end the service; quit turns the kill switch off first | connect, disconnect |

## Joining and the map

| Word | Means | Not |
|---|---|---|
| **Invite** | an admin's offer for one machine, with an end date | join link |
| **Join link** | the text of an invite, `thinkpol://join/…` | link |
| **Join request** | what a machine sends to join, with the switches *tunnel* and *lan*, named as the modes | request |
| **Join code** | the six digits both sides compare | code |
| **Withdrawn** | a join request that its machine took back, as its member stopped joining | cancelled |
| **Declined** | what the admin said to a join request | rejected |
| **Rejected** | parts of a map a node doesn't run, because its own `config.json` doesn't allow them or it can't use them | left out, declined |
| **Removed** | the newest map has no section for this node | left |
| **Active space** | the one that a device runs, of those it is in; at most one | current space, enrolled |
| **Switch** (to a space) | make another space the active one | connect, one of a node's five switches |
| **Leave** | take this machine out of a space, by its member: its keys, the map and their choices there are removed | quit, disconnect, switch, removed |
| **Place** | the seat an invite keeps in the map until its machine has come in, or its end date | a position on the canvas |
| **Recovery key** | the space's second key, which its admin saves or prints once and the admin app doesn't keep. It is for the day the signing key is lost or stolen | |
| **Recovery record** | what the recovery key signs: from this key epoch on, the signing key is that one | |
| **Key epoch** | which signing key of the space, 0 for the first | |
| **Backup** | a file with what the admin app needs to go on elsewhere, sealed to the recovery key | |
| **Restore** | make the space's admin app anew from a backup and the recovery key. Of an earlier map: its network becomes the draft | |
| **First map** | the one that makes a machine a node, when no peer can hand it over yet | |
| **Draft** | the admin's changes that aren't published yet | |
| **Publish** | sign a new map and send it to the space | deploy, push |
| **Cut off** | a node that a new map would leave without a way to get the next one | |

## Inside the service, for the code only

| Word | Means |
|---|---|
| **Agent** | the code of the service |
| **Supervisor**, **worker** | on a node that runs closed off: the part that owns the machine's network, and the confined process that runs the space |
| **Engine** | one running data plane |
| **Membership** | what the newest map makes of a node |
| **Out**, **mismatch** | *out*: the node runs nothing of the map, because it is removed or because of a *mismatch*: the map asks for what the node doesn't do as it runs |
| **Choice**, **settings** | *choice*: what a member picked for one thing their node does (its mode, the kill switch), or its owner in `config.json` or the space's admin in the map did for them; *settings*: what the node runs with, each the choice that stands |
| **Source** | whose word a setting is: the member's, `config.json`'s, the space's or the build's |
| **Folder** | the files that make a machine a node of each space it is in, with its member's choices and what it joins by |
| **Joining**, **join record** | *joining*: a machine's way into a space, by one join link or as the computer it begins on, until it is in or it is over; *join record*: what it goes on from after a restart |
| **Window**, **holder**, **core** | the three processes of the Android app: what the member sees; what Android knows as the VPN, which stays while the core is away; and the agent |
| **Refused dial** | the far end answered, and doesn't know the link's secret. Not a link that doesn't come up |
| **Meant up** | the connection is up, or comes up by itself as soon as it can |
| **Crash posture** | with the kill switch off, nothing leaves after a crash of a node that was meant up, unless its split tunnel is the space's |
| **Board** | one place where notes are left, in package `meeting`: a Nostr relay |
