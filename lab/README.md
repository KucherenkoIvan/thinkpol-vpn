# The lab

Where every test of Linux networking runs. What it is for is in [the design docs](../docs/design/lab.md). All it needs is Docker and Go; nothing in the lab touches the host's network stack.

```sh
make lab-test     # everything that needs the lab, in minutes (V=1 shows each test's time)
make lab-gotest PKG=./internal/dataplane/netcfg/... RUN=TestRoutes   # one package (SKIP=regexp, COUNT=n, LAB_TIMEOUT=d)
make lab-gotest PKG=./lab RUN=TestChains   # one lab test
make lab-dpi      # what public tools for reading traffic call each transport, beside a real browser (see "Outside tools")
make lab-perf     # the tests that judge speed: with nothing else on the machine
make lab-down     # remove what this checkout's runs left
```

`make lab-test` runs the tests in `lab/` and every package that has files of Linux's own or a test checking `THINKPOL_LAB`; the other packages' tests are `make test`'s.

**Outside tools.** `make lab-dpi` runs `TestOutsideTools` (`dpi_test.go`; `make lab-test` runs it too) and prints two tables. A headless Chrome on device-a loads the same two pages from the same nginx site every time, one browse-like (22 objects in four bursts, with pauses) and one 10 MB download: straight to the camouflage site, or through a tunnel. The router captures each load on connections of its own, and [nDPI](https://github.com/ntop/nDPI)'s `ndpiReader`, its heuristics for obfuscated traffic on, and OpenGFW read the capture offline. The first table is what each tool calls it, and what nDPI saw when it flags a tunnel: no web protocol in the greeting, or a tunnel inside; the second is the sizes, rate and gaps of the TLS records (datagrams for `udp` and WireGuard) beside the browser's own, for a person to read. The test fails when a tool takes `reality` for a tunnel or for TLS that isn't a website's, and when a tool misses what it is known to catch: plain WireGuard, the browser's TLS and, for nDPI, a plain TLS tunnel. `udp` is expected to be recognised, or to look like nothing known.

The tools and Chrome are pinned in `lab/Dockerfile`, run as separate programs in the nodes and reach nothing outside the lab. nDPI is built from a commit of its repository. OpenGFW's repository is gone from GitHub: its last release, v0.4.1, comes from the Go module proxy, which can't be updated any more.

**Strangers.** `TestAStrangerGetsTheSitesAnswer` sends a `reality` server what someone who isn't a member could (random bytes, plain HTTP, TLS hellos, ChangeCipherSpec records after one, a member's connection replayed) and fails unless the server answers and ends the connection as the camouflage site does, over IPv4 and IPv6.

**The basics.** `TestM0` builds a space of two devices and a server from [`maps/m0.yaml`](maps/m0.yaml), once with the server reached over IPv4 and once over IPv6, and checks that

- the devices reach the server, and each other through it, over the space's IPv4 and IPv6;
- the traffic between the devices really goes through the server, and never straight across the network that they share;
- the server runs the space in one worker, in network, user, PID and mount namespaces of its own and without root;
- no datagram at the router looks like WireGuard. `TestCaptureFlagsRawWireGuard` keeps that check honest: plain WireGuard, captured the same way, is found.

## How it is built

**A run is one Docker container, the hub,** with no network of its own (`--network none`). In it every lab node is a set of Linux namespaces (mount, PID, network, UTS, IPC, cgroup) with a copy of the image's filesystem: what a container is, without asking Docker for one each time. So a lab of six nodes starts in about a second, a command in a node costs milliseconds, and no lab can reach the host, another lab or another run, so labs all use the same addresses. The hub goes when the run ends, and with it everything in it; a hub whose runner was killed ends by itself after three hours.

- [`hub.go`](hub.go) builds the image (`lab/Dockerfile`, tagged with its hash, so checkouts share it; the first build takes minutes) and the run's binaries, and starts the hub. The binaries (`thinkpol`, `labctl`, `labdns`, `labmeet`, and `tpol-admin`, which makes the maps, at the commit [`tools/go.mod`](tools/go.mod) pins: `go -C lab/tools get github.com/KucherenkoIvan/thinkpol-admin/cmd/tpol-admin@<commit>` moves it) are cross-compiled outside, under the run's own `lab/.run/<hub>`, and mounted read-only at `/opt/thinkpol/bin`, on every node's `PATH`; the checkout is at `/src`.
- [`lab.go`](lab.go) starts a lab: a network namespace with a bridge for each lab network (the switch), the nodes ([`node.sh`](node.sh)), a cable from each node to its networks, addresses, routes. Nodes find each other through `/etc/hosts`; there is no resolver and no way out.
- [`labctl`](labctl/main.go) runs `go test` with `-exec`: `lab/`'s test binary runs in the hub and starts labs there, any other package's in a node of its own.
- [`turn`](turn.go) starts the labs of `lab/`'s tests one after another, those of the longest tests first (`ranks` in `lab.go`), each when a seventh of the machine's CPU is idle, or after 4 s. Tests fail for the load where all start at once, and a long one that begins last has the whole run wait for it. What a test waits here counts in its time: alone it is faster than `V=1` says of it. The count is per run: two full runs on one machine are too many for it.
- **Confined nodes** (`NodeSpec.Confined`, a server in container mode) get a read-only `/proc/sys/net`, as in a container. The tests named `TestContainer…` run on the host, and there such a node is a real container, started with the run line of [the runbook](../docs/runbook-by-hand.md).
- **systemd nodes** (`NodeSpec.Systemd`) run systemd as PID 1, with systemd-resolved, systemd-networkd and nginx masked; `Restart` reboots one.

