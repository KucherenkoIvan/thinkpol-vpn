---
id: TP-371
title: "A member picks the mode and sends addresses their own way"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [D2, D3, D4, docs/design/desktop-client.md#the-desktop-app]
needs_human: macos
owner: "agent-mode"
branch: "tp-371-mode-and-addresses"
---

## Goal
A member switches between Tunnel and LAN, and says which addresses go direct, through the tunnel or nowhere, without root and without a restart. Today the mode is in root's `config.json`, read at start, and nothing sets a device's own rules.

## Decisions
- [The desktop app](../../docs/design/desktop-client.md#the-desktop-app). The calls are fixed in `localapi.proto`: `SetRouteScope`, `SetAddressRules`, `Status.space_name`, `Status.address_rules`, `JoinRequest.kill_switch`.
- The member's choice goes over `config.json`'s, which stays the default. Both are in `preferences.pb`.
- A connected device stays connected over a change of mode, with a short break. Nothing leaves around the tunnel in that break that wouldn't before and after it.
- In LAN the kill switch is kept and not applied, without being a problem.
- An address sent through the tunnel takes the exit in use. Where there is none it is blocked.
- Joining sets the mode by its tunnel switch, and the kill switch as asked, whatever `config.json` says of either.
- The command line gets the same: `tpol mode tunnel|lan`, `tpol address`.

## Won't handle
- Rules by site or by app: later.
- A kill switch the system refuses during the change of mode: the change goes on, as a connect does, and the status says `kill_switch_not_enforced`.
- Holding everything after a start that failed in the change: the new mode and the kill switch's toggle decide, as after any failed start.
- Connections to the LAN break in the change without allow-LAN.

## Done when
In the lab, a connected device goes from Tunnel to LAN and back, by the call alone: its internet traffic follows, its links to the other machines work throughout but for the break, and with the kill switch on nothing leaves in the clear while it goes back to Tunnel. An address set to direct, tunnel and block does each at once. All of it is still so after the service restarted.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-mode, branch: tp-371-mode-and-addresses
- 2026-12-27 built and reviewed; the lab still to run: `TestTheModeAndAddressesChangeByACallAlone` (new), and what this touches: `TestOverlayRoutesLeaveTheRestToAnotherVPN`, `TestKillSwitchUnderSystemd`, `TestAMachineJoinsByALink`, `TestTheAdminAppPublishes`, `TestRouteTableSendsOnlyDirectAroundTheTunnel`, `TestLocalAPI` and the rollback tests
- 2026-12-27 in-progress → review — branch: desktop-lab, joined with TP-372 and TP-373. The lab shows every line of "Done when" (`TestTheModeAndAddressesChangeByACallAlone`) and found no mistake in the product, one in that test. Not checked: macOS and Windows
- 2026-12-27 merged to `master`: lint, unit tests and the full lab pass; stays in review until it was tried on a Mac
