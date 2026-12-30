# Writing a transport

thinkpol is a VPN between the machines of one private network, called a space: its nodes. A
transport carries packets between two nodes. Yours can be a program of its own, in
any language with gRPC: a transport plugin. thinkpol starts it on both machines, gives it
encrypted packets on one and wants the same packets on the other. It may lose, delay and
reorder them, as any network does.

- The contract, with every field explained:
  [plugin.proto](../proto/thinkpol/plugin/v1/plugin.proto).
- A whole plugin, over TCP: [in Go](../examples/transport-go/main.go) and
  [in Python](../examples/transport-python/transport.py). The two understand each other.

Both machines run Linux: a device, which somebody uses, and a server in a container. Elsewhere
thinkpol refuses to start with a plugin in its config.

## What the program does

1. **Starts** without arguments. It makes a Unix socket in the directory that
   `PLUGIN_UNIX_SOCKET_DIR` names, serves the contract's `TransportService` on it with
   plain gRPC, and then writes one line to standard output:

   ```
   1|1|unix|/the/socket's/path|grpc
   ```

   The second number is the version of the contract. This is
   [go-plugin](https://github.com/hashicorp/go-plugin)'s handshake, and the program has
   10 seconds for it.
2. **Answers calls**, several at a time, until it ends. Fix gRPC's receive window at 64 KiB
   a call: left alone it grows to megabytes, and a slow link's packets wait there, where
   thinkpol can't drop them.
3. **Ends when its standard input ends.** That's how thinkpol stops it, and how it learns
   that thinkpol was killed. End the open calls first, and tell the other machine that you
   go, if your transport can: otherwise it waits until it notices. Two seconds later the
   program is killed.

In Go, `transportplugin.Serve(yourServer)` does all three. When thinkpol stops the program,
the calls' contexts end, and `Serve` waits for your methods to return:

```sh
go get github.com/KucherenkoIvan/thinkpol-vpn@master
```

In Python the contract's code is generated, once, in a checkout of thinkpol:

```sh
pip install -r examples/transport-python/requirements.txt
python -m grpc_tools.protoc -I proto --python_out=. --grpc_python_out=. \
  thinkpol/plugin/v1/plugin.proto
```

The folder `thinkpol` this makes belongs beside your program.

What the program writes to standard error goes into thinkpol's log, 1 KiB a line and 20
lines in 10 seconds at most. If it exits, or leaves a `Describe` unanswered, its links end
and thinkpol starts it again, after a longer pause each time. Meanwhile `thinkpol status`
says `transport_plugin_down` and why.

If the far end of a link you dial answers but doesn't know the secret, end `Link` with
the gRPC status `UNAUTHENTICATED` before the link is open. A machine that joins a space by
your transport can then tell a dead link; without it, it keeps trying until the link's end
date. Use the code for nothing else.

## Links come and go

thinkpol closes a link that works once nobody has sent anything for a while, and opens
another when there is something to say. The machine that dials decides that, after 3 minutes
without a packet, or on a phone whose screen is off after 16 seconds at first, and
up to 3 minutes for a link that is soon needed again. What the map says of the
link goes first; the map is the space's configuration, which its admin signs. Else the machine
closes every link if `suspend_idle_links` is `true` in its own `config.json`, as it is on
phones, and the link to a device that lets nobody connect to it, since such a device may sleep.
A server's links to other servers stay.

- **Opening a link has to be cheap and quick.** It happens many times a day, at any time, and
  the user's first packets wait for it, for as long as it may take: about 12 seconds, and
  twice your wakeup limit. If it fails they are lost.
- **What you keep for a link is gone with it:** the next `Link` call is a new one, with the
  same secret, address and settings. What is dear to set up and safe to keep belongs to the
  program, not to the call.
- **The far end's `Link` call ends too.** At neither end is it an error, and the listener
  goes on waiting for the next link.
- **Both programs are told.** The last message of the call has `suspended` set, and the call
  ends a second later. Leave the connection open until then: if you close it at once, the
  other machine's call may end before it is told.

Your program can refuse. On the machine that dialed, send `may_suspend: false` while closing
the link would lose something the next one can't have back, such as a half-done exchange with
the far end, and `true` as soon as that is over. Say it when it changes, since thinkpol
doesn't ask. The link then stays open, with its checks, until you agree. On a phone that
costs battery: every check wakes the radio, with the screen off too. That a link was dear to
open is no reason: keep what was dear in the program. And don't count on it: when the phone
sleeps, or changes networks, the link is closed whatever you said, without `suspended`.
A link that breaks while you refuse is dialed again.

## What the program lives in

- **A user of its own,** which nobody else on the machine is, without any privileges: it
  opens no raw sockets and reads no files but those everybody can.
- **One folder it can write to,** gone when it ends: its working directory, `HOME` and
  `TMPDIR`.
- **512 MiB of memory,** and 4096 threads together with every other plugin on the machine. The
  container below has less for everything in it: 512 MiB and 512 processes and threads.
  Under pressure it's the first the kernel kills.
- **The network as it is without the tunnel,** also with the kill switch on. That holds for
  your program alone, so a program that carries other programs' traffic opens a way around
  the kill switch. In a server's container it reaches the internet, but no private
  networks.
- **No name lookup through the tunnel:** the tunnel may need the very link your program
  opens. Take IP addresses, or ask a resolver yourself.

## Test it

In a checkout of thinkpol, with Go installed:

```sh
make plugin-test PROGRAM=/path/to/your/program
```

It runs the tests every built-in transport passes, over two copies of your program on this
machine: one listens, the other dials. `V=1` shows each test. If your program needs options or
settings:

```sh
make plugin-test PROGRAM=/path/to/your/program \
  OPTIONS='{"key": "transports.<name>.options"}' \
  LISTEN_SETTINGS='the listener {n}' DIAL_SETTINGS='the link to listener {n}'
```

Many listeners run at once. Each has an address of its own, `127.0.0.1` and a free port; a
transport without addresses tells them apart by `{n}`, a number that's another one for each
listener and the same in both settings. A listener that is closed and opened again keeps
its number.

What the tests don't tell you:

- `Replay` is skipped. If somebody on the way records a connection's first bytes and sends
  them again, they shouldn't get in, nor learn what your program is: test that yourself.
- `BadCredential` checks that a stranger doesn't get in, not what the stranger sees.
- The tests named after shaping, the padding and delays that the map can ask of a built-in
  transport, and `Overhead` check thinkpol, not your program: a plugin has no such settings.
- They want an open link and each packet within 5 seconds. A slower transport can't pass
  them as they are.

## Run it

You need both machines, thinkpol, and `tpol-admin` from
[thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin), which makes the map. Here the server is 192.0.2.1 and the
transport is called `pass-through`; yours is called what you like.

**1. The map.** On your own computer, in an empty folder, write `spec.yaml`:

```yaml
nodes:
  - name: server
    lan: false
    tunnel: false
    endpoints:
      - {transport: pass-through, address: "192.0.2.1:7000"}
    ingress: true
  - name: laptop
paths:
  - [laptop, server]
```

An endpoint can also have `settings: "any text"`, which both programs get. Leave `address`
out if your transport needs none. Then:

```sh
tpol-admin space keygen -out keys
thinkpol keygen -out keys server laptop
tpol-admin map build -keys keys -out map.bin spec.yaml
```

This makes both machines' private keys here, which is good enough to try a transport. For a
space that you mean to use, run `thinkpol keygen` on each machine and copy only its
`<name>.pub` to `keys`.

**2. The space's files, on both machines,** as root. Copy `map.bin`, `keys/space.pub` and the
machine's own key there, `keys/server.key` or `keys/laptop.key`, and nothing else from
`keys`. On the server:

```sh
install -d -m 700 /var/lib/thinkpol /var/lib/thinkpol/space
install -m 600 server.key /var/lib/thinkpol/space/node.key
install -m 600 space.pub map.bin /var/lib/thinkpol/space/
```

**3. The laptop,** as root:

```sh
thinkpol config init -mode tunnel
thinkpol plugin add your-program
thinkpol up
```

`plugin add` copies your program to where only root can change it, starts the copy once,
for its name and version, and names it in `config.json`. The copy is one file: what your
program needs beside itself has to be in it (Python: `zipapp`) or installed for everybody. Neither it nor
its interpreter may have file capabilities (`setcap`).
`-name` gives the transport another name than your program does, and `-options file` your
options, a JSON object that the program gets as it is.

**4. The server's container.** Its image has thinkpol at `/usr/local/bin/thinkpol` and
whatever your program needs. This runs it, once its config is there (`--init` clears away what
your program started and left):

```sh
docker network create thinkpol
docker run -d --name thinkpol --restart unless-stopped --init --log-driver none \
  --network thinkpol \
  --cap-drop ALL --cap-add NET_ADMIN --cap-add SETUID --cap-add SETGID --cap-add KILL \
  --device /dev/net/tun \
  --read-only --tmpfs /run:mode=0755 --tmpfs /tmp \
  --security-opt no-new-privileges \
  --sysctl net.ipv4.conf.all.rp_filter=2 --sysctl net.ipv4.conf.default.rp_filter=2 \
  --sysctl net.ipv4.ip_forward=1 --sysctl net.ipv6.conf.all.forwarding=1 \
  --sysctl net.ipv4.ip_unprivileged_port_start=0 \
  --memory 512m --pids-limit 512 \
  -v /etc/thinkpol:/etc/thinkpol -v /var/lib/thinkpol:/var/lib/thinkpol \
  -p 7000:7000/tcp your-image thinkpol up
```

So first make the config. Run the same line twice with `--rm` instead of `-d --restart
unless-stopped`, and at its end, instead of `thinkpol up`:

```sh
thinkpol config init -isolation container -allow ingress -transports udp
thinkpol plugin add /src/your-program     # with -v "$PWD":/src:ro
```

**5. On the laptop,** in another terminal:

```sh
thinkpol status        # the link to the server, over pass-through, and its address inside the network
thinkpol plugin list   # your program's version, whether it runs, how many links use it
ping <that address>
```

A newer program goes in with `plugin add` again, and `plugin remove pass-through` takes it
out. thinkpol takes either when it restarts.

If the link doesn't come up, `thinkpol status` names the problem and `thinkpol logs` has
the rest, on the server as `docker exec thinkpol thinkpol logs`. If the container doesn't start,
run its line with `--rm` instead of `-d --restart unless-stopped`: it prints why. A program that never dialed is `no_start` (it didn't write its line or serve its
socket, or the log names a system setting that keeps its replies out) or `refused`
(somebody else could change its file).
