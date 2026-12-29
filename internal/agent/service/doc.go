// Package service installs the node agent as the host's service (PRD D2,
// D5): a systemd unit on Linux, a launchd daemon on macOS, a service on
// Windows (`thinkpol service install`, `uninstall`). It changes the host only
// through the [Installer]'s paths and its service manager's tools ([System]:
// [Systemd], [Launchd], [SCM]), so tests run it against a temporary root and a
// fake manager. What follows is every OS's; what Windows does otherwise is in
// "Windows".
//
// # What install does
//
// As root, and only once the host runs the manager (systemd: there is a
// /run/systemd/system; OpenRC, a container or WSL1 is refused before
// anything changes) and the node can run (its files read as
// `thinkpol up` would read them: without keys and a map the service would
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
// install refuses, before it writes a config.json, while an agent holds the
// host lock (one run by hand,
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
//   - puts the short command `tpol` beside it, a relative link to it. A `tpol`
//     that is anything else stays, there and at uninstall, and install says so;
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
//   - writes the start socket's definition beside it ("Quit and start");
//   - stops an installed service, its start socket first, checks the host
//     lock, and (re)starts both: `systemctl daemon-reload`, `enable` and
//     `restart`; `launchctl bootstrap`. launchd may refuse a bootstrap with EIO just after the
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
// follows the boot's recorded connect choice, unless they quit (package agent, "A device's
// connection"). A definition that isn't what install writes (edited by
// hand, by another version, or unreadable) is replaced with a warning.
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
// alone; if its install fails, the agent is looked at as it runs, and the
// node isn't back ([ErrNotBack]) only if it isn't.
//
// Before it installs anything, the replaced binary is made durable as
// PreviousPath: the run is recorded, an older PreviousPath moved aside
// (asidePath), the installed binary hard-linked as PreviousPath, the
// directory synced. Then the new binary's own `service install` runs
// with an empty -user, in a process group of its own and to its end even if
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
// installed one becoming the previous, so it toggles. Neither touches
// the node's files.
//
// # The definitions
//
// Both run `thinkpol up -service` and set nothing else, no flag and no
// variable: the node's settings are in its config.json (agent.ConfigFile),
// the member's, connect-on-boot among them, in its preferences.pb.
// -service has the device's connect-on-boot decide a
// boot's first start and one after a quit (off unless the member turns it on, PRD D5) and
// keep its connect choice for the boot, so any other start in the same boot (after a
// crash, a restart) comes back as the device was left, whatever
// connect-on-boot says (package agent, "A device's connection"). Both
// restart the agent unless a member quit, after [RestartAfterSeconds] seconds,
// without a limit (crash posture: docs/design/security.md "Kill switch"):
// systemd's Restart=always with StartLimitIntervalSec=0; launchd's KeepAlive
// (SuccessfulExit false) with ThrottleInterval. A stop waits [StopTimeoutSeconds] for the agent to
// take its data plane down (TimeoutStopSec, ExitTimeOut).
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
// the data directory, appended to (launchd's StandardErrorPath; systemd's
// StandardError=append:, never truncate:, which would empty it before the
// agent reads the previous run's trace). systemd older than 240 doesn't
// know append: and ignores the line, so the agent's stderr is the journal
// there and no trace is kept. The agent reads the file at each start,
// makes it root's 0600 and empties it once the node has the trace, and
// logs only to its ring there (package agent), so the file holds the
// last run's crash, nothing more (PRD S2's device exception). A server's
// sets no stderr: launchd's goes nowhere on disk, systemd's to the
// journal. Neither sets stdout (StandardOutPath,
// StandardOutput): the agent writes nothing there. Install picks the
// definition by the mode the node will run in ([Installer].Prepare,
// agent.PrepareService: config.json's mode, tunnel and lan a device's, a
// server's only with isolation supervisor: one isolated by its container is
// refused, since the host's service manager never runs it in one), and a
// definition of the other mode isn't taken for a changed one, so a node
// whose mode changed is installed anew without a warning. A node without a
// config.json is refused before anything changes, so an update or a
// rollback of its service, which runs an install, says so and leaves the
// running agent alone; given config init's flags ([Options].Config), the
// install first writes the file, once no agent runs by hand and the binary's
// directory is trusted; one that then fails in a later step (the group, the
// user) leaves it, as the node's owner asked for it. Should a server run under a device's
// definition all the same (its config.json changed since), its agent
// detaches from the file and removes it (package usecases).
//
// A device's install makes the file anew before it starts the service,
// root's and 0600 (crashtrace.Create: whatever was at the path
// removed first, created exclusively, not through a symlink), so the
// manager opens it as it is instead of creating it with its own mode,
// which another user could open in the moment before the agent fixes it;
// a trace left from before the install is gone with it. A machine that
// never ran thinkpol gets its data directory here, root's and 0700. A server's
// install removes the file, after the installed service is stopped, so an
// agent crashing on the way out doesn't leave one behind.
//
// # Quit and start
//
// A member's quit (agent.Node.Quit) ends the agent with exit status 0, the one
// after which the manager leaves the service down until the machine's next start
// or someone's. Every other clean stop is [ExitStopped], so an agent that a stray
// SIGTERM ends comes back. An install or an update starts a service that was quit.
// Whoever starts it, it connects as connect-on-boot says.
//
// Starting it takes no root for the members of [Group]. The manager holds a
// socket only they can open: a systemd socket unit, a launchd job of its own.
// Each connection runs the hidden `thinkpol service start-requested`, as root,
// which reads nothing from it, asks the manager to start the service, answers "ok"
// or why not, and ends ([RequestStart] is the other side). A service that runs is
// an "ok"; one that is just ending can be too, and then stays down: start it
// again. A server gets the socket as well. On Windows the group and each of its
// members have the right to start the service, not to stop it, and there is no
// socket. The members are those of the last install: somebody taken out of the group
// since then can still start the service, and nothing else. A member who starts
// it in the middle of an install can make that fail: install again.
//
// # Connect-on-boot and drop-ins
//
// Connect-on-boot is no longer the definition's: a member of the group
// sets it through the local API (`thinkpol connect-on-boot on|off`, no
// root), the service stores it in preferences.pb, and the definition
// never changes. `thinkpol service connect-on-boot` and `service install
// -connect-on-boot` are refused with a message naming the new command.
//
// systemd drop-ins for the unit (thinkpol.service.d/*.conf, and every
// service's service.d/*.conf) are unsupported, since one can replace the
// command line, and with it the settings config.json gives,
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
// (systemctl disable --now; launchd's bootout) and with its start socket gone, and waits for the agent to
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
// Then it removes the definitions (systemd forgets the units), the binary,
// the previous one, `tpol` and whatever else updates left beside them, and in the agent's runtime directories (its lock's directory, the local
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
// # Windows
//
// The service `thinkpol` runs as LocalSystem, starts with Windows (not
// delayed) and depends on BFE, Nsi and Tcpip. It is changed through sc.exe and
// net.exe, whose exit codes alone decide, and read through the service
// manager's API, since those tools answer in the machine's language. The
// definition install compares is that reading written as text.
//
// Stops. Windows starts a failed service again after [RestartAfterSeconds]
// seconds, for ever, and to it a service has failed when its process ends
// without having said it stopped. So the agent says so only after a shutdown
// or a stop meant to last, which install, update and uninstall ask for with a
// control of their own (controlStopForGood), which the service's rights leave
// to administrators. After any other stop its process
// just ends, and Windows starts it again: `sc.exe stop thinkpol` is a restart,
// and so is Windows stopping BFE, which stops what depends on it first. To
// keep the service stopped, disable it, then stop it. Windows can also count a
// stop with an error code as a failure (`sc.exe failureflag`), but only from
// the next boot on, so it isn't used.
//
// Files. The binaries are in %ProgramFiles%\thinkpol, wintun.dll beside them
// (package tun writes it). Only Administrators and SYSTEM can change the
// directory; every user can run what is in it, as a member runs `thinkpol
// status`. Windows won't replace or remove a program that runs but lets it be
// renamed, so where a rename or a removal is refused, what is in the way is
// moved to a name of its own (displacedPattern) first; an install removes those
// once the old agent has stopped, or the next one does. A run killed between
// the two renames leaves no installed binary: the running agent runs on, a
// start fails, and an update or a rollback says to run the previous binary's
// `service install`. Any install puts it right. An uninstall run by the
// installed binary leaves that one file and the directory to a PowerShell that
// waits for its end; what that can't remove goes at the next restart.
//
// `tpol` is a script, tpol.cmd. Install adds the directory to the machine's PATH
// (the registry's value, its type and other entries kept) and uninstall takes it
// out; a value that can't be read is left alone, with a warning.
//
// The update's lock is its journal opened shared with no one, a handle the
// binaries it runs inherit; every user can read the file, so one who holds it
// open keeps updates out. Those have a console of their own, so neither a
// Ctrl-C nor a closed window reaches them.
//
// A device's crash trace is the process's standard error: Windows gives a
// service none, so the agent opens the file itself ([RunByManager]). Install
// adds the user who runs it to the group: an administrator who answered
// another user's prompt names that user with -user. A second user of the machine
// gets in by another install, which restarts the service.
//
// The desktop app's setup (thinkpol-tray, windows/setup) installs the service and the
// app, with -app and the flags beside it, which are for the setup to give. It asks an
// administrator to run the thinkpol.exe that it has unpacked, and others may write to
// that folder. So every file that is installed, thinkpol.exe too, is checked as it was
// read, by the hashes on the command line ([App]), and thinkpol.exe's libraries come
// from System32 only. The app loads libraries from its folder,
// %ProgramFiles%\thinkpol\app, so an install removes there what its list doesn't
// name. One that breaks off leaves files of two versions, and the next puts them
// right. The machine's registry has the app for thinkpol:// links, at each login and
// among the installed apps, and the Start menu has it for every user.
//
// Install and uninstall end the app for every user who is signed in; an install's
// setup opens it again for its own. Uninstall also removes what the app keeps in the
// registry for each of them, and with -spaces the group and the state directory.
// Nobody sees what either prints when the app or the setup starts it, so -window has
// Windows show it ([Say]).
//
// # Where it is proven
//
// No test has run on Windows: there the owner's device steps are the proof
// (TP-331's Notes). Here a fake refuses what Windows refuses for a program that
// runs, and updates and rollbacks are killed before every rename, removal and
// tool they and the install they run make.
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
// forwarding, tables, veths or routes. A member's quit and start are lab
// TestKillSwitchUnderSystemd's "quit". The device's lab test also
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
//
//archcheck:ports-only it installs the host's service (DESIGN.md "Repository layout")
package service
