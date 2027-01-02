# Design

How thinkpol works, and why it is built that way. What it does for whom is in the [README](README.md).

thinkpol joins computers, phones and rented Linux servers into one private network, a **space**. Every packet between two nodes is encrypted by WireGuard. Between neighbours it travels over a **transport**, which can be made to look like something else. Traffic to the internet can leave through one server or through a chain of them. All of this is described in one signed file, the **map**, that the space's admin makes on their own computer.

There are two planes. The **data plane** moves packets on every node. The **control plane** decides what the network looks like: the admin app builds the map, and the nodes pass it on to each other. Nodes need the admin app only for a new map, so a space runs on while it is off.

## What to read

These files say what has to stay true, and why. [Security](docs/design/security.md) comes first, as the others assume it.

| To learn | Read |
|---|---|
| what a word means | [Glossary](docs/design/glossary.md) |
| who thinkpol protects from what, the rules that follow, the leak guard, the kill switch | [Security](docs/design/security.md) |
| what isn't covered | [Known gaps](RESIDUAL-RISKS.md) |
| what a node can be: the five switches, and which process does what | [Nodes](docs/design/nodes.md) |
| how packets travel, addresses, direct links between homes | [Overlay](docs/design/overlay.md) |
| what a link looks like on the wire, packet sizes, plugins | [Transports](docs/design/transports.md), [how to write one](docs/writing-a-transport.md) |
| how a node knows that a link works, and when it takes another | [Path liveness](docs/design/path-liveness.md), [Link health](docs/design/link-health.md) |
| which traffic goes where: rules, routes, DNS, lists | [Routing](docs/design/routing.md) |
| how a server is closed off, and how it runs in a container | [Server agent](docs/design/server-agent.md) |
| the admin app, the map, how a machine joins | [Control plane](docs/design/control-plane.md) |
| the app on a member's computer, and the local API | [Desktop client](docs/design/desktop-client.md) |
| what is different on Windows | [Windows](docs/design/windows.md) |
| where a setting lives, and every key of `config.json` | [Configuration](docs/design/configuration.md) |
| the commands, exit codes, JSON, and every file on the machine | [Commands, local API and files](docs/design/api-overview.md) |
| how it is tested beyond unit tests | [The lab and device tests](docs/design/lab.md) |
| how to set up a space by hand | [Runbook](docs/runbook-by-hand.md) |

## Limits

