---
id: TP-440
title: "A computer routes by a site's name"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-424, TP-430, TP-434]
refs: [docs/design/routing.md#dns]
owner: agent-sites
branch: tp-440-sites-on-computers
---

## Goal
A site that the space sends directly, or through one server, goes that way on a computer too. Today only a phone does it: on a computer a rule by name picks who is asked for the name, and the connection follows the rules by address.

## Decisions
- Owner, 2026-12-29: sites work on computers as they do on phones (TP-424).
- One address may serve several sites. A connection that a rule sends into the tunnel must not go direct because another site at the same address does.

## Settle first
One page before any code, to the orchestrator: how a connection on a Mac, on Windows and on Linux gets its site's name, what of the phone's way serves as it stands, what the kill switch lets out for a direct site, and what a wrong guess does. With the lines expected.

## Done when
In the lab, a computer in mode tunnel with the kill switch on reaches a site named by a direct rule from its own address though no list has the site's address, one off the rules from the exit's, and of two sites at one address each goes its own way. The member's own list takes a site by name.

## Notes
**How.** Linux: the kernel takes a direct site's packets around the tunnel, by an nftables table. macOS and Windows: this process opens a direct site's connections, from a second TUN of 9000-byte packets. [routing.md](../../docs/design/routing.md#dns) has the whole.

**Two halves of the range, and what they cost.** On macOS and Windows a direct site's address is of the upper half of the IPv4 range, which the second TUN has, and a tunnelled one's of the lower half. So neither a packet's source nor the size of TCP's segments has to be changed on the way.
- Half of the numbers are left, on every system: 2^26, and 2^16 on Windows. A run gives one again only after all the others. After a restart one may come again 15 days later (as before this ticket), on Windows 22 minutes later.
- An open connection never gets to the site that has its address by then. thinkpol keeps each with the site it began with, and resets a TCP segment of a connection it doesn't know (`TestAnAddressThatIsGivenAgain`). Linux's kernel, which keeps direct ones, forgets a silent one after 5 days, before the address can come again (`TestAnAddressIsKeptBack`).
- A program that kept the address itself over a restart, for longer than that, opens a new connection by it to the other site, by that site's rule.

**Speed,** one TCP connection by iperf3, Mbit/s down / up, each the range of two runs of 3 s. In the lab, all nodes on one machine with clean links, so these are what the processor can do and no network's speed:

| | one packet at a time, as a network card takes them | the kernel's large ones |
|---|---|---|
| by address, the system's way | 2470-2600 / 2030-2120 | 33000-41400 / 30400-30900 |
| direct by the site's name | 1490-1930 / 4310-4770 (*) | 28300-29500 / 29900-31600 |
| into the tunnel by the site's name | 700-1020 / 610-850 | 600-810 / 710-850 |

(*) The lab's limit is on the network card's side alone, and by name a connection starts at the TUN, which has none: the upload isn't really faster. By name a segment is the TUN's, 1228 bytes for 1448, hence a part of the slower download.

macOS's way, without its TUN, both ends and the sockets in one process: 2100-3600 / 2300-5200. On a real Mac and a PC nobody has measured yet.

## Won't handle
- A ping to a direct site on macOS and Windows gets no answer (by IPv6 on Windows it does), and on macOS there are no direct sites by IPv6: such a site has its IPv4 address alone.
- On macOS and Windows a site whose rule changes from `direct` is refused at the old address until the app looks the name up again.
- On macOS and Windows a site that goes direct by its name and by its address has its real address, for the system's full speed. When its name's rule turns to the tunnel, open connections stay direct until they end, and new ones until the app looks the name up again (Chrome keeps a name for 60 s and an open connection for as long as it is used).
- Another network ends direct sites' connections on macOS and Windows within 10 s. Until then a new one to an address in use may fail. Another Wi-Fi that gives the same IPv4 address isn't noticed: a download that only receives hangs until the app gives up.
- On a Mac the first connection to a direct site's address waits for its route and the kill switch's table, and other direct sites' packets and names with it.
- Where the sites' own TUN fails, as if somebody removes the adapter, the log says so and the status doesn't: direct sites don't open until the next start.
- With the agent killed on a Mac, root may still reach the real addresses of the direct sites in use, by TCP and UDP, until the next start (RR13).
- On Linux a direct connection that only receives goes quiet when its site's rule turns, until the computer next sends something by it.
- On Linux a UDP socket has no answers after its site turned from the tunnel to `direct`, until it is silent for two minutes or the app opens another. A TCP connection is reset.
- firewalld's own reverse path filter for IPv6 drops a direct site's answers on Linux; IPv4 works.
- After a clean stop a site address that a program has kept goes where the system's default route goes, and nobody is there.
- Containers on Linux get at a tunnelled site only where the rules send the local ranges direct, as any other address.
- Two programs that need 198.18.0.0/15 on one Windows PC: the status says so, with or without a direct site, and one has to stop.

## To check on real machines
Nobody has run the macOS and Windows parts: their deciding code is proved on fakes. For the owner, with a space that sends other traffic through an exit:

**A Mac,** no root needed. After each `address` line open the page again, `curl -4 https://www.cloudflare.com/cdn-cgi/trace`, whose `ip=` is who asks:
1. `thinkpol mode tunnel; thinkpol kill-switch on`: `ip=` is the exit's.
2. `thinkpol address www.cloudflare.com direct`: it is your own. `dscacheutil -q host -a name www.cloudflare.com` says an address from 244.0.0.0 to 247.255.255.255, and `route -n get` of that one says a `utun`.
3. `thinkpol address one.one.one.one tunnel; thinkpol address 1.1.1.1 direct`: `https://one.one.one.one/cdn-cgi/trace` sees the exit, `https://1.1.1.1/cdn-cgi/trace` your own.
4. While `curl --limit-rate 500k -o /dev/null "https://speed.cloudflare.com/__down?bytes=50000000"` runs with that site `direct`, `thinkpol address speed.cloudflare.com tunnel` ends it.
5. The same download without `--limit-rate`, with the site `direct`, and with thinkpol disconnected and the kill switch off: at least 70% of the speed.
6. `thinkpol disconnect` with the kill switch on: the address of step 2 answers nothing, and `ifconfig | grep 244.` nothing either.

**A Windows PC,** in PowerShell as an administrator:
1. Steps 1 to 6 with `curl.exe`; the address of step 2 (`Resolve-DnsName www.cloudflare.com -Type A`) begins with 198.19, and `Find-NetRoute -RemoteIPAddress <it>` says `thinkpol-sites`.
2. A UDP one: a page of a direct site over HTTP/3 in a browser (its developer tools say `h3`).
3. `taskkill /F /IM thinkpol.exe` with the service stopped from starting it (`sc.exe config thinkpol start= disabled` first): the address of step 1 answers nothing, `Get-NetAdapter` has no `thinkpol-sites`. Then `sc.exe config thinkpol start= auto; sc.exe start thinkpol`.
4. `New-NetIPAddress -InterfaceAlias "Loopback Pseudo-Interface 1" -IPAddress 198.18.0.9 -PrefixLength 30`: within 10 s `thinkpol status` says that another program has addresses in 198.18.0.0/15. `Remove-NetIPAddress -IPAddress 198.18.0.9` takes it away.
5. `thinkpol disconnect`, `thinkpol connect` twice, and an update: one `thinkpol-sites` each time, and none after `thinkpol quit`.

## Log
- 2026-12-29 created in backlog, at the owner's yes
- 2026-12-29 backlog → in-progress — owner: agent-sites, branch: tp-440-sites-on-computers; it starts from TP-434's branch, whose ipstack it needs
- 2026-12-29 shared and Linux built; macOS and Windows built by a second TUN with half of the range, a change to the approved page that the orchestrator accepted. The limit of new product lines went from 1000 to 1100.
- 2026-12-29 docs changed: routing.md, configuration.md, api-overview.md, windows.md, RR13 and RR29 (which only a geosite rule and an old Linux have now)
- 2026-12-29 in-progress → review — both reviews of all three systems are answered: another network now ends the connections that thinkpol opened on macOS and Windows, another program's 198.18.0.0/15 is reported without a direct site too, nothing opens as the agent stops; what else they found is in "Won't handle". Not verified: macOS and Windows on a real machine ("To check on real machines"), and the full lab on the merged tree
- 2026-12-29 the full lab was red in five older tests: they compared a name's answer with its real address, or with labdns's old output. They check now that the name has a site's address and that a connection by it gets to the real one, from the right source; no product code changed
- 2026-12-29 `TestKillSwitchRefusesABridgeAsSoonAsItBecomesTheUplink` failed once in a full lab on a busy machine: the gateway's socket, read only at the end, was full, and dropped the last datagram. Forced with a slow change, and fixed in the test alone
- 2026-12-29 merged to `master`: the full lab passes but for the control of `TestOutsideTools`, where a third-party tool misjudged a connection without thinkpol; run again alone on the same tree it passes. Stays in review for the checks on a real Mac and a real Windows PC
