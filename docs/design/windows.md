# thinkpol-vpn — Windows design

r7, 2026-12-12, approved by the owner.

How a Windows device meets what a macOS or Linux device does on master today (TP-047, the data plane; TP-076, the kill switch). Nothing here is built. Entry point: [DESIGN.md](../../DESIGN.md); `RRn` are [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md) rows, RR77–RR88 [proposed below](#proposed-residual-risks); `[n]` are [sources](#appendix-sources); "decision n" is in [Decided](#decided); the device is [the owner's machine](#the-owners-machine). A0's checklist and plan B are in [TP-047's Notes](../../tickets/backlog/TP-047-windows-dataplane.md#notes).

## The detour

**A Windows CLI at parity with macOS and Linux** (owner, 2026-12-12), built after coalescing (TP-320 → TP-304 → TP-337), then the configuration revision (TP-308, TP-310–TP-319), then TP-338, then TP-307, TP-301, TP-336 and TP-257 (owner, 2026-12-13: coalescing is the priority; Windows is then built on the new configuration layout once); before the rest of link health (TP-321–TP-325) and M3's chains. The first goal is the owner reaching their Mac from Windows over the tunnel.

| In | Out |
|---|---|
| every `thinkpol` command that applies to a device (below) | the tray (TP-049), invite links, the space switcher: M5 stays the desktop client |
| both route layouts: `routes` `"all"` and `"overlay"` ([routing](routing.md#overlay-only-routes), TP-296) | a Windows server (`mode` `"server"` is refused as on macOS: exit 1, `ErrUnsupported`) |
| the IPv6 leak guard; the kill switch with allow-LAN and the crash posture | Windows 10 and Windows on ARM (decision 8; the owner's machine is x64) |
| DNS; connect-on-boot; the service: install, update, uninstall, restart on failure | forwarding for other machines: master's devices don't offer it (no subnet-router mode, [milestones](milestones.md#out-of-scope-for-now)); what Windows forwards on its own (hotspot, ICS) is only confined by the kill switch, as `forwardRules` does on Linux |
| the local API over a named pipe; status, logs, diag (online and offline), rollback, the crash trace | |
| every transport: `reality`, `udp` | |

**Commands.** `up`, `connect`, `disconnect`, `status`, `spaces`, `logs`, `diag`, `rollback`, `kill-switch`, `allow-lan`, `connect-on-boot`, `rules preset`, `service install|update|uninstall`, `version`. The `dev` tools build on Windows already and aren't device commands; `worker` and `dev netns` are a Linux server's. Windows has no SIGHUP: a new map is taken within the map poll (`-map-poll`, 5 s), which needs nothing new.

**Testing** (decided 2026-11-15, unchanged). The owner proves Windows on one real device: no CI runners, no VMs. Each adapter has a pure half (layouts, rule rendering, policies, definitions), unit-tested with fakes on every OS, and a thin OS half proven in device sessions: an elevated test binary built on the development machine (`GOOS=windows go test -c -tags windowsdevice`) that prints evidence and undoes its changes. Nothing is built on WFP behaviour A0 hasn't shown; where A0 says no, plan B says what changes.

## Seams

Windows code goes in `_windows.go` files of the package that owns each seam, where an `_other.go` stub refuses today. `cmd/thinkpol/platform.go` only wires. `platform_guard_host.go` wires both the guard and the kill switch, so W9 splits it: Windows joins the guard's file at W9, the kill switch's at W10. grpckit already serves any `net.Listener` (KRN-001, done); W5 changes `peerCredentials.ServerHandshake` (`localapi/auth.go:264`), which refuses all but Unix sockets.

| Seam (master) | Windows provides | Ticket |
|---|---|---|
| `tun.Create` (`tun/tun_other.go:11`), `WorkerHost.NewTUN` (`agent/platform.go:39`) | Wintun via `wgtun` | W2 |
| `netcfg.Configurator` (`netcfg/netcfg.go:550`), `Clear`, `Inspect`, `InspectInterface` | winipcfg | W2 |
| `ifbind.bind` (`ifbind/ifbind_other.go`), `blobs.bindTo` (`blobs/bind_other.go`) | `IP_UNICAST_IF`, `IPV6_UNICAST_IF` | W2 |
| `agent.supported`, `HostLock`, `HostConnectRecord`, `DefaultStateDir`, `openTrustedDir` (`agent/*_other.go`) | device mode; `LockFileEx`; a record stamped with `BootSession`; `%ProgramData%\thinkpol`; DACL checks | W3 |
| `trusteddir.Open` (`trusteddir/trusteddir.go:19`), `BootSession` (`trusteddir/boot_linux.go:17`) | owner and DACL checks; a volatile registry key | W1 |
| `routetable.LayoutOf` (`routetable/split.go:34`) | `"overlay"`: node host routes (W3); `"all"`: macOS's split routes without rejects (W9) | W3, W9 |
| `dns.SetSystem`, `RestoreSystem`, `SystemUpstreams`, `Inspect` (`dns/*_other.go`) | an NRPT rule for the zone, `SystemUpstreams` and its change source (W3); DNS on the TUN (W9) | W3, W9 |
| `transport.TCPResends` (`transport/resends_other.go:9`) | `SIO_TCP_INFO` | W4 |
| `localapi.Listen`, `callerOf`, `Caller`, `Policy` (`localapi/listen_other.go:12`, `auth.go:68,85`) | a named pipe; the OS-blind `Principal` seam | W5 |
| `service.HostInstaller`, `HostUpdater`, `CheckRoot`, `InstallingUser` (`service/host_other.go`); `System` (`service/install.go:26`) | `sc.exe` behind the `Runner` | W6 |
| `openJournal`, `openRegular`, `syncDir`, `checkTrusted` (`service/update_other.go`, `trusted_other.go`); `fixCrashTraceFile`, `detachStderr` (`agent/crashtrace_other.go`) | update on NTFS; `debug.SetCrashOutput` | W6, W7 |
| `routetable.Guard` (`routetable/guard.go:20`), `newGuard`, `inspectGuard` | the guard on WFP | W9 |
| `agent.KillSwitch` (`agent/killswitch.go:23`), `newKillSwitch`, `inspectKillSwitch`, `firewall.KillSwitchPlace` | the kill switch on WFP | W10 |
| `agent.Inspector` and TP-133's offline readers | readers for winipcfg, NRPT, WFP, the service | W7, W11 |

`linksMarked` (`agent/killswitch.go:128`) becomes true on Windows (W10): an entry on the LAN serving on 53 or 853 stays in `NoDNS`, and the agent's app-ID permit, like the mark, lets the agent through.

## Files and paths

Windows is built on the configuration revision's files and locations ([config-revision.md](config-revision.md#locations); owner, 2026-12-13), not on master's node file, device file and state directory; [below](#what-the-configuration-revision-changes).

| What | Linux (macOS) on master | Windows |
|---|---|---|
| binary | `/usr/local/bin/thinkpol`, `thinkpol.previous`, `.thinkpol.update.lock`, `.thinkpol.previous.aside`, `.thinkpol.staged-*` | `%ProgramFiles%\thinkpol\thinkpol.exe`, `thinkpol.previous.exe`, the same dot files; `wintun.dll` beside them (decision 12) |
| state | `/var/lib/thinkpol` (`/private/var/lib/thinkpol`): `node.json`, `device.json`, `node.key`, `space.pub`, `map.bin`, `blobs/`, `crash-trace` (the revision: `config.json`, `space/`, `preferences.pb`, `crash-trace`, the cache's `blobs/`) | the revision's (owner, 2026-12-13): `%ProgramData%\thinkpol\config.json`, `space\` (`node.key`, `space.pub`, `map.bin`), `preferences.pb`, `crash-trace`, `cache\blobs\` |
| runtime | `/run/thinkpol` (`/private/var/db/thinkpol`): `agent.lock`, the connect record, route and resolver records | `%ProgramData%\thinkpol\run\`, every record stamped with the boot session |
| boot session | the kernel's boot id | a nonce in the volatile key `HKLM\SOFTWARE\thinkpol\Boot` |
| local API | `/run/thinkpol-api/api.sock` | `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api` |
| service | systemd unit, launchd plist | the SCM's service `thinkpol`, made by `sc.exe` |

- Both `%ProgramFiles%\thinkpol` and `%ProgramData%\thinkpol` get a protected DACL: SYSTEM and Administrators only. The binary's `previous` keeps `.exe`, as rollback runs its own `service install`.
- **Trusted owners** are SYSTEM, Administrators and TrustedInstaller; never a user, whose unelevated processes could rewrite the DACL. thinkpol makes its directories with owner Administrators when elevated and SYSTEM as the service, so the service trusts what an elevated `up` made before it (keys and map kept). A0 records the owner an elevated `mkdir` gets.
- **A foreign `%ProgramData%\thinkpol`.** Any user may create folders in `%ProgramData%`; `trusteddir` refuses one made by someone else, with a foreign write ACE, or a junction. Install renames it aside (`thinkpol.untrusted-<time>`, never following a junction), creates a fresh one and says so: a pre-planted folder costs a re-enrolment, never a lockout.

## TUN

- **Decision.** Wintun through `golang.zx2c4.com/wireguard/tun` (`CreateTUNWithRequestedGUID`), with a GUID derived from the name, so the LUID, the interface's registry key and its firewall profile stay the same across runs (A1 confirms the LUID). `tun.WintunTunnelType` is set to `thinkpol`; `DefaultName` is `thinkpol`.
- **`wintun.dll`** is embedded only under `//go:build windows && wintun_embed` (a stub returns `ErrNoWintun` otherwise, so `make lint` and clean checkouts never need it); `make build-windows` fetches Wintun 0.14.1 by pinned SHA-256 and sets the tag. At start the agent rewrites the on-disk DLL if its hash differs [1][24].
- **Its directory.** Wintun loads the DLL from the executable's directory or System32 (`LoadLibraryEx`, `dll.go:86` in the pinned module). So before writing or loading it, `tun.Create` checks the executable's directory with `trusteddir` and refuses one a non-trusted owner can write: an elevated `up` from Downloads fails. Sessions before the service run from `%ProgramFiles%\thinkpol`.
- **Offloads.** Wintun has none, and its `BatchSize` is 1, which the router already takes (`router/router.go:186`). TP-299 measured Linux's TUN offloads making no difference, so nothing replaces them.
- **Leftovers.** The binding has Create, Open, Close and Uninstall, and Close removes only an adapter this process created [2]. A crash's adapter, if one survives, is reused by the restart's create (`tun/tun_windows.go:66-67` in the pinned wireguard-go), so netcfg flushes its addresses, routes and DNS values itself. Rollback and uninstall leave it: it has no session, `rollback` and `diag` list it, and the next create reuses it.
- **Lost.** WireGuard-NT (owns its UDP socket, so transports can't sit under it); tap-windows6; a driver of our own.

## Addresses, MTU and routes

- **Decision.** `golang.zx2c4.com/wireguard/windows/tunnel/winipcfg` [3] behind a `netcfg` adapter. The overlay MTU is set on the LUID, and again whenever the engine lowers or raises it (TP-300's raise hold); `link_mtu` is OS-blind. IPv6's is set only at 1280 or above: below it the overlay's IPv6 is off (`netcfg.go:296`), and Windows may refuse a smaller one (A1 records it), which would fail the whole Apply. The TUN's IPv6 interface has DAD and router discovery off, so the resolver's IPv6 listen doesn't wait on a tentative address and no router solicitation goes into the TUN.
- **`routes` `"overlay"` (W3)**, as on macOS: one host route per node address (/32, /128) on the Wintun LUID; nothing is shadowed, as a host route outranks every route around it. Windows has no reject route, so a node address can't be held while the adapter is gone: after a crash the adapter's routes go with it (A1), and node addresses follow the OS's routing until the service restarts the agent, as on macOS (RR69 gains Windows). The links' sockets are not bound and DNS upstreams follow the OS, as on master (`agent/transports.go`). The guard isn't loaded, and the kill switch is refused, as on macOS and Linux.
- **Equal prefixes.** Windows keeps two routes to one prefix and takes the lower metric (route plus interface). Ours carry route metric 0 on a TUN with the lowest interface metric Windows takes (A1 records it). A foreign route of the same prefix whose metric isn't higher counts as ahead: `overlay_routes_ahead` here, `Ahead` under `"all"` (RR23 gains Windows).

**`routes` `"all"` (W9)**, macOS's layout (`SplitRoutes`): `0/1`, `128/1` and the IPv6 `/2`s into the TUN; direct prefixes and endpoints via the default gateway; foreign routes over tunnelled space shadowed (Windows honours DHCP option 121 and RA route options).
- **No reject routes.** While the TUN exists the IPv6 halves go into it even with an IPv4-only overlay, and the router refuses what the TUN can't carry; once it's gone, the [guard](#firewall-two-owners-two-sessions) refuses IPv6 and the overlay's networks off the TUN. `LayoutOf` takes the OS as a parameter, so Windows' layouts are goldens on every OS.
- **Ownership.** Routes on the Wintun LUID are the overlay's; uplink routes have no owner tag, so they go in a route record per owner stamped with the boot session, as on macOS (`netcfg/record_darwin.go`; corrupt records follow RR53).
- **Links bypass the tunnel by socket.** `SocketControl` sets `IP_UNICAST_IF` (IPv4: the index in network byte order) or `IPV6_UNICAST_IF` (host order) [4][30]. The links' UDP sockets are re-bound on every default-route change, as wireguard-windows does [4], or Wi-Fi → Ethernet would keep the old uplink; `reality` links redial. Endpoint routes stay too.
- **No upstream routes.** macOS gives each direct DNS upstream a route scoped to the uplink (`RTF_IFSCOPE`, `split.go:385-401`). Windows has no scoped route, and a plain one would send everything to that address (an uplink's DoH resolver) around the tunnel. So Windows' layout adds none, netcfg refuses a `Route.Scope`, and the upstreams' sockets leave by `IP_UNICAST_IF` as the links' do (C1 checks one reaches an address no route on that interface names).
- **Big tables.** About 27k routes are reported very slow on Windows [5]. Diffs only (`winipcfg.SetRoutes` flushes first, so it isn't used); direct routes go in after the TUN's, tunnelled meanwhile (slow, never a leak); A1 measures 1k and 10k (decision 14). Whether `CreateIpForwardEntry2` routes are active-store only is settled by A1's reboot; the record clears survivors.

- **Lost.** Copying winipcfg; `route.exe`/`netsh` (slow, text, no events); a WFP "route" (needs a callout driver).

## Transports

| Master | Windows |
|---|---|
| `udp`: `WSAEMSGSIZE` is already "too long" (`udp/msgsize_windows.go`); TP-300's budgets and `link_mtu` | as is |
| `reality` dialer and `connect_timeout` (TP-303) | as is: pure Go; `splice_other.go` only lacks a server's reset watch |
| `notsent_lowat` (TP-305): `TCP_NOTSENT_LOWAT` | none exists (`transport/notsent_other.go`); a number or `auto` sets nothing, and status shows the kernel's bound, as configuration.md says. `SO_SNDBUF` would cap the rate too, so it isn't used |
| TP-303's loss redial reads `TCP_INFO` (`resends_linux.go`, `resends_darwin.go`) | `SIO_TCP_INFO` (`TCP_INFO_v0`: `BytesOut`, `BytesRetrans`) [46]; until W4, `TCPResends` reports nothing (`resends_other.go:9`) and `redial_on_loss` never fires |

## DNS

**`routes` `"overlay"` (W3).** The OS gets the node's resolver for the space's names alone, as `Supplemental` asks: a local NRPT rule for `.<space>.internal` naming the resolver's overlay addresses, under `HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig`, the DNS client's cache flushed after each change [10][11]. Every other name stays with the OS's resolvers. A Group Policy NRPT rule makes Windows ignore local ones [10][11]: then the space's names don't resolve, and `Problem` says so (RR83). A crash leaves the rule naming a dead resolver: only the space's names fail until `RestoreSystem` at the next start, or rollback, removes it.

**`routes` `"all"` (W9).**
1. Windows is pointed at the node's resolver **on the TUN interface** (its servers are the resolver's overlay addresses, lowest interface metric); the DNS client's cache is flushed on connect and on each map or rule change.
2. **The guard wins.** Off the TUN, UDP and TCP 53 and 853 are refused for every process but the agent whenever thinkpol's firewall is in place (the guard's static set while connected and after a crash, the kill switch's while it is on), allow-LAN or not, as OpenVPN's `block-outside-dns` and wireguard-windows do [7][8]. Smart multi-homed name resolution sends each query to every interface's servers, and its policy switch isn't always honoured [9], so the block is required.
3. **The OS resolver is confined to the TUN.** Windows 11's DNS client can send DoH to an uplink's resolver [12], past the 53/853 block, and a DoH template may name any port. So both owners refuse the **DNS Client service (`Dnscache`)** every unicast and broadcast destination off the TUN, any port (destination address type [43]); only multicast, where mDNS and LLMNR go, stays the LAN's (RR7). It is matched by its service SID: `FWPM_CONDITION_ALE_USER_ID` takes a security descriptor checked against the socket's token [31], a service SID is a group in its service's token, and Windows' service-hardening rules filter services this way [32]. A query made while impersonating carries the caller's token instead [31] (RR86).
4. **Only while `Dnscache` runs alone.** Below about 3.5 GB of memory Windows shares svchost processes between services [40], and a service SID then matches the whole process: the block could cut the DHCP client. So each apply checks that no other service shares `Dnscache`'s process ID (`EnumServicesStatusEx`); if one does, the block isn't placed and `Problem` says so (RR86).

- **The divergence** (decision 16; [security.md](security.md#kill-switch) states it). With allow-LAN, Linux and macOS let DNS to the LAN out while connected; Windows can't tell the router's resolver from another LAN one, and multi-homed resolution would send it every query. So on Windows only, LAN and direct-set resolvers are refused (RR85), and a stop or crash with the toggle off leaves no names (RR87). The kill switch's static set refuses DNS everywhere (`NoDNS` and `Upstreams` covered by the agent's permit).
- **Upstreams (W3).** `SystemUpstreams` reads, through `GetAdaptersAddresses`, the DNS servers of the interfaces holding a default route, the TUN excluded. Its change source, `NotifyIpInterfaceChange` plus a registry watch on `Tcpip\Parameters\Interfaces` (coalesced), calls the `Upstreams` callback as macOS's watch does. Direct queries leave from the agent, which the app-ID permit lets through.
- **`RestoreSystem`** removes the TUN's DNS registry values if the adapter is gone, and the zone's NRPT rule. LLMNR, mDNS and NetBIOS stay the LAN's (RR7); NetBIOS over TCP/IP is off on the TUN. Apps' own DoH is RR3.
- **Lost.** An NRPT `.` rule for `"all"` (Tailscale's [10]): Group Policy NRPT overrides it [11], it is registry state outliving a crash, and multi-homed queries go on. Disabling multi-homed resolution: incomplete [9], machine-wide. Rewriting the uplinks' DNS: others' state, restored after a crash.

## Inbound: the Windows firewall

- Wintun's network is unidentified, so Windows gives it the Public profile. Defender's inbound blocks sit in their own sublayer and beat our soft permits [16], whatever the layout. So a flow the Mac starts (ping, ssh to Windows) is dropped; Windows → Mac works, as replies pass by state.
- **Fix (decision 21, W3):** the TUN network's category is set to Private at each create, as Tailscale does [47]. Windows' Private-profile rules then decide what other nodes reach, as on a home network. Private alone opens nothing: Windows 11 keeps the inbound echo rule off on Private unless sharing is on, and no sshd runs by default; the owner allows those.
- **The first-run prompt.** The resolver listens on the TUN's addresses, so the first `up` from a terminal makes Defender ask about `thinkpol.exe`; the answer stays as a rule for that path. Answer Cancel: `thinkpol.exe` takes no connection from other machines (devices don't listen; the resolver serves this host), and the block it leaves covers only unsolicited inbound to it. B1 checks names still resolve after it; A0 records whether the service prompts at all.

## Firewall: two owners, two sessions

- Only `routes` `"all"` uses it: the guard (W9) implements `routetable.Guard`, the kill switch (W10) `agent.KillSwitch` with TP-048's shapes. One WFP engine adapter (W8) serves both.
- **Ownership.** Each owner has its own provider (`thinkpol-killswitch`, `thinkpol-guard`) and sublayer, at weight `0xFFFF` [8][15]. Our permits are soft (no `CLEAR_ACTION_RIGHT`), so a packet passes only if no sublayer blocks it [16]. Every filter has a stable key, derived from (owner, role, layer, slot). Every change is made by key, an owner touches only its own provider's objects, and a provider or sublayer goes only when nothing of ours references it. So either owner's `Close` leaves the other whole. The two sessions:

| Session | Holds | When the agent dies |
|---|---|---|
| **static**: non-dynamic, not `PERSISTENT` | providers, sublayers; the kill switch's down shape; the guard's blocks and link-scoped permits; both owners' agent and loopback permits | stays until a change by key, rollback, a BFE stop, or a full restart [17] |
| **dynamic**: `FWPM_SESSION_FLAG_DYNAMIC`, opened at connect, closed going down | the TUN permits; `Direct`; the guard's direct IPv6 permits | deleted by BFE when the session ends, a crash included [17] |

- The kill switch's static set is the down shape whatever the shape asked for, because on Windows nothing in the down shape depends on being connected: `Allow` is static, DNS is refused everywhere, the agent passes by app ID. A dynamic filter in a static sublayer is the permitted direction (persistent objects can't reference non-persistent ones, not the reverse [17]); A0 proves it.
- **One lock.** A WFP transaction belongs to its session handle, and both owners share the two handles, so one adapter lock serializes every transaction on either session, every re-apply (tick, watch, reopen) and the reopen itself; a change's three steps run under it as one.

**Change order while up.** One logical change spans two sessions:
1. **Add** the new dynamic permits, under the slot key not in use (dynamic transaction 1).
2. **Change the static filters by key**: delete and add the changed ones in one transaction. If A0 shows a key can't be re-added in the transaction that deleted it, static filters alternate slots too.
3. **Delete** the old slot's dynamic permits (dynamic transaction 2).

- **Leaks:** the union of the old and new `Direct` while both slots are in: between steps 1 and 3, and after a failed step 2 or 3 until the next apply (within 10 s) deletes the unwanted slot; health shows the extra slot meanwhile. A crash drops both with the session.
- **Blocks:** none: every state lets out what the shape in force allows, since the new permits are in first.
- A failure is reported and the next tick retries; Apply compares the owner's provider with the wanted set by key and writes only differences.

**Going down** (a tunnel drop or a disconnect) **closes the dynamic session** (`FwpmEngineClose0`): BFE deletes all of it at once [17], where deletes by key could half-fail and leave the old `Direct` open. Then the static sets change by key: on a disconnect the guard goes, and the kill switch too unless the toggle or the crash posture holds it. The next connect opens a new dynamic session.
- **Leaks:** between the drop and the close, as on every OS. A close that errs still drops the handle; if enumeration then finds a dynamic filter of ours, the agent exits non-zero and BFE ends the session as after a crash.
- **Blocks:** between the close and the static change, the down shape plus the guard's static set; under the "space" preset with the toggle off, a tunnel drop keeps the guard without its direct IPv6 permits until the reconnect.

- **Watches.** Each owner subscribes (`FwpmFilterSubscribeChanges0`) to its own provider's filters only; a notification triggers a re-apply under the lock, a compare that writes only differences, so the watches can't undo each other.
- **Engine errors** are exactly a dead handle (`ERROR_INVALID_HANDLE`), `RPC_S_SERVER_UNAVAILABLE` and `FWP_E_SESSION_ABORTED`: what a BFE stop or crash produces, with every object, session and subscription gone [17][33]. On one the adapter drops both sessions, reopens with backoff, re-subscribes, and re-applies each owner's last wanted set at once, not waiting for the keeper (its gate, `agent/killswitch.go:283`, would leave up to 10 s unenforced). Any other error (`FWP_E_TIMEOUT` behind another product's transaction) fails that change alone. While BFE is down nothing is enforced (RR78).
- **Lost.** *Dynamic only* (wireguard-windows [8]): the kill switch vanishes on a crash. *Persistent* (Mullvad [15]): closes the boot window (RR77) but outlives a broken install (decision 10). *Boot-time filters*: useful only with persistent ones [18].

## Service

**Decision.** A service `thinkpol`, LocalSystem, made through `sc.exe` behind the `Runner` (`sc create`, `config`, `failure`, `failureflag`, `sidtype`, `sdset`) [20][34]. `Render` produces the canonical `sc qc`, `sc qfailure` and `sc qfailureflag` text, which install compares with what `sc.exe` reports: a hand-edited service is `ErrDefinitionChanged`, as for systemd.
- ImagePath `"%ProgramFiles%\thinkpol\thinkpol.exe" up -service`; start **automatic, not delayed** (delayed widens the boot window); dependencies `BFE`, `Nsi`, `Tcpip`; service SID unrestricted.
- **Restart:** `actions= restart/5000`, reset after a day, `failureflag 1`. The last action repeats [44], so there is no start limit, as security.md wants. Recovery runs only when the process ends without reporting STOPPED, or reports it with a non-zero code under that flag [20].
- **Start:** the agent reports RUNNING once it holds the host lock, before the node starts, so a slow connect is not a start timeout. Its first engine open backs off until BFE answers.
- **Stops restart.** Every stop but a shutdown exits with a non-zero service code unless install, uninstall or update marked it intended (a marker in `run\`, stamped with the boot session), so any stop is followed by a restart 5 s later; to keep it stopped, disable it first ([recovery](#recovery)). The reason is BFE: `net stop bfe` stops its dependents first, thinkpol among them, while BFE still runs; the restart starts BFE again. A0 proves the order; failing that, `sc.exe start thinkpol` or a restart brings it back (RR78).
- **Shutdown.** Stop and preshutdown are accepted at Windows' default 10 s preshutdown timeout [35]; a stop cut short aborts any WFP transaction in flight, leaving the static set whole. A stop leaves the down shape ("a stop is not a disconnect").
- **Connect-on-boot** is a preference in `preferences.pb` (the device file's toggle on master; owner, 2026-12-13): the boot session tells a boot's first start from a restart. A Fast Startup power-on resumes the hibernated agent rather than starting it, so connect-on-boot doesn't fire there: the agent comes back as it was left, as after sleep (A0 confirms).

- **Update** (TP-298 as built, W7): the same command and crash matrix, plus one step. `service install` writes the binary before it stops the service (`install.go:179`, `:186`), and the CLI itself may run from the installed path; Windows refuses to rename over a running image but renames the image itself (A0). So on Windows `replaceFile` first renames `BinaryPath` aside (`.thinkpol.displaced-*`, its name in the journal first), then renames the new file in; running processes keep their image under the new name. `wintun.dll` takes the same step (the old agent still maps it), with its own journal name. The rest holds: the previous is a hard link (NTFS has them), install stops with the intended-stop marker and starts, `syncDir` is `FlushFileBuffers` on the directory handle.
- **New crash rows** (W7, on every OS with a fake rename): killed between the two renames, `BinaryPath` (or `wintun.dll`) is missing and the displaced copy is the replaced file; the next update, rollback or install renames it back first, and SCM's restarts fail until then (RR87: fails closed). Killed after: master's "installed" row. A displaced copy no process maps is removed by the next run, as staged copies are; a missing or stale DLL is also rewritten by the agent at start. Uninstall run from the installed binary renames it and the DLL aside and deletes it at the next boot (`MOVEFILE_DELAY_UNTIL_REBOOT`).
- **Crash trace.** SCM gives a service no stderr, so the agent opens `crash-trace` and passes it to `debug.SetCrashOutput`; `up` writes its exit error there. A start takes and empties it as on master (`agent/crashtrace.go`).
- **Fast Startup.** Windows' default "Shut down" hibernates the kernel session; "Restart" and `shutdown /s` don't [21]. A Fast Startup power-on is expected to keep the process, static objects, boot key, adapter and routes; A0 proves which survive.
- **Install** follows today's steps (readiness, binary and DLL by the displaced step, group, crash-trace file, stop the old service with the marker, host lock, create or update and start). **Uninstall** marks the stop intended, stops and deletes the service, takes the host lock and runs `ClearHost`, then removes the binary. The group stays, as on Unix, and so does the Wintun driver.
- **Lost.** A scheduled task (no restart or stop semantics); NSSM, WinSW (a third-party SYSTEM binary in front of ours); `svc/mgr` alone (no definition to compare).

## Crash posture, boot session, recovery

- **After a crash** static objects stay and dynamic ones go: the kill switch's down shape (toggle on or crash posture) plus the guard's static set. So **new** flows to direct destinations, DNS off the TUN, IPv6 beyond link scope and the overlay are refused at once. Live flows may not be: ALE authorizes a flow once, at its start. Until A0 shows live flows stop when their permit goes or a block arrives, only new flows are claimed (RR18; plan B otherwise). SCM restarts the agent in about 5 s; its start-time cleanup narrows to the down shape, clears recorded routes, then connects if the boot's record says so. Under `"overlay"` a crash holds nothing, as on macOS.
- **Boot session.** `%ProgramData%\thinkpol\run` survives restarts, so records carry a boot session: a random nonce in the volatile key `HKLM\SOFTWARE\thinkpol\Boot`, gone at the next real boot. `REG_OPTION_VOLATILE` doesn't change an existing key [36], so the agent takes a new nonce only on `REG_CREATED_NEW_KEY`, and checks an existing key with a non-volatile probe subkey, which a volatile parent refuses (`ERROR_CHILD_MUST_BE_VOLATILE`) [36]; a non-volatile key is deleted and made anew, and health reports it.
- **Rollback** is `thinkpol rollback` in an elevated terminal, as built (no flags): exit 75 while the host lock is held; it records the boot disconnected and runs `ClearHost` (recorded routes, the TUN's DNS values and the NRPT rule, both providers' objects), then reports what's left. `KillSwitchPlace` names the WFP sublayer `thinkpol-killswitch`.
- **Exit codes** keep their numbers: `ERROR_ACCESS_DENIED` on a named input is 77; no pipe (`ERROR_FILE_NOT_FOUND`) is `service_down`, 69; `ERROR_PIPE_BUSY` after retries is 75.
- **The stop note** (`KillSwitchStopNote`, `agent/killswitch.go:98`) gets Windows wording in W10: "a stop leaves the kill switch in place, as a crash does, and the service restarts in 5 s: only the entries (and the LAN with allow-LAN, its DNS refused) are reachable, and no names resolve, until the agent runs again; to stop with traffic going direct, run `thinkpol kill-switch off` and `thinkpol disconnect` first; once it is stopped and disabled, `thinkpol rollback` in an elevated terminal removes it".

### Recovery

For an agent that dies at each start, in an elevated Command Prompt (always `sc.exe`: in PowerShell `sc` is `Set-Content`): disable restarts, kill the agent if one runs, clear what's left.

```bat
sc.exe config thinkpol start= disabled
taskkill /F /IM thinkpol.exe
"%ProgramFiles%\thinkpol\thinkpol.exe" rollback
```

After fixing or reinstalling: `sc.exe config thinkpol start= auto`, then `sc.exe start thinkpol`. With the service disabled no start puts the kill switch back, so rollback needs no new options (decision 19). **A full restart** (Start → Power → Restart, or `shutdown /r /t 0`) clears the static objects, the boot session, the adapter and probably the routes, when the toggle is off. **"Shut down" is not a way out** while Fast Startup is on (A0 settles it).

## Local API over a named pipe

The gates, codes and access levels (`AccessControl`, `AccessAdmin`) are [desktop-client.md](desktop-client.md#the-local-api)'s; Windows-specific (W5):

- **Pipe.** `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`, the `-api-socket` default. The session manager's `ProtectedPrefix\Administrators` lets only administrators and SYSTEM create pipes beneath it, so no standard user can squat the name while the service is down; Tailscale's daemon pipe lives there [23][37]. go-winio [22] serves it: it rejects remote clients, creates the first instance exclusively, and exposes the handle.
- **Every instance carries the DACL.** go-winio v0.6.2 passes the descriptor only for the first handle (`pipe.go:344-371`, `:416-417`). A0 checks the DACL and owner on a second connection; if either differs, our own listener passes it to every instance.
- **A failed Listen isn't fatal** (a name taken in the restart gap, under the prefix only by an administrator): the data plane keeps running and Listen retries with backoff, as "the API never takes the VPN down" says; the CLI sees `service_down`.
- **DACL** (protected; owner as below): SYSTEM and Administrators full; the access group `FILE_READ_DATA`, `FILE_WRITE_DATA`, `FILE_READ_ATTRIBUTES`, `READ_CONTROL`, `SYNCHRONIZE`, and nothing else. Never generic write: it includes `FILE_APPEND_DATA`, which on a pipe is `FILE_CREATE_PIPE_INSTANCE` [38]. Clients dial with exactly those rights at `SecurityIdentification` (`DialPipeAccessImpLevel`), since `DialPipeAccess` is anonymous (`pipe.go:272-273`) [22][23].
- **The client checks the server on every connection**: `GetSecurityInfo` on its handle must show the owner SID SYSTEM or Administrators (`OpenProcessToken` on a SYSTEM process is denied to standard users). The server sets `O:SY` as the service and `O:BA` from an elevated terminal (B2 runs before the service); the prefix already keeps everyone else from creating the pipe.
- **The caller, per connection.** The server impersonates at Identification level (on a locked OS thread), reads the token's user, enabled groups and elevation, and reverts: the analogue of `SO_PEERCRED`. A failed impersonation (an anonymous dial) is no one, never admin.

**Seam.** `auth.go` becomes OS-blind:
- `type Principal string`: `uid:0`, `gid:20`, or a SID string;
- `Caller{Admin bool; User Principal; Groups []Principal}`, enabled groups only (deny-only ones are dropped);
- `Policy{Service, Group Principal; HasGroup bool; Membership}`, with `Membership.IsMember(ctx, user, group Principal)`.
- `callerOf_windows` maps SYSTEM, or a token with Administrators enabled, to admin; an unelevated admin's deny-only Administrators group is dropped, so they count as a member or no one. `Policy` and its tests run on every OS.

- **Group.** A local group `thinkpol`, made by install (`net localgroup` through the `Runner`); the console session's user is added (`-user` overrides). Membership counts from the next logon (RR43).

## What the configuration revision changes

[config-revision.md](config-revision.md) (approved, built before the detour: owner, 2026-12-13) lists Windows' locations, and its Q7 approved them: `config.json` and `preferences.pb` in `%ProgramData%\thinkpol\`, the space in `space\`, the cache in `cache\blobs\`, runtime records under `run\` keyed by boot. On Windows it changes only paths and file names: each is a constant in a `_windows.go` file, the trusted-directory check takes any directory, and install applies the same DACL to each new one. Nothing Windows-only reads `config.json` or `preferences.pb` itself (the agent's files do), so the Windows tickets take the revision's files as they find them.

## Tickets

Serial, in the order listed: each ticket keeps master building and its tests green on every OS. Windows files sit behind build tags; from W1 `make lint` vets `GOOS=windows` with `-tags windowsdevice` too and builds `cmd/thinkpol` for Windows. Sizes as estimated; plan for 1.5–2x (past estimates ran about 2x optimistic). Ids are filed when the owner approves; TP-047 is the epic, and W10 keeps TP-076's id. Each ticket files the residual rows it ships (the RR table's Ticket column) and the Windows wording of existing rows it changes.

| Id | Size | Depends | What | Proved by |
|---|---|---|---|---|
| W1 | M | — | Windows build in `make lint` and `make build-windows` (pinned Wintun); the device harness, its `prepare` ([the first reach](#the-first-reach)) and the A0 probe (`internal/windowsdevice`); `trusteddir` on Windows (trusted owners, DACL, junctions); `BootSession` | unit: DACL rules on parsed descriptors, boot-key states on a fake registry; session A0 |
| W2 | M | W1 | Wintun `tun.Create` with the executable-directory check; netcfg on winipcfg (addresses, MTU and its changes, IPv6 MTU only from 1280, DAD and router discovery off, routes on the LUID, survey, watch, clear, inspect); `ifbind` and `blobs.bindTo` by `IP_UNICAST_IF` | unit: netcfg's diff on a fake winipcfg; session A1 (LUID across runs, MTU change and an IPv6 MTU below 1280, equal-prefix metrics, the adapter after `taskkill /F`) |
| W3 | M | W2 | A Windows device: `supported` (device mode only, server refused as on macOS), state and runtime directories with their owners and DACLs, `openTrustedDir`, host lock, connect record; `routes` `"overlay"`'s layout with pinned metrics; `"all"` refused until W9 (decision 20); the zone's NRPT rule; `SystemUpstreams` and its change source; the TUN network Private (decision 21); RR83; RR7, RR23, RR44, RR51 and RR69's Windows wording | unit: overlay layout goldens (a same-prefix foreign route), NRPT rendering, every OS; session B1, [the first reach](#the-first-reach) |
| W4 | S | W3 | `SIO_TCP_INFO` for TP-303's loss redial | unit: counter parsing; session B1 repeats with `redial_on_loss` shown in status |
| W5 | M | W3 | Local API over the named pipe (`ServerHandshake`, the owner check); the `Principal` seam; the group; RR43's Windows wording | unit: `Policy` over principals and the DACL string, every OS; session B2: status, connect, disconnect, spaces, the settings commands and diag from an unelevated member's terminal; `logs` from an elevated one (admin-only, as on macOS and Linux) |
| W6 | M | W5 | The service: `sc.exe` System, `Render`, install, uninstall, restart on failure, the intended-stop marker, connect-on-boot; RR87 | unit: `Render` goldens, install and uninstall on a fake `Runner`; session B3: install, reboot with connect-on-boot, `taskkill` and the restart, uninstall |
| W7 | M | W6 | `service update` and `-rollback` on NTFS with the displaced-image step; the crash trace; `rollback`; offline `diag` readers (TP-133) | unit: the update's crash matrix with the new rows on a temp root, every OS; session B3 continues: update, a forced bad update rolled back, a panic's trace, offline diag |
| W8 | M | W1 | WFP engine adapter: two sessions, the lock, engine errors and the forced re-apply, closing the dynamic session, the `Dnscache` process check; the library spike (decision 11); RR78 | unit: the fake engine; A0 already ran its checks |
| W9 | L | W7, W8 | `routes` `"all"`: split routes without rejects or upstream routes, diffs, the route record, the links' and upstreams' binding and re-bind; the guard on WFP with the DNS and `Dnscache` blocks, its wiring split from the kill switch's; DNS on the TUN; `"all"` allowed, with the other-full-tunnel log line; RR82, RR85, RR86, RR83's `"all"` half, RR17's Windows half closed; RR3, RR15, RR21 and RR22's Windows wording | unit: layout and guard goldens, the change order on the fake engine; session C1: leak checks, timings (decision 14) |
| W10 | M | W9 | Kill switch on WFP (TP-076): owners, change order, crash posture, allow-LAN, forwarding (F) layers, `linksMarked`, the stop note, its wiring; RR77, RR79–RR81, RR84, RR87's kill-switch half, RR88; RR18, RR58, RR59 and RR62's Windows wording | unit: kill-switch goldens, going down on the fake engine; session C2: TP-076's acceptance |
| W11 | S | W10 | Windows diag readers for WFP and the service; mechanism into package docs; the device checklist | session C3: `diag` online and offline after a crash, `net stop bfe`, Fast Startup |

Filed (2026-12-12): W1 TP-326, W2 TP-327, W3 TP-328, W4 TP-329, W5 TP-330, W6 TP-331, W7 TP-332, W8 TP-333, W9 TP-334, W10 TP-076, W11 TP-335.

**Device sessions.** A0 at the end of W1 (the throwaway probe, before any golden filter); A1 after W2; B1–B3 after W3 to W7; C1–C3 after W9 to W11. Sessions before W6 run the agent from an elevated terminal, from `%ProgramFiles%\thinkpol` (W2's directory check; W3–W5 need no WFP); WFP probes before the service run as a SYSTEM scheduled task (`schtasks /ru SYSTEM`) from the installed path, so the agent permit matches.

### The first reach

W3's session B1, in order:
0. On Windows, in an elevated terminal: the harness's `prepare` (W1) creates `%ProgramFiles%\thinkpol` and `%ProgramData%\thinkpol` with owner Administrators and the protected DACL, copies `thinkpol.exe` and `wintun.dll` in, and the node key, `space.pub` and the map into `space\`, from a given folder, and sets each file's owner to Administrators. `up` only opens the state directory (`agent/node.go:403`, `nodefile.go:185`), and a folder made by hand gets the user as owner and `%ProgramData%`'s Users ACEs, which `trusteddir` refuses.
1. On the development machine: `thinkpol dev keygen node` for the Windows node; its device section in the map spec, with links over `reality` and over `udp` to an existing Linux server with ingress on, which the Mac also links to (devices don't listen, `netmap/section.go:447`; a server with ingress off refuses devices, `section.go:106-119`; macOS can't be a server); `thinkpol dev map build` re-signs the map.
2. The new map goes to the server, the Mac and the folder step 0 reads; each running node takes it within its map poll. A Mac on the old map has no route to Windows.
3. `"%ProgramFiles%\thinkpol\thinkpol.exe" up -routes overlay -connect` (the default `"all"` is refused until W9, decision 20).
4. Ping and ssh the Mac by its overlay address, once per transport; then again with the other Wintun client's TUN on ([coexistence](#coexistence)).

Windows → Mac works at W3. Mac → Windows needs decision 21's fix plus whatever the owner allows on Private (the echo rule, sshd). W3 still lacks the local API (no `status`, `connect` or `diag` from another terminal), the service and connect-on-boot, the crash trace, `"all"` and with it the guard and the kill switch (`"overlay"` needs neither, as on macOS and Linux), and the loss redial (W4). From W6 the owner can use Windows daily in `"overlay"`.

## The owner's machine

Facts (owner, 2026-12-12); only what this device has gets proven.

| | |
|---|---|
| Hardware, OS | x64; a stripped Windows 11 build, edition unknown; Smart App Control state unknown |
| Virtualisation | no WSL2, Docker or Hyper-V: RR79 stays unproven |
| Network | no native IPv6 at home: RR81 and RR15's Windows half stay unproven; no forwarding: RR88 stays unproven |
| Other VPNs | two other VPN clients: one using Wintun with its own WFP filters (a TUN mode), one with its own virtual adapter |

A stripped build may lack services a stock one has, so A0 first records the edition and Smart App Control's state and checks that BFE and WFP, Defender Firewall, the network-list service (network category), the service control manager and the NRPT are present and working.

### Coexistence

| Other software | What can clash | Holds by design | Checked |
|---|---|---|---|
| another Wintun user | the adapter pool, name or GUID; `wintun.dll` loaded by both; the driver | our pool is `thinkpol` and our GUID is derived from our name; each process loads its own DLL from its own directory; the driver is shared, and the newest installed serves both | A0 lists adapters; A1 creates ours beside theirs |
| another TUN holding the default route | under `"all"`, two default layouts | `routes` `"overlay"` runs beside another full-tunnel VPN (TP-296's purpose): node host routes outrank its default; `"all"` needs the other client's TUN mode off | B1 step 4 with the other TUN on |
| another client's WFP filters | sublayer weights: a hard permit or a block in its sublayer decides before or beside ours (RR78) | `"overlay"` uses no WFP; under `"all"` the guard and kill switch are proven only with the other TUN mode off | A0 lists providers and sublayers; `diag` lists others' `0xFFFF` sublayers and hard permits |
| another virtual adapter's routes | routes overlapping the overlay's networks or the split | a foreign route with a metric no higher counts as ahead (`overlay_routes_ahead`, or `Ahead`) | A0 lists adapters and their routes |

Master's macOS and Linux don't detect another full tunnel, so Windows refuses none either: under `"all"`, another adapter's default route or halves at a metric no higher count in `Ahead` (`policy_rules_ahead`, degraded), and `up` logs a line naming the adapter and saying its full-tunnel mode must be off.

## Mechanism (moves to package docs at their tickets)

### Moves to `firewall/doc.go` at W9 and W10

Layers: C = `ALE_AUTH_CONNECT`, R = `ALE_AUTH_RECV_ACCEPT`, F = `IPFORWARD` (ICS, the hotspot, WinNAT if it uses it: A0), each V4 and V6 unless marked. R matters because replies to accepted inbound connections never meet C. F is per packet and has no protocol or port conditions [43], so there a block drops rather than refuses. `FWP_UINT8` weights; the highest match in a sublayer decides.

| W | Kill switch | Layers | Session |
|---|---|---|---|
| 15 | permit loopback | C R | static |
| 14 | permit the agent: app ID of the installed `thinkpol.exe` **and** user LocalSystem | C R | static |
| 13 | permit the TUN: by its LUID; on F two filters, leaving by it and arriving from it | C R F | dynamic |
| 12 | **block** `Dnscache` (service-SID descriptor) to unicast and broadcast destinations (the two address types consecutive, so they OR), any port; only while it runs alone | C | static |
| 11 | **block** DNS (UDP, TCP 53, 853) to anywhere | C | static |
| 10 | permit `Allow` (entries; the LAN with allow-LAN); on F the entries only: to them, and from them to the LAN ranges | C R F | static |
| 9 | permit `Direct`; on F, minus `lists.Local`, to it and from it to the LAN ranges | C R F | dynamic |
| 8 | permit DHCPv4: local 68 → remote 67, and inbound from 67 to local 68; DHCPv6: 546 → 547 at `ff02::1:2`, and inbound from 547 to local 546 | C R | static |
| 7 | permit ND 135/136 to and from anywhere; RS 133 to `ff02::2`; RA 134 and redirect 137 from `fe80::/10`; MLD 130–132, 143 to multicast | C6 R6 | static |
| 0 | **block** all | C R F | static |

| W | Guard | Layers | Session |
|---|---|---|---|
| 15, 14 | permit loopback; permit the agent (as above) | C R | static |
| 13 | permit the TUN (as above) | C R F | dynamic |
| 12 | **block** `Dnscache` (as above) | C | static |
| 11 | **block** DNS (53, 853) | C | static |
| 10 | **block** the overlay's networks (its IPv4 range and ULA) | C R F | static |
| 9 | permit `Exempt.Direct`'s IPv6 part; on F6 to it, and from it to the LAN ranges | C6 R6 F6 | dynamic |
| 8 | permit link-scoped: ND as above, DHCPv6 as above, `fe80::/10`, `ff02::/16` | C6 R6 | static |
| 0 | **block** IPv6 | C6 R6 F6 | static |

- `Mark`, `NoDNS` and `Upstreams` (kill switch) and `Mark` and `Upstreams` (guard) are ignored: the agent's permit covers them. The app ID is the installed path, which updates keep and only Administrators can write.
- **Forwarding (F)** mirrors `forwardRules` (`firewall/killswitch_linux.go:619-641`), in order:

  | Linux | F | Can't be said, and what changes |
  |---|---|---|
  | `oifname` TUN, `iifname` TUN (:623) | 13, two filters: egress `IP_FORWARD_INTERFACE` = its LUID; arrival `SOURCE_INTERFACE_INDEX` = its index [43][45] | nothing (one filter would AND them) |
  | a bridge to itself (:625-627) | none | a Hyper-V switch is layer 2, never routed by the host (RR79) |
  | `noDNS` (:628) | none | no ports on F: down, DNS to an entry on the LAN passes (RR88); `NoDNS` is set only while down (`agent/killswitch.go:185-190`) |
  | `Allow`, `Direct` by destination (:629) | 10 the entries; 9 `Direct` minus `lists.Local` | `Allow`'s LAN and `Direct`'s local ranges are left out: no LAN address but the entries (decision 18, for now) |
  | by source, `ct direction reply` (:634-639) | 10, 9: from the set to the LAN ranges (`firewall.LAN`) | no direction: not replies only (below) |
  | reject (:640) | 0 block | dropped, not refused |

  So a routed client reaches the TUN and back, the entries and `Direct` but its local ranges (any port, DNS included), no other LAN address, connected or not, allow-LAN or not. Both presets send `local` direct (`rules/rules.go:58-74`). A crash or the down shape drops forwarded `Direct` at once (F is per packet).
- **Replies and NAT.** ICS and hotspot replies arrive addressed to the machine, so F can meet them only after translation; no Microsoft page says where ICS or WinNAT translate; A0 records it (plan B). Without NAT the source filters pass any packet from an entry or `Direct` to a LAN address, unsolicited too (RR88).
- **Address sets** are one filter with consecutive remote-address conditions: conditions AND, but "consecutive conditions with the same fieldKey will be evaluated using the OR operator" [41], as wireguard-windows relies on [42]. If 10,000 don't fit one filter (A0 times it), the set is chunked into filters at the same weight and action.
- ND and MLD can't be limited by hop limit at ALE (RR81); kernel-generated ND may never meet ALE, which A0 shows on native IPv6.
- Interface-bound sockets (RR21) meet the same filters: ALE runs whatever routing chose. `diag` lists other providers' `0xFFFF` sublayers and hard permits at our layers (RR78).

### Moves to `netcfg/doc.go` at W2

Watch: `NotifyRouteChange2`, `NotifyIpInterfaceChange` and `NotifyUnicastIpAddressChange`, coalesced. Apply is all-or-nothing per owner; ownership by LUID and record; `Survey` and `Close` as the contract above `netcfg.go:550`.

### Moves to `dns/doc.go` at W3 and W9

`Problem()` reports unprotected when Group Policy NRPT rules exist (their names are refused by the block: they fail, not leak; RR83), the interface write failed, the DNS block isn't enforced, or an uplink has DoH configured while the `Dnscache` block isn't in place (RR86). Stale and no-upstream as on the other OSes.

### Moves to the agent's diag doc at W7 and W11

Readers: interface (winipcfg); routes (`GetIpForwardTable2`: ours by LUID, ours by record, foreign); WFP (`FwpmFilterEnum0` per provider, sublayer and session; the dynamic session's presence; others' `0xFFFF` sublayers and hard permits; WFP keeps no per-filter counters); DNS (per-interface servers, local and GP NRPT, the multi-homed policy, DoH settings, whether `Dnscache` runs alone); the service as `sc.exe` reports it, flagged when it differs from `Render`. `schema_version` stays 2 (`localapi/json.go:27`). Offline, the same readers run in an elevated terminal; unelevated is 77, as TP-133 built. Evidence without thinkpol: `netsh wfp show filters`, `netsh wfp show state`, `route print`, `Get-DnsClientServerAddress`, `Get-DnsClientNrptPolicy`, `Resolve-DnsName` (not `nslookup`, which ignores NRPT [10]), `pktmon` [13].

## Proposed residual risks

Proposed, not yet in RESIDUAL-RISKS.md; numbered above master's highest row (RR76, link-health.md's). Each row's ticket files it.

| # | Residual | When | What leaks, to whom | Breaks | Why accepted | Ticket |
|---|---|---|---|---|---|---|
| RR77 | Boot window (Windows) | toggle on, from power-on to the first apply (after a full restart; a Fast Startup power-on resumes the agent, per A0) | what the machine sends meanwhile goes direct | D4, R2 | static objects die at restart; persistent ones would outlive a broken install (decision 10) | W10 |
| RR78 | WFP state not ours | a hard permit in a sublayer evaluated first; a callout driver; BFE stopped (admin only) until it's back | what it permits passes; while BFE is down, everything | D4, D6, R2 | WFP arbitration allows it; `diag` lists them; the agent re-applies when BFE is back, and a stop restarts it | W8 |
| RR79 | Hyper-V guests and NAT (unproven) | WSL2 (NAT, mirrored), Sandbox, Docker on Hyper-V, VMs on a NAT or external switch | unproven: possibly all their traffic direct [19] | D4, D6, R2 | RR61's counterpart; "unproven" until a device with them runs A0's checks | W10 |
| RR80 | App ID wider than a mark | kill switch or guard in place | any socket of the installed `thinkpol.exe` as LocalSystem passes | R2 | ALE matches processes; the agent opens no other outbound socket; its path is admin-only | W10 |
| RR81 | ND and MLD by type | kill switch or guard in place | ND 135/136 to any address and MLD to multicast from any process | D4 | no hop limit at ALE (RR13's counterpart); unproven without native IPv6 | W10 |
| RR82 | Slow direct routes | large direct sets | nothing: direct goes through the tunnel while routes install, or beyond a cap | — | narrowing direct is safe (decision 14) | W9 |
| RR83 | Group Policy NRPT | managed machines with NRPT rules | nothing: their names fail (`"overlay"`: the space's names); health says unprotected | R4 | GP NRPT overrides local rules [11] | W3, W9 |
| RR84 | DHCP to anywhere (Windows) | kill switch in place | UDP 68 → 67 and DHCPv6 546 → 547, and their replies, from any process that binds those ports | D4, R2 | RR60's reasoning; ALE can't tell the DHCP client's svchost from another | W10 |
| RR85 | No LAN or direct-set resolver (Windows) | `"all"`, connected (and in the down shape): a resolver on the LAN with allow-LAN (a Pi-hole, a local container) or among the direct destinations | nothing: lookups to it are refused; names it alone serves fail, on Windows only | R4 | the DNS block outranks `Allow` and `Direct`; the guard can't tell a LAN resolver from the router's (decision 16) | W9 |
| RR86 | The OS resolver's DoH | an uplink with DoH set, while `Dnscache` shares its svchost or queries while impersonating | the OS resolver's lookups to that resolver, encrypted, past the guard | R4 | confined by service SID where it runs alone (A0); `Problem` reports it otherwise; apps' DoH is RR3 | W9 |
| RR87 | A restart loop (Windows) | the agent dies at every start; SCM restarts it every 5 s without limit [44] | toggle on: no network but the entries; toggle off, `"all"`: IPv4 by address only, no names (the guard's static DNS block) | — | fails closed; [recovery](#recovery) disables, kills, rolls back | W6, W10 |
| RR88 | Forwarded traffic (Windows) | the kill switch in place while the device forwards (hotspot, ICS, WinNAT) | down, a routed client's DNS to an entry on the LAN (Linux refuses it); packets from an entry or `Direct` to a LAN address, not only replies | R4 | F has no ports or direction; routed clients reach the TUN, the entries and `Direct` but `lists.Local` (decision 18); unproven: the owner's device doesn't forward | W10 |

Existing rows, each changed by the ticket that ships the behaviour: RR17's Windows half closes (W9); RR44 drops Windows (W3); RR23 gains "Windows: a foreign same-prefix route takes the address only with a metric no higher than ours" (W3); RR69 gains "Windows: as macOS, a crash takes the node routes with the adapter" (W3); RR18 gains "Windows: new direct flows refused at once (live ones per A0); names refused until restart or rollback" (W10); RR62 gains "Windows: DNS to the LAN, and `Dnscache` to any unicast address, is refused in both shapes (RR85); forwarded clients reach no LAN address but the entries (RR88)" (W10); RR58 gains Windows' window of about a second (W10); RR59 points to RR77 (W10). Windows wording: RR7 and RR51 (W3), RR43 (W5), RR3, RR15, RR21 and RR22 (W9).

## Decided

The owner's answers, 2026-12-12:
- (8) Windows 11 only.
- (9) The device sessions as [listed](#tickets): A0, A1, B1–B3, C1–C3.
- (10) Boot window: static objects, gone at a full restart (RR77); persistent down-shape filters go with RR59 as one cross-OS ticket later.
- (11) WFP library: `github.com/tailscale/wf` at a pinned commit if W8's spike passes its whole checklist, else wireguard-windows' syscall layer plus the calls it lacks.
- (12) `wintun.dll`: fetched by pinned hash, embedded behind the build tag, verified and rewritten at start; shipping it beside the binary is TP-051's, at M5.
- (13) Unsigned for the owner-only CLI; signing for members is TP-051's (M5).
- (14) Slow direct routes: decided after C1; meanwhile accepted, tunnelled while they install.
- (16) Under `"all"`, DNS goes only through the tunnel: no LAN or direct-set resolver while connected (RR85), stated in security.md.
- (17) The device doesn't forward: the forwarding checks stay unproven, and RR88 says so.
- (18) Forwarded clients get no LAN address but the entries (F uses `Direct` minus `lists.Local`), for now.
- (19) No Start-menu shortcut and no new rollback options: [recovery](#recovery) disables the service first.
- (20) `"all"` refused on Windows until W9 (exit 1, `ErrUnsupported`, naming `"overlay"`); the ticket order stays.
- (21) The TUN network set to Private at each create (W3).

Dropped: **15** (the tray and a stopped service): the tray is out of the detour; it returns with TP-049. Until then the service keeps Windows' default DACL.

## Appendix: sources

Checked 2026-11-15 (43, 45: 2026-11-16; 46, 47: 2026-12-12).

1. Wintun: <https://git.zx2c4.com/wintun/about/>
2. Wintun README: <https://git.zx2c4.com/wintun/tree/README.md>
3. `winipcfg`: <https://git.zx2c4.com/wireguard-windows/tree/tunnel/winipcfg/luid.go>; Tailscale's use: <https://github.com/tailscale/tailscale/blob/main/wgengine/router/ifconfig_windows.go>
4. wireguard-windows default-route monitor: <https://git.zx2c4.com/wireguard-windows/tree/tunnel/defaultroutemonitor.go>
5. OpenVPN forum, "Extremely long routing tables": <https://forums.openvpn.net/viewtopic.php?p=103139>
6. (dropped)
7. OpenVPN `block_dns.c`: <https://third-party-mirror.googlesource.com/openvpn/+/refs/heads/master/src/openvpn/block_dns.c>
8. wireguard-windows firewall: <https://github.com/WireGuard/wireguard-windows/tree/master/tunnel/firewall>
9. Smart multi-homed name resolution: <https://www.ovpn.com/en/blog/deactivate-smart-multi-homed-name-resolution-in-windows-8-8-1-and-10>
10. Tailscale DNS on Windows: <https://tailscale.com/docs/reference/dns-in-tailscale.md>, <https://github.com/tailscale/tailscale/blob/main/net/dns/nrpt_windows.go>
11. Microsoft, NRPT: <https://learn.microsoft.com/en-us/windows-server/networking/dns/name-resolution-policy-table>
12. Windows DoH: <https://techcommunity.microsoft.com/blog/networkingblog/windows-insiders-gain-new-dns-over-https-controls/2494644>
13. Microsoft, `pktmon`: <https://learn.microsoft.com/en-us/windows-server/networking/technologies/pktmon/pktmon>
14. (dropped)
15. Mullvad security doc: <https://github.com/mullvad/mullvadvpn-app/blob/main/docs/security.md>
16. Microsoft, WFP filter arbitration: <https://learn.microsoft.com/windows/win32/fwp/filter-arbitration>
17. Microsoft, WFP object management: <https://learn.microsoft.com/windows/win32/fwp/object-management>
18. Microsoft, WFP operation: <https://learn.microsoft.com/en-us/windows/win32/fwp/basic-operation>
19. Mullvad, "Linux under WSL2 can be leaking": <https://mullvad.net/en/blog/linux-under-wsl2-can-be-leaking>
20. `SERVICE_FAILURE_ACTIONS_FLAG`: <https://learn.microsoft.com/en-us/windows/desktop/api/winsvc/ns-winsvc-service_failure_actions_flag>
21. Fast Startup: <https://learn.microsoft.com/en-us/troubleshoot/windows-client/setup-upgrade-and-drivers/fast-startup-causes-system-hibernation-shutdown-fail>, <https://support.microsoft.com/en-us/help/3211190>
22. go-winio: <https://pkg.go.dev/github.com/Microsoft/go-winio>
23. Tailscale `safesocket`: <https://github.com/tailscale/tailscale/blob/main/safesocket/pipe_windows.go>
24. Wintun builds and prebuilt-binaries licence: <https://www.wintun.net/>, <https://git.zx2c4.com/wintun/tree/prebuilt-binaries-license.txt?h=0.14.1>
25. (moved to TP-051)
26. (moved to TP-051)
27. Go 1.17 ports: <https://go.dev/doc/go1.17#ports>
28. WireGuard for Windows 0.3 (ARM64): <https://lists.zx2c4.com/pipermail/wireguard/2020-November/006075.html>
29. `wf`: <https://pkg.go.dev/github.com/tailscale/wf>; Tailscale on the Windows firewall: <https://tailscale.com/blog/windows-firewall>
30. Microsoft, `IPPROTO_IP` socket options: <https://learn.microsoft.com/windows/win32/winsock/ipproto-ip-socket-options>
31. Microsoft, permitting and blocking applications and users; impersonated sockets carry the user's SID: <https://learn.microsoft.com/windows/win32/fwp/permitting-and-blocking-applications-and-users>, <https://learn.microsoft.com/en-us/archive/msdn-technet-forums/f2bf0f58-6332-44ec-81c9-61e2b42097dd>
32. Microsoft, Windows Service Hardening rules and their WFP sublayer: <https://learn.microsoft.com/windows/win32/api/netfw/nn-netfw-inetfwservicerestriction>, <https://learn.microsoft.com/windows/win32/fwp/management-filtering-sublayer-identifiers>
33. Microsoft, monitoring filter changes: <https://learn.microsoft.com/windows/win32/fwp/monitoring-filter-changes>
34. Microsoft, `sc failure`, `sc failureflag`: <https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-server-2012-r2-and-2012/cc742011(v=ws.11)>
35. `SERVICE_PRESHUTDOWN_INFO`: <https://learn.microsoft.com/windows/win32/api/winsvc/ns-winsvc-service_preshutdown_info>
36. `RegCreateKeyEx`: <https://learn.microsoft.com/windows/win32/api/winreg/nf-winreg-regcreatekeyexw>; `ERROR_CHILD_MUST_BE_VOLATILE` (1021): <https://learn.microsoft.com/windows/win32/debug/system-error-codes--1000-1299->
37. Protected named-pipe prefixes: <https://tyranidslair.blogspot.com/2017/>; Tailscale's pipe path: <https://github.com/tailscale/tailscale/blob/main/paths/paths.go>; hcsshim's anti-squatting use: <https://pkg.go.dev/github.com/Microsoft/hcsshim/internal/runhcs>
38. Microsoft, named pipe security and access rights: <https://learn.microsoft.com/windows/win32/ipc/named-pipe-security-and-access-rights>
39. Microsoft, Smart App Control: <https://support.microsoft.com/en-us/topic/what-is-smart-app-control-285ea03d-fa88-4d56-882e-6698afdb7003>
40. Microsoft, service host grouping: <https://learn.microsoft.com/en-us/windows/application-management/svchost-service-refactoring>
41. Microsoft, `FWPM_FILTER0`: <https://learn.microsoft.com/en-us/windows/win32/api/fwpmtypes/ns-fwpmtypes-fwpm_filter0>
42. wireguard-windows `rules.go:479,999` at `704675c33561`: <https://github.com/WireGuard/wireguard-windows/blob/704675c33561/tunnel/firewall/rules.go>
43. Microsoft, conditions at each layer: <https://learn.microsoft.com/en-us/windows/win32/fwp/filtering-conditions-available-at-each-filtering-layer>
44. Microsoft, `SERVICE_FAILURE_ACTIONS`: <https://learn.microsoft.com/en-us/windows/win32/api/winsvc/ns-winsvc-service_failure_actionsw>
45. Microsoft, filtering condition identifiers: <https://learn.microsoft.com/en-us/windows/win32/fwp/filtering-condition-identifiers->
46. Microsoft, `SIO_TCP_INFO` and `TCP_INFO_v0`: <https://learn.microsoft.com/en-us/windows/win32/winsock/sio-tcp-info>, <https://learn.microsoft.com/en-us/windows/win32/api/mstcpip/ns-mstcpip-tcp_info_v0>
47. Tailscale, setting the adapter's network category to Private: <https://tailscale.com/docs/reference/messages/client/set-network-category-failed>