- **Small spaces:** a family or a group of friends, about 10 servers and 20 devices.
- **Rented servers are the admin's:** thinkpol neither rents them nor changes their addresses.
- **No anonymity.** The nodes on a chain are the space's own and know their neighbours, and there is no onion encryption. An exit node sees where members' traffic goes, as an internet provider would.
- **No outside service carries traffic.** STUN servers and Nostr relays help two homes find each other, only in a space whose admin has turned them on.
- **No cipher of its own,** but some [constructions](docs/design/security.md#rules) out of known ones, and nobody from outside has reviewed them.
- **The admin app has one user,** in a browser on the computer that it runs on.
- **No iOS.**

## Where the mechanism lives

Each package's `doc.go` holds its mechanism; this table is the way in.

| Package | Role |
|---|---|
| `cmd/thinkpol` | the program `thinkpol`: the service (`up`) and the command line |
| [`cmd/thinkpol-probe`](cmd/thinkpol-probe/main_windows.go) | asks a Windows computer what [the Windows part](docs/design/windows.md) rests on |
| [`agent`](internal/agent/doc.go) | the node agent: maps, modes, host lock, connection, what a node keeps |
| [`agent/domain`](internal/agent/domain/doc.go) | the rules: what a map makes of a node, its connection's states, what may leave past the kill switch, a member's choices, joining, the last run's trace, a plugin's name |
| [`agent/application/usecases`](internal/agent/application/usecases/doc.go) | what a node is asked for: connecting, quitting, a member's choice, a map, joining, installing a plugin, taking the last run's trace; what they need is `agent/application/ports` |
| [`agent/adapters/host`](internal/agent/adapters/host/doc.go) | the machine's routes, firewall, interfaces and resolvers for the agent; the kill switch, what else is on the host |
| [`agent/adapters/engine`](internal/agent/adapters/engine/doc.go) | running the data plane; p2p links |
| [`agent/adapters/servers`](internal/agent/adapters/servers/spaces.go) | a server's supervisor and its workers for the agent |
| [`agent/adapters/folder`](internal/agent/adapters/folder/folder.go) | the files that make a machine a node of its space: where, checked how, written how |
| [`agent/adapters/crashtrace`](internal/agent/adapters/crashtrace/file.go) | the file a device's service sends the agent's stderr to |
| [`agent/adapters/plugins`](internal/agent/adapters/plugins/installed.go) | the plugins' programs: trying, installing, and whom each runs as |
| [`agent/service`](internal/agent/service/doc.go) | installing the agent as the host's service: the systemd unit, the launchd daemon, the Windows service |
| [`agent/supervisor`](internal/agent/supervisor/doc.go) | servers: isolation, egress, the workers as processes; the gate as a process, a member's machine's too, and that machine's outlet |
| [`agent/gate`](internal/agent/gate/doc.go) | the process that reads what strangers send to a node |
| [`agent/outlet`](internal/agent/outlet/doc.go) | the process that opens members' connections to the internet, where the exit node is a member's machine |
| [`agent/learned`](internal/agent/learned/learned.go) | the rule for addresses learned from a peer, and how many a node may send to |
| [`agent/worker`](internal/agent/worker/doc.go), [`agent/ipc`](internal/agent/ipc/doc.go) | a space's sandboxed data plane and its protocol |
| [`agent/adapters/localapi`](internal/agent/adapters/localapi/doc.go) | the local API: socket, gates, limits |
| [`agent/logring`](internal/agent/logring/doc.go) | the bounded in-memory log ring |
| [`dataplane`](internal/dataplane/doc.go) | the engine: its ports, the overlay's MTU |
| [`dataplane/tun`](internal/dataplane/tun/doc.go) | the overlay interface |
| [`dataplane/router`](internal/dataplane/router/doc.go) | classifying packets by destination; broadcasts inside the space; local reflection on macOS |
| [`dataplane/repeater`](internal/dataplane/repeater/doc.go) | the same broadcasts on the local network |
| [`dataplane/wg`](internal/dataplane/wg/doc.go) | the WireGuard devices, one per egress |
| [`dataplane/path`](internal/dataplane/path/doc.go) | destination routing, liveness, failover; [`path/decide`](internal/dataplane/path/decide/liveness.go) has the rules |
| [`dataplane/transport`](internal/dataplane/transport/doc.go), [`shaping`](internal/shaping/doc.go) | the transport port, shaping, stream transports |
| [`dataplane/transport/udp`](internal/dataplane/transport/udp/doc.go) | `udp`: wire format, replay rules, bounds |
| [`dataplane/transport/p2p`](internal/dataplane/transport/p2p/doc.go) | `p2p`: hole punching, the last way that worked, bounds; its ports' adapters are `p2p/stun`, `p2p/udpask` (the space's servers), `p2p/upnp` and `p2p/tunnel` |
| [`dataplane/meeting`](internal/dataplane/meeting/doc.go) | the notes two nodes leave each other when no server can be reached; `meeting/nostr` is the board |
| [`dataplane/transport/reality`](internal/dataplane/transport/reality/doc.go) | `reality`: the seal, the splice, frames |
| [`dataplane/rules`](internal/dataplane/rules/doc.go) | matchers, split tunnels, what they make of addresses and names |
| [`dataplane/routetable`](internal/dataplane/routetable/doc.go), [`dataplane/netcfg`](internal/dataplane/netcfg/doc.go) | the route table on every OS; routes and rules |
| [`dataplane/ifbind`](internal/dataplane/ifbind/doc.go), [`dataplane/trusteddir`](internal/dataplane/trusteddir/doc.go), [`dataplane/nsthread`](internal/dataplane/nsthread/doc.go) | socket binding; trusted directories; namespace threads |
| [`dataplane/firewall`](internal/dataplane/firewall/doc.go) | the IPv6 leak guard and the kill switch (nftables, pf, the Windows Filtering Platform) |
| [`dataplane/egress`](internal/dataplane/egress/doc.go) | an exit node's uplink |
| [`dataplane/packet`](internal/dataplane/packet/packet.go) | reading an IP packet's headers |
| [`dataplane/ipstack`](internal/dataplane/ipstack/doc.go) | a TCP/IP stack in the process: packets in, sockets out |
| [`dataplane/sites`](internal/dataplane/sites/doc.go) | a connection goes by its site's name |
| [`dataplane/dns`](internal/dataplane/dns/doc.go) | the resolver; pointing the OS at it |
| [`dataplane/blobs`](internal/dataplane/blobs/doc.go), [`lists`](lists/doc.go) | lists and their distribution |
| [`netmap`](netmap/doc.go) | the signed map |
| [`keyfile`](keyfile/doc.go) | the key files: field names, typed values, reading and writing them |
| [`linksettings`](linksettings/doc.go) | what the map says about a `udp` or `reality` link: sizes, checks, the overlay's MTU |
| [`join`](join/doc.go) | joining by a link: its text, the sealed join request, the server's answers, the join code |
| [`apisocket`](apisocket/doc.go) | where the local API is, and its client's connection; on Windows the check of the pipe's owner |
| [`telemetry`](telemetry/doc.go) | what a node tells the admin app of its links and problems, sealed to it |
| `proto` | the buf module; `gen/` is generated |
| [`lab`](lab/doc.go), [lab/README.md](lab/README.md) | the test network in a container |
| [`lab/devicetest`](lab/devicetest/doc.go), [`lab/devicetest/safety`](lab/devicetest/safety/doc.go) | the device-test harness: what a run guarantees, how a plan is written, and its frozen safety core |

