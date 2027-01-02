# Security

What thinkpol protects against and how: the threat model, the rules that every part keeps to, the IPv6 guard, the kill switch, and what is on a node that falls into other hands. Read it before the other design files. Where the design falls short is in [known gaps](../../RESIDUAL-RISKS.md), whose rows are cited here as `RRn`. [DESIGN.md](../../DESIGN.md) is the index.

## Threat model

Somebody controls the network between a member and the internet: they can watch it, block what they recognise, and connect to a server to see what answers. They may also get hold of a server or a device.

| They | Answer |
|---|---|
| **recognise a protocol**, by its packets or by names and addresses on a list | WireGuard is never on the wire. Links between nodes use [transports](transports.md), of which `reality` is made to look like ordinary web traffic |
| **connect to a server** to see what it is | A transport reveals nothing before a connection has shown that it knows the secret. `reality` passes strangers on to a real website, `udp` stays silent (RR30, RR31) |
| **study the traffic**: sizes, times, the way TLS is set up | `reality` uses a browser's TLS greeting and hides small sizes. It isn't a browser's traffic, and somebody who looks closely can tell (RR65) |
| **let only listed addresses through** | A chain can begin at a server whose address is on the list, if you have one. thinkpol can't get past such a list by itself (RR50) |
| **take or inspect a server** | A node knows only [what it needs](#node-safety): its own part of the map, ids without names, and no log on disk |
| **take a member's device** | Not prevented. The device holds valid keys, so nobody can tell its new owner from the member. It shows the member's servers and rules, and reaches what the member could. The admin publishes a map without it, and the nodes pass that on (RR52, RR56) |
| **have an app on the device** that looks for a VPN | It sees one: the interface, its routes and the DNS settings are visible to every program (RR51). The split tunnel `domestic-direct` keeps such apps' own traffic out of the tunnel. On a phone the member can list the apps that use it, and the others don't get it as their network |
| **have an app ask a website for its address** | It learns the exit's address, as every site does. See [where the servers stand](#where-the-servers-stand) |

Not defended against: a network that blocks everything unknown, the owner of a node who uses what [it has to see](../../RESIDUAL-RISKS.md#not-defended) or runs a changed program, and somebody who watches both ends and matches the traffic by time and size. Nor is there anything against somebody who records the traffic now and has a quantum computer one day: WireGuard is used without a preshared key.

**The others in the space.** A member trusts the admin, who sets the rules, picks the exits that a member can choose from, and so decides whose machine sees their traffic. Two nodes with a path between them reach each other's open ports like two computers on one network, and thinkpol filters nothing there (RR113): keep the computer's own firewall on.

### Where the servers stand

Somebody who knows an exit's address and sees the connections of a whole network can look up who in that network connects to it. What they find depends on the chain:

| Chain | They find |
|---|---|
| one server is both the entry and the exit | every member |
| an entry inside that network → an exit outside | the entry, and through it every member |
| an entry outside → another exit outside | nobody: the link between the two never crosses that network |
| an entry inside → a relay outside → another exit outside | nobody: only the relay is seen there, and no site learns its address |

So for this purpose an exit should take connections from other servers only.

With [`egress.interface`](server-agent.md#server-agent-one-worker-per-space) members leave by the address of a VPN provider that others use too, and sites learn no address of the space's. A server's link to the next one can leave by that interface as well.

## Rules

1. **WireGuard is the inner layer only.** It encrypts from end to end and never touches the network itself: whatever it sends goes through the path layer and a transport.
2. **Nothing depends on the admin app at run time.** The configuration is a signed map, not a service. Nodes keep the last valid map for as long as it takes. With the admin app closed the network goes on, and only stops changing.
3. **A way to the internet is a list of hops,** chosen for each destination by the rules.
4. **No cipher of our own.** What members send is encrypted by WireGuard, whatever carries it. The ciphers, hashes and handshakes around it come from known libraries, but the project puts some of them together itself. A reviewer should look there first: the seal on `udp` datagrams ([`udp`](../../internal/dataplane/transport/udp/doc.go)), the client's half of REALITY ([`reality`](../../internal/dataplane/transport/reality/doc.go)), the map's sealed sections ([`netmap`](../../netmap/doc.go)), joining and its six digits ([`join`](../../join/doc.go)), and the notes left at a meeting place ([`meeting`](../../internal/dataplane/meeting/doc.go)).
5. **A node knows only what it needs.** It can read its own part of the map alone, and keeps nothing on disk that it could do without.
6. **Spaces never touch.** On a server each space has a process and a network stack of its own.
7. **What a node can't resolve fails closed.** A list that isn't there, a rule or an action it doesn't know, a split tunnel that the map can't build: none of them widens what goes direct or what a transport reveals. The exceptions are deliberate: a device without rules it can read sends everything direct (RR28), and a system that can't host the IPv6 guard still connects (RR10, RR12).

## IPv6

If the local network has IPv6 and the tunnel doesn't carry it, programs connect around the tunnel.

- **IPv6 never leaves by accident.** A device sends it into the tunnel. An exit without IPv6 refuses it there at once, so programs fall back to IPv4. If the space itself carries no IPv6, the device's routes make it unreachable.
- **The guard** is a firewall rule that refuses IPv6 on the physical interfaces, except to the entry nodes, to destinations the rules send direct, and to the resolvers for direct names. It holds programs that choose their own interface, which routes can't. It stays when thinkpol dies.
- **If the guard can't be set,** the device connects all the same, `status` says so, and it is tried again (RR10 to RR16).

## Kill switch

While it is on and the device isn't connected, the computer's firewall refuses everything that isn't on this list:

- the entry nodes, and the links' own connections;
- DHCP, and the neighbour discovery of the local link;
- the local network, if the member allows it: the private subnets the device is on, broadcast and local multicast, but **no DNS**. A home router would pass every name on to the provider (RR62). What thinkpol itself [repeats there](overlay.md#broadcasts) may be for any group, and no router passes it on;
- on Linux: what a [plugin](transports.md#transport-plugins) sends, and the answers of a [public port](nodes.md#processes) and its connections to the site it imitates.

It also holds what the computer routes for others, such as containers and the clients of a hotspot. It doesn't hold containers and virtual machines with a network card of their own (RR61). Refused connections fail at once instead of hanging. While connected, the tunnel and whatever the rules send direct pass too.

- **A layer of its own.** It is separate from the IPv6 guard, and a packet has to pass both: an nftables table on Linux, a pf anchor on macOS, filters on Windows. It is set again every 10 s, so another program's change is repaired within about 15 s (RR58). thinkpol doesn't undo other programs' firewall rules, and `status` says when one of them stands in the way (RR57, RR78).
- **It is the member's to set,** and takes effect at once. `config.json` and the space can have a default. Without one it is off, and it is on for a machine that joins by a link with its internet traffic going through the space.
- **Mode `lan` has none.** It would refuse everything that mode leaves to the system.
- **No pause for login pages.** In a hotel you turn it off, log in, and turn it on again. The apps show clearly that it is off.

**After a crash the device fails closed** if its member sends everything through the tunnel (split tunnel `off` or `domestic-direct`), also with the switch off. This is the *crash posture*. The reason: whoever never touched a setting is the least likely to notice a crash. `fail_closed_after_crash` in `config.json` turns it off. What stays reachable after a crash is what was reachable while connected: the entry nodes, the local network if allowed, and the last direct destinations (RR18). The service starts thinkpol again within seconds, and its first act is to narrow that to the entry nodes until it is connected again.

**A stop is not a disconnect.** When the service is stopped or updated, the rules stay as after a crash, so a failed update leaks nothing. A member's `disconnect` follows the switch: with it off, traffic goes direct.

**The ways out:**

- `thinkpol quit` turns the switch off, disconnects and ends the service.
- `sudo thinkpol rollback`, for a thinkpol that died and won't start: it removes the routes, the guard, the DNS changes and the kill switch, and says part by part what it found. It is refused while thinkpol runs. The next start then stays disconnected; if the switch is on, that start sets it again.
- `sudo thinkpol service uninstall` removes the same, and the service.

**After a crash the service comes back as the member left it,** connected or not. Only the first start after the computer's, and one after `quit`, follow the setting `connect-on-boot`.

**Windows is stricter with DNS.** While the guard or the kill switch is in place, DNS leaves only through thinkpol, the local network's included, because Windows asks every adapter's resolver at once. So a resolver on the local network can't be used in mode `tunnel` (RR85), and after a stop or a crash no names resolve until thinkpol runs again or is rolled back. What Windows routes for others is held differently too (RR88). [Windows](windows.md#dns) has the details.

## Node safety

What somebody finds on a server that they take or inspect:

| | |
|---|---|
| Program and service definition | They show that thinkpol runs there |
| Keys | The node's own, and the space's public ones. The private ones were made on the node |
| Map | The node's own part, opened: the addresses and secrets of its links, and ids. **No names, no rules that it doesn't apply itself, no other node's secrets** |
| Logs | None written by thinkpol. They stay in memory. Under systemd what it prints goes to the system's journal too, which the admin app sets to stay in memory on a machine that it sets up. In container mode thinkpol prints only the error that it ends with and a crash, and the run line has Docker keep neither |
| Telemetry | Only in memory, at most 15 minutes of it, each record encrypted to the admin app. It says which links are up, by which transport and what is wrong, in codes. Never a public address or a destination |

A device's part of the map also names the nodes it may reach. What a node keeps on disk is in [the four places](configuration.md#four-places), which only root can read or change: whoever could replace the space's keys would choose the maps that the node believes. Workers can't read them; the supervisor gives them what they need. Besides, a node writes down what it changed on the computer, so that the next start can undo it after a crash. On macOS that includes the entry nodes' addresses (RR52).

**A device keeps the trace of its last crash,** in a file that only root can read: what a Go program prints as it dies, and never the log. The next start reads it for `thinkpol diag` and empties the file. A server keeps none.

**Keys stay valid until a map leaves the node out.** They are made on the node and readable by root alone; nothing copies them off it. Only `thinkpol keygen`, for spaces run by hand, writes them wherever it is run. They aren't changed by themselves, and nothing notices that a key was stolen (RR56).

## Elsewhere

- [The route table](routing.md#route-table): only the rules decide what goes around the tunnel.
- [DNS](routing.md#dns): names go where their rule sends them.
- [The server agent](server-agent.md#server-agent-one-worker-per-space): a worker answers its peers and nobody else.
- [The signed map](control-plane.md#the-signed-map): nobody can read who a part is for, and maps only move forward.
- [The local API](desktop-client.md#the-local-api): it gives nobody but root a public address, and nobody a key.
