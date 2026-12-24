---
id: TP-364
title: "Does our core run on an Android phone, and what does idling cost it?"
milestone: later
area: dataplane
stream: clients
repo: thinkpol-vpn
size: M
depends_on: []
refs: [R10]
owner: ""
branch: ""
---

## Goal
An answer, not a product: a bare test app with one button that runs the data plane inside Android's VPN service, on a real phone, with a map copied by hand (owner, 2026-12-24).

## Decisions
- The code is thrown away: it stays on a branch of its own and isn't merged. What the client needs from the data plane is written down here.
- The first Android client's scope (owner, 2026-12-24): connect, disconnect, status; joining by a link or QR code with the switches overlay and tunnel; the list of apps that use the tunnel (R10); coming back after a restart and a network change. Not in it: being a server or an exit, several spaces, health graphs, an app store, widgets, TV.
- (owner, 2026-12-24) The app list rather than Android's own "Block connections without VPN": with that on, an app left out of the VPN has no network at all. The listed apps can then leak only while thinkpol itself isn't running.

## Won't handle
- Joining by a link, the app list from the space, a restart of the phone.

## Done when
The app connects on a phone, a site opens through the exit, another machine answers, it survives Wi-Fi going away and coming back, and the battery used in some hours of idling is known, against the same hours without it.

## Notes
The spike is on the branch `spike-android`: `mobile/` (the Go side for gomobile, and the app in `mobile/android/`) and small changes in `internal/dataplane`. Checked in an emulator (Android 16, arm64) against two containers; the battery is for a real phone to answer.

**It runs.** `dataplane.NewEngine` with no interface name and no route table, on the file descriptor that `VpnService` gives. No cgo in the data plane, nothing of it needed netlink, routes or files on Android.

Seen working in the real app: a site through the exit (the page saw the exit's address), another machine by name and by address, over reality and udp; Wi-Fi to mobile data, no network at all and back; deep doze with the screen off, also with the network changing in it; public IPv6 refused at the exit.

Cost there: the APK is 4.9 MB, the whole app takes 32 MB of memory, 42 MB after a 10 MB download (Go's part 10 to 16 MB in use). Idle in doze: 33 packets and 0.06 s of CPU in 100 s, no wake locks and no alarms of the app. Between containers an idle hour is about 1,200 packets: 345 KB over reality, 130 KB over udp. An emulator never suspends, so whether those packets keep a phone awake is what the owner's two nights will show.

What the client needs from the data plane (sizes in lines, tests included):

| Need | Why | On the branch | Size |
|---|---|---|---|
| Redial at once on a network change, and stop dialing with no network (TP-179) | Wi-Fi to mobile data and back takes 1 to 1.2 s with it | `path.Node.Redial`: drops every link first | 80 |
| Start a new WireGuard handshake when the first link is back | WireGuard waits 5 s after one that was lost with the old link, so the first page after some minutes of sleep waited 5.5 s; now 0.9 s | `wg.Device.Rehandshake` | 60 |
| Names answered from the TUN's packets | an app can't have port 53, Android takes a DNS server without a port, and an app left out of its VPN has no socket into it | UDP only, on the last address of the space's network | 350, with TCP for long answers and an address the map keeps free |
| No timers while idle | `path.Node.watch` ticks twice a second and the dials are checked every 2 s: about 14 wakeups a second in the process while it is awake | nothing | 100 |
| Notice that the phone slept | Go's clock stands still while Android sleeps, so sessions and links look younger than the far end knows them | nothing: the far end's close, or a missing answer, starts it again | 40 |
| A limit on the engine's MTU | Android fixes the TUN's MTU when it is made (1280 here), the engine moves its own between 1280 and 1370 | nothing, harmless so far | 15 |
| New maps and lists (TP-037) without a supervisor | the code that follows them is in `internal/agent` | nothing: the map in the bundle is final | 200 |
| `direct` rules | a packet can't be handed back to Android: it takes `excludeRoute` (Android 13) and a new TUN on each change, or sockets of our own | not tried, the test map has none | 300 or more; the app list covers the first client |

What the app itself has to do:

- Watch the best network that isn't a VPN. For the VPN's owner the default network is always its own VPN, also when the app is left out of it, so the usual callback never fires.
- Hold the run in a plain foreground service that starts the `VpnService`. Android didn't restart a killed `VpnService`, with "Always-on VPN" neither; this way it is connected again about 2 s after a kill. Listed apps leak for those 2 s. "Block connections without VPN" closes that, and thinkpol, left out of its own VPN, still connects under it.
- Give the VPN an IPv6 address and route always: IPv6 then ends at an exit that has none, instead of going outside.
- "Private DNS" set to a provider's name bypasses the space's names. Say so in the app.

## Log
- 2026-12-24 created in later
- 2026-12-25 spike built on `spike-android` and checked in an emulator (see Notes); left: the phone and the battery nights, by the owner
