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
/var/lib/thinkpol/          # Linux; a macOS device: /private/var/lib/thinkpol
  node.key                  # the node's id and private keys (0600)
  space.pub                 # the space's id and public keys: what every map is verified against
  map.bin                   # the latest map; the node can open only its own section
  blobs/                    # GeoIP list blobs, files named by their SHA-256
  node.json                 # optional: the operator's settings (0600), see below
  device.json               # a device's member toggles, written by the service only (0600)
```

A node's settings go in `node.json`, one JSON object, root's, 0600. Every
key is optional; a flag on `up` or a `THINKPOL_*` variable wins over it.
For example, a server whose network has a smaller MTU, logging at debug:

```json
{"mode": "server", "link_mtu": 1400, "log_level": "debug"}
```

The keys are `mode`, `isolation` (a server's: `"namespaces"`, the
default, or `"container"`, see "Running a relay in a container"),
`interface`, `link_mtu`, `log_level`, `map_poll`,
`dns`, `dns_upstream` and `egress_allowed` (the last two are lists of
strings), the kill switch's `kill_switch`, `allow_lan` and
`fail_closed_after_crash`, `routes`, and how links redial:
`redial_on_loss`, `redial_loss_threshold`, `redial_min_wait`,
`redial_max_per_hour` and `connect_timeout`; how much a link's TCP
connection holds unsent: `notsent_lowat`;
docs/design/configuration.md "Node level" has their types and defaults. **A server needs `"mode": "server"`**: a node runs as a device
unless its node file (or `-mode server`, or `THINKPOL_MODE=server`) says
otherwise, whatever its kind in the map, and a device runs no server's
section: a server left without its mode opens no listener, takes no
link, relays and forwards nothing, and leaves the box's network alone;
`thinkpol status` shows `mode_mismatch` and its log says to set the mode.
`"auto"` is no longer a mode.
An unknown key, a key given twice, a null, a wrong type or a bad value
stops `up` with exit status 78 and a message naming the file and the key;
so does a file that isn't root's or isn't 0600 (`chmod 600` it).
`up` reads the file at start: restart the service after changing it
(`systemctl restart thinkpol`). Don't put settings in a systemd drop-in
(`thinkpol.service.d/`): drop-ins are unsupported, and `thinkpol diag`
lists any it finds.

The **admin's build machine** holds the `keys/` directory from
`thinkpol dev keygen space` and `thinkpol dev keygen node`: `space.key`
(the signing key — private), `recovery.key` (offline, never on any machine
that runs the network; create it with `dev keygen space -recovery-out
<dir>`), `space.pub`, and per node `<name>.key` and `<name>.pub`. The spec
(`spec.yaml`) describing the space lives next to it; `thinkpol dev map
spec` prints its format.

Never copy `space.key` or `recovery.key` onto a node: the agent refuses to
start when it finds a space's private key in its state directory, and a
node that could sign maps breaks the trust model. A node needs only its own
`<name>.key` (as `node.key`), `space.pub` and `map.bin`.

Key files are text, one `field: "value"` line per value, and every key
value carries a prefix naming its kind, so a key pasted into the wrong
line is refused, never used. `node.key` holds `node-id: "tpnid:…"`,
`map-private-key: "tpmapsk:…"` and `wireguard-private-key: "tpwgsk:…"`;
`space.pub` holds `space-id: "tpsid:…"`, `signing-public-key:
"tpsignpk:…"` and `recovery-public-key: "tprecpk:…"`. Every file's fields
are in [the configuration revision's table](design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin).
Files from before typed values (`map-key`, `wireguard-key`, `signing-key`,
`recovery-key`, bare hex) are not read: see "Key files from before typed values".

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
`thinkpol` group and the state directory stay. If undoing fails it stops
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

## Running a relay in a container

A server can run in a plain Docker container in container mode
(`"isolation": "container"`, docs/design/server-agent.md "Container
mode"): the container is its one space's isolation, so it needs no
SYS_ADMIN, no AppArmor or seccomp exception and no writable /proc/sys. One
container serves one space; a second space is another container. The
image holds the `thinkpol` binary at `/usr/local/bin/thinkpol`, mode 0755
(the worker runs it as another user); the state directory is a volume
holding `node.key`, `space.pub` and `map.bin` as on any node, root's,
0700. This is the run line the lab proves (lab tests
`TestRelayInAPlainContainer` and `TestExitInAPlainContainer`), for a relay
or an exit with a `reality` listener.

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
  -v thinkpol-state:/var/lib/thinkpol \
  -p 443:443/tcp \
  -e THINKPOL_MODE=server -e THINKPOL_ISOLATION=container \
  thinkpol thinkpol up
```