`lab/seccomp.json` is Docker's default seccomp profile plus one rule allowing `pivot_root` with `SYS_ADMIN`, which every worker sandbox needs. `make lab-seccomp` generates it (`lab/seccompgen`) from the `github.com/moby/profiles/seccomp` version `lab/seccompgen/go.mod` pins, and `make lint` fails if the committed file differs. To follow a newer Docker, raise that version and run `make lab-seccomp`.

**The network is a bad one.** Every cable has 5 ms of delay, 0.25% loss and 20 Mbit/s (`badLink`), so a round trip through the router takes 20 ms and loses 1%. A test that can't have that takes `WithCleanLinks` with the reason. One packet can always get lost: a probe that must be answered sends a few.

## The standard topology

```
device-a, device-b ── [devices] ── router ── [servers] ── server-1, server-2, internet
```

`lab.Standard()`: networks `devices` and `servers` (dual-stack), the `router` on both with forwarding on, devices and servers routing through it, `internet` (the target for egress and "direct" traffic) on the servers side. Servers have forwarding on too (relays, exit nodes). Everything between the two sides crosses the router: that is where packets are captured, as an observer on the path would see them.

`lab.Upstream()` adds a `camouflage` node on a network of its own, `world`, joined by the router: a server's connection to it crosses the router too, where an observer would see it. `lab.StartCamouflage(t, l)` runs the camouflage site there: nginx, TLS 1.2 and 1.3, HTTP/2 and HTTP/1.1, on port 443 of both its addresses, with a certificate for `camouflage.example.net` (and `www.example.net`) signed by the lab CA. The image makes the lab CA when it is built and puts it in the system roots, so every node verifies the site as it would a real one: a reality listener's certificate check passes, and REALITY's own detection learns the site's post-handshake records. It is the target reality's listener splices to, and the site a stranger's probes and the browser are compared on.

## Writing a lab test

Put a test that drives nodes in `lab/`, behind the `lab` build tag, and have it start with `t.Parallel()`. It declares only the nodes it drives. A long sequence splits into parallel subtests, each with a lab of its own.

```go
//go:build lab

package lab_test

func TestRelayPing(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, tunnelTopology) // router, device-a, server-1 (topologies_test.go)
	dev, srv := l.Node(lab.DeviceA), l.Node(lab.Server1)

	space := newM0Space(t, l.Node(lab.Router), srv)
	envelope, version := space.build(t)
	space.install(t, srv, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	startUp(t, srv) // `thinkpol up` on the config.json install wrote, stopped at the end
	startUp(t, dev)
	waitStatus(t, dev, mapApplied(version), linkUp)
	s4, _ := space.overlay(1)
	ping(t, dev, s4)
}
```

