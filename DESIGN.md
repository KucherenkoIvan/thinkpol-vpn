# thinkpol-vpn — Design

A self-hosted virtual network that survives a censor: your devices and VPS nodes form one private network (device ↔ device, device → exit node → internet), traffic between nodes is disguised by pluggable transports, and egress can be chained through several hops. The upkeep story Tailscale gets right — one command to join a node, keys and config handled for you — without its three problems: a WireGuard wire format the censor can block by protocol, clients depending on someone else's servers, and no chaining.

Built for taste, not for a deadline: every layer is a port with swappable adapters, so the interesting parts (transports, routing policy, path selection) stay easy to change. Product name **thinkpol-vpn**; the binary is **`thinkpol`**; the admin app and the tray app are programs of their own, in the repositories [thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin) and [thinkpol-tray](https://github.com/KucherenkoIvan/thinkpol-tray) (owner, 2026-12-24). Requirements, users and the release plan are in [PRD.md](PRD.md); this document is how.

This document is the model: what must stay true, and why. The mechanism (numbers, paths, OS details) is in the package docs, listed in [Where the mechanism lives](#where-the-mechanism-lives). What the design accepts falling short of is in [RESIDUAL-RISKS.md](RESIDUAL-RISKS.md), each case with its ticket (none for what the threat model leaves undefended).

## Security

The threat model, the rules, the IPv6 leak guard, the kill switch and node safety are in [security](docs/design/security.md). Read it first: every other design file assumes it.

## Architecture

Two planes. The **data plane** moves packets on every node; the **control plane** decides what the network looks like and publishes it as the signed map.

Each area's design is a file of its own under `docs/design/`; this file is the entry point and the index:

| File | Topic |
|---|---|
| [Glossary](docs/design/glossary.md) | what each word means, one meaning a word |
| [One rank of nodes](docs/design/nodes.md) | approved 2026-12-27: five switches in place of device and server, the gate (built) |
| [Security](docs/design/security.md) | the threat model, the rules, the IPv6 leak guard, the kill switch, node safety |
| [Overlay](docs/design/overlay.md) | the data plane, IPv6 addressing, destination routing, p2p links, the node agent |
| [Transports](docs/design/transports.md) | the transport port and traffic shape |
| [Path liveness](docs/design/path-liveness.md) | how a link is proven alive: liveness on data, idle probes backing off (TP-080; approved by the owner, 2026-11-22) |
| [Server agent](docs/design/server-agent.md) | the supervisor, the gate, one worker per space, egress, container mode |
| [Routing](docs/design/routing.md) | routing rules, the route table, DNS, lists |
| [Desktop client](docs/design/desktop-client.md) | the client and the local API |
| [Windows](docs/design/windows.md) | approved 2026-12-12, built by the six tickets it lists: the Windows device from the CLI, a detour (owner, 2026-12-12) built alongside what is left before M3 (owner, 2026-12-23): both route layouts, WFP guard and kill switch, DNS, the service, the named-pipe local API |
| [Control plane](docs/design/control-plane.md) | the admin app, the signed map, joining, kernel usage |
| [Censor lab](docs/design/lab.md) | how outside tools, a real browser and probes judge the disguise; device testing |
| [Milestones](docs/design/milestones.md) | the done-when checks, out of scope |
| [Configuration](docs/design/configuration.md) | the three levels (network, node, device), the four places of a node's files, `config.json`'s keys, the key files, `preferences.pb`, precedence, file formats |
| [Configuration revision](docs/design/config-revision.md) | approved 2026-12-11, mostly built: the owner's decisions, the map against `config.json` (TP-312) and what else is still to build |
| [Link health](docs/design/link-health.md) | approved 2026-12-12, built (TP-320, TP-322) but for TP-325 (put off): transports as plugins that judge their own links (`healthy`, `degraded`, `down`), when a node moves to another connection, one endpoint rule with cooldowns; TP-325: `skip_when_degraded`, failover modes `dial`/`probe`/`warm` |
| [API overview](docs/design/api-overview.md) | the user-facing surface as built (CLI, local API, configuration, on-disk state), the planned additions, and a consistency review (TP-139); a snapshot, not a source of truth |
| [API overview: reference](docs/design/api-overview-reference.md) | the overview's command-by-command CLI and local API reference, with example output |

## Where the mechanism lives

Each package's `doc.go` holds its mechanism; this table is the way in.

| Package | Role |
|---|---|
| `cmd/thinkpol` | the one binary (`up`, CLI); composition roots |
| [`cmd/thinkpol-probe`](cmd/thinkpol-probe/main_windows.go) | asks a Windows machine what windows.md rests on; removed once the answers are in |
| [`agent`](internal/agent/doc.go) | the node agent: maps, modes, host lock, connection, what a node keeps |
| [`agent/domain`](internal/agent/domain/doc.go) | the rules: what a map makes of a node, its connection's states, what may leave past the kill switch, a member's choices, joining, the last run's trace, a plugin's name |
| [`agent/application/usecases`](internal/agent/application/usecases/doc.go) | what a node is asked for: connecting, quitting, a member's choice, a map, joining, installing a plugin, taking the last run's trace; what they need is `agent/application/ports` |
| [`agent/adapters/host`](internal/agent/adapters/host/doc.go) | the machine's routes, firewall, interfaces and resolvers for the agent; the kill switch, what else is on the host |
| [`agent/adapters/engine`](internal/agent/adapters/engine/doc.go) | running the data plane; p2p links |
| [`agent/adapters/servers`](internal/agent/adapters/servers/spaces.go) | a server's supervisor and its workers for the agent |
| [`agent/adapters/folder`](internal/agent/adapters/folder/folder.go) | the files that make a machine a node of its space: where, checked how, written how |
| [`agent/adapters/crashtrace`](internal/agent/adapters/crashtrace/file.go) | the file a device's service sends the agent's stderr to |
| [`agent/adapters/plugins`](internal/agent/adapters/plugins/installed.go) | the plugins' programs: trying, installing, and whom each runs as |
| [`agent/service`](internal/agent/service/doc.go) | installing the agent as the host's service: the systemd unit, the launchd daemon, listing the unit's (unsupported) drop-ins |
| [`agent/supervisor`](internal/agent/supervisor/doc.go) | servers: isolation, egress, the workers as processes; the gate as a process, a member's machine's too, and that machine's outlet |
| [`agent/gate`](internal/agent/gate/doc.go) | the process that reads what strangers send to a node |
| [`agent/outlet`](internal/agent/outlet/doc.go) | the process that opens members' connections to the internet, where the exit node is a member's machine |
| [`agent/learned`](internal/agent/learned/learned.go) | the rule for addresses learned from a peer, and how many a node may send to |
| [`agent/worker`](internal/agent/worker/doc.go), [`agent/ipc`](internal/agent/ipc/doc.go) | a space's sandboxed data plane and its protocol |
| [`agent/adapters/localapi`](internal/agent/adapters/localapi/doc.go) | the local API: socket, gates, limits |
| [`agent/logring`](internal/agent/logring/doc.go) | the bounded in-memory log ring |
| [`dataplane`](internal/dataplane/doc.go) | the engine: its ports, the overlay's MTU |
| [`dataplane/tun`](internal/dataplane/tun/doc.go) | the overlay interface |
| [`dataplane/router`](internal/dataplane/router/doc.go) | classifying packets by destination; local reflection on macOS |
| [`dataplane/wg`](internal/dataplane/wg/doc.go) | the WireGuard devices, one per egress |
| [`dataplane/path`](internal/dataplane/path/doc.go) | destination routing, liveness, failover; [`decide`](internal/dataplane/path/decide/liveness.go) has the rules |
| [`dataplane/transport`](internal/dataplane/transport/doc.go), [`shaping`](internal/shaping/doc.go) | the transport port, shaping, stream transports |
| [`dataplane/transport/udp`](internal/dataplane/transport/udp/doc.go) | `udp`: wire format, replay rules, bounds |
| [`dataplane/transport/p2p`](internal/dataplane/transport/p2p/doc.go) | `p2p`: hole punching, the last way that worked, bounds; its ports' adapters are `p2p/stun`, `p2p/udpask` (the space's servers), `p2p/upnp` and `p2p/tunnel` |
| [`dataplane/meeting`](internal/dataplane/meeting/doc.go) | the notes two nodes leave each other when no server can be reached; `meeting/nostr` is the board |
| [`dataplane/transport/reality`](internal/dataplane/transport/reality/doc.go) | `reality`: the seal, the splice, frames |
| [`dataplane/rules`](internal/dataplane/rules/doc.go) | matchers, split tunnels, compilation into prefixes |
| [`dataplane/routetable`](internal/dataplane/routetable/doc.go), [`dataplane/netcfg`](internal/dataplane/netcfg/doc.go) | route-table mode on Linux and macOS; routes and rules |
| [`dataplane/ifbind`](internal/dataplane/ifbind/doc.go), [`dataplane/trusteddir`](internal/dataplane/trusteddir/doc.go), [`dataplane/nsthread`](internal/dataplane/nsthread/doc.go) | socket binding; trusted directories; namespace threads |
| [`dataplane/firewall`](internal/dataplane/firewall/doc.go) | the IPv6 leak guard and the kill switch (nftables, pf) |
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
| [`lab`](lab/doc.go), [lab/README.md](lab/README.md) | the lab |
| [`lab/devicetest`](lab/devicetest/doc.go), [`lab/devicetest/safety`](lab/devicetest/safety/doc.go) | the device-test harness: what a run guarantees, how a plan is written, and its frozen safety core |

### Repository layout

- **OS specifics** are per-OS files (`_linux.go`, `_darwin.go`, `_windows.go`) inside the package they belong to; there is no separate platform tree.
- **What the map builder needs too** ([thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin), the control plane; `netmap`, `keyfile`, `lists`, `linksettings`, `join`, `telemetry`) sits at the top, where another repository can import it; the rest is under `internal/`.
- **Lists** sit outside `dataplane` because both planes use them: built offline (`tpol-admin lists build`), distributed by `dataplane/blobs`, read by the rules.
- **Dependency direction**: `dataplane` and what the map builder needs too import neither `agent` nor go-kernel. The planes meet only through the signed map: this repository never imports thinkpol-admin, but for the lab, which makes its maps with it (`lab/tools`).
- **The agent's rules know no host.** `agent/domain` and `agent/application` import nothing that touches routes, the firewall, interfaces, DNS, the supervisor or the engine; `make lint` refuses it. Package `agent` binds their ports to `agent/adapters`: a node's in `agent.go`, a server's worker's in `servespace.go`.
- **Processes are infrastructure.** `agent/supervisor`, `agent/worker`, `agent/gate`, `agent/outlet`, their messages (`agent/ipc`) and `agent/service` start, isolate and install processes. They decide nothing about a node, so they stay outside the agent's layers.
- **Domain outside the agent**: `netmap`, `lists` and `internal/dataplane/rules` are what a space and its members decide, not how a host does it, so the agent's domain may import them. thinkpol-admin imports the first two.
- **Mobile**: everything under `dataplane`, `netmap`, `lists`, `linksettings`, `join` and `telemetry` is pure Go; all of it except `tun`, `egress` and `firewall` builds for Android. `mobile/` is the agent as an Android app's library, a Go module of its own, so that gVisor's TCP/IP stack and gomobile are nobody else's dependencies.

## Open questions

- **Signing in to the admin app from another device.** For now it answers only the admin's browser on the machine it runs on ([control plane](docs/design/control-plane.md)). Who else may sign in, with what rights, isn't designed (TP-186); overlay reachability is not access control.