### Repository layout

- **OS specifics** are per-OS files (`_linux.go`, `_darwin.go`, `_windows.go`) inside the package they belong to; there is no separate platform tree.
- **What the map builder needs too** ([thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin), the control plane; `netmap`, `keyfile`, `lists`, `linksettings`, `join`, `telemetry`) sits at the top, where another repository can import it; the rest is under `internal/`.
- **Lists** sit outside `dataplane` because both planes use them: built offline (`tpol-admin lists build`), distributed by `dataplane/blobs`, read by the rules.
- **Dependency direction**: `dataplane` and what the map builder needs too import neither `agent` nor go-kernel. The planes meet only through the signed map: this repository never imports thinkpol-admin, but for the lab, which makes its maps with it (`lab/tools`).
- **The agent's rules know no host.** `agent/domain` and `agent/application` import nothing that touches routes, the firewall, interfaces, DNS, the supervisor or the engine; `make lint` refuses it. Package `agent` binds their ports to `agent/adapters`: a node's in `agent.go`, that of a server's worker in `servespace.go`.
- **Processes are infrastructure.** `agent/supervisor`, `agent/worker`, `agent/gate`, `agent/outlet`, their messages (`agent/ipc`) and `agent/service` start, isolate and install processes. They decide nothing about a node, so they stay outside the agent's layers.
- **Domain outside the agent**: `netmap`, `lists` and `internal/dataplane/rules` are what a space and its members decide, not how a host does it, so the agent's domain may import them. thinkpol-admin imports the first two.
- **Mobile**: everything under `dataplane`, `netmap`, `lists`, `linksettings`, `join` and `telemetry` is pure Go; all of it except `tun`, `egress` and `firewall` builds for Android. `mobile/` is the agent as an Android app's library, a Go module of its own, so that gVisor's TCP/IP stack and gomobile are nobody else's dependencies.
