# thinkpol-vpn — Desktop client design

The desktop client: the service, the tray and the local API. The entry point is [DESIGN.md](../../DESIGN.md); `RRn` are rows of [RESIDUAL-RISKS.md](../../RESIDUAL-RISKS.md).

## Desktop client

Two processes. The **service** is the node agent: it runs privileged (TUN, routes, firewall), installed as a launchd daemon, systemd unit or Windows service. The **tray app** is unprivileged and talks to the service over a local socket (named pipe on Windows) with a small gRPC API (the local API, below). The CLI is a third client of the same API. The tray app is native, with no web view, in Rust, and in a repository of its own, [thinkpol-tray](https://github.com/KucherenkoIvan/thinkpol-tray) (owner, 2026-12-24): it must not cost more than the service under it.

A device can be in several spaces but runs **one at a time**: switching spaces tears down one data plane and brings up the other.

When the entry node in use belongs to another space, the tray labels it **`owned by <space>`**: that space's node owner can see the member's IP and traffic volume (see Trust in the PRD).

## The desktop app

What a member sees and picks (owner, 2026-12-27). The Mac comes first (TP-049), then Windows, then Linux; each with its system's own controls.

- **An eye in the menu bar:** open when connected, crossed out when not, red with an exclamation mark when no server answers, orange while the kill switch is off (red wins), a spinner for a pupil while connecting, an hourglass while an admin decides on a joining. It moves only when something changes.
- **A menu and one window.** The window has the mode, the exit, the split tunnel, the connections with their transports, the kill switch, the local network and connect-at-start. Kinds of split tunnel thinkpol can't do yet are shown and can't be used. Under the servers, the connections list each device while a link to it is open; there is nothing to pick for one. Where there is another space to go to, the menu and the window's head list the machine's spaces, each with its mode; a click switches (TP-429).
- **Mode:** Tunnel or LAN. In LAN only what goes to the space's nodes goes through thinkpol; the exit, the split tunnel and the kill switch don't apply.
- **Exit:** a member picks among those the admin offers to that machine, and sees no other.
- **Transports, per server:** *automatic* (the space's order), the member's own order, or *off*.
  - **Their own order** is tried from the first, at once, and nothing else is, also when none of it answers. The link in use carries on meanwhile if its transport is in the order, and closes if it isn't.
  - **Off:** no link to that server and no redials. What only it leads to can't be reached and is dropped, never sent past the tunnel; if that is the exit node, the status says it doesn't answer. In the app, unticking the last transport is Off. Turning off the last server that is on disconnects instead and isn't stored: Connect brings it back as it was.
  - **A fallback only,** as the admin marks one, is shown, can't be picked and is used in automatic alone.
  - **A choice that leaves nothing to dial doesn't count:** an order the map has no transport of, or a map with only servers that are off, is automatic.
- **Refresh** (TP-433): Cmd+R on the Mac, F5 and Ctrl+R on Windows and Linux, and a pull at the top of the phone's page ask how every link is this second ([path-liveness.md](path-liveness.md)). A small spinner shows until each has answered or failed. In the form to join, or with a question open, the keys do nothing.
- **Quit** ends the service too, until the app is opened again or the machine restarts. It turns the kill switch off, and the app says so before it does; the switch stays off until the member turns it on. The app starts a service that isn't running, which after a Quit connects with "Connect at start" on, as after a restart of the machine, and otherwise doesn't (TP-451; owner, 2026-12-29).
- **Several spaces** (TP-426; owner, 2026-12-28): the machine is in any number of them and runs one. A switch stops the one and starts the other: connected if it was, and never back by itself. A join link accepted in a space takes the machine out of it at once; it is in none until the admin has approved, and the member may go back meanwhile, which gives the joining up. The kill switch, allow local network and connect-on-boot are the machine's; mode, exit, split tunnel, transports, address rules and a phone's apps are each space's. A kill switch that is on holds all the while, and lets out only what joins; in a space in mode `lan` it is kept and not applied.
- **Leave**, the window's last row, takes the Mac out of its space after one question, also once an admin has removed it. The kill switch goes off with it, and the window then asks for a join link (TP-417); another space than the active one is left from the list in the window, by its name, and nothing else changes.
- **Another user of the Mac:** the service answers only the group it was installed for, so the app offers them "Allow this user", which takes an administrator's password (TP-376). On Windows that is the same install again, and the service restarts (TP-427). On Linux every user begins with it, as the package is installed for nobody by name, and the app opens again to be in the group (TP-443).
- **Install**, on Windows: where the service isn't there the app offers it, and Windows asks for an administrator. It installs the service and the app, for every user of the PC (TP-427). On Linux both are one package, and removing it leaves the keys and the settings (TP-443).
- **Joining:** a click on a join link opens the app's join window: the machine's name, the two switches (other nodes, internet through the space) and the kill switch, on whenever internet is. In a space it opens too, and nothing changes there before Join.

## The local API

Status, connect and disconnect, spaces, the split tunnel, the in-memory log and `diag`'s snapshot, for the CLI and the tray. Connect and disconnect bring a device's data plane up and down while the service keeps following its space's maps; a server serves whenever it runs.

- **Two gates.** The socket's directory (on Windows the pipe's rights, with administrators for root) admits only root, the service's user and one group; every call then checks the caller's kernel-recorded credentials (on macOS, which records only the login's first 16 groups, a caller lacking the group there is also looked up in Directory Services, as the directory's gate is): the group sees the status, controls the node and gets `diag` without its host parts and the log without its debug lines, which may quote the map, a plugin's own lines and any address. There is no read-only tier for other users (RR43). A refused call says why, by its code, and the tray acts on the code, not the wording: `permission_denied` (not in the group: ask an admin to add you), `root_only` (root's call: don't offer it), `membership_unknown` (the OS didn't say in time, sent as Unavailable: try again shortly), `membership_check_failed` (asking the OS failed, sent as Internal: retrying won't help until it is fixed); at dial time `service_down` (nothing listens: start or install the service; root's `diag` then reads the host itself, as it does when the service holds the socket without answering, `service_not_answering`, and says `service_restarted_during_read` when an agent answers once the host was read), per call `not_running` (the service is up, the node isn't) and, for a kill switch or the local network allowed toggle, `kill_switch_not_enforced` with its `reason` (kept, but the kill switch isn't as meant).
- **The API never takes the VPN down.** If it can't serve, the node runs on without it, retrying.
- **A member's choices** are stored by the service and nothing else writes them ([preferences.pb](configuration.md#preferencespb)); a file that can't be read stops the node from starting rather than reading as no choices.
- **Nothing the API reports is a public address, a key or a secret** (S1, S4): ids are opaque, addresses are the overlay's, failures are named from fixed vocabularies. Clients sanitize every string they receive before showing it. The one exception is root's half of `diag`, a versioned snapshot whose host parts (routes, leak guard, kill switch, resolvers) name public addresses, never a key or a secret; see [`agent/adapters/localapi`](../../internal/agent/adapters/localapi/doc.go).

The kill switch is [security](security.md#kill-switch)'s: its design, and the decided crash posture, are there.