What each capability is for, and nothing else is needed:

| Capability | For |
|---|---|
| `NET_ADMIN` | the supervisor's nftables table and routes; the worker's TUN, routes and tables |
| `SETUID`, `SETGID` | starting the worker as its own unprivileged user (uid and gid 2000300000) with no supplementary groups, so it can't read root's files in the container, the state directory included |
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
volume keeps the state. A map rotation copies `map.bin` into the volume
the same way as onto a server (staged, then renamed over the old one).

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
     state directory under a temporary name and rename it over `map.bin`
     (same directory, same filesystem — no torn write), the same way as
     for servers. Each device drops off until the servers have the new map
     too, so finish the servers right after.
   - **Then every server, in parallel.** Admin access over the overlay can
     drop mid-rollout as credentials change, so reach servers by their
     **public** addresses from the spec. Per server, stage the file in a
     directory made on the node, copy it into the state directory under a
     temporary name, and rename it over `map.bin`:

     ```sh
     set -e
     staging=$(ssh root@<node> mktemp -d)
     test -n "$staging"
     scp map.bin root@<node>:"$staging/map.bin"
     ssh root@<node> "install -m 644 -o root -g root \"$staging/map.bin\" /var/lib/thinkpol/.map.new && mv -f /var/lib/thinkpol/.map.new /var/lib/thinkpol/map.bin && rm -rf \"$staging\""
     ```

     The rename is atomic (same directory, same filesystem), so an agent
     that starts or polls mid-copy sees the old map or the new one, never
     a half-written file; the dev tooling writes its own output the same
     way. The file must end up owned by root (or the agent's user) and
     not group- or world-writable.
4. Each node takes the new map within its map poll (5 s by default,
   `THINKPOL_MAP_POLL`) and says so in `thinkpol status` (the map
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

The state directory survives; everything else the node knew is in memory
on purpose (no logs, no state on disk). Recovery is starting the agent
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
touches `node.json`, `device.json`, the keys or the map. A relay that runs
in a container is updated by replacing its image instead (TP-297).

1. Build or download the binary for the node's platform (`make build` from
   the revision you trust; verify a release's checksum with whatever
   accompanied it), and copy it to a directory made on the node:

   ```sh
   staging=$(ssh root@<node> mktemp -d)
   scp bin/thinkpol root@<node>:"$staging/thinkpol"
   ```

   A binary from before TP-111 picked a server's mode by its kind in the
   map. Updating a server from one: first make sure its `node.json` has
   `"mode": "server"` (create the file, root's, 0600, if there is none),
   and that no drop-in or definition sets `THINKPOL_MODE=auto` or
   `-mode auto`, which now stop `up` with exit status 78:

   ```sh
   ssh root@<node> 'cd /var/lib/thinkpol && if [ -e node.json ]; then cat node.json; else (umask 077 && printf "{\"mode\": \"server\"}\n" >node.json); fi'
   ```

   With no file it writes `{"mode": "server"}` (root's, 0600). If it
   printed a file without `"mode": "server"`, add that key to it. Without
   it the server comes back in device mode and runs nothing of its map
   (no listener, link, relay or exit; its network left alone), its status
   shows `mode_mismatch`, and `service install` warns that the map makes
   it a server while node.json sets no mode.

   Updating from a binary from before TP-315: rewrite the node's key
   files now, between this step and the next, as "Key files from before
   typed values" below says.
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

### Key files from before typed values

A binary from before TP-315 wrote and read key files with the old field
names (`map-key`, `wireguard-key`, `signing-key`, `recovery-key`) and bare
hex; a newer one refuses them, and the older one refuses the new files:
`up` stops at start, and `service install` refuses before it changes
anything, naming the first field it can't take. So the files are rewritten
in place, keys and ids kept, right before the update, and a copy of the old
files is kept for going back.

On a node, after step 1 (the new binary staged in `$staging`):

**a. Copy and rewrite node.key and space.pub.** On a macOS device too:
`/var/lib` is `/private/var/lib` there.

```sh
ssh root@<node> sh -s <<'EOF'
set -eu
cd /var/lib/thinkpol
sk='
s/^node-id: "(?!tpnid:)/node-id: "tpnid:/;
s/^space-id: "(?!tpsid:)/space-id: "tpsid:/;
s/^(?:map-key|map-private-key): "(?!tpmapsk:)/map-private-key: "tpmapsk:/;
s/^(?:wireguard-key|wireguard-private-key): "(?!tpwgsk:)/wireguard-private-key: "tpwgsk:/;
s/^(?:signing-key|signing-private-key): "(?!tpsignsk:)/signing-private-key: "tpsignsk:/;
s/^(?:recovery-key|recovery-private-key): "(?!tprecsk:)/recovery-private-key: "tprecsk:/;
'
pk='
s/^node-id: "(?!tpnid:)/node-id: "tpnid:/;
s/^space-id: "(?!tpsid:)/space-id: "tpsid:/;
s/^(?:map-key|map-public-key): "(?!tpmappk:)/map-public-key: "tpmappk:/;
s/^(?:wireguard-key|wireguard-public-key): "(?!tpwgpk:)/wireguard-public-key: "tpwgpk:/;
s/^(?:signing-key|signing-public-key): "(?!tpsignpk:)/signing-public-key: "tpsignpk:/;
s/^(?:recovery-key|recovery-public-key): "(?!tprecpk:)/recovery-public-key: "tprecpk:/;
'
list='
next unless /\S/ && !/^\s*#/;
if (/^(node-id|space-id|ipv6-network|(?:map|wireguard|signing|recovery)(?:-private|-public)?-key):(?:\s+"?(tp[a-z]+:))?/) {
  if (defined $2) { print "$ARGV: $1: $2\n" }
  elsif ($1 eq "ipv6-network") { print "$ARGV: $1: (not a key, no prefix)\n" }
  else { print "$ARGV: $1: NOT TYPED\n"; $bad = 1 }
} else { print "$ARGV: line $.: not a key file field\n"; $bad = 1 }
close ARGV if eof;
END { exit 1 if $bad }
'
old=/var/lib/thinkpol-old-keys
mkdir -p -m 700 "$old"
copied=
for f in node.key space.pub; do
  if ! grep -Eq '^[a-z-]+: "?tp[a-z]+:' "$f"; then
    cp -p "$f" "$old/$f"
    copied="$copied $f"
  fi
done
sync
if [ -n "$copied" ]; then echo "copied$copied to $old"; else echo "nothing needed copying: both files hold typed values"; fi
echo "copies in $old:" $(ls "$old")
for f in node.key space.pub; do
  case $f in *.key) e=$sk ;; *) e=$pk ;; esac
  cp -p "$f" "$f.new"
  perl -pe "$e" "$f" >"$f.new"
done
sync
for f in node.key space.pub; do
  [ -s "$f.new" ] || { echo "$f.new is empty: nothing renamed"; exit 1; }
  mv "$f.new" "$f"
done
sync
perl -ne "$list" node.key space.pub
EOF
```

It copies each file that holds no typed value yet, and only those, into
`/var/lib/thinkpol-old-keys` (root's only), and says which it copied, or
that nothing needed copying, and what the directory holds. So running it
again, or after a run stopped halfway, never copies a rewritten file over
the old one, and changes nothing already rewritten. Each file is written
beside, synced, checked not empty and renamed over the old one, never
left half-written. The last lines list each file's fields with their
prefixes only, never a value: `node.key: node-id: tpnid:` …
`space.pub: recovery-public-key: tprecpk:`. A line it couldn't rewrite
(a value not in double quotes) shows as `NOT TYPED`, by field, and the
script exits 1: write that line's prefix by hand, after the field's new
name. The running agent keeps the keys it loaded.

**b. Check the files with the new binary:**

```sh
ssh root@<node> "$staging/thinkpol" dev map inspect -keys /var/lib/thinkpol -node-key /var/lib/thinkpol/node.key /var/lib/thinkpol/map.bin
```

It prints `valid map, signed by the space key in …/space.pub`, the
header, and a `section for …/node.key` block: the map verifies against
space.pub and node.key opens its section. This reads both files with the
map builder's reader, not the agent's; the agent reads them with its own
when it starts in step 2, and an update it refuses puts the older binary
back. Anything else here: put the copy back (d) and stop.

**c. Update (step 2), then step 3.** Once the node is back and you won't go
back to the older binary, remove the copy, which holds the node's
private keys: `ssh root@<node> rm -r /var/lib/thinkpol-old-keys`.

**d. Going back to the older binary,** whenever step 2 doesn't end with
`update done` or later: the older binary can't read the new files, so
`service update` can't put it back by itself (exit 69: its `service
install` refuses the files). Put the copy back first, then the binary:

```sh
ssh root@<node> sh -s <<'EOF'
set -eu
cd /var/lib/thinkpol
old=/var/lib/thinkpol-old-keys
for f in node.key space.pub; do
  if [ -e "$old/$f" ]; then
    cp -p "$old/$f" "$f.back"
  else
    echo "no copy of $f in $old: it held typed values before; left as it is"
  fi
done
sync
for f in node.key space.pub; do
  if [ -e "$f.back" ]; then
    [ -s "$f.back" ] || { echo "$f.back is empty: not renamed"; exit 1; }
    mv "$f.back" "$f"
    echo "put back $f"
  fi
done
sync
EOF
ssh root@<node> /usr/local/bin/thinkpol version
```

Each file is copied beside, synced, checked and renamed, as in a; run
again, it puts the same copy back. If `version` is still the new one,
`ssh root@<node> /usr/local/bin/thinkpol service update -rollback` puts
the older one back. If it is the older one, the update had put it back
already, and its agent runs on the keys it had loaded; with the copy
back, it starts again too. Keep the copy until the node runs a binary
that reads typed values.

The machine that builds maps rewrites its `keys/` directory the same way,
before its next `dev map build` with a newer binary (an older one can't
build from it afterwards). From the directory that holds `keys/`:

```sh
sh -s <<'EOF'
set -eu
sk='
s/^node-id: "(?!tpnid:)/node-id: "tpnid:/;
s/^space-id: "(?!tpsid:)/space-id: "tpsid:/;
s/^(?:map-key|map-private-key): "(?!tpmapsk:)/map-private-key: "tpmapsk:/;
s/^(?:wireguard-key|wireguard-private-key): "(?!tpwgsk:)/wireguard-private-key: "tpwgsk:/;
s/^(?:signing-key|signing-private-key): "(?!tpsignsk:)/signing-private-key: "tpsignsk:/;
s/^(?:recovery-key|recovery-private-key): "(?!tprecsk:)/recovery-private-key: "tprecsk:/;
'
pk='
s/^node-id: "(?!tpnid:)/node-id: "tpnid:/;
s/^space-id: "(?!tpsid:)/space-id: "tpsid:/;
s/^(?:map-key|map-public-key): "(?!tpmappk:)/map-public-key: "tpmappk:/;
s/^(?:wireguard-key|wireguard-public-key): "(?!tpwgpk:)/wireguard-public-key: "tpwgpk:/;
s/^(?:signing-key|signing-public-key): "(?!tpsignpk:)/signing-public-key: "tpsignpk:/;
s/^(?:recovery-key|recovery-public-key): "(?!tprecpk:)/recovery-public-key: "tprecpk:/;
'
list='
next unless /\S/ && !/^\s*#/;
if (/^(node-id|space-id|ipv6-network|(?:map|wireguard|signing|recovery)(?:-private|-public)?-key):(?:\s+"?(tp[a-z]+:))?/) {
  if (defined $2) { print "$ARGV: $1: $2\n" }
  elsif ($1 eq "ipv6-network") { print "$ARGV: $1: (not a key, no prefix)\n" }
  else { print "$ARGV: $1: NOT TYPED\n"; $bad = 1 }
} else { print "$ARGV: line $.: not a key file field\n"; $bad = 1 }
close ARGV if eof;
END { exit 1 if $bad }
'
mkdir -p -m 700 keys-old
copied=
for f in keys/*.key keys/*.pub; do
  if ! grep -Eq '^[a-z-]+: "?tp[a-z]+:' "$f"; then
    cp -p "$f" keys-old/
    copied="$copied ${f#keys/}"
  fi
done
sync
if [ -n "$copied" ]; then echo "copied$copied to $PWD/keys-old"; else echo "nothing needed copying: every file holds typed values"; fi
echo "copies in $PWD/keys-old:" $(ls keys-old)
for f in keys/*.key keys/*.pub; do
  case $f in *.key) e=$sk ;; *) e=$pk ;; esac
  cp -p "$f" "$f.new"
  perl -pe "$e" "$f" >"$f.new"
done
sync
for f in keys/*.key keys/*.pub; do
  [ -s "$f.new" ] || { echo "$f.new is empty: not renamed"; exit 1; }
  mv "$f.new" "$f"
done
sync
perl -ne "$list" keys/*.key keys/*.pub
EOF
```

It copies, per file, as on a node, into `keys-old` beside `keys/` (yours
only), and lists the fields as on a node, `ipv6-network` without a prefix.
Check with the newer binary: `thinkpol dev map inspect -keys keys
-node-key keys/<name>.key map.bin` prints the map and `<name>`'s
section, as above. To go back to an older binary, put the copy back the
same way, from the same directory:

```sh
sh -s <<'EOF'
set -eu
for c in keys-old/*; do
  cp -p "$c" "keys/${c#keys-old/}.back"
done
sync
for c in keys-old/*; do
  f="keys/${c#keys-old/}"
  [ -s "$f.back" ] || { echo "$f.back is empty: not renamed"; exit 1; }
  mv "$f.back" "$f"
  echo "put back $f"
done
sync
EOF
```

Once no older binary builds maps from `keys/` again, remove the copy,
which holds the signing seed and every node's private keys: `rm -r
keys-old`.

`recovery.key`, kept offline, is rewritten where it is kept, from the
directory that holds it; the first run copies it to `recovery.key.old`
beside it, and a later run copies nothing once it holds a typed value:

```sh
sh -s <<'EOF'
set -eu
if ! grep -Eq '^[a-z-]+: "?tp[a-z]+:' recovery.key; then
  cp -p recovery.key recovery.key.old
  sync
  echo "copied recovery.key to recovery.key.old"
else
  echo "nothing needed copying: recovery.key holds typed values"
fi
cp -p recovery.key recovery.key.new
perl -pe '
s/^space-id: "(?!tpsid:)/space-id: "tpsid:/;
s/^(?:recovery-key|recovery-private-key): "(?!tprecsk:)/recovery-private-key: "tprecsk:/;
' recovery.key >recovery.key.new
sync
[ -s recovery.key.new ] || { echo "recovery.key.new is empty: not renamed"; exit 1; }
mv recovery.key.new recovery.key
sync
perl -ne '
next unless /\S/ && !/^\s*#/;
if (/^(space-id|recovery-key|recovery-private-key):(?:\s+"?(tp[a-z]+:))?/) {
  if (defined $2) { print "$ARGV: $1: $2\n" } else { print "$ARGV: $1: NOT TYPED\n"; $bad = 1 }
} else { print "$ARGV: line $.: not a key file field\n"; $bad = 1 }
END { exit 1 if $bad }
' recovery.key
EOF
```

Going back: `mv recovery.key.old recovery.key`. Once no older binary
needs it, `rm recovery.key.old`, a copy of the recovery key.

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

- `thinkpol status`: connection, health (problems from a fixed vocabulary),
  a server's workers and public listeners, a device's peers and neighbors.
- `thinkpol logs`: the agent's own log ring (root only).
- A node that its map no longer includes idles instead of failing: it
  starts, finds no section for itself, and waits. Adding it back to the
  spec and rotating brings it in at the next map. 
