# Server agent

How thinkpol runs on a node that only serves, here a *server*: closed off from the machine it is on, with `isolation` in its [`config.json`](configuration.md#configjson). [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Server agent: one worker per space

Three processes: the **supervisor**, the **gate**, and one **worker** for the space. The supervisor is made to run several workers, one for each space, and keeps them apart; the service gives it one space.

- **The worker lives in its own network namespace,** with its own interface, WireGuard devices, routes, firewall and resolver. Spaces can't see each other's packets because they don't share a network stack, not because the code is careful.
- **It is sandboxed.** Its rights hold only inside its namespaces, it can't read the node's keys on disk, and it never outlives the supervisor. If it crashes, the supervisor starts it again in a fresh namespace.
- **The host keeps the spaces apart.** A space can send only from its own transit address and receive only replies to its own connections, so a forged packet can't touch another space or the host.
- **The gate has the public address** and reads everything that strangers send. It has a user of its own and no rights on the machine. The supervisor opens the ports, hands them to it and reads none. The gate checks who may come in and hands the traffic to the space's worker. Everybody else sees the site that the server imitates (`reality`), or nothing (`udp`; RR30).
- **A gate that is taken over costs little** (RR37). It holds the secrets of the links and no WireGuard key, no map and no names. The firewall lets it answer what came in, reach the imitated sites, and send UDP from its own ports, nothing else. The supervisor and the workers trust its word as little as a stranger's. The supervisor starts it again when it ends or stops answering, and whenever the list of public ports changes. `reality` links that are up go on meanwhile, `udp` links and new ones wait some seconds.
- **A worker answers its peers and nobody else.** Its replies leave only to addresses that its space's own packets lately came from. The one exception is the site that `reality` imitates (RR64).
- **A replayed connection is no way to find a server.** On `reality` it gets exactly what a stranger gets. `udp` drops it. What was seen is remembered in memory alone; on disk it would be a record of who connected when. So after a restart, whatever was sent before it is refused, which leaves the small gaps of RR34. The price: a device whose clock is behind the server's can't connect for as long as it is behind, at most five minutes.
- **Everything kept about strangers has a limit.** Where forgetting would let a replay in, a full memory refuses instead.
- **Each server imitates a site of its own.** One default for all would be a mark that they belong together. The admin types the site, and the node checks that it fits.
- **Egress:** members leave by the server's public address, or by the interface that `egress.interface` names. Only the address families that the map grants pass, and never to private networks or a provider's metadata service, unless `egress.private_prefixes` names them. The supervisor turns the kernel's forwarding on when it is needed and puts it back.
- **With `egress.interface` members have no other way out.** The firewall accepts their packets out of that interface alone, and the routes that lead there refuse without it. So when the interface is gone, members have no internet, and never the server's own address instead. This outlives a crash.
- **A link to another server can be held to that interface too,** if the map says so for one of the link's transports. Another transport can take over by the server's own address when the interface is gone; without one the link stops. A plugin can't use the interface.
- **There is no fair share.** Outside a container nothing limits the memory, processes and bandwidth of a space (RR38); in one, the container's own limits do.

What a server may be asked to do is its owner's to say, in `config.json`; the map acts [within that](overlay.md#node-agent).

## Container mode

With `"isolation": "container"` a server runs in an ordinary container, which is then its space's isolation. The other mode, `"supervisor"`, makes namespaces itself, and inside a container it would need rights that take most of the container's own protection away.

- **One space for each container.** A second is refused.
- **The worker gets no namespace of its own.** It runs in the container as an unprivileged user with the right to change the container's network, `NET_ADMIN`, and no other. It can't read root's files, the node's key among them, and can't touch the supervisor.
- **The firewall rules are the same,** in the container's own namespace. As the worker may change that namespace, they bind a worker that follows its map, not one that was taken over (RR68). A neighbour on the Docker network can't reach the space through the container.
- **[Plugins](transports.md#transport-plugins)** run beside the worker, each as a user of its own without rights. A plugin may answer whoever connects to it and reach the internet, with the same exceptions as members.
- **It runs only in a container.** It refuses to start where `/proc/sys/net` can be written, which means a host or a privileged container, and in the host's network namespace.
- **It reads kernel settings and never writes them.** The command that starts the container sets them. At its start the server checks all that it could need and names the `--sysctl` of each one that is wrong. A map that needs a setting the container lacks is refused, and the node goes on with the map it has (`retrying`).

[Running a relay in a container](../runbook-by-hand.md#running-a-relay-in-a-container) has the whole command, and says what each of its parts is for. The lab starts containers with that very command.
