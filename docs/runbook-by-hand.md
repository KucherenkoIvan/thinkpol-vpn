# Running a space by hand

A space can run without the admin app's page: its maps are built with
`tpol-admin map build`
([thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin)) and
copied to the nodes by hand. This is the runbook for that: rotating
the map, restarting a node after a reboot, updating a binary, and keeping
the nodes' clocks in agreement. What the admin app does or will do (SSH
provisioning, building maps, signed updates, dashboards) is out of scope
here; the design refs are PRD A4/A5,
[docs/design/control-plane.md](design/control-plane.md#the-signed-map) and
[docs/design/server-agent.md](design/server-agent.md#server-agent-one-worker-per-space).

**Read this before you set up a server inside Russia.** Running an entry node
there is a legal risk to you, the person it belongs to, not only a server
you may lose. Since 2025 article 13.52 of the administrative code fines the
owner of hardware or software that gives access to blocked resources,
private persons included. Since 26 June 2026 a hosting provider must stop
serving such an owner (law 210-FZ), and users report virtual machines closed
on suspicion of VPN use. Decide who takes that risk before the first step,
and treat such an entry node as disposable: nothing on it that you can't lose,
and another entry node in every device's list. This isn't legal advice, and the
law changes ([PRD](../PRD.md#risks)).

## What lives where

A **node** (server or device) holds only:

```
/etc/thinkpol/config.json   # the node owner's settings, see below
/var/lib/thinkpol/
  space/                    # what makes it a node of the space
    node.key                # the node's id and private keys
    space.pub               # the space's id and public keys: what every map is verified against
    map.bin                 # the latest map; the node can open only its own section
    seeds/                  # a server's GeoIP list blobs, if it seeds any: files named by their SHA-256
    preferences.pb          # what the member chose for this space on a device, written by the service only
  spaces/                   # the same for each space that a device is in and doesn't run now
  preferences.pb            # what the member chose for the device: kill switch, local network, connect on boot
  crash-trace               # a device's last crash
/var/cache/thinkpol/blobs/  # a device's GeoIP lists, fetched from peers, by space
```

On macOS they are `/private/etc/thinkpol`, `/private/var/lib/thinkpol` and
`/private/var/db/thinkpol-cache`. Everything is root's, files 0600 and
directories 0700: `up` refuses (exit 78) a file, `space/`, `seeds/` or
`blobs/` that anyone else could read, and anything they could change, and
names it.

A node's settings go in `config.json`, one JSON object; a
flag on `up` wins over it. `thinkpol config init`, as root, writes one with
every key that has a default, but those the space can have one for, and never
over an existing one. For a device
(`-mode lan` for one that takes only the space's nodes into it), and for a server
on its own host, with the switches its map may turn on:

```sh
thinkpol config init -mode tunnel
thinkpol config init -isolation supervisor -allow ingress,relay,egress \
  -transports reality,udp
```

Written by hand, a device needs:

```json
{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}
```

and a server:

```json
{
  "isolation": "supervisor",
  "ingress": {}, "relay": {}, "egress": {},
  "transports": {"reality": {}, "udp": {}}
}
```

Every key, its type and its default is in
[docs/design/configuration.md](design/configuration.md#configjson)
(`thinkpol up -help` lists them too). `thinkpol config check`, as root,
prints `ok`, or what `up` would refuse in it; run it where the node runs, a
container's in its container. The keys, the map, `preferences.pb` and the
rest of the host aren't checked. Without a `config.json` a node in a space exits 78 at `up`, and
so it does at `service install`, unless it is given `config init`'s flags, from
which it writes one (a machine in no space needs none: it waits for
`thinkpol join <join link>`); `up -no-config` runs a device on the defaults, for a try by
hand. While `up` refuses to start, a device has no kill switch after a
reboot: it sends in the clear. **A server needs `"isolation"`**: a
node without it runs no map that has it relay, let traffic out or listen: it
opens no listener, takes no link and leaves the box's network alone;
`thinkpol status` shows `isolation_mismatch` and its log says what to change.
A server whose spec lacks `lan: false` and `tunnel: false` shows the same. A
switch or a transport the map gives a node and its
`config.json` doesn't list isn't used, and `thinkpol status` names it
(`switch_not_allowed`, `transport_not_allowed`). An unknown key, a key given
twice, a null, a wrong type or a bad value stops `up` with exit status 78
and a message naming the file and the key; so does a file that isn't root's
or isn't 0600 (`chmod 600` it).
`up` reads the file at start: restart the service after changing it
(`systemctl restart thinkpol`). Don't put settings in a systemd drop-in
(`thinkpol.service.d/`): drop-ins are unsupported, and `thinkpol diag` lists
any it finds.

The **admin's build machine** holds the `keys/` directory: `space.key` (the
signing key — private), `recovery.key` (offline, never on any machine that
runs the network) and `space.pub`, from `tpol-admin space keygen
-recovery-out <dir>`, and every node's `<name>.pub`. A node's keys are made
on the node, with `thinkpol keygen <name>`: only `<name>.pub` comes here.
The spec (`spec.yaml`) describing the space lives next to `keys/`;
`tpol-admin map spec` prints its format.

Never copy `space.key`, `recovery.key` or `link-secrets.json` onto a node: the agent refuses to
start when it finds a space's private key among its files, and a
node that could sign maps breaks the trust model. A node needs only its own
`<name>.key` (as `node.key`), `space.pub` and `map.bin`.

Key files are text, one `field: "value"` line per value, and every key
value carries a prefix naming its kind, so a key pasted into the wrong
line is refused, never used. `node.key` holds `node-id: "tpnid:…"`,
`map-private-key: "tpmapsk:…"` and `wireguard-private-key: "tpwgsk:…"`;
`space.pub` holds `space-id: "tpsid:…"`, `signing-public-key:
"tpsignpk:…"` and `recovery-public-key: "tprecpk:…"`. Every file's fields
are in [the configuration design's table](design/configuration.md#the-space-directory).

The server agent is `thinkpol up`, run as root on the VPS. It serves the
space whenever it runs; its log goes to stderr and an in-memory ring
(`thinkpol logs`, whole to root only), never to disk by the agent's own hand. Run it
as a service: `thinkpol service install`, as root, copies the binary to
`/usr/local/bin/thinkpol`, writes the systemd unit `thinkpol.service`,
makes the `thinkpol` group (the local API's; `-user` adds someone to it)
and starts the agent. It starts at every boot, and systemd starts it again
5 s after any exit. `systemctl reload thinkpol` sends SIGHUP to the agent
alone, which re-reads the map at once; the per-space workers it runs don't
handle SIGHUP, so never signal the whole unit. `thinkpol service uninstall`
stops it, undoes what a crashed agent left (a server's forwarding, firewall
tables and veths included), and removes the unit and the binary; the
`thinkpol` group and the node's files stay. If undoing fails it stops
with the unit and binary still on disk and says what is left; fix that and
run it again, or add `-force` to remove them anyway. To undo what a dead
agent left without uninstalling (a device's routes, DNS changes and kill
switch, which a crash or a stop leaves on purpose, or a server's
forwarding, tables and veths), run `sudo thinkpol rollback` while no
agent runs: it says part by part what is left, and a device's service
then starts disconnected for the rest of the boot. On a device, whether
the service connects at boot is the member's choice: `thinkpol
connect-on-boot on|off`, run by a member of the `thinkpol` group without
root, from the next boot or start after a quit (off by default). Both refuse
while an agent you started by hand holds the host lock: stop it first. Package `agent/service` has the unit and why it is so.

When systemd captures the agent's stderr, journald stores it on disk. The admin
app keeps the journal in memory on a machine it sets up; by hand, put
`Storage=volatile` and `ForwardToSyslog=no` under `[Journal]` in a file in
`/etc/systemd/journald.conf.d/` and restart `systemd-journald`, before thinkpol
first starts.

Without a map yet, a service with its keys waits: put `space/map.bin` there (a new
file, then renamed) and `systemctl reload thinkpol`. `thinkpol node keys <
space.pub` makes a node's keys in place.

## Names and the short command

While a device is connected, it reaches the space's nodes by name:

```
laptop.home.tpol.internal
│      │    └ always the same: a thinkpol name
│      └ the space
└ the node
```

`laptop.home.thinkpol.internal` is the same node. Use the `tpol` form in
saved settings: it is the main one, and programs such as ssh take the two for
different hosts. `.internal` is set aside for private networks, so these names
never hide a real site.

- **Where they come from.** The `name` of the node and the `name` under
  `space` in `spec.yaml`: up to 63 lowercase letters, digits and dashes, no
  dash first or last. Without a space name there are no names. To rename,
  change the spec and [distribute a new map](#rotating-and-distributing-the-map);
  a node's key files are called by its name, so rename them too.
- **Which nodes have one for you.** Your own device and those the spec
  gives it a path to. Names are for devices only: a server, relays included,
  is never told any.
- **When they work.** While connected, with `dns.enabled` on in `config.json`
  (the default). In mode `lan` on Linux they also need systemd-resolved.

`tpol` is the same program as `thinkpol`, shorter to type: `tpol status`.
`thinkpol service install` makes it beside the binary and `service uninstall`
removes it. If another program's `tpol` is there, it stays, install says so,
and you type `thinkpol`. On Windows, install also adds thinkpol's folder to
the machine's `PATH`, so both work in any window opened afterwards.

## Running a relay in a container

A server can run in a plain Docker container in container mode
(`"isolation": "container"`, docs/design/server-agent.md "Container
mode"): the container is its one space's isolation, so it needs no
SYS_ADMIN, no AppArmor or seccomp exception and no writable /proc/sys. One
container serves one space; a second space is another container. The
image holds the `thinkpol` binary at `/usr/local/bin/thinkpol`, mode 0755
(the worker runs it as another user); `/etc/thinkpol` and
`/var/lib/thinkpol` are volumes holding the same files as on any node. The `config.json` is a server's as above, with
`"isolation": "container"`: write it by
hand, or run `thinkpol config init -isolation container -allow ingress,relay
-transports reality` in the container, with the run line below, `--rm` in
place of `-d --restart unless-stopped` and that command in place of
`thinkpol up` (on the host itself it refuses to write a container's). This
is the run line the lab proves (lab tests `TestContainerRelay` and
`TestContainerExit`), for a relay or an exit node with a `reality`
listener.

It is for Docker or Podman (the lab runs Docker; Podman takes the same
flags but is untested). Under LXC (`proc:mixed`) or systemd-nspawn with a
private network, /proc/sys/net is writable and the server refuses to start.

**Pick the port first.** Choose a TCP port P that is free on the host
(443 below is only an example: on a box where something else already
listens on 443, pick another). The map's `reality` listener for this
node must be on P, and the container publishes P on the host as P
(`-p P:P/tcp`): devices dial the host's address on P, so the two sides
of `-p` and the listener's port are the same number.

First a Docker network for this container alone (add `--ipv6` and an
IPv6 subnet for IPv6):

```sh
docker network create thinkpol-relay
```

Then the container:

```sh
docker run -d --name thinkpol-relay --restart unless-stopped \
  --network thinkpol-relay \
  --cap-drop ALL --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add KILL \
  --device /dev/net/tun \
  --read-only --tmpfs /run --tmpfs /tmp \
  --security-opt no-new-privileges \
  --sysctl net.ipv4.conf.all.rp_filter=2 --sysctl net.ipv4.conf.default.rp_filter=2 \
  --sysctl net.ipv4.ip_forward=1 --sysctl net.ipv6.conf.all.forwarding=1 \
  --sysctl net.ipv4.ip_unprivileged_port_start=0 \
  --memory 512m --pids-limit 512 \
  -v thinkpol-config:/etc/thinkpol -v thinkpol-data:/var/lib/thinkpol \
  -p 443:443/tcp \
  thinkpol thinkpol up
```

What each capability is for, and nothing else is needed:

| Capability | For |
|---|---|
| `NET_ADMIN` | the supervisor's nftables table and routes; the worker's TUN, routes and tables |
| `SETUID`, `SETGID` | starting the worker and the gate, which reads what strangers send, each as its own unprivileged user (uid and gid 2000300000 and 2000299999) with no supplementary groups, so they can't read root's files in the container, the node's key included |
| `KILL` | stopping the gate, and a worker that doesn't stop when asked: other users' processes |

`-p 443:443/tcp` is P = 443; use your P on both sides. On a host booted
with `ipv6.disable=1`, Docker refuses `--sysctl
net.ipv6.conf.all.forwarding=1` (there is no such sysctl): drop that flag
there; the server takes IPv6 forwarding being absent as a kernel without
IPv6.

Docker's default AppArmor and seccomp profiles stay on: don't add
`--privileged`, `apparmor=unconfined` or a seccomp profile, or share any
of the host's namespaces (`--pid host`, `--userns host` and the like).

**The network is the container's alone.** The worker holds NET_ADMIN in
the container's namespace, so a worker taken over could take another
endpoint's address on the same Docker network (its MAC or IP, gratuitous
ARP) and receive that endpoint's traffic (RESIDUAL-RISKS.md RR68). On a
network with no other container there is nobody to impersonate. Never
use the default bridge, which every container without `--network`
shares, nor `--network host`: the server refuses to start in the host's
network namespace.

**The sysctls are set on the run line.** In container mode the server
reads sysctls and never writes them: at its start it checks every one it
could need, whatever the map says, and stops naming the `--sysctl` that
sets one that is wrong: loose reverse-path filtering (0 or 2),
forwarding in both families (a relay forwards nothing, but a later map
may make the node an exit node), and `ip_unprivileged_port_start` 0 so the
listener on P (if below 1024) and the worker's resolver on 53 need no NET_BIND_SERVICE
(Docker's default on a network of the container's own; with
`--cap-add NET_BIND_SERVICE` it isn't checked). Forwarding is safe on: the
server's table forwards only what the space's map grants. A map that
needs forwarding the container somehow lacks is refused untouched: the
node keeps serving the map it has, `thinkpol status` shows `retrying` and
the log names the sysctl. The server also refuses to start where
`/proc/sys/net` is writable (a host, or a privileged container): container
mode is for a plain container only.

**The limits** (`--memory`, `--pids-limit`) are the space's: in container
mode the container's cgroup is its worker's, so they bound what a worker
taken over can take from the host. Size them for the space's traffic.

`docker exec thinkpol-relay thinkpol status` shows the relay as on any
server (one worker, no veth); `docker logs thinkpol-relay` its log. To
update the binary, build a new image and recreate the container: the
volumes keep the node's files. A map rotation copies `map.bin` into the data
volume's `space/` the same way as onto a server (staged, then renamed over the old one).

## Sending members out by a VPN provider

Apps on members' phones ask sites what address they come from. By default the
answer is the exit node's. With `egress.interface` members' internet traffic
and the exit node's DNS questions leave by a network interface you name, such as a
WireGuard tunnel to a VPN provider, and sites see the provider's address. The
links between your servers keep the server's own, but for those you send out by it
too (below).

The interface is yours to make. Take the provider's WireGuard configuration,
and in its `[Interface]` section

- add `Table = off`, so that the server's own traffic, your SSH session
  included, stays where it is;
- remove the `DNS` line, which would change the server's own DNS.

Save it as `/etc/wireguard/exit0.conf` (mode 0600) and bring it up, now and at
each boot:

```sh
systemctl enable --now wg-quick@exit0
```

Then name it in the exit node's `config.json` and restart the service:

```json
"egress": {"interface": "exit0"}
```

It must be point-to-point (WireGuard and TUN interfaces are), and members get
the families it has an address of, private ones included.

**To check it**, open a "what is my address" site on a connected member: it
must show the provider's address, over IPv4 and IPv6. On the server `thinkpol
status` says `uplink: exit0`. While the interface is missing or down members
have no internet, never the server's address instead: the status then says
`uplink: none (interface_down: exit0)` with the health problem
`egress_interface_down`. When the interface is up but the provider doesn't
answer, traffic stops and the status doesn't say why: `wg show exit0` has the
last handshake.

**The link to the next server** can leave by the interface too. In the map's
spec, name the transports that do:

```yaml
links:
  - between: [server-1, server-2]   # server-1 comes first in nodes, so it dials
    transports: [reality, udp]
    by_egress_interface: [reality]
```

server-1 needs `"egress": {"interface": "exit0"}` in its `config.json`, also when
it is no exit node in the map. `reality` then goes by the interface and by nothing
else; `udp`, not named, takes over by the server's own uplink while the
interface is gone. Leave `udp` out and the link stops instead. A server without
the interface in its `config.json` passes such a transport over: `thinkpol
status -json` has it under `skipped`, "no egress interface to leave by". Update
server-1 first: an older version refuses the map and keeps the one it has.

- It hides server-2 from whoever watches server-1's network, who sees only the
  tunnel to the provider, and server-1's address from server-2 and its network,
  who see the provider's.
- It hides neither from the provider, and whoever sees both ends, the provider
  included, can still match the traffic by time and size. A fallback by the
  uplink shows server-2 on server-1's network each time it takes over.
- `reality` fits any interface. `udp` by the interface needs `link_mtu` on
  server-1: the interface's MTU, plus 20 if server-2's address is IPv4. Below
  1460 the paths through that link carry no IPv6 inside the space.

**A server in a container** needs the interface inside the container's network
namespace, under the name in its `config.json`. A WireGuard interface made on
the host and moved in keeps its tunnel on the host's network. Its addresses
(the configuration's `Address`) are set after the move, and all of it again
after each start of the container:

```sh
ip link add exit0 type wireguard
wg-quick strip exit0 | wg setconf exit0 /dev/stdin
pid=$(docker inspect -f '{{.State.Pid}}' thinkpol-relay)
ip link set exit0 netns "$pid"
nsenter -t "$pid" -n ip addr add 192.0.2.2/32 dev exit0
nsenter -t "$pid" -n ip link set exit0 mtu 1280 up
```

An interface made inside the container instead sends its tunnel from there. If
its peer has a private address, add that address to
`egress.private_prefixes` (`192.0.2.1/32`): without it members' name
lookups fail, and the status says nothing about it.

**Example: Cloudflare WARP**, which is free. The tool that makes a WireGuard
configuration for it, [`wgcf`](https://github.com/ViRb3/wgcf), is unofficial:
Cloudflare can end an account made with it, and then members have no internet
until you make a new one the same way.

```sh
wgcf register   # an account, in wgcf-account.toml
wgcf generate   # the configuration, wgcf-profile.conf
```

Edit `wgcf-profile.conf` as above and save it as `/etc/wireguard/exit0.conf`.

## Rotating and distributing the map

The nodes follow the newest map they are given. To change the network you
issue a new map version and put it on **one** node that stays in the space
and is connected: devices and servers hand it to each other from there,
usually within a few minutes (`thinkpol status` shows each one's map
version).

Copy it by hand to

- every node, when the build says that the link secrets of the map before
  were not kept: nodes on the two maps can't link to each other, so nothing
  can carry it;
- a node that the build names as cut off (it builds such a map only with
  `-force`), or that is more than one map behind when its links change;
- a server that no device has as a peer: one that every path only passes
  through (the ends of a path in the spec are peers);
- a server only reached through another one, if it was down while the map
  spread and `thinkpol status` still shows the old version once it is back;
- a node that can reach none of its servers;
- a node whose log says it couldn't save the newer map.

A node the new map removes isn't told, and gets nothing from the others.

1. Edit `spec.yaml`.
2. Build the map:

   ```sh
   tpol-admin map build -keys keys -out map.bin spec.yaml
   ```

   It takes a version past the map at `-out`, so nodes take it. `tpol-admin
   map inspect -keys keys map.bin` shows what it says.

   The links' secrets are kept in `keys/link-secrets.json`, as private as
   `space.key`: keep it with the keys and back it up with them. A map keeps
   the secrets of the links it doesn't change. The first map built 30 days
   after they were made replaces them all, and says so; the old ones work for
   30 more days, so a node that misses a map still connects for that long, and
   both ends drop them by themselves then. A map built only to try something
   counts too: the file follows the last map built, so a node left out of it
   gets new secrets when it comes back, and a map that says every secret is new
   has to be distributed. Back the file up again after such a map: an older copy
   leads to new secrets that no node has.

   `tpol-admin map rotate` (same flags) replaces every secret now, whatever
   their age, for instance after a copy of the file got out. While
   the old ones of an earlier change still work it refuses and says until when;
   `-force` ends them, and cuts off the nodes that have nothing newer until
   they get the map. If secrets are known to others, only their end shuts
   those out: rotate, distribute, then rotate with `-force` and distribute
   again.

   Without the file (the first build with a version that keeps it, or a lost
   one) every link gets a new secret, and nodes on the map before can't link
   to nodes on the new one: the build says so, and that map has to reach every
   node promptly.

   The file also remembers what the last map's nodes are reached by. A map that
   would leave a node where neither it nor the next map could reach it through
   the network isn't built: the build names each such node, why, and what to do
   instead. A server moves in two maps, for example: first with both addresses
   in the spec, then, once every node has that map, with the new one only.
   `tpol-admin map build -force` builds it anyway, and those nodes need it by hand. A
   rotation can't be forced past this: build that map first, then rotate.
3. Put `map.bin` on one node, and on those listed above:

   - **Devices** have no SSH path: deliver the file through
     whatever channel you use for device config. Stage it in the device's
     `space/` under a temporary name and rename it over `map.bin`
     (same directory, same filesystem — no torn write), the same way as
     for servers.
   - **Servers.** Reach them by their **public** addresses from the spec:
     a link that the map changes, or whose secret it replaces, reconnects.
     Per server, stage the file in a
     directory made on the node, copy it into `space/` under a
     temporary name, and rename it over `map.bin`:

     ```sh
     set -e
     staging=$(ssh root@<node> mktemp -d)
     test -n "$staging"
     scp map.bin root@<node>:"$staging/map.bin"
     ssh root@<node> "install -m 600 -o root -g root \"$staging/map.bin\" /var/lib/thinkpol/space/.map.new && mv -f /var/lib/thinkpol/space/.map.new /var/lib/thinkpol/space/map.bin && rm -rf \"$staging\""
     ```

     The rename is atomic (same directory, same filesystem), so an agent
     that starts or polls mid-copy sees the old map or the new one, never
     a half-written file; `tpol-admin` writes its own output the same
     way. The file must end up owned by root (or the agent's user), 0600.
4. Each node takes the new map within its map poll (5 s) and says so in `thinkpol status` (the map
   version). To take it at once, `ssh root@<node> systemctl reload
   thinkpol` with the service's unit, which sends SIGHUP to the agent's main
   process only. Don't use `systemctl kill -s HUP thinkpol`: it signals
   every process in the unit's cgroup, and a per-space worker there dies
   of the SIGHUP it doesn't handle (the agent restarts it, an outage for
   that space).

Notes:

- Every node gets the same file: the envelope is signed for the whole
  space, and each node can open only its own sealed section inside it.
- Two nodes on different maps link to each other as long as both maps have the
  link with the same addresses and server names, the same end dialing (of two
  servers, the first in the spec), and secrets at most one change apart.
- A node refuses any map older than the one it holds on the normal poll
  path. A restart loads whatever `map.bin` verifies, so replacing the
  file and restarting rolls **that** node back, until a peer hands it the newer
  map again: they still link, as above. To undo a map, issue the old spec as a
  newer one.
- `space.pub` only changes when the space's keys themselves change; nodes
  already hold it.

## After a VPS reboot

The node's files survive; everything else it knew is in memory on purpose
(no logs). Recovery is starting the agent
again:

1. The service starts the agent at boot (with your own service manager,
   start it the way you run it).
2. Check `thinkpol status`: serving, its workers ready.

Nothing else to do. The agent re-derives its firewall and network setup on
start, removes what a dead predecessor left, and keeps serving the map it
has until you give it a new one.

## Updating a binary over SSH

Signed updates distributed through the network come later
(TP-044). Until then, updates are hand-carried, one node at a time, with
`thinkpol service update` (macOS and Linux, as root). It checks the new
binary runs on the node, keeps the installed one, installs the new one and
restarts the agent, waits up to a minute (`-wait`) for the agent to be
back as it was (a device connected if it was, a server serving with its
workers ready), and puts the installed binary back if it isn't. It never
touches the node's settings, keys, map or a member's choices. A relay that runs
in a container is updated by replacing its image instead (TP-297).

1. Build or download the binary for the node's platform (`make build` from
   the revision you trust; verify a release's checksum with whatever
   accompanied it), and copy it to a directory made on the node:

   ```sh
   staging=$(ssh root@<node> mktemp -d)
   scp bin/thinkpol root@<node>:"$staging/thinkpol"
   ```

   Make sure the node has its `config.json` before the new binary runs
   ("What lives where"): a binary reads its settings from nowhere else.
   Without one the update stops before it touches the running agent, and
   says to write one. Check it with the new binary, which says what it
   would refuse:

   ```sh
   ssh root@<node> "chmod 755 \"$staging/thinkpol\" && \"$staging/thinkpol\" config check"
   ```

   A device's kill switch is off unless `config.json` or the member's own
   choice turns it on.

   A binary that kept everything in one state directory (`config.json` in
   `/var/lib/thinkpol`) can't be updated this way: see "Moving a
   space to this release" below.

2. Update. The installed binary runs the update, by its full path (root's
   `PATH` over ssh on macOS doesn't include `/usr/local/bin`). A binary
   from before TP-298 has no `service update`: run the staged one's,
   `"$staging/thinkpol" service update "$staging/thinkpol"`, the first
   time:

   ```sh
   ssh root@<node> "/usr/local/bin/thinkpol service update \"$staging/thinkpol\" && rm -rf \"$staging\""
   ```

   It prints the versions, old → new, and `update done` once the agent is
   back. Exit 1 with `rolled back` means the new agent didn't come back
   within the wait: the old binary runs again and the message says what
   failed; the staging directory stays, to look at. Exit 69 means the
   node isn't back as it was even with the old binary: the message says
   what is installed; the old binary is `/usr/local/bin/thinkpol.previous`,
   and `-rollback` (below) puts it back. Exit 75: another update runs on
   the node. It refuses, changing nothing, a binary that doesn't run on
   the node, one built for another platform, and the installed binary
   itself (`-force` installs it again). Ctrl-C, or the ssh session
   dropping, never leaves it halfway: the first Ctrl-C ends the wait and
   puts the old binary back; an update killed outright leaves the old
   binary installed or kept as `thinkpol.previous`, and the next update
   or rollback settles it first (if the killed one had installed the new
   binary, an update refuses, naming both, and `-rollback` puts the old
   one back).

3. `ssh root@<node> /usr/local/bin/thinkpol status`: the `version` line is the new one;
   a server is serving, its workers ready.

To go back to the binary the last update replaced
(`/usr/local/bin/thinkpol.previous`), with the same wait:

```sh
ssh root@<node> /usr/local/bin/thinkpol service update -rollback
```

A second `-rollback` undoes the first. The restart is the whole outage:
keys and map are on disk, and the agent refuses to start twice on one
host, so a stray manual run changes nothing. On a device the restart's
stop fails closed like a crash (docs/design/security.md, "Kill switch").

## Clocks

Transports rely on clocks: nodes' clocks must agree within five minutes,
and `udp` drops datagrams sealed further from its own clock than that
(docs/design/transports.md, "The map says, the engine converts, the transport decides"). A
node whose clock is off by more cannot link to its peers.

- **Linux nodes:** install and enable chrony (any NTP client will do;
  provisioning sets this up automatically from M4, TP-038):

  ```sh
  apt install chrony           # Debian/Ubuntu; service unit: chrony
  # dnf install chrony         # Fedora/RHEL; service unit: chronyd
  systemctl enable --now chrony  # or chronyd on Fedora/RHEL
  chronyc tracking               # check the "System time" offset is small
  ```

- **Devices:** keep the OS's own automatic date and time on (macOS and
  Windows do this by default).

- **Spotting a clock that is off:** `thinkpol status` has no clock
  problem yet (TP-090). The symptom is links that never come up between
  nodes on the same map version. Compare the clocks of both ends
  (`date -u` on each, `chronyc tracking` on Linux), fix the one that is
  off, and leave the map alone; no restart is needed. A smaller error
  shows only right after a node's agent starts: a peer dialing it whose
  clock runs behind the node's gets no link for as long as it is behind
  (at most five minutes; RESIDUAL-RISKS.md RR34).

## When something is wrong

- `thinkpol status`: the tunnel, which relays answer a device, health
  (problems from a fixed vocabulary), links and drops, a server's worker and
  public listeners, a device's peers.
- `thinkpol logs`: the agent's own log ring (whole to root only).
- `thinkpol report`: the status, the log and a joining in one text to send to
  somebody, without keys, links or public addresses.
- A node that its map no longer includes idles instead of failing: it
  starts, finds no section for itself, and waits. Adding it back to the
  spec brings it in at the next map. 