- **Nodes:** `l.Node(name)` gives `IPv4(network)`, `IPv6(network)`, `Interface(network)` (eth0, …), `Exec(ctx, args...)` (a non-zero exit is an error, `Result` has stdout, stderr and the code), `MustExec(t, args...)` (returns stdout), `WriteFile(t, path, data)`, and `Start(t, args...)` for background processes (`Stop`, `Done`, `Output`; their output goes to the test log on failure).
- **Starting nodes and reading what they do** (`nodestatus_test.go`): a node runs on a `config.json`, written by `configure(t, node, over...)` (which `m0Space.install` calls): the lab's default for the node's name (a `server-*` runs closed off and allows ingress, relay and egress, anything else starts in mode `tunnel`, both with every transport) with the JSON objects `over` merged in, so a test writes only what it sets otherwise. It then starts `thinkpol up` through `startUp(t, node, args...)`, or `upCommand(env, args...)` for a command line it runs another way, both checking the map file every second. Without a `config.json` `up` exits 78, unless `-no-config` is given (`startUp(t, node, "-no-config")`), which runs on the built-in defaults. A fact `thinkpol status -json` reports (mode, connection, the map version applied, the entry nodes that answer, health and its problems, the overlay's MTU, links, counters, a server's uplink) is read from it, never from a log line: `waitStatus(t, node, checks...)` with checks such as `mapApplied(version)` (on a server, also its workers ready, which exist only after its first serve), `closedOff`, `tunnelRunning`, `reach`, `health`, `problem`, or `readStatus` for one read. A log line is asserted only where the line is what the test is about or the status doesn't report the fact (a server's worker applying a map, `workerApplied`; a blob fetched; the map's ingress and egress flags), and a check of the status's text view only where that view is what is tested.
- **Waiting:** for an event where there is one (a process's `Done`, a channel). What a node never announces is polled with `lab.Eventually`. A window in which nothing may happen is a sleep, saying why at the line (`//nolint:forbidigo // <why>`); `make lint` refuses any other.
- **Failing tests:** with `THINKPOL_LAB_KEEP=1` a failed test's lab stays up, and the log says how to enter its nodes; `make lab-down` removes it.
- A test of a package that needs root or network namespaces stays in its package: it skips unless `THINKPOL_LAB` is set, and `make lab-test` finds it by that.

Another node or network is declared in the test:

```go
topo := lab.Standard().With(
	lab.NodeSpec{Name: "server-3", Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true},
)
// or a network of its own, joined by the router:
topo = topo.WithNetworks(lab.Network{Name: "mobile"}).With(
	lab.NodeSpec{Name: lab.Router, Networks: []string{lab.NetDevices, lab.NetServers, "mobile"}, Forward: true},
	lab.NodeSpec{Name: "phone", Networks: []string{"mobile"}, Gateway: lab.Router},
)
```

### Capturing packets

```go
c := l.Node(lab.Router).Capture(t, "udp")          // tcpdump filter, "" for everything
// ... traffic ...
p := c.WaitFor(t, 5*time.Second, func(p lab.Packet) bool { return p.DstPort == 51820 })
all := c.Stop()                                      // every packet; also stopped at the end
```

A `Packet` has `Src`, `Dst`, `Proto`, `SrcPort`, `DstPort`, `Payload` (after the TCP/UDP header; the whole message for ICMP), the whole `IP` packet, and where it was seen: `Network` (the lab network of the interface, "" for one the lab didn't create, e.g. a TUN) and `Outgoing`. Capture returns once tcpdump is listening, so nothing sent after it is missed. `Complete()` stops the capture and errors if tcpdump reported packets dropped by the kernel or interface (or no statistics at all); a capture's clean-up fails the test the same way, and a check that something is *absent* from a capture should call `Complete` first.

The router sees each forwarded packet **twice**: arriving (`Network: "devices", Outgoing: false`) and leaving (`"servers"`, `Outgoing: true`); filter on one side when counting. Capture works on any node, not only the router.

## WireGuard's timers

The `thinkpol` the lab puts in its nodes runs WireGuard's timers sped up, by 10 unless `THINKPOL_LAB_WG_TIMER_SCALE` says otherwise (1 to 10; 1 is real time). The lab's build of it, and nothing else, reads a go.mod of its own (`go build -modfile`, written to a temp dir with the checkout's go.sum): the checkout's go.mod plus `replace golang.zx2c4.com/wireguard => <copy>`, the copy being wireguard-go with its `device/constants.go` timers (REKEY_AFTER_TIME, REKEY_ATTEMPT_TIME, REKEY_TIMEOUT and its jitter, REJECT_AFTER_TIME, KEEPALIVE_TIMEOUT, the cookie refresh, the initiation rate limit, the under-load time) divided by the factor, their relations kept (the jitter's whole milliseconds round down), and its counts and sizes left as they are. (`go build -overlay` can't do it: it refuses to replace files in the module cache.) The copy lives in the user cache, `<os.UserCacheDir>/thinkpol-lab/wgtimers/<version>-<hash>` (`~/.cache` on Linux, `~/Library/Caches` on macOS), one per wireguard-go version and factor, so the binary stays the same from run to run; each build checks the copy's content against the module and makes it again if it differs, and removes copies a killed build left unfinished. Delete the directory to reclaim it. go.mod, `make build`, release builds and the package tests run in nodes never see it.

The build fails if `device/constants.go`'s constants change (one missing, renamed or added), so an upgrade of wireguard-go can't run real timers there unnoticed. It checks that file only: a timer written as a literal elsewhere in wireguard-go would keep real time unnoticed.

Every lab test runs with these timers, and so does product code that derives from them: at the default factor the exit handshake deadline (`dataplane.ExitHandshakeDeadline`, 3 × REKEY_TIMEOUT) is 1.5 s, WireGuard gives up a handshake after 9 s (REKEY_ATTEMPT_TIME) and drops a session after 18 s (REJECT_AFTER_TIME). Only a full run at real time, `THINKPOL_LAB_WG_TIMER_SCALE=1 make lab-test`, tests the real values. `TestLinksStayUpAtProductionTimings` runs a second build, unscaled, in every run.

At the default factor a tunnel rekeys every 12 s.

The same factor divides one timer of thinkpol's own: how long a link without traffic is kept before it is suspended (`keptAwake` in [`decide`](../internal/dataplane/path/decide/suspend.go)), 18 s in the lab instead of 3 minutes. The build does it with `go build -overlay`, and fails if that constant isn't found. It can't be much shorter: a machine at rest suspends after 16 s, in real time, and that has to stay the sooner of the two. Everything else keeps real time (reality's own timing, TCP, thinkpol's path probes).

## Tests that judge speed

They depend on what else the machine does, so they check `THINKPOL_LAB_PERF` (set by `make lab-perf`), are named `Test…Throughput`, and their package is in the Makefile's `LAB_PERF_PKGS`. Run them with nothing else on the machine. In `make lab-test` such a test checks only that the path works, in a way load can't change. `reality`'s coalescing has measurements of its own (`THINKPOL_LAB_COALESCE`, below).

## What else is here

| Path | What |
|---|---|
| [`pcap`](pcap/pcap.go), [`ip`](ip/ip.go) | the pcap reader and IP decoder every capture is read with: the lab's and the device-test harness's |
| [`labdns`](labdns/main.go) | the stand-in for resolvers out in the world: answers every name with fixed addresses and prints who asked what |
| [`labmeet`](labmeet/main.go) | the stand-in for a public Nostr relay and a public STUN server: prints who comes to it |
| [`devicetest`](devicetest/doc.go), `devicetest/devicetest-root` | the device-test harness for real Macs: what a run guarantees, how a plan is written; its root side, a binary of its own linking only the frozen core in [`devicetest/safety`](devicetest/safety/doc.go) |

## Environment

A real node can't be changed by any of these: `thinkpol` reads one only with `THINKPOL_LAB=1`, which nothing sets outside the lab (the service's definition sets no variable, a server's worker starts with an empty environment), and each changes a period, a size or a queue, never what is verified, allowed or refused.

| Variable | Effect |
|---|---|
| `THINKPOL_LAB_KEEP` | a failed test's lab stays up |
| `THINKPOL_LAB_PERF` | set to 1 by `make lab-perf`; tests check their speed targets only then |
| `THINKPOL_LAB_MAP_POLL` | read by `thinkpol` in a lab node (with `THINKPOL_LAB=1`) only: how often it checks its map file, 100 ms to 1 h; another value stops `up`, unset is the agent's 5 s. SIGHUP reads the file at once whatever it is, and what a map is checked for never changes. `startUp` sets 1 s; a test of SIGHUP itself sets 1 h |
| `THINKPOL_LAB_KILL_SWITCH_REAPPLY` | read by `thinkpol` in a lab node (with `THINKPOL_LAB=1`) only: its kill switch's re-apply period, 1 s to under 10 s, its direct destinations expiring after three of them; anything else is the defaults (10 s, 30 s). The kill-switch test sets 2 s through a systemd drop-in |
| `THINKPOL_LAB_WG_TIMER_SCALE` | the factor the lab's `thinkpol` divides WireGuard's timers and a link's quiet time by, 1 to 10 (default 10; 1 runs them at real time); read by the build and by tests that wait on those timers, so set it for the whole run. See [WireGuard's timers](#wireguards-timers) |
| `THINKPOL_LAB_COALESCE` | set to 1, the tests of `reality`'s coalescing that judge rates and round trips run (`TestCoalescingThroughputFloor`, `TestCoalescingKeepsLightLoadLatency`, `TestCoalescingOnASlowLink`; 5 to 30 minutes each), alone on the machine; unset, they skip, and `TestCoalescingReachesEveryWriter`, which counts records, still runs |
| `THINKPOL_LAB_COALESCE_RUNS` | their runs per arm (default 3) |

## Gotchas

- Some machines' AppArmor profile for `wg` lets it read keys only in `/etc/wireguard`, in a node too.
- `ip route replace default via <gateway>` without `dev` finds the gateway by the routes of the moment, a tunnel's included.
- `lab/devicetest/safety` refuses group-writable directories, its tests' temp directories included: run a plain `go test ./lab/devicetest/...` under `umask 022` (the Makefile's test recipes set it).
- `getent hosts <node>` prefers IPv6; use `getent ahostsv4` for the IPv4 address.
- The image's tags accumulate as the Dockerfile changes; remove old ones with `docker image rm thinkpol-lab:<tag>`.
