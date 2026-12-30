# Windows

What is different about a node on Windows. Everything else is as on macOS and Linux. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

**What runs:** a member's device on Windows 11, x86-64, with every transport that is built in, modes `tunnel` and `lan`, the leak guard, the kill switch and the desktop app. A node that runs closed off, ingress over `reality` or `udp`, and transport plugins are Linux's alone.

**What it needs of Windows:** the Base Filtering Engine (BFE), Windows' own firewall, the network-list service, the service control manager and the name resolution policy table (NRPT).

**What isn't proven on a real computer:** the guard and the kill switch on a network with public IPv6 (RR15), Hyper-V guests (RR79), a computer that forwards for others (RR88).

## Files and paths

| What | Where |
|---|---|
| the binary | `%ProgramFiles%\thinkpol\thinkpol.exe`, `thinkpol.previous.exe`, and `wintun.dll` beside them |
| the node's files, the [four places](configuration.md#four-places) | `%ProgramData%\thinkpol\`: `config.json`, `space\`, `spaces\`, `preferences.pb`, `crash-trace`, `cache\blobs\` |
| records of the running node | `%ProgramData%\thinkpol\run\`, each stamped with the boot session |
| boot session | a random number in the volatile key `HKLM\SOFTWARE\thinkpol\Boot` |
| local API | the named pipe `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api` |
| service | `thinkpol`, in the service control manager |
| the desktop app | `%ProgramFiles%\thinkpol\app\`; `HKLM\SOFTWARE\Classes\thinkpol` for `thinkpol://` links; the Start menu's `thinkpol.lnk`; under `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion` the entry among the installed apps (`Uninstall\thinkpol`) and what opens it at each login (`Run`) |

- `%ProgramData%\thinkpol` is open to SYSTEM and administrators only. `%ProgramFiles%\thinkpol` is too, but every user can read and run what is in it.
- **A `%ProgramData%\thinkpol` that somebody else made is refused,** since any user may create folders there. An administrator removes it and installs again.
- **An elevated `up` from a folder that others can write to fails,** as `wintun.dll` is written and loaded beside the binary.
- **There is no SIGHUP:** a new map file is noticed within 5 s.

## TUN and routes

