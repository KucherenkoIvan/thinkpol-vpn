# Desktop client

What a member has on their computer: the service, the app and the local API between them. [DESIGN.md](../../DESIGN.md) is the index; `RRn` are [known gaps](../../RESIDUAL-RISKS.md).

## Desktop client

Two processes. The **service** is the node itself. It runs with full rights, as it makes the TUN, the routes and the firewall's rules: a launchd daemon, a systemd unit or a Windows service. The **app** runs as the user, without rights, and talks to the service over a local socket (on Windows a named pipe). The command line is another client of the same API.

The app is native, with no web view, and written in Rust, so that it costs no more than the service under it. It has a repository of its own, [thinkpol-tray](https://github.com/KucherenkoIvan/thinkpol-tray).

A computer can be in several spaces but runs **one at a time**: a switch stops the one and starts the other.

## The desktop app

- **An eye in the menu bar or tray:** open when connected, crossed out when not, red with an exclamation mark when nobody in the space answers, orange while the kill switch is off (red wins), a spinner for a pupil while connecting, an hourglass while an admin decides on a joining.
- **A menu and one window.** The window has the mode, the exit, the split tunnel, the connections with their transports, the kill switch, the local network and connect-at-start. If the computer is in more than one space, the menu and the window list them.
- **Mode:** Tunnel or LAN. In LAN only what goes to the space's nodes goes through thinkpol; the exit, the split tunnel and the kill switch don't apply.
- **Exit:** a member picks among those that the admin offers to that computer, and sees no other.
- **Transports, per server:** *automatic* (the space's order), the member's own order, or *off*.
  - **Their own order** is tried from the first, at once, and nothing else is, also when none of it answers. The link in use carries on meanwhile if its transport is in the order, and closes if it isn't.
  - **Off:** no link to that server. What only it leads to can't be reached and is dropped, never sent around the tunnel. Turning off the last server that is on disconnects instead and isn't stored.
  - **A fallback only,** as the admin marks one, is shown, can't be picked and is used in automatic alone.
  - **A choice that leaves nothing to dial doesn't count** and is taken as automatic.
- **Refresh** (Cmd+R, F5, Ctrl+R, a pull at the top of the phone's page) asks how every link is this second ([path liveness](path-liveness.md)).
- **Save report,** in this app and in the admin app, writes one text file to the desktop: what `thinkpol report -save` writes ([`localapi`](../../internal/agent/adapters/localapi/doc.go) "A report"). It sends nothing.
- **Quit** ends the service too, until the app is opened again, somebody signs in or the computer restarts. It turns the kill switch off, and says so first; the switch stays off until the member turns it on. The app starts a service that isn't running.
- **At login,** with "Connect at start" on, the app opens for each user with its eye alone; with it off it ends at once. What a member turns off in their system's own list of login items stays off.
- **Several spaces.** After a switch the other space is connected if the first one was. Nothing switches by itself. The kill switch, allow local network and connect-on-boot are the computer's; mode, exit, split tunnel, transports and address rules are each space's. A kill switch that is on holds during a switch and a joining.
- **Joining:** a click on a join link opens the app's join window: the computer's name, two switches (other nodes, internet through the space) and the kill switch, which is on whenever internet is. Joining takes the computer out of the space it runs at once; it is in none until the admin has approved, and the member can go back meanwhile. A link to a space that the computer is in already asks to leave that one first.
- **Leave** takes the computer out of a space, after a question. Leaving the active one turns the kill switch off.
- **Another user of the computer:** the service answers only the group it was installed for. The app offers others "Allow this user", which takes an administrator's password; on Windows that is the installation again.
- **Installing.** On Windows one file installs or updates the service and the app for every user, and Windows' settings remove them. On Linux both are one package. On the Mac the app, from Applications, installs the service that it has in it, and updates an older one; a command removes it. Removing thinkpol keeps the computer's spaces and keys, unless the question on Windows is answered otherwise.

## The local API

Status, connect and disconnect, spaces, a member's choices, the log in memory and `diag`'s snapshot. The calls and refusals are listed in [api-overview](api-overview.md#local-api). Connect and disconnect bring a device's data plane up and down while the service keeps following its space's maps; a server serves whenever it runs.

- **Two gates.** The socket's directory (on Windows the pipe's rights) lets in only root, the service's user and one group. Every call then checks the caller again, by the credentials the system recorded.
- **What the group gets:** the status, control of the node, `diag` without its host parts, and the log without addresses, debug lines and a plugin's own lines. There is no tier that can only read (RR43).
- **A refused call says why by a code,** and clients act on the code, never on the wording.
- **The API never takes the VPN down.** If it can't serve, the node runs on without it and tries again.
- **A member's choices** are stored by the service and nothing else writes them ([preferences.pb](configuration.md#preferencespb)). If the file can't be read the node doesn't start, rather than run as if there were no choices.
- **Nothing the API reports is a public address, a key or a secret:** ids are opaque, addresses are the space's own, failures have fixed names. The one exception is root's half of `diag`, whose host parts (routes, guard, kill switch, resolvers) name public addresses, but never a key or a secret.

The mechanism is in [`localapi`](../../internal/agent/adapters/localapi/doc.go). The kill switch is in [security](security.md#kill-switch).
