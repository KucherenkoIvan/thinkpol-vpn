# thinkpol-vpn — Windows design

r7, 2026-12-12, approved by the owner.

How a Windows device meets what a macOS or Linux device does on master today (built by the tickets [below](#tickets)). Entry point: [DESIGN.md](../../DESIGN.md); `RRn` are [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md) rows; `[n]` are [sources](#appendix-sources); "decision n" is in [Decided](#decided); the device is [the owner's machine](#the-owners-machine). A0's program is [`cmd/thinkpol-probe`](../../cmd/thinkpol-probe/main_windows.go); its checklist and plan B are where [TP-326's Notes](../../tickets/done/TP-326-windows-groundwork-and-probe.md#notes) say.

## The detour

**A Windows CLI at parity with macOS and Linux** (owner, 2026-12-12), on the new configuration layout, built alongside what is left before M3 (owner, 2026-12-23). The first goal is the owner reaching their Mac from Windows over the tunnel.

| In | Out |
|---|---|
| every `thinkpol` command that applies to a device (below) | the tray (TP-049), invite links, the space switcher: M5 stays the desktop client |
| both route layouts: modes `tunnel` and `lan` ([routing](routing.md#mode-lan), TP-296) | a Windows server (`mode` `"server"` is refused as on macOS: exit 1, `ErrUnsupported`) |
| the IPv6 leak guard; the kill switch with the local network allowed and the crash posture | Windows 10 and Windows on ARM (decision 8; the owner's machine is x64) |
| DNS; connect-on-boot; the service: install, update, uninstall, restart on failure | forwarding for other machines: master's devices don't offer it (no subnet-router mode, [milestones](milestones.md#out-of-scope-for-now)); what Windows forwards on its own (hotspot, ICS) is only confined by the kill switch, as `forwardRules` does on Linux |
| the local API over a named pipe; status, logs, diag (online and offline), rollback, the crash trace | |
| every transport: `reality`, `udp` | |

**Commands.** `up`, `connect`, `disconnect`, `status`, `spaces`, `logs`, `diag`, `rollback`, `kill-switch`, `local-network`, `connect-on-boot`, `split-tunnel`, `service install|update|uninstall`, `version`. `keygen` builds on Windows already and isn't a device command; `worker` is a Linux server's. Windows has no SIGHUP: a new map is taken within the map poll (5 s), which needs nothing new.

**Testing** (decided 2026-11-15, unchanged). The owner proves Windows on one real device: no CI runners, no VMs. Each adapter has a pure half (layouts, rule rendering, policies, definitions), unit-tested with fakes on every OS, and a thin OS half proven in device sessions. Nothing is built on WFP behaviour A0 hasn't shown; where A0 says no, plan B says what changes.

## Seams

Windows code goes in `_windows.go` files of the package that owns each seam; `cmd/thinkpol/platform.go` only wires. All of them are built.

## Files and paths

Windows keeps its files as Linux and macOS do ([configuration](configuration.md#four-places)), at the [places approved for it](config-revision.md#locations-on-windows) (owner, 2026-12-13); [below](#what-the-configuration-revision-changes).

| What | Linux (macOS) on master | Windows |
|---|---|---|
| binary | `/usr/local/bin/thinkpol`, `thinkpol.previous`, `.thinkpol.update.lock`, `.thinkpol.previous.aside`, `.thinkpol.staged-*` | `%ProgramFiles%\thinkpol\thinkpol.exe`, `thinkpol.previous.exe`, the same dot files; `wintun.dll` beside them (decision 12) |
| the node's files | [four places](configuration.md#four-places) | `%ProgramData%\thinkpol\config.json`, `space\` (`node.key`, `space.pub`, `map.bin`), `spaces\`, `preferences.pb`, `crash-trace`, `cache\blobs\` |
| runtime | `/run/thinkpol` (`/private/var/db/thinkpol`): `agent.lock`, the connect record, route and resolver records | `%ProgramData%\thinkpol\run\`, every record stamped with the boot session |
| boot session | the kernel's boot id | a nonce in the volatile key `HKLM\SOFTWARE\thinkpol\Boot` |
| local API | `/run/thinkpol-api/api.sock` | `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api` |
| service | systemd unit, launchd plist | the SCM's service `thinkpol`, made by `sc.exe` |
| the desktop app (TP-427) | — | `%ProgramFiles%\thinkpol\app\`; `HKLM\SOFTWARE\Classes\thinkpol` for `thinkpol://` links; the Start menu's `thinkpol.lnk`, every user's; `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\thinkpol`, the entry among the installed apps (TP-455); the value `thinkpol` of `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, which opens the app at each login (TP-459) |

- `%ProgramData%\thinkpol` gets a protected DACL: SYSTEM and Administrators only. `%ProgramFiles%\thinkpol` gets the same and lets every user read and run, since members run `thinkpol` from it. The binary's `previous` keeps `.exe`, as rollback runs its own `service install`.
- **Trusted owners** and what is refused: [`trusteddir`](../../internal/dataplane/trusteddir/doc.go). What it makes is Administrators', so the service trusts what an elevated `up` made before it (keys and map kept).
- **A foreign `%ProgramData%\thinkpol`.** Any user may create folders in `%ProgramData%`; `trusteddir` refuses one made by someone else, with a foreign write ACE, or a junction. Install refuses with it and names it: an administrator removes it and installs again.

## TUN

Built (TP-328): [`tun`](../../internal/dataplane/tun/doc.go). Its GUID is derived from the name, so the LUID, the interface's registry key and its firewall profile should stay the same across runs (A1 confirms the LUID). An elevated `up` from Downloads fails: the DLL is written and loaded beside the binary, in a folder only administrators can change.

- **Offloads.** Wintun has none, and its `BatchSize` is 1, which the router already takes (`router/router.go:186`). TP-299 measured Linux's TUN offloads making no difference, so nothing replaces them.
- **Leftovers.** The binding has Create, Open, Close and Uninstall, and Close removes only an adapter this process created [2]. A crash's adapter, if one survives, is reused by the restart's create (`tun/tun_windows.go:66-67` in the pinned wireguard-go), so netcfg flushes its addresses and routes itself. Rollback and uninstall leave it: it has no session, `rollback` and `diag` list it, and the next create reuses it.
- **Lost.** WireGuard-NT (owns its UDP socket, so transports can't sit under it); tap-windows6; a driver of our own.

## Addresses, MTU and routes

- **Built (TP-328):** [`netcfg`](../../internal/dataplane/netcfg/doc.go) on winipcfg [3], and (TP-334) mode `tunnel`'s and `lan`'s layouts in [`routetable`](../../internal/dataplane/routetable/doc.go). A1 records whether Windows takes an IPv6 MTU below 1280, which netcfg never sets.
- **mode `lan`**: the links' sockets are bound to the physical adapter, DNS upstreams follow the OS, as on macOS and Linux; the guard isn't loaded, and the kill switch isn't applied.
- **Equal prefixes.** Windows keeps two routes to one prefix and takes the lower metric (route plus interface). Ours is 0 on both (A1 records whether Windows takes it). A foreign one no higher is `overlay_routes_ahead` in `lan`, and under `tunnel` one of a halve's or a host's length counts in `Ahead` (RR22).

**mode `tunnel`**: built (TP-334), macOS's layout without rejects or upstream routes: [`routetable`](../../internal/dataplane/routetable/doc.go) "Windows: split routes", [`netcfg`](../../internal/dataplane/netcfg/doc.go) "Windows". What the design didn't have:
- **A second adapter**, `thinkpol-sites`, for the sites that go direct by name (TP-440): [routing.md](routing.md#dns) "On macOS and Windows". Not run on a PC yet.
- **No route record.** Our routes outside the adapter carry a metric no one else uses, and are told by it.
- **No re-bind of a link's UDP socket** when the default route changes: the link is redialled, and binds anew.

What Windows takes with thousands of direct routes [5] is measured in the ticket's session (decision 14).

- **Lost.** Copying winipcfg; `route.exe`/`netsh` (slow, text, no events); a WFP "route" (needs a callout driver).

## Transports

| Master | Windows |
|---|---|
| `udp`: `WSAEMSGSIZE` is already "too long" (`udp/msgsize_windows.go`); TP-300's budgets and `link_mtu` | as is |
| `reality` dialer and `connect_timeout` (TP-303) | as is: pure Go; `splice_other.go` only lacks a server's reset watch |
| `unsent_limit_bytes` (TP-305): `TCP_NOTSENT_LOWAT` | none exists (`transport/notsent_other.go`); a number or `auto` sets nothing, and status shows the kernel's bound, as package `reality`'s doc says. `SO_SNDBUF` would cap the rate too, so it isn't used |
| TP-303's loss redial reads `TCP_INFO` (`resends_linux.go`, `resends_darwin.go`) | `SIO_TCP_INFO` (`TCP_INFO_v0`: `BytesOut`, `BytesRetrans`) [46]: built (TP-328) |

## DNS

**mode `lan`.** Built (TP-328): [`dns`](../../internal/dataplane/dns/doc.go) "Windows", an NRPT rule for the space's names alone [10][11].

**mode `tunnel`.** Built (TP-334): the same rule for every name, and the [guard](../../internal/dataplane/firewall/doc.go) refusing DNS past the tunnel to every program but thinkpol, and everything but multicast to the DNS Client service (`Dnscache`), matched by its service SID [31][32]. The design had this rule under "Lost", with the TUN's resolver set on the adapter instead. It turned round: Windows sends each query to every adapter's servers at once [9], and waits for the refused ones, where the rule sends it to one place; Group Policy's own table, which overrides the rule [11], makes names fail, not leak (RR83); a volatile key takes the rule away at a restart. Whether `Dnscache` runs alone in its process isn't checked: sharing one would block more, not less (RR86).

- **The divergence** (decision 16; [security.md](security.md#kill-switch) states it). With the local network allowed, Linux and macOS let DNS to the local network out while connected; Windows can't tell the router's resolver from another local network one, and multi-homed resolution would send it every query. So on Windows only, local network and direct-set resolvers are refused (RR85), and a stop or crash with the toggle off leaves no names (RR18). The kill switch refuses DNS everywhere too, connected or not.
- **Upstreams.** Built with `lan`. Direct queries leave from the agent, which the app-ID permit lets through.
- LLMNR, mDNS and NetBIOS stay the local network's (RR7). Apps' own DoH is RR3.
- **Lost.** Resolvers on the TUN's adapter (above). Disabling multi-homed resolution: incomplete [9], machine-wide. Rewriting the uplinks' DNS: others' state, restored after a crash.

## Inbound: the Windows firewall

- Wintun's network is unidentified, so Windows gives it the Public profile. Defender's inbound blocks sit in their own sublayer and beat our soft permits [16], whatever the layout. So a flow the Mac starts (ping, ssh to Windows) needs a rule in Windows' own firewall; Windows → Mac works without, as replies pass by state.
- **Built (TP-452): one rule of ours** ([`firewall`](../../internal/dataplane/firewall/doc.go), "Letting the space in"), on the TUN alone and from the space's addresses alone. With LAN on it lets them reach every program; with LAN off, only `thinkpol.exe` on the maps' port. It lives as long as the connection.
- **What Windows was told to block stays blocked:** a block rule wins over ours, and so does "Block all incoming connections". That is why the rule isn't a hard permit in the filtering platform, which would override those too.
- **Built (decision 21, TP-328):** [`tun`](../../internal/dataplane/tun/doc.go) sets the TUN network's category to Private at each create, as Tailscale does [47]. So other programs' rules for Private networks hold on it too, with LAN off as well.
- **The first-run prompt.** The resolver listens on the TUN's addresses, so the first `up` from a terminal makes Defender ask about `thinkpol.exe`; the answer stays as a rule for that path. Allow it on private networks: Cancel leaves a rule that blocks `thinkpol.exe`, which wins over ours, so no device gets the space's maps from this one, and a p2p link opens only if this machine is the end that dials ([which one](nodes.md#what-follows-from-the-switches): never one with ingress on, towards one without). Whoever answered Cancel removes the `thinkpol.exe` rules in `wf.msc`. The question itself isn't tried on a real PC yet; one that runs the service had no rule for `thinkpol.exe`, so it hadn't asked there.

## Firewall: two owners

- Only mode `tunnel` uses it. Built, the guard (TP-334) and the kill switch (TP-076), on the same code: [`firewall`](../../internal/dataplane/firewall/doc.go), "Windows" and "The kill switch".
- **Ownership.** Each owner has its own provider and sublayer, at weight `0xFFFF` [8][15]. Our permits are soft (no `CLEAR_ACTION_RIGHT`), so a packet passes only if no sublayer blocks it [16]. An owner touches only its own objects, by their keys, so either one's `Close` leaves the other whole.
- **One static set each**: not tied to the process, not `PERSISTENT`, so it stays until the next Apply, rollback, a stop of Windows' firewall engine or a full restart [17]. An Apply replaces all of it in one transaction, so there is no state between two sets and nothing to order, lock or watch; the kill switch's re-apply (10 s) and the guard's (a minute at most) mend what someone removed.
- **Lost.** *What lets traffic through in a second, dynamic session that dies with the agent*: it would close the direct destinations at a crash, as Linux does within 30 s, for a second handle, a change order across the two and an engine restart to recover from. macOS keeps them until the next start too (RR18). *Dynamic only* (wireguard-windows [8]): the kill switch vanishes on a crash. *Persistent* (Mullvad [15]): closes the boot window (RR77) but outlives a broken install (decision 10). *Boot-time filters*: useful only with persistent ones [18].

## Service

Built (TP-331): [`service`](../../internal/agent/service/doc.go), "Windows"; it installs the desktop app too (TP-427). Left out of the first design, as `service install` or a restart puts the same cases right: `failureflag` (it counts only from the next boot, so before it a stop would not have been followed by a restart; the agent ends without reporting STOPPED instead), the intended-stop marker (a service control of our own says it), preshutdown (a stop cut short is a crash), the displaced copy's name in the journal, and `sidtype`.

- **BFE.** `net stop bfe` stops its dependents first, thinkpol among them, while BFE still runs; the restart starts BFE again. A0 proves the order; failing that, `sc.exe start thinkpol` or a restart brings it back (RR78).
- **The engine.** The agent reports RUNNING at once, so nothing it waits for is a start timeout; the service depends on BFE, so the firewall is there before it. A stop cut short by a shutdown aborts any WFP transaction in flight, leaving the set whole. A stop leaves the down shape ("a stop is not a disconnect").
- **Connect-on-boot** is a preference in `preferences.pb`: the boot session tells a boot's first start from a restart. A Fast Startup power-on resumes the hibernated agent rather than starting it, so connect-on-boot doesn't fire there: the agent comes back as it was left, as after sleep (A0 confirms).
- **Fast Startup.** Windows' default "Shut down" hibernates the kernel session; "Restart" and `shutdown /s` don't [21]. A Fast Startup power-on is expected to keep the process, static objects, boot key, adapter and routes; A0 proves which survive.
- **Lost.** A scheduled task (no restart or stop semantics); NSSM, WinSW (a third-party SYSTEM binary in front of ours); changes through `svc/mgr` (no command to show when one fails).

## Crash posture, boot session, recovery

- **After a crash** the guard stays whole: IPv6, DNS off the TUN and the overlay's networks are refused until the next start, a rollback or a restart (RR18). The kill switch (toggle on, or the crash posture) stays too, the direct destinations with it until the next start. SCM restarts the agent in about 5 s; its start-time cleanup clears routes and rules, then connects if the boot's record says so. Under `lan` a crash holds nothing, as on macOS.
- **Boot session.** `%ProgramData%\thinkpol\run` survives restarts, so records carry a boot session: a random nonce in the volatile key `HKLM\SOFTWARE\thinkpol\Boot`, gone at the next real boot. `REG_OPTION_VOLATILE` doesn't change an existing key [36], so the agent takes a new nonce only on `REG_CREATED_NEW_KEY`, and checks an existing key with a non-volatile probe subkey, which a volatile parent refuses (`ERROR_CHILD_MUST_BE_VOLATILE`) [36]; a non-volatile key is deleted and made anew, and health reports it.
- **Rollback** is `thinkpol rollback` in an elevated terminal, as built (no flags): exit 75 while the host lock is held; it records the boot disconnected and runs `ClearHost` (the routes, the NRPT rule, the guard's and the kill switch's filters, the [inbound rule](#inbound-the-windows-firewall)), then reports what's left.
- **Exit codes** keep their numbers: `ERROR_ACCESS_DENIED` on a named input is 77; no pipe (`ERROR_FILE_NOT_FOUND`) is `service_down`, 69; `ERROR_PIPE_BUSY` after retries is 75.

### Recovery

For an agent that dies at each start, in an elevated Command Prompt (always `sc.exe`: in PowerShell `sc` is `Set-Content`): disable restarts, kill the agent if one runs, clear what's left.

```bat
sc.exe config thinkpol start= disabled
taskkill /F /IM thinkpol.exe
"%ProgramFiles%\thinkpol\thinkpol.exe" rollback
```

What shows the machine's state without thinkpol: `netsh wfp show filters`, `route print`, `Get-DnsClientServerAddress`, `Get-DnsClientNrptPolicy`, `Resolve-DnsName` (not `nslookup`, which ignores NRPT [10]), `pktmon` [13].

After fixing or reinstalling: `sc.exe config thinkpol start= auto`, then `sc.exe start thinkpol`. With the service disabled no start puts the kill switch back, so rollback needs no new options (decision 19). **A full restart** (Start → Power → Restart, or `shutdown /r /t 0`) clears the static objects, the boot session, the adapter and probably the routes, when the toggle is off. **"Shut down" is not a way out** while Fast Startup is on (A0 settles it).

## Local API over a named pipe

Built (TP-330): [`localapi`](../../internal/agent/adapters/localapi/doc.go), "On Windows". Since TP-427 the group's members count as they are at each call, not as they were at a user's last sign-in, so nobody signs out after an install.

## What the configuration revision changes

[config-revision.md](config-revision.md) lists Windows' locations, approved by its Q7: `config.json` and `preferences.pb` in `%ProgramData%\thinkpol\`, the space in `space\`, the cache in `cache\blobs\`, runtime records under `run\` keyed by boot. On Windows only the paths differ: each is a constant in a `_windows.go` file, the trusted-directory check takes any directory, and install applies the same DACL to each new one. Nothing Windows-only reads `config.json` or `preferences.pb` itself (the agent's files do), so the Windows tickets take the files as they find them.

## Tickets

Six tickets (2026-12-23), each a whole feature; the table is the design's own cut, which they fold together:

| Ticket | Parts | What works after it |
|---|---|---|
| TP-326 | W1 | `thinkpol.exe` builds; the probe (A0) says what the owner's machine allows |
| TP-328 | W2, W3, W4 | [the first reach](#the-first-reach), mode `lan` |
| TP-330 | W5 | the commands from an ordinary terminal |
| TP-331 | W6, W7 | the service, update and rollback |
| TP-334 | W8, W9 | mode `tunnel`, without leaks |
| TP-076 | W10, W11 | the kill switch, `diag` for it |

TP-330 needs nothing before it; the rest go in this order. Each ticket files the residual rows it ships (the RR table's Ticket column) and the Windows wording of existing rows it changes. Windows files sit behind build tags.

| Id | Size | Depends | What | Proved by |
|---|---|---|---|---|
| W1 | M | — | Built: `make build-windows`, `trusteddir`, `BootSession`, the A0 probe (`cmd/thinkpol-probe`) | session A0 |
| W2 | M | W1 | Built: Wintun, netcfg on winipcfg, `ifbind` and `blobs.bindTo` | session A1 (LUID across runs, MTU change, equal-prefix metrics, the adapter after `taskkill /F`) |
| W3 | M | W2 | Built: a Windows device in mode `lan`, its files and locks, the names, the TUN network Private | session B1, [the first reach](#the-first-reach) |
| W4 | S | W3 | Built: `SIO_TCP_INFO` for TP-303's loss redial | session B1 shows the resent share in `diag` |
| W5 | M | W3 | Local API over the named pipe (`ServerHandshake`, the owner check); one policy for every OS; the group; RR43's Windows wording | unit: `Policy` over principals and the DACL string, every OS; session B2: status, connect, disconnect, spaces, the settings commands and diag from an unelevated member's terminal; `logs` from an elevated one (admin-only, as on macOS and Linux) |
| W6, W7 | — | W5 | Built (TP-331): the service, `service update` and `-rollback`, the crash trace, offline `diag` | session B3: TP-331's Notes |
| W8, W9 | L | W7 | Built (TP-334): mode `tunnel`, its guard and DNS; what the design had and it does without is under [Addresses](#addresses-mtu-and-routes), [DNS](#dns) and [Firewall](#firewall-two-owners) | session C1: TP-334's Notes |
| W10, W11 | M | W9 | Built (TP-076): the kill switch, and `diag` for it and the service; what the design had and it does without is under [Firewall](#firewall-two-owners) | session C2: TP-076's Notes |

**Device sessions** (four instead of the seven first planned): A0 after TP-326; the first reach (A1, B1) after TP-328; B2 and B3 after TP-331; C1 after TP-334; C2 (with C3's `diag`) after TP-076. Sessions before W6 run the agent from an elevated terminal, from `%ProgramFiles%\thinkpol` (W2's directory check; W3–W5 need no WFP); WFP probes before the service run as a SYSTEM scheduled task (`schtasks /ru SYSTEM`) from the installed path, so the agent permit matches.

### The first reach

W3's session B1, step by step in [TP-328's Notes](../../tickets/review/TP-328-windows-first-reach.md#notes): the Windows node joins the space's map with links over `reality` and `udp` to a Linux server with ingress on, which the Mac also links to (there were no links between devices yet; macOS can't be a server); `thinkpol prepare <folder>` puts the binary, the node's key, `space.pub` and the map where `up` takes them; then ping and ssh to the Mac by address and by name, once per transport, and again with the other Wintun client's TUN on ([coexistence](#coexistence)).

Windows → Mac works. Mac → Windows works with LAN on ([inbound](#inbound-the-windows-firewall)), where a program listens (no sshd runs by default).

## The owner's machine

Facts (owner, 2026-12-12); only what this device has gets proven.

| | |
|---|---|
| Hardware, OS | x64; a stripped Windows 11 build, edition unknown; Smart App Control state unknown |
| Virtualisation | no WSL2, Docker or Hyper-V: RR79 stays unproven |
| Network | no native IPv6 at home: neighbour discovery and MLD past the kill switch (RR13) and RR15's Windows half stay unproven; no forwarding: RR88 stays unproven |
| Other VPNs | two other VPN clients: one using Wintun with its own WFP filters (a TUN mode), one with its own virtual adapter |

A stripped build may lack services a stock one has, so A0 first records the edition and Smart App Control's state and checks that BFE and WFP, Defender Firewall, the network-list service (network category), the service control manager and the NRPT are present and working.

### Coexistence

| Other software | What can clash | Holds by design | Checked |
|---|---|---|---|
| another Wintun user | the adapter pool, name or GUID; `wintun.dll` loaded by both; the driver | our pool is `thinkpol` and our GUID is derived from our name; each process loads its own DLL from its own directory; the driver is shared, and the newest installed serves both | A0 lists adapters; A1 creates ours beside theirs |
| another TUN holding the default route | under `tunnel`, two default layouts | mode `lan` runs beside another full-tunnel VPN (TP-296's purpose): node host routes outrank its default; `tunnel` needs the other client's TUN mode off | B1 step 4 with the other TUN on |
| another client's WFP filters | sublayer weights: a hard permit or a block in its sublayer decides before or beside ours (RR78) | `lan` uses no WFP; under `tunnel` the guard and kill switch are proven only with the other TUN mode off | A0 lists providers and sublayers; `diag` lists others' `0xFFFF` sublayers and hard permits |
| another virtual adapter's routes | routes overlapping the overlay's networks or the split | a foreign route with a metric no higher counts as ahead (`overlay_routes_ahead`, or `Ahead`) | A0 lists adapters and their routes |
| a proxy client with addresses in 198.18.0.0/15 | thinkpol's addresses for sites are there (TP-440) | health says `entries_skipped` and the status which; one of the two programs has to stop | the ticket's session |

Another full tunnel is not refused: our routes are more specific than its default and lower than its halves, so they win, and the log names its adapter ([`routetable`](../../internal/dataplane/routetable/doc.go)). Whether both work is up to the other's firewall.

## Decided

The owner's answers, 2026-12-12:
- (8) Windows 11 only.
- (9) The device sessions as [listed](#tickets): A0, A1, B1–B3, C1–C3.
- (10) Boot window: static objects, gone at a full restart (RR77); persistent down-shape filters go with RR59 as one cross-OS ticket later.
- (11) WFP library: `github.com/tailscale/wf` at a pinned commit; it does what the guard needs.
- (12) `wintun.dll`: fetched by pinned hash, embedded behind the build tag, verified and rewritten at start; shipping it beside the binary is TP-051's, at M5.
- (13) Unsigned for the owner-only CLI; signing for members is TP-051's (M5).
- (14) Slow direct routes (RR82): decided after C1; meanwhile accepted, tunnelled while they install.
- (16) Under `tunnel`, DNS goes only through the tunnel: no local network or direct-set resolver while connected (RR85), stated in security.md.
- (17) The device doesn't forward: the forwarding checks stay unproven, and RR88 says so.
- (18) Forwarded clients get no local network address but the entry nodes, for now. As built (TP-076), an entry node on the local network isn't theirs either: the firewall isn't told which of the allowed addresses are entry nodes, and they reach it through the tunnel.
- (19) No Start-menu shortcut and no new rollback options: [recovery](#recovery) disables the service first.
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
