# Running a space by hand (before the controller)

Until the controller exists (M4), a space's maps are built with the dev
tooling and copied to the nodes by hand. This is the runbook for that
period: rotating the map, restarting a node after a reboot, updating a
binary, and keeping the nodes' clocks in agreement. Everything the
controller will automate (SSH provisioning, map gossip, signed updates,
dashboards) is out of scope here; the design refs are PRD A4/A5,
[docs/design/control-plane.md](design/control-plane.md#the-signed-map) and
[docs/design/server-agent.md](design/server-agent.md#server-agent-one-worker-per-space).

## What lives where

A **node** (server or device) holds only:

```
/etc/thinkpol/config.json   # the operator's settings, see below
/var/lib/thinkpol/
  space/                    # what makes it a node of the space
    node.key                # the node's id and private keys
    space.pub               # the space's id and public keys: what every map is verified against
    map.bin                 # the latest map; the node can open only its own section
    seeds/                  # a server's GeoIP list blobs, if it seeds any: files named by their SHA-256
  preferences.pb            # what the member chose on a device, written by the service only
  crash-trace               # a device's last crash
/var/cache/thinkpol/blobs/  # a device's GeoIP lists, fetched from peers
```

On macOS they are `/private/etc/thinkpol`, `/private/var/lib/thinkpol` and
`/private/var/db/thinkpol-cache`. Everything is root's, files 0600 and
directories 0700: `up` refuses (exit 78) a file, `space/`, `seeds/` or
`blobs/` that anyone else could read, and anything they could change, and
names it.

A node's settings go in `config.json`, one JSON object; a
flag on `up` wins over it. `thinkpol config init`, as root, writes one with
every key that has a default, and never over an existing one. For a device
(`-mode network` for one that routes only the overlay), and for a server
on its own host, with the roles it may take:

```sh
thinkpol config init -mode tunnel
thinkpol config init -mode server -roles ingress,relay,egress \
  -transports reality,udp -isolation supervisor
```

Written by hand, a device needs:

```json
{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}
```

and a server:

```json
{
  "mode": "server",
  "server": {"isolation": "supervisor", "ingress": {}, "relay": {}, "egress": {}},
  "transports": {"reality": {}, "udp": {}}
}
```

Every key, its type and its default is in
[docs/design/configuration.md](design/configuration.md#configjson)
(`thinkpol up -help` lists them too). `thinkpol config check`, as root,
prints `ok`, or what `up` would refuse in it; run it where the node runs, a
container's in its container. The keys, the map, `preferences.pb` and the
rest of the host aren't checked. Without a `config.json` `up` exits 78, and so
does `service install`, unless it is given `config init`'s flags, from which
it writes one; `up -no-config` runs a device on the defaults, for a try by
hand. While `up` refuses to start, a device has no kill switch after a
reboot: it sends in the clear. **A server needs `"mode": "server"`**: a
device, whatever its kind in the map, runs no server's section: it opens no
listener, takes no link, relays and forwards nothing, and leaves the box's
network alone; `thinkpol status` shows `mode_mismatch` and its log says to
set the mode. A role or a transport the map gives a node and its
`config.json` doesn't list isn't used, and `thinkpol status` names it
(`role_not_allowed`, `transport_not_allowed`). An unknown key, a key given
twice, a null, a wrong type or a bad value stops `up` with exit status 78
and a message naming the file and the key; so does a file that isn't root's
or isn't 0600 (`chmod 600` it).
`up` reads the file at start: restart the service after changing it
(`systemctl restart thinkpol`). Don't put settings in a systemd drop-in
(`thinkpol.service.d/`): drop-ins are unsupported, and `thinkpol diag` lists
any it finds.

The **admin's build machine** holds the `keys/` directory from
`thinkpol dev keygen space` and `thinkpol dev keygen node`: `space.key`
(the signing key — private), `recovery.key` (offline, never on any machine
that runs the network; create it with `dev keygen space -recovery-out
<dir>`), `space.pub`, and per node `<name>.key` and `<name>.pub`. The spec
(`spec.yaml`) describing the space lives next to it; `thinkpol dev map
spec` prints its format.

Never copy `space.key` or `recovery.key` onto a node: the agent refuses to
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
(`thinkpol logs`, root only), never to disk by the agent's own hand. Run it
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
root, from the next boot (off by default). Both refuse
while an agent you started by hand holds the host lock: stop it first. Package `agent/service` has the unit and why it is so.

When systemd captures the agent's stderr, journald stores it on disk;
keeping the journal volatile is part of provisioning (TP-038), not of this
runbook.

## Names and the short command

While a device is connected, it reaches the space's machines by name:

```
laptop.home.tpol.internal
│      │    └ always the same: a thinkpol name
│      └ the space
└ the machine
```

`laptop.home.thinkpol.internal` is the same machine. Use the `tpol` form in
saved settings: it is the main one, and programs such as ssh take the two for
different hosts. `.internal` is set aside for private networks, so these names
never hide a real site.

- **Where they come from.** The `name` of the node and the `name` under
  `space` in `spec.yaml`: up to 63 lowercase letters, digits and dashes, no
  dash first or last. Without a space name there are no names. To rename,
  change the spec and [distribute a new map](#rotating-and-distributing-the-map);
  a node's key files are called by its name, so rename them too.
- **Which machines have one for you.** Your own device and those the spec
  gives it a path to. Names are for devices only: a server, relays included,
  is never told any.
- **When they work.** While connected, with `dns.enabled` on in `config.json`
  (the default). In mode `network` on Linux they also need systemd-resolved.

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
`"isolation": "container"` (the default, so it can be left out): write it by
hand, or run `thinkpol config init -mode server -roles ingress,relay
-transports reality` in the container, with the run line below, `--rm` in
place of `-d --restart unless-stopped` and that command in place of
`thinkpol up` (on the host itself it refuses to write a container's). This
is the run line the lab proves (lab tests `TestRelayInAPlainContainer` and
`TestExitInAPlainContainer`), for a relay or an exit with a `reality`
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
| `SETUID`, `SETGID` | starting the worker as its own unprivileged user (uid and gid 2000300000) with no supplementary groups, so it can't read root's files in the container, the node's key included |
| `KILL` | stopping a worker, another user's process, that doesn't stop when asked |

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
may make the node an exit), and `ip_unprivileged_port_start` 0 so the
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
answer is the exit's. With `server.egress.interface` members' internet traffic
and the exit's DNS questions leave by a network interface you name, such as a
WireGuard tunnel to a VPN provider, and sites see the provider's address. The
links between your servers keep the server's own.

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

Then name it in the exit's `config.json` and restart the service:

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

The nodes follow the newest map they are given and never ask anything
else: to change the network you issue a new map version and copy it to
every node.

1. Edit `spec.yaml`.
2. Rotate the map:

   ```sh
   thinkpol dev map rotate -keys keys -out map.bin spec.yaml
   ```

   `dev map rotate` rebuilds the spec with fresh per-link credentials and a
   version past the deployed map (so nodes take it). It requires a valid
   signed map of the same space at `-out` (the file to replace); the first
   build of a space is `thinkpol dev map build` instead. `thinkpol dev map
   inspect -keys keys map.bin` shows what the new map says.

   Every `dev map build` and every rotation re-keys **all** links in the
   spec, not only the ones you changed. Nodes on different map versions
   cannot link to each other.
3. Copy the same `map.bin` to every node. Whichever side of a link has
   the new map can't link to the other until both have it, so go in this
   order:

   - **Devices first.** They have no SSH path: deliver the file through
     whatever channel you use for device config. Stage it in the device's
     `space/` under a temporary name and rename it over `map.bin`
     (same directory, same filesystem — no torn write), the same way as
     for servers. Each device drops off until the servers have the new map
     too, so finish the servers right after.
   - **Then every server, in parallel.** Admin access over the overlay can
     drop mid-rollout as credentials change, so reach servers by their
     **public** addresses from the spec. Per server, stage the file in a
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
     a half-written file; the dev tooling writes its own output the same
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
- A rotation re-credentials every link. A node that already has the new
  map refuses links from nodes still on the old one, and the other way
  round, so distribute the file to all nodes promptly; links come back as
  each end picks the new map up.
- A node refuses any map older than the one it holds on the normal poll
  path. A restart loads whatever `map.bin` verifies, so replacing the
  file and restarting rolls **that** node back; peers already on the newer
  map won't link to it until they roll back too or you issue a newer map
  everyone takes.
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
has until you rotate a new one.

## Updating a binary over SSH

Signed updates distributed through the network arrive with the controller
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

### Moving a space to this release

From a release that kept everything in `/var/lib/thinkpol`. Nothing reads
the old layout, and nothing looks for it, so `service update` and
`-rollback` can't cross this release: each node is moved by hand, once.

1. **Keys and map.** If `node.key` has typed values (`map-private-key:
   "tpmapsk:…"`), the node keeps its `node.key`, `space.pub` and `map.bin`,
   and nodes can move one at a time. Otherwise the space is keyed anew, and
   nodes on different sides of the move can't link. On the build machine,
   with the new binary (servers that paths go through need `relay: true` in
   `spec.yaml`):

   ```sh
   thinkpol dev keygen space -out keys-new -recovery-out <offline dir>
   thinkpol dev keygen node -out keys-new <name>...
   thinkpol dev map build -keys keys-new -out map-new.bin spec.yaml
   ```
2. Reach every server by its public address or console, never through the
   space: a node you can reach only that way needs another way in first. On
   the device you work from, `thinkpol kill-switch off` and `thinkpol
   disconnect`; it goes last.
3. **Settings.** A node that has a `config.json` keeps it as it is. For
   another write one, by hand or with the new binary's `thinkpol config init
   -config <a file of yours>` ("What lives where"). A relay in a container
   leaves `isolation` out.

   **A member's choices don't move**, the kill switch among them. Either the
   member repeats them after the move, or the device's `config.json` sets
   them as its defaults:

   ```json
   {
     "mode": "tunnel",
     "device": {"defaults": {"kill_switch": true, "connect_on_boot": true}},
     "transports": {"reality": {}, "udp": {}}
   }
   ```
4. On each node, in a directory made with `mktemp -d`, put the new
   `thinkpol`, `node.key`, `space.pub`, `map.bin` and `config.json`: the
   node's own from `/var/lib/thinkpol`, or step 1's (`<name>.key` as
   `node.key`, `map-new.bin` as `map.bin`). A server that seeds lists also
   gets them there as `seeds/` (its old `blobs/`). There, as root (macOS:
   `c=/private/etc/thinkpol; d=/private/var/lib/thinkpol`, and the line
   further down for the `systemctl` one):

   ```sh
   (set -eu; umask 077; c=/etc/thinkpol; d=/var/lib/thinkpol; b=/usr/local/bin/thinkpol
   test ! -e $c; test ! -e $d.old; test ! -e $d.new; chmod 755 thinkpol
   install -d -m 700 $c $d.new $d.new/space
   install -m 600 config.json $c/; install -m 600 node.key space.pub map.bin $d.new/space/
   test ! -d seeds || cp -R seeds $d.new/space/
   ./thinkpol config check
   ./thinkpol dev map inspect -keys $d.new/space -node-key $d.new/space/node.key $d.new/space/map.bin
   systemctl stop thinkpol
   mv $d $d.old; mv $b $b.old; mv $d.new $d
   ./thinkpol service install); /usr/local/bin/thinkpol status
   ```

   macOS (`bootout` may fail or return while the agent still ends):

   ```sh
   launchctl bootout system/org.thinkpol.agent || true; while launchctl print system/org.thinkpol.agent >/dev/null 2>&1; do sleep 1; done
   ```

   It stops at a file the new binary refuses before it stops the old agent:
   then remove `/etc/thinkpol` and `/var/lib/thinkpol.new`, fix the file and
   run it again. A device fetches its lists again from its peers.

   On a device the member then repeats their choices: `thinkpol
   connect-on-boot`, `split-tunnel`, `allow-lan`, and last, once `thinkpol
   connect` works (`thinkpol status` says `tunnel: running` and a relay
   answers, `reach`), `thinkpol kill-switch on`.

   Once the space works, remove both `.old` copies and the staging directory.
   **Going back:** stop the same way, then `mv /var/lib/thinkpol
   /var/lib/thinkpol.failed`, `mv /var/lib/thinkpol.old /var/lib/thinkpol`
   and `/usr/local/bin/thinkpol.old service install`. If the script stopped
   before it moved anything (there is no `/var/lib/thinkpol.old`), only
   `/usr/local/bin/thinkpol service install`.
5. A relay in a container: as root on the host, lay out `config/` with
   `config.json` and `data/space/` with the other files, modes as in "What
   lives where". `docker rename thinkpol-relay thinkpol-relay-old` (it runs
   on), then the run line with the new image and `docker create` for `docker
   run -d`, and copy the files in:

   ```sh
   docker cp config/. thinkpol-relay:/etc/thinkpol/
   docker cp data/. thinkpol-relay:/var/lib/thinkpol/
   ```

   Check them with the new image, before the old relay stops:

   ```sh
   new="docker run --rm --network none -v thinkpol-config:/etc/thinkpol -v thinkpol-data:/var/lib/thinkpol <new image> thinkpol"
   s=/var/lib/thinkpol/space
   $new config check && $new dev map inspect -keys $s -node-key $s/node.key $s/map.bin
   ```

   If it refuses a file, fix it and copy again. Then `docker stop
   thinkpol-relay-old` and `docker start thinkpol-relay`. Going back: `docker
   rm -f thinkpol-relay`, rename the old one back, start it.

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
- `thinkpol logs`: the agent's own log ring (root only).
- A node that its map no longer includes idles instead of failing: it
  starts, finds no section for itself, and waits. Adding it back to the
  spec and rotating brings it in at the next map. 