- **The adapter is Wintun's** ([`tun`](../../internal/dataplane/tun/doc.go)). Its GUID follows from its name, so Windows takes it for the same one from run to run. After a crash the next start takes over an adapter that is still there.
- **A second adapter,** `thinkpol-sites`, is for [sites that go direct by name](routing.md#sites-by-name).
- **Of two routes to one destination Windows takes the lower metric.** thinkpol's is 0; another program's that is no higher is reported (`overlay_routes_ahead`, RR22, RR23).
- **There are no routes that refuse,** so what they do elsewhere is the guard's ([`routetable`](../../internal/dataplane/routetable/doc.go) "Windows: split routes"). thinkpol's routes outside its adapter have a metric that nobody else uses, and are told by it.
- **Direct routes go in one by one,** which takes time with thousands of them (RR82).

## DNS

- **Mode `lan`:** a name rule sends the space's names to the node's resolver, and Windows keeps the rest.
- **Mode `tunnel`:** the same rule for every name. The guard refuses DNS around the tunnel to every program but thinkpol, and to Windows' own DNS client.
- **A name rule rather than a resolver on the adapter,** because Windows asks the resolvers of all adapters at once, and waits for those that are refused. A rule sends the question to one place. It is gone after a restart of Windows.
- **Stricter than elsewhere:** resolvers on the local network are refused while connected, also with the local network allowed, because Windows can't tell the router's from another (RR85).
- Group Policy's own name rules win over thinkpol's (RR83).

The mechanism is in [`dns`](../../internal/dataplane/dns/doc.go) "Windows".

## Inbound: the Windows firewall

Windows' own firewall drops every connection that no rule lets in, on the adapter too. So for another node to start one (a ping, `ssh`) thinkpol adds a rule of its own ([`firewall`](../../internal/dataplane/firewall/doc.go) "Letting the space in").

- **It covers the adapter alone, and the space's addresses alone.** With LAN on in the map it lets them reach every program, with LAN off only `thinkpol.exe` on the port that passes maps on. It lasts as long as the connection.
- **What Windows was told to block stays blocked:** a rule that blocks wins, and so does "Block all incoming connections".
- **The adapter's network is set to Private** at each start, so other programs' rules for private networks hold on it.
- **The question at the first start.** An `up` from a terminal makes Windows ask about `thinkpol.exe`. Allow it on private networks. Cancel leaves a rule that blocks thinkpol: no node gets a newer map from this one then, and a direct link opens only if this end dials. The rule can be removed in `wf.msc`.

## Firewall: two owners

The guard and the kill switch are filters in the Windows Filtering Platform ([`firewall`](../../internal/dataplane/firewall/doc.go) "Windows", "The kill switch"). Only mode `tunnel` uses them.

- **Each has a sublayer of its own** at the highest weight, and touches only its own filters, so removing one leaves the other whole. A packet passes only if no sublayer blocks it, whichever program's it is (but RR78).
- **They outlive the process and not a restart of Windows.** So a crash leaves them in place. Filters that outlast a restart would close the gap while Windows starts (RR77), but also outlast a broken installation and leave a computer without a network.
- **An update replaces all of a set at once,** so there is no moment between two sets. What another program removed is put back within 10 s (the kill switch) or a minute (the guard).

## Service

[`service`](../../internal/agent/service/doc.go) "Windows" has the mechanism.

- **It depends on BFE,** so the firewall is there before it. Stopping BFE stops thinkpol first.
- **`sc.exe stop thinkpol` is a restart,** as Windows starts it again. To keep it stopped, disable it first ([recovery](#recovery)).
- **"Shut down" isn't a restart** while Fast Startup is on, Windows' default: Windows puts the running system to disk and brings it back. thinkpol then comes back as it was left, and connect-on-boot has nothing to do. "Restart" really restarts.

**After a crash** the guard stays whole: IPv6, DNS around the tunnel and the space's networks are refused until the next start, a rollback or a restart. So does the kill switch, if it is on or the [crash posture](security.md#kill-switch) holds. Windows starts the service again after about 5 s.

## Recovery

For a service that dies at each start, in an elevated Command Prompt: disable it, end the process if there is one, clear what is left.

```bat
sc.exe config thinkpol start= disabled
taskkill /F /IM thinkpol.exe
"%ProgramFiles%\thinkpol\thinkpol.exe" rollback
```

Always write `sc.exe`: in PowerShell `sc` is another command. `rollback` removes the routes, the name rule, the guard's and the kill switch's filters and the inbound rule, and says what is left.

What shows the computer's state without thinkpol: `netsh wfp show filters`, `route print`, `Get-DnsClientServerAddress`, `Get-DnsClientNrptPolicy`, `Resolve-DnsName` (not `nslookup`, which ignores name rules) and `pktmon`.

After the repair: `sc.exe config thinkpol start= auto`, then `sc.exe start thinkpol`. A full restart (Start → Power → Restart, or `shutdown /r /t 0`) also clears the filters and the adapter; "Shut down" doesn't while Fast Startup is on.

## Coexistence

| Other software | What can clash | What happens |
|---|---|---|
| another program with a Wintun adapter | the adapter's name, the driver | the names differ, each process loads its own DLL, and the driver is shared |
| another VPN that takes the default route | in mode `tunnel`, two default routes | thinkpol's are more specific and win, and the log names the other adapter. Whether both work is up to the other's firewall. Mode `lan` is made to run beside it |
| another program's filters | one that lets traffic pass for good, or blocks | RR78; `diag` lists them |
| another virtual adapter's routes | routes that overlap the space's networks | reported if they win (`overlay_routes_ahead`) |
| a program with addresses in 198.18.0.0/15 | thinkpol's addresses for sites are there | `entries_skipped`, and the status says which; one of the two has to stop |
