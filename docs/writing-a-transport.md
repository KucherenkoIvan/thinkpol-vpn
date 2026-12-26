# Writing a transport

A transport carries packets between two machines. Yours can be a program of its own, in
any language with gRPC: a transport plugin. thinkpol starts it on both machines, gives it
encrypted packets on one and wants the same packets on the other. It may lose, delay and
reorder them, as any network does.

- The contract, with every field explained:
  [plugin.proto](../proto/thinkpol/plugin/v1/plugin.proto).
- A whole plugin in Go, over TCP: [examples/transport-go](../examples/transport-go/main.go).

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
2. **Answers calls**, several at a time, until it ends.
3. **Ends when its standard input ends.** That's how thinkpol stops it, and how it learns
   that thinkpol was killed. Two seconds later it's killed.

In Go, `transportplugin.Serve(yourServer)` does all three:

```sh
go get github.com/KucherenkoIvan/thinkpol-vpn@tp-369-transport-programs
```

What it writes to standard error goes into thinkpol's log, 1 KiB a line and 20 lines in 10
seconds at most. If it exits, thinkpol shows its last line in the link's status and starts
it again, after a longer pause each time.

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
- The tests named after shaping and `Overhead` check thinkpol, not your program: a plugin has
  no shaping settings of the map's.
- Peers have no settings of their own (`Peer.settings` is empty).
- They want an open link and each packet within 5 seconds. A slower transport can't pass
  them as they are.
