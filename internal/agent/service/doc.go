// Package service installs the node agent as the host's service (PRD D2,
// D5): a systemd unit on Linux, a launchd daemon on macOS (`thinkpol
// service install`, `uninstall`). The Windows service
// is TP-047's. It changes the host only through the [Installer]'s paths
// and its service manager's tools ([System]: [Systemd], [Launchd]), so
// tests run it against a temporary root and a fake manager.
//
// # What install does
//
// As root, and only once the host runs the manager (systemd: there is a
// /run/systemd/system; OpenRC, a container or WSL1 is refused before
// anything changes) and the node can run (its state directory reads as
// `thinkpol up` would read it: without keys and a map the service would
// only restart). Every step that can fail but the start runs before
// anything is stopped, so a reinstall that fails there leaves a working
// service running as it was. One refused by the host lock after the stop,
// or whose start fails, says first what install knows: whether it stopped
// the installed service, that the definition is on disk, and what the
// manager reports of the service now (systemd's `is-enabled` and
// `is-active`, "activating" meaning Restart=always retries it; whether
// launchd has the daemon and whether an override disables it), then the
// manager's own error. It claims nothing else: a unit an earlier install
// wrote but never enabled reads "disabled". A first install whose start
// fails leaves the definition on disk and, under systemd, the unit enabled
// if `enable` ran. A unit file an install wrote and then died before
// starting (never daemon-reloaded) doesn't block the next one: systemd 252
// loads it for the stop (seen in the lab), and one that doesn't answers
// "not loaded" (exit 5), read as stopped. With no service installed,
// install refuses while an agent holds the host lock (one run by hand,
// which the service's agent would only restart against, every
// RestartAfterSeconds, forever); with one, whose agent holds the lock
// itself, the check comes after the service is stopped (systemctl stop,
// still enabled; launchd's bootout) and before it is started again. It:
//
//   - copies the running binary to [BinaryPath], /usr/local/bin/thinkpol,
//     which the service runs as root. Its directory, and every one above
//     it, must be root's and writable by no one else (trusteddir), or
//     install refuses: whoever could replace the binary would run as root
//     (a /usr/local/bin a package manager gave a user, say). What is at
//     BinaryPath is kept only if it is root's own regular file, 0755, and
//     the running binary itself; a symlink, or a file anyone else could
//     change, is replaced with a copy;
//   - makes the local API's group, [Group] (`thinkpol`, the agent's
//     default -api-group), if it is missing (groupadd -r; dseditgroup in
//     Directory Services on macOS), and adds the user who ran sudo
//     (SUDO_USER; -user names another, empty no one) unless they are in
//     it. A member gets the group from their next login
//     (RESIDUAL-RISKS.md RR43 for macOS);
//   - writes the definition ([SystemdUnit] at [UnitPath], [LaunchdPlist]
//     at [PlistPath]), a device's or a server's (see "The definitions"),
//     0644, replaced atomically: the manager reads it only when started
//     below;
//   - stops an installed service, checks the host lock, and (re)starts
//     it: `systemctl daemon-reload`, `enable` and `restart`; `launchctl
//     bootstrap`. launchd may refuse a bootstrap with EIO just after the
//     job it replaces is gone, and may say EIO of one that loaded the job:
//     after an EIO, a job `launchctl print` shows counts as started; else
//     the bootstrap is retried briefly (5 tries), and a print that fails
//     then is reported with the EIO. `launchctl enable` runs only if
//     someone disabled the daemon, so a clean install writes no launchd
//     override.
//
// Stopping a launchd daemon is `launchctl bootout`, then a wait until
// `launchctl print` no longer shows it, whatever bootout said: it may
// return before the agent has exited, or fail with a slow exit
// ("Operation now in progress") that ends all the same. The wait lasts up
// to [StopTimeoutSeconds] and a margin; bootout's error is reported only
// if the daemon outlives it. A print that fails for another reason than
// no such service (exit status 113) fails the stop rather than read as
// gone, so nothing is removed from under a daemon launchd still has.
//
// Installing again replaces the binary and restarts the agent. The agent
// comes back as the member left it, since a start in the same boot
// follows the boot's recorded connect choice (package agent, "A device's
// connection"). A definition that isn't what install writes (edited by
// hand, or unreadable) is replaced with a warning. One written before
// connect-on-boot became the member's toggle (it carries
// THINKPOL_CONNECT_ON_BOOT) is replaced with a note saying where the
// setting went: the device file, off until a member turns it on. The
// setting it carried is not carried over.
//
// # What update does
//
// `thinkpol service update <binary>` ([Updater]) replaces the installed
// binary with another, as root, and puts it back unless the agent comes
// back as it was. The rule above all: whatever ends it (a signal, SIGKILL,
// power loss, a failing install, two runs at once), the node is left
// running the new binary or the old one, and the old one's bytes are
// never lost.
//
// It refuses, changing nothing, without an installed service (the
// definition and [BinaryPath], a regular file only root can change, in a
// trusted directory) and while another update or rollback runs: the
// journal (journalPath, root's 0600) is flock'ed for the whole run, and
// by every binary the run starts, which inherits it, for as long as that
// one runs (an install killed with nothing else outlives the update); it
// is also the record of the run in flight. It copies the new binary, read
// only if it is a regular file, beside the installed one (stagedPattern,
// a name of its own, root's 0700) so that what it checks is what it
// installs, and refuses one whose `version` doesn't run (within
// versionTimeout), isn't thinkpol's, names another platform than the
// installed binary's `version` (this process's, when that one doesn't
// answer), or is byte for byte the installed binary, unless forced; a
// forced one is installed again keeping nothing, [PreviousPath] left
// alone.
//
// Before it installs anything, the replaced binary is made durable as
// PreviousPath: the run is recorded, an older PreviousPath moved aside
// (asidePath), the installed binary hard-linked as PreviousPath, the
// directory synced. Then the new binary's own `service install` runs
// without SUDO_USER, in a process group of its own and to its end even if
// the update is interrupted: each binary installs itself with its own
// definition, so a definition that changed between versions is written
// by the version that runs under it, an update and a rollback alike. Then
// it waits, up to [UpdateWait] (`-wait`), until the agent ([AgentState],
// through the local API) is back as it was and stays so for updateSettle,
// its workers not started again: the same mode, a device's connection as
// it was (connecting may come back connected), a server serving with
// every worker that was ready ready, the new version (an agent too old to
// report one is taken for any), and no crash since the install. An agent
// that didn't answer before is waited on only until it answers. Once it
// holds, the record is marked held, the aside copy goes and the record is
// cleared; a failure there is a warning, not the update's: it held. If
// not (or the first SIGINT or SIGTERM ends the wait), the replaced
// binary's own `service install` runs from PreviousPath, under a context
// that isn't cancelled, with the same wait; once the installed binary is the
// replaced one again, the aside copy goes back as PreviousPath and the
// record is cleared. A new binary whose install refused before it
// replaced the installed one is only waited on. Until the replaced binary
// is installed again, it stays PreviousPath and the record stays:
// [ErrNotBack] names it.
//
// The next update or rollback settles a run that was killed outright,
// under the lock, by its record and the disk (Updater.recoverFrom): one
// that held is cleared; with the installed binary still (or again) the
// replaced one, PreviousPath is put back as it was; with the killed run's
// binary installed, an update refuses, naming both, and a rollback puts
// the replaced one back.
//
// `-rollback` is the same with PreviousPath as the new binary (installed
// from asidePath once the installed one is linked in its place), the
// installed one becoming the previous, so it toggles. Neither touches the
// node file, the device file, the state directory, the map or the keys.
//
// # The definitions
//
// Both run `thinkpol up -service` and set nothing else: the node's
// settings are in its node file (agent.NodeFile), the member's, connect-on-
// boot among them, in the device file (agent.DeviceFile). -service has the
// device's connect-on-boot decide a boot's first start (off unless the
// member turns it on, PRD D5) and keep its connect choice for the boot,
// so a start in the same boot (after a crash, a restart) comes back as the
// device was left, whatever connect-on-boot says (package agent, "A
// device's connection"). Both restart the agent whenever it exits, after
// [RestartAfterSeconds] seconds, without a limit (crash posture:
// docs/design/security.md "Kill switch"): systemd's Restart=always with
// StartLimitIntervalSec=0; launchd's KeepAlive with ThrottleInterval. A
// stop waits [StopTimeoutSeconds] for the agent to take its data plane
// down (TimeoutStopSec, ExitTimeOut).
//
// The systemd unit:
//
//   - has no RuntimeDirectory=: systemd would delete /run/thinkpol when the
//     unit stops, and with it the inode of the agent's host lock, so a
//     second agent could lock a fresh file while the first still runs
//     (package agent, "One agent per host"). The agent makes /run/thinkpol
//     and /run/thinkpol-api itself (root 0700; the API's 0750 with the
//     group);
//   - uses KillMode=mixed: SIGTERM goes to the agent alone, which stops a
//     server's workers itself; whatever is left is killed after it;
//   - reloads with SIGHUP to the agent alone (`systemctl reload thinkpol`),
//     which reads the map file at once; a server's workers don't handle
//     SIGHUP. Under launchd: `launchctl kill HUP system/org.thinkpol.agent`;
//   - starts after network.target and systemd-resolved (if there), and
//     so stops before them, with the network still there to undo its
//     routes and resolver configuration against.
//
// A device's and a server's definitions differ in one thing: a device's
// sends the agent's stderr to its crash trace, agent.CrashTraceFile in
// the state directory, appended to (launchd's StandardErrorPath; systemd's
// StandardError=append:, never truncate:, which would empty it before the
// agent reads the previous run's trace). systemd older than 240 doesn't
// know append: and ignores the line, so the agent's stderr is the journal
// there and no trace is kept. The agent reads the file at each start,
// makes it root's 0600 and empties it once the node has the trace, and
// logs only to its ring there (package agent), so the file holds the
// last run's crash, nothing more (PRD S2's device exception). A server's
// sets no stderr: launchd's goes nowhere on disk, systemd's to the
// journal (RESIDUAL-RISKS.md RR40). Neither sets stdout (StandardOutPath,
// StandardOutput): the agent writes nothing there. Install picks the
// definition by the mode the node will run in ([Installer].Ready,
// agent.ServiceMode: config.json's mode when it is there, tunnel and
// network a device's, else the node file's; with none, device, the
// default), and a definition of the other mode isn't taken for one
// changed by hand, so a node whose mode changed is installed anew without
// a warning. A node without a config.json whose node file sets no mode
// is installed as a device
// only while its map shows it as one: one the map makes a server (a
// server whose node file lacks "mode": "server", say after an upgrade
// from when the map's kind picked the mode) or doesn't hold yet gets a
// server's definition, with a warning to set the server's mode or to
// install again once a map includes it: a server must never keep a
// trace, and a device installed so only lacks one. Should a server run
// under a device's definition all the same (its node file changed
// since), its agent detaches from the file and removes it (package
// agent).
//
// A device's install makes the file anew before it starts the service,
// root's and 0600 (agent.CreateCrashTrace: whatever was at the path
// removed first, created exclusively, not through a symlink), so the
// manager opens it as it is instead of creating it with its own mode,
// which another user could open in the moment before the agent fixes it;
// a trace left from before the install is gone with it. A server's
// install removes the file, after the installed service is stopped, so an
// agent crashing on the way out doesn't leave one behind.
//
// # Connect-on-boot and drop-ins
//
// Connect-on-boot is no longer the definition's: a member of the group
// sets it through the local API (`thinkpol connect-on-boot on|off`, no
// root), the service stores it in the device file, and the definition
// never changes. `thinkpol service connect-on-boot` and `service install
// -connect-on-boot` are refused with a message naming the new command.
//
// systemd drop-ins for the unit (thinkpol.service.d/*.conf, and every
// service's service.d/*.conf) are unsupported, since one can set
// THINKPOL_* variables behind the node file's back
// (docs/design/configuration.md "File formats"). Install neither reads
// nor removes them; [HostDropIns] lists those on systemd's whole system
// unit search path, in its order (systemd.unit(5): system.control,
// transient, the generators' directories, /etc, system.attached, /run,
// /usr/local/lib, /usr/lib, /lib; a directory reached twice through a
// link once), for `thinkpol diag`. `systemctl set-property` writes one
// under /etc/systemd/system.control.
//
// # What uninstall leaves
//
// Nothing of the service but its group. It stops the service, disabled
// (systemctl disable --now; launchd's bootout), and waits for the agent to
// exit (which takes its data plane down: TUN, routes, leak guard, the
// resolver configuration), then takes the host's agent lock: while an
// agent still holds it (one run by hand, one the stop didn't end)
// uninstall refuses before it touches a lock or a record, since removing
// them would let the next agent lock a fresh inode beside the running one.
// Holding the lock, it undoes what a crashed agent left, as the agent's
// own next start would, since there is no next start once the binary is
// gone (agent.Platform.ClearHost): a device's (the start-time cleanup
// without a connect: the route table's routes and leak guard, the
// overlay's routes, the resolver configuration, a missing resolv.conf
// being nothing to put back) and a server's (the supervisor's start-time
// cleanup, supervisor.ClearLeftovers: the spaces' veths and the routes its
// configurator recorded, the root's forwarding it turned on and recorded
// in forwarding.json, put back where it still holds what it wrote, then
// its nftables tables, which stay while that forwarding can't be turned
// off). A stop that timed out leaves them too. It says what the server's
// cleanup undid.
//
// A cleanup that fails stops uninstall there, saying what failed and what
// is left: the service stopped and disabled (launchd's booted out, but
// loaded again from its plist at the next boot), its definition and
// binary on disk, so the binary is there to try again. Some failures come
// back on every try: on macOS, a resolver backup record the cleanup can't
// read (readBackup rejects it), which only a hand can fix. -force goes on
// past the failure, reporting it as left on the host, and removes the
// service as below.
//
// Then it removes the definition (systemd forgets the unit), the binary,
// and in the agent's runtime directories (its lock's directory, the local
// API's) the locks, the boot's connect record and stale sockets, then the
// directories left empty, and the device's crash trace: the service whose
// stderr it was is gone. It removes agent.lock while it holds it: the
// service can't start an agent in between (systemd's is disabled and
// stopped, launchd's booted out), and one started by hand afterwards makes
// a fresh lock with nothing to share. Anything else there is reported and
// left: on macOS a crashed run's route or pf records; on a server, a
// forwarding.json whose forwarding couldn't be put back. A crashed
// server's per-space cgroup directories under /sys/fs/cgroup/thinkpol/
// stay too: empty once their workers are gone, and gone at the next boot
// (cgroupfs isn't on disk). The group stays:
// it may be older than the service, or someone's group for other reasons;
// remove it by hand if nothing uses it. So does the node's state
// directory, its keys and map.
//
// # Where it is proven
//
// The lab runs a device under systemd (lab TestServiceUnderSystemd):
// install, a reinstall over the running connected agent, a crash
// restarted and back as the member left it, a Go crash (SIGQUIT) whose
// trace the restarted agent shows (root's diag, the group's status) with
// the file root's 0600 and emptied, connect-on-boot set by a
// member of the group (not root) off, on and off again across reboots, a
// drop-in shown by diag, uninstall right after a crash (the restart held off)
// leaving nothing, before and after a reboot; and a server under systemd
// (lab TestServiceUninstallAfterAServerCrash): killed while it serves a
// space's egress, uninstalled at once, leaving none of its supervisor's
// forwarding, tables, veths or routes. The device's lab test also
// updates the running, connected agent with `service update`: to another
// version (back connected and running it, the replaced binary kept as
// the previous), to a
// build whose agent never starts (rolled back, connected again, the
// previous unchanged), and back with -rollback (nothing but the lock
// left). Killed runs are tested here, stopped after each step that
// changes the disk. launchd is tested as files
// and with a fake launchctl here (plutil reads a device's plist, its
// StandardErrorPath included); the install, reboot and uninstall on a
// Mac are the owner's device steps (TP-046's checklist), and a crash's
// trace under launchd is TP-141's (its Notes).
package service
