// Package agent is the node agent, on servers and devices alike: it
// follows its space's maps and applies each, runs the data plane, and
// hands `thinkpol up` what runs the node next to the local API (package
// localapi). Server-only parts live in agent/supervisor and agent/worker;
// installing it as the host's service is agent/service's. Not yet:
// updating itself (TP-044).
//
// # Engine and agent
//
// The engine ([dataplane.Engine]) is in-process wiring configured by one
// Apply per map, and owns the ports it drives (package dataplane says
// which, and why it imports none of the host adapters). Everything around
// it is the agent's: watching for maps and applying each, building the
// transport registry ([Transports], whose sockets carry the host's
// marking), opening, serving and closing the listeners, and adapting
// netcfg, routetable and dns to the engine's ports, adding what only an
// adapter means, such as the resolver's direct upstreams, which the route
// table keeps reachable.
//
// The node's host adapters are chosen and wired per OS by the composition
// root (cmd/thinkpol) and handed over as a [Platform]. Its [Host] is what
// one data plane needs, in two parts: a [WorkerHost], what any data plane
// needs of its network namespace (a configurator per owner, the TUN, the
// transport registry, the blob services' network), and a [DeviceHost],
// what only a device's uses, which a server's worker never gets: the
// route table with the host's leak guard (package firewall's adapter for
// routetable's Guard port; routetable never imports firewall), clearing
// what a crashed run left, and the OS's resolvers and their
// configuration. The Platform adds what is host-wide: the host's agent
// lock and putting back a resolver configuration a crashed run left. Some
// of them are this package's own functions ([HostLock], [Transports]).
// The agent only sequences them.
//
// [Prepare] reads and checks what the node runs from, touching nothing on
// the host; [Node.Adapters] then returns the node's adapters (the map
// watcher and the node), which `thinkpol up` runs with the local API's
// under go-kernel's app.RunWith.
//
// # Configuration and logs
//
// `thinkpol up` uses go-kernel's config, app and observability (and the
// local API, grpckit and ddd). A node reads no setting from the environment.
// What says where its files are and how it is run (-config, -data, -cache,
// -map, -api-socket, -api-group, -service, -connect) comes from flags alone,
// the tagged fields of [Config] over [DefaultConfig]; every other setting from a
// flag, then config.json, then the built-in default ([ApplySettings]). The
// result is validated once ([Config.Validate]). app.RunWith runs the
// adapters with the agent's logger; a first SIGINT or SIGTERM shuts the node
// down, a second one force-quits a hung shutdown.
//
// [ConfigFile] (docs/design/configuration.md "config.json") is the
// node owner's settings: one JSON object, root's, 0600, written by
// hand, by provisioning or by `thinkpol config init`; the agent writes one only as it joins a space and finds none. Its keys, sections, types,
// bounds, defaults and flags come from one tagged struct, [FileConfig]:
// walking its tags lists every key (configKeys), applies the defaults,
// reads the file, and generates each key's flag, its path in kebab-case
// (-transports.reality.redial.min-wait), so the three can't drift; a test
// walks the struct against the flags. A transport or a server role is
// listed by its key in the file or by the list flags -transports and
// -server.roles, which replace the file's list; only those grant, so a
// sub-key flag of an entry neither lists is refused.
//
// The file is strict (decodeConfigFile): keys
// match exactly (encoding/json alone ignores case), and an unknown key, a
// key twice, a null (leave the key out for the default), a wrong type or a
// bad value, invalid JSON, an empty file and a section of the other mode
// (server in tunnel or lan, device in server) are each refused, naming
// the key's path. So is what can't start: no transport listed, a server
// with no role. A bad value is refused even when a flag overrides it: the
// file is the node owner's, and a mistake in it is never passed over. So is a file that isn't the service's user's
// (root's) or that others may read, the message saying what to chmod or
// chown. Each stops `up` with a [*ConfigError], which the CLI exits with
// as EX_CONFIG (78), as it does for a bad flag value, and for a device
// that would start disconnected without the local API. The file is read
// once, at start: a change takes effect at the next one.
//
// Without a config.json `up` doesn't start (78), and says what to run.
// With -no-config, refused beside a file, it runs on the flags over the
// built-in defaults, resolved from a document of them by the same code
// (builtinConfig): a tunnel device with both transports, or with -mode
// server a server, which must still be given its roles and transports.
// `config init` ([InitConfig]) resolves the same document under its few
// flags (-mode, -roles, -transports, -isolation: up's, two of them under
// shorter names), and writes the result out whole, every key that has a
// default shown, so it never replaces a file or, on Unix, where it is linked
// into place, leaves a part of one. `config check` reads the file and the
// flags with up's own code, so the two refuse the same. What else reads the settings
// reads them the same way, with no flag given (readOwnerSettings): rollback's next start, the crash trace's device
// check, [PrepareService]. The check that a container's server runs in one is the
// host's: up's supervisor makes it, and config check too ([CheckIsolation]).
//
// Each transport's options object is its plugin's: core checks the file
// down to it and passes it unread to the transport's Configure
// (transport.Transport), which validates its own keys; a refusal names
// transports.<name>.options.<key>. -transports.<name>.options takes a JSON
// object whose keys override the file's, key by key. The objects travel
// as [Config.TransportOptions] to every place the node builds its
// transports ([Transports]: a device's, the supervisor's, and a worker's
// through [WorkerConfig]).
//
// A transport with a program (transports.<name>.program) is one the build
// doesn't know: a name among the options that isn't built in stands for it
// everywhere. The node runs the programs (package program), each as a user of
// its own, from before its data plane starts until after it ends. A device lets
// those users around the tunnel, by the route table and the firewall, and
// connects its own transports to them; a server's supervisor hands connections
// to its worker.
//
// The lab's switches (THINKPOL_LAB_*, lab/README.md
// "Environment") are no settings and can't weaken a real node: only
// cmd/thinkpol's composition root reads one, and only with THINKPOL_LAB=1
// beside it; no service definition sets a variable, and a worker starts
// with an empty environment. Each changes a period
// (how often the map file is checked, [Platform.MapPoll]: SIGHUP and
// every check on a map stay as they are), never what is verified, allowed
// or refused.
//
// The agent's log ([NewLogs]) is observability's text logger, writing to
// stderr and to an in-memory [logring.Ring] of [LogRingSize], at the
// node's own level ([Config.LogLevel]: config.json's log_level or
// -log-level), never go-kernel's LOG_LEVEL. grpc's own log joins it
// (grpckit.SetGRPCLogger) instead of going to stderr. The agent writes it
// to no file (PRD S2): under a device's service stderr is the crash trace
// and the log goes only to the ring ([CrashTrace.LogOutput]), as it does
// under `up -service` whenever stderr is any other regular file. Under
// systemd a server's stderr is the journal, which keeps the log on disk
// unless the journal is volatile: nothing sets that yet (provisioning
// will, TP-038; RESIDUAL-RISKS.md RR40). The local API serves the ring to
// root only, since debug lines may quote the map.
//
// A device's crash trace is PRD S2's one exception: under a device's
// service, stderr is [CrashTraceFile] in the data directory, which the
// service manager opens for each run, appending (package service, "The
// definitions"). `up` first thing, before anything of the run writes to
// stderr, makes the file root's and 0600 whatever the manager created it
// with (service install creates it so; a wider one is fixed and said in
// the log), and reads what the runs before left there ([TakeCrashTrace]:
// the head, up to [CrashTraceLimit], as valid UTF-8, cut at a character),
// cutting the file to that head. The node empties it only once it has the
// trace ([Node.KeepLastRun], [CrashTrace.Release]): a start that fails
// before that adds its error after the trace, and the next start reads
// both, so a crash followed by failing starts isn't lost; the file stays
// bounded by its head and one run's output. A file with another link isn't
// read: it is emptied and removed, and the run's stderr goes to the null
// device ([CrashTrace.Detach]); so does it, without writing to the file,
// when the file can't be fixed, cut or emptied, which stops the start.
// The agent's log goes only to the ring, so the file holds what the
// runtime writes there (a panic's trace, a fatal error's, SIGQUIT's
// goroutine dump) and the error `up` exits with: nothing on a clean stop
// (a signal's cancellation is no error, [CleanStop]), and nothing from a
// kill. Status says the last run crashed (Status.LastRunCrashed), or that
// its trace wasn't read (Status.LastRunUnreadable), and Diagnostics has
// the trace, or why, root's only. With no agent to answer, root's diag
// reads the file itself ([DiagnoseHost]) as it is: the head as a start
// reads it, never fixed, cut or emptied, and not at all when it isn't a
// regular file with a single link. A server keeps no trace: right after
// reading the file, before anything else that can fail, `up` detaches
// stderr from it (emptied, removed, stderr to the null device) unless the
// node is known to be a device: its config.json says so (tunnel or
// network), whatever its map, or it is in no space yet, which only a device
// can be ([CrashTrace.KeepOnlyOnADevice]). A device
// mode given only by a flag or by -no-config isn't enough, and a node in a
// space whose config.json is missing, or one that can't be read as `up` reads
// it, keeps none, even of the start's own error: `thinkpol config check` says it. A
// server's start detaches the same way once the node is prepared
// ([Node.KeepLastRun]), warning that a device's definition runs it, and
// warns of a crash-trace it finds in its data directory otherwise. A
// device that detaches (a file it couldn't empty) makes the file anew,
// root's 0600, so its manager's next start doesn't create it with its
// own mode.
// A stderr that isn't the file (a terminal, the journal, a server's
// service) leaves it alone, and the log goes to stderr as ever. It survives a
// reboot, unlike the runtime directory (/run on Linux), so a crash just
// before one is still there, and the manager can open it before the agent
// has made any directory of its own. A server's workers log at the
// node's level; only the node owner's space's worker output joins the
// node's log, line by line, prefixed with its space and sanitized
// ([Sanitize]), while a guest space's stays in its own ring in the
// supervisor.
//
// # One agent per host
//
// A node agent changes host-wide state outside any namespace (routes, the
// resolver configuration), so one runs per host. Before [Node.Adapters]
// hands anything over, before anything of the node or its local API
// touches the host, it takes the host's agent lock ([HostLock]): an
// exclusive lock on /run/thinkpol/agent.lock on Linux,
// /private/var/db/thinkpol/agent.lock on macOS and
// %ProgramData%\thinkpol\run\agent.lock on Windows, next to netcfg's locks,
// close-on-exec so no worker inherits it, and released when the node
// stops or the process dies. Its directory is opened through
// [trusteddir], so no one can rename it away from under a running agent
// and have the next one lock a fresh file (trusteddir says why every
// directory on the way counts, and why that rules out macOS's /var/run).
//
// A second `thinkpol up` exits with "another thinkpol agent is running on
// this host" (EX_TEMPFAIL, 75) and changes nothing. Its start-time
// cleanups (putting back a resolver configuration a crash left, clearing
// a crashed run's route table and overlay routes) would otherwise undo
// the running agent's.
//
// # Device and server
//
// Device mode ([ModeDevice]) runs one space's engine in-process on the
// node's own TUN and sockets ([RunDataPlane]). Server mode ([ModeServer])
// runs the supervisor and a worker per space, each running the same data
// plane with the supervisor's shared listeners as its inbound; it needs
// Linux, and on macOS and Windows the node refuses to start in it. Windows
// refuses mode "tunnel" too, naming "lan": it has no leak guard yet.
//
// The mode is the node's own, never its kind in the map (PRD A4: a node
// starts with ingress and egress off): config.json's "mode", or -mode over
// it. Its "tunnel" and "lan" are device mode, its "server" server
// mode; any other value exits EX_CONFIG. A node that starts removed from
// its space runs in its mode all the same, and a newer map that changes
// its kind changes nothing of the mode.
//
// Device mode runs no server's section (kind server, an entry node or an exit node
// alike): it would open the map's public listeners, admit links and relay
// other nodes' packets. A node in device mode whose map makes it a server (a
// server whose config.json says a device's mode) is handled
// like a removed one: no listener, link, relay or egress, and the host's
// network left alone (no TUN, route, resolver configuration or firewall, not
// even a crashed run's clean-up: the box is a server's). The agent stays up
// following the space's maps, the local API answers, Status has ModeMismatch
// (health problem mode_mismatch), and the log says to set "mode": "server"
// in config.json and restart. A newer map that makes a running device a
// server stops its data plane the same way; one that makes it a device again
// starts it.
//
// Failing closed costs this: a device that crashed while connected and
// comes back on a map that makes it a server keeps what the crashed run
// left (its resolver configuration, the route table's rules, its kill
// switch) until a map makes it a device again, or `thinkpol rollback`
// ([Rollback]) or `thinkpol service uninstall` clears the host
// ([Platform.ClearHost]) while no agent runs. `thinkpol disconnect` and
// `thinkpol kill-switch off` in that state clear none of it: the
// disconnect reports success (the connection down, as asked, the host
// left alone); a kill switch toggle is stored and refused as not applied
// ([KillSwitchNotEnforcedError], `not_applied`), as is one set while a
// node that waited removed from its space is then made a server: its
// status says not_applied from then on, whatever it enforced before. A
// mismatch is told to no subscriber: no event says it starts or ends
// (nothing subscribes in production yet), only Status and the log.
//
// Server mode runs no device's section either: a server whose map has no
// server part stops its workers and idles with the same problem. Its host is
// its own, so what a device run left there is cleared at start all the same.
//
// config.json also caps what a map can ask within the mode
// (docs/design/config-revision.md "Map against config (D1)"): [Allowed] is its
// transports and roles, and its narrow cuts every section to them before
// anything reads it, in the supervisor, in a worker ([WorkerConfig]) and on a
// device. What it cut is worked out from the config and the map each time,
// never stored: Status.Rejected (health problems transport_not_allowed and
// role_not_allowed) and the log name it.
//
// # Taking a new map
//
// The map watcher checks the map file every 5 s ([Platform.MapPoll] in a lab)
// for a change (replaced, resized or touched), and reads it at once on
// SIGHUP; what it reads goes to the node latest-wins. The node takes it
// only through [netmap.Map.Next]: valid, signed by the space and newer
// than the map it has; otherwise it keeps running on the current one.
// Device mode, server mode and a node waiting while removed all take maps
// through the same follower, so what a newer map means can't drift
// between them. The map is all a node takes: it never asks the admin app.
//
// A newer map that a peer handed over (package blobs, "Maps") takes the same
// way: mapWatcher.save checks it against the newest map known and replaces the
// file, and the watcher finds it. Never saved are a map that isn't the space's,
// one that isn't newer and one whose section this build can't read; one without
// a section for the node is. On a server the space's worker received it and
// passes it to the supervisor's process, which checks it again and saves it:
// what the space didn't sign ends the worker. A node that can't write the file
// logs it and keeps its map.
//
// A valid newer map without a section for the node means it was removed
// from the space. The data plane stops (on a server, the space's worker
// and listeners), the agent stays up and idle following the space's maps,
// and the data plane starts again when a later map includes the node. A
// node that finds itself removed when it starts (its map, valid, has no
// section for it) starts the same way, idle, rather than failing and being
// restarted over and over by its service manager.
//
// # A device's connection
//
// A device's connection is one state with its transitions (connection), the
// [Tunnel] its [Status] shows: stopped (down on purpose, still following the
// space's maps), starting, running, removed (meant to be up while its map has
// no section for the node) and retrying (meant to be up, but a start failed:
// it starts again after [RetryAfter], on a newer map, or on a Connect). A
// move its state can't make is refused, logged as a bug, and leaves it
// where it was. Running says nothing of whether a relay answers:
// [Status.Reach] does.
//
// [Node.Connect] and [Node.Disconnect] (the local API's) bring a device's
// data plane up and down while the service keeps running and following its
// space's maps. Connect starts it at once on the current map and returns
// once it is up, or with the step it failed at (a [*StartError]); out of
// its space, it comes up once a map includes the node again. -connect=false
// starts a device stopped, which then needs the
// local API to connect. A server serves its spaces whenever it runs and
// refuses both ([ErrServerMode]). Its tunnel reads starting until its
// first serve of the map has ended, then serving if at least one of the
// map's listeners serves (or it lists none), any other failed being
// retried ([Status.Retrying], health degraded); with every listener
// failed, or out of its space, it reads retrying
// or removed (health down). A listener serves once the worker of
// each space it may be routed to is routed to and knows it, or after the
// supervisor's StopTimeout, when a worker not routed to yet reads not
// ready (health down: worker_down). A later map shows its version once its
// serve has ended, served or retried, and the "map applied" log line
// comes once one has served every listener. A node, device or server,
// that isn't running (stopped, or its first start failed) reads
// stopped.
//
// A server's engine runs in its space's worker, so its Status.DataPlane is
// what the worker answers when the status is read, in JSON, within a second. It
// is the worker's word: shown, and beyond a failed Apply nothing follows
// from it. A worker that gives none leaves DataPlane nil and
// Status.DataPlaneError saying so.
//
// [Node.Quit] is a disconnect that also turns the member's kill switch off,
// clears a device's part of the host ([Platform.ClearHost]'s, in a mode mismatch
// too) and ends the node with [ErrQuit]. What can't be cleared keeps the node
// running: its process is what tries again.
//
// The service runs `up -service` ([Config.Service]). Connect-on-boot is the
// member's toggle in [PreferencesFile], set through the local
// API ([Node.SetConnectOnBoot]; PRD D5: off unless the member, or the
// owner's default, turns it on); it takes effect at the next boot. Under the service a device keeps its
// connect choice for the boot ([ConnectRecord]: [ConnectRecordFile] next to
// the host's agent lock, stamped with the boot session): the first start of
// a boot (no record, or one of an earlier boot) connects if connect-on-boot
// is on and records that; each Connect and Disconnect is recorded before it
// is acted on, and a Connect that fails, leaving the device down, records it
// down again; `thinkpol rollback` records it down too ([Rollback]). A later
// start in the same boot follows the record: a crash and the service's
// restart neither drop a connected member (whose traffic would go direct)
// nor undo their disconnect or rollback, whatever connect-on-boot says by
// then. A start reads the record under the host's agent lock
// ([Node.Adapters]), which rollback writes it under: a start whose process
// began while a rollback ran either is refused the lock or reads the
// rollback's record. -service needs the local API, without which nothing
// could change the choice (Validate refuses it). Run by hand, without it,
// -connect decides every start and nothing is recorded. A record that can't
// be written is logged and the node goes ahead; one that can't be read is
// logged and connect-on-boot decides.
//
// A split tunnel or an exit chosen through the local API
// ([Node.SetSplitTunnel], [Node.SetExit]) is taken by the goroutine that runs
// the data plane: it stores the choice in [PreferencesFile], hands it to the
// engine ([dataplane.Engine.SetRules]) at once, and only then has Status show
// it. A relay's transports ([Node.SetTransports]) go the same way, but as an Apply
// of the section without what the member ruled out (transportChoices), whose
// failure is retried as a map's is and not returned. Turning off the last relay
// that is on is a Disconnect instead. With no data plane running
// (the node waits for a section, or stopped) it is stored and shown, and
// the next start takes it (a stopped node says [ErrNotRunning], as a kill
// switch toggle does): every start takes the stored preset as
// [dataplane.EngineConfig.Rules]. A request the node never took (its
// caller gave up first) changes nothing, and a store that fails leaves
// the old preset everywhere. Status says the preset is enforced
// (RulesEnforced) only while the engine's router enforces that preset
// ([dataplane.RuleStatus.SplitTunnel]); while the data plane switches, it
// shows the new preset as soon as the router enforces it, as the OS
// routing table catches up. When laying it out fails, the engine keeps
// the preset all the same, and the failure is told by where it left the
// router. Failing before the router took it, the router keeps the preset
// it had: the stored one is shown as not enforced yet
// ([ProblemSplitTunnelNotEnforced]) and the caller gets
// [ErrSplitTunnelNotEnforced]. Failing after (an exit node's device, or the OS
// routing table, once the router's table changed), the router enforces
// the new preset with the rest missing: it is shown enforced and
// incomplete ([ProblemSplitTunnelIncomplete]; a chain's exit without its
// device drops that chain's traffic) and the caller gets
// [ErrSplitTunnelIncomplete]. Either way the data plane retries with its next
// Apply, which lays out the preset the engine kept.
//
// The member's rules for addresses ([Node.SetAddressRules]) go the same way. So
// does the route scope ([Node.SetRouteScope]: what `up` takes from config.json's
// mode, over which the member chooses), but a data plane that is up goes down
// and comes back for it, as nothing of it is built to change scope: the
// connection stays meant up, and the kill switch is put in place first,
// whatever its toggle, and is as meant again once the new one runs or failed to
// start. A failed start is retried in the new scope.
//
// What the member chose ([PreferencesFile], docs/design/configuration.md
// "preferences.pb") is written only by the service, atomically, when a member of
// the API group changes a choice. One the member hasn't made is config.json's
// device.defaults, else the built-in default ([DeviceSettings]).
//
// # The kill switch
//
// A device's kill switch ([KillSwitch], the host's: package firewall) is
// kept by the goroutine that runs the node, never by the route table: it
// outlives a disconnect, a stop and a crash. It is in place when the
// toggle is on (the member's, else config.json's default), and,
// the toggle off, with split tunnel "off" or "domestic-direct"
// while the connection is meant up (connecting, connected, retrying,
// removed), unless config.json opts out (device.fail_closed_after_crash): the
// crash posture, so a crash leaves it. Otherwise it is removed, and
// always on a device in mode lan
// ([DeviceSettings.RouteScope] [routetable.RouteScopeLAN]): there it
// would refuse everything outside the overlay, which the OS routes (another
// VPN), so the toggle is only kept. Its rules
// ([firewall.KillSwitchRules]) are the down shape (the endpoints the
// device's links can dial, none while removed, and with the local network allowed
// the subnets it sends direct ([rules.Local]'s LocalNetwork, and
// [firewall.LocalNetworkScoped]), but no DNS to them, an entry node there included (on
// Linux the links' sockets pass by their mark before the refusals; on
// macOS an entry node whose transport is on port 53 or 853 is spared), as
// the OS is back on its own resolvers, a router that forwards lookups in
// the clear; owner, 2026-11-12) or, while the data plane is up, the connected
// one: the TUN, and the direct destinations and upstreams the route
// table exempts (routetable.GuardFor of the last Want) on top, and with
// the local network allowed all of it, DNS included.
//
// When: at start, before connecting and before the resolver configuration a
// crash left is put back (a crashed or stopped run's rules are narrowed to
// the down shape, or removed if not meant); at every turn of the node's loop
// (a connect, a disconnect, a map, a preset, a retry); at every 10 s tick (a
// re-apply checks it is whole, and on Linux renews the direct destinations,
// which expire 30 s after the last one; an apply between ticks can push the
// next re-apply a tick later, so they are renewed, and a change from outside
// repaired, at most about 15 s apart, and a node loop stalled for about 15 s
// lets them expire; a lab node may shorten the tick,
// [DeviceHost.KillSwitchReapply], and the kill switch's keeper sets the
// expiry to three ticks, 30 s by default); and when a member changes a
// toggle ([Node.SetKillSwitch], [Node.SetAllowLocalNetwork]), which return once it
// was acted on, with a [KillSwitchNotEnforcedError] if the kill switch is
// then not as meant (the toggle stays), or [ErrNotRunning] from a stopped
// node (stored for its next start). A connect, a disconnect and a split
// tunnel ([Node.Connect], [Node.Disconnect], [Node.SetSplitTunnel]) also
// return only once the kill switch followed them, so the Status a caller
// reads then (and the CLI prints) is the kill switch after the change, a
// failed apply or remove included; their error doesn't say it. A stop is no
// deliberate disconnect: the node returning leaves the down shape in place
// if it was meant up or the toggle is on, as a crash would, and warns so
// ([KillSwitchStopNote]) whenever rules are in place, an apply that put them
// there but failed ([firewall.ErrKillSwitchInPlace]) included. Only a
// deliberate disconnect with the toggle off (or no crash posture), a start
// that comes up so, `rollback` ([Rollback]) or `service uninstall`
// ([Platform.ClearHost]) removes it. A disconnect is recorded for the boot
// before the node hears of it ([Node.Disconnect]), so one sent while a slow
// first start hangs, and waited on until it fails, is honoured by the next
// start; one whose caller gives up while the node runs puts the node's own
// choice back. A start that fails at once serves the local API for
// milliseconds, so there the way out is `sudo thinkpol rollback`
// ([Rollback]: under the host lock, the boot's connect choice recorded down,
// so the service's next start comes up disconnected, then the agent's
// start-time cleanup, the kill switch with it; the member choosing no tunnel
// over failing closed) or `service uninstall`. A mode mismatch leaves a
// previous run's kill switch alone (above); until the node applies it, the
// status says it isn't applied yet (`not_applied`, which the health leaves
// to the start). A failure is logged, retried at the next turn or within 10
// s (a pf skip or flush on macOS, [firewall.ErrKillSwitchOverridden], with the same
// rules asked, only at the first turn at least half that period after the
// attempt, at worst about 15 s later; the stop and a toggle apply at once),
// and in the status ([KillSwitchStatus], health `kill_switch_not_enforced`,
// or `kill_switch_unsupported` where the OS can't hold it); it never fails a
// connect. A server has none, and removes at its start what a device run on
// the host left: it would refuse the server's traffic.
//
// # P2P links
//
// p2pLinks binds the p2p transport's ports to their adapters: a socket; who can tell it
// its address (the space's servers, else the map's STUN servers); who takes its
// question to the far end (package blobs while a path to it is up, else package
// meeting at the map's Nostr relays); the network's gateway; what it remembers (P2PFile, a
// worker's by its supervisor); and leave to send to the addresses it learned. On a
// server the supervisor gives leave. A device checks them by the same rules (package
// learned) and binds the socket to the physical network, as it does the links' (package
// routetable, "The links' sockets"). On Linux the kill switch and the routes know the socket by
// the links' mark, on Windows by the program; on macOS the runner first puts a scoped
// route and the kill switch's rule in place for each address, and leave waits for them.
// With the kill switch on and local network off the router isn't asked for a port.
//
// The far end is a server or another device. A device whose map lets a peer in over
// p2p listens on its overlay addresses for that one question (package blobs), and
// answers with a socket held as tightly as the one it dials with. To another device
// the link is there only while there is traffic (package path, "Links on
// demand"), and nothing is sent to keep its last way open.
//
// The STUN servers and Nostr relays are reached by the physical network too, and only at the
// addresses the map has; a node without a p2p link has none. A device turns to them
// when it dials and has no tunnel, but looks for no other device at the meeting place:
// none listens there. A server listens at the meeting place while a peer that
// may open a p2p link to it is missing (p2pPlan.missing), and a minute longer.
//
// A p2p link's socket may send to the addresses of the device's own networks too, since two in
// one house meet there, but not to the device itself or a broadcast address
// (RESIDUAL-RISKS.md RR105). A server refuses its own networks' addresses.
//
// A neighbour with nothing but a p2p link that is down doesn't count against
// the node's health: its traffic has another path. One that may sleep is in the status
// only while a link to it is up.
//
// # Events
//
// What happens to a node is told as typed events ([Event]) to whoever
// subscribes ([Node.Subscribe]), each once the node's status shows it, on
// the goroutine that runs the node: removed from the space and back in it,
// connected, DNS unprotected (`dns_not_protected`), and the route table not
// enforced (whether an Apply or a rule change failed to put the rules in
// place or the route table failed to put them back on its own). Each is an
// edge: a problem is told when the status starts showing it, not on every
// retry that fails again, and again only once the status said otherwise or
// the data plane went down.
//
// # Joining a space
//
// A device whose data directory holds no key, no trust and no map is in no space
// ([OutsideSpace]), and `up` runs a [Newcomer] in place of a [Node]: the host's
// agent lock and the local API, and nothing else until there is a link. No timer
// runs, and no route, firewall rule or resolver is touched. It needs no
// config.json; one that is there says how the machine will run, and a server's
// can't join by a link.
//
// Join writes the link and fresh keys to [JoinFile] and returns; from there the
// service does the work, whoever watches. It asks at the link's server over the
// link's transport ([dataplane.AskToJoin]) and stays connected until the answer is
// final, by the physical network, for which macOS holds a route meanwhile. Approved,
// it opens a tunnel to that server and to nothing else, with no
// exit and no names, and fetches the map through it ([blobs.Service.FirstMap]). The
// map is taken only if the link's key signed it and it has this machine's section.
// Then the files of a node are written: config.json if there was none (mode tunnel,
// or network without the tunnel switch), the member's mode and, with the tunnel,
// kill switch over whatever is in it ([PreferencesFile]), the connect record, node.key, space.pub,
// and the map last. The newcomer's adapter returns [ErrJoined], and `up` goes on as
// at any start, from the files.
//
// The map decides which it is. A start without one, but with a JoinFile, goes on
// joining with the same keys, and so shows the same code, whatever was saved
// besides; a start with one is a node's, and removes the JoinFile if it is still
// there. So a crash between any two writes ends as waiting or as joined.
//
// A dead link can't be told from a wrong clock: a reality server answers both as
// its camouflage site, and udp says nothing to either ([JoinEnded]). A link past its
// end isn't tried, unless the server had the join request once (kept in the JoinFile): an
// approval may have come while the machine was off, and the old secret works for 7
// days after one.
//
// A device in a space refuses Join. Leaving is by hand: uninstall the service,
// which removes its binary too, delete the space directory, and install it again.
//
// # A node's files
//
// Of its own, a node keeps the four places of docs/design/configuration.md
// "Four places" on disk, and on macOS the records listed under "What else is on
// the host" (PRD S1). [LoadState] reads and checks them; the comment at
// [SpaceDir] says what each file is and why nobody else may write one. A space's
// private keys found there (space.key, recovery.key, link-secrets.json) stop the node; anything
// else unexpected is reported and not used. On Windows they are in one
// directory, %ProgramData%\thinkpol, with run\ for the locks and the connect
// record, and `thinkpol prepare` puts the key, space.pub and the map there
// ([InstallSpace]): a file copied by hand would be its user's own, which the
// node refuses.
//
// `thinkpol up` reads and watches the map, and a node won't start without a valid
// one: whoever provisions the node puts the first there, or the machine gets it as it
// joins (above), and the node replaces it with the newer ones its peers hand over.
//
// A server only reads its seeds: the lists of its space that provisioning put
// there, which the supervisor reads when it sends them to a worker (one sealed
// memfd each, kept nowhere else). What a worker fetches from peers stays in its
// memory, since a server uses no list itself and fetches the set again after a
// restart. A device caches the lists its rules use, with an index of their
// names, fetched from peers and pruned when the map stops naming them, because
// it needs them from the moment it starts, before any peer is reachable; the
// previous version of a list stays until its successor is verified. Either way
// the contents are public lists the map already names by hash, checked against
// the map whenever they are read.
//
// A server's workers get their keys and map from the supervisor over their
// sockets, since they can't read the files. The agent writes no pid or log
// file.
//
// # What else is on the host
//
// What else a node changes on the host, each owned so that a crashed run's
// is found and undone or taken over at the next start:
//
//   - Locks, recorded nowhere else: the agent's lock (above), netcfg's
//     owner locks and the local API's lock next to its socket. On Linux
//     they are under /run (/run/thinkpol, /run/thinkpol-api), a tmpfs; on
//     macOS, which has none, under /private/var/db (thinkpol,
//     thinkpol-api), on disk; on Windows under %ProgramData%\thinkpol\run.
//   - Under the service (-service), a device's connect choice for
//     the boot ([ConnectRecordFile], above), next to the agent's lock,
//     stamped with the boot session; `thinkpol rollback` writes it too.
//   - On macOS, records under /private/var/db/thinkpol: netcfg's route
//     records (netcfg/<owner>.routes, next to <owner>.lock), which list
//     the routes it added, the link endpoints' addresses among them, and
//     the leak guard's and the kill switch's pf enable references
//     (pf-guard.token, pf-killswitch.token). They outlive
//     a crash on purpose, and are stamped with the boot session, so a
//     record of an earlier boot owns nothing. A corrupt route record is
//     set aside by its owner at start, as <owner>.routes.corrupt-<boot
//     session>, and removed at its first start in a later boot; another
//     owner's is reported in place, never touched (its owner sets it
//     aside at its next start or, still running, rewrites it at its next
//     change). Health `route_records_corrupt` while a corrupt record is
//     seen and routes no record names are left.
//   - Routes and policy rules (package routetable and netcfg), and the
//     leak guard: an nftables table on Linux; a pf anchor and an enable
//     reference on macOS; filters of the Windows Filtering Platform, which
//     a restart clears too (package firewall).
//   - A device's kill switch: an nftables table on Linux; a pf anchor and
//     an enable reference (its record pf-killswitch.token, next to the
//     guard's) on macOS; filters of the Windows Filtering Platform
//     (package firewall). It outlives a crash and a stop on purpose
//     (above).
//   - The OS's resolver configuration (package dns): on Linux
//     systemd-resolved's link for the TUN, or /etc/resolv.conf rewritten
//     with the overlay resolver's addresses and the space's zone, the
//     original kept inside the file and put back when the device
//     disconnects or stops; on macOS overrides in configd's in-memory
//     store, the originals kept there; on Windows a name rule in the
//     registry, for every name, which a restart clears too. In mode
//     lan only a
//     resolver for the space's names: resolved's routing-only domain on
//     the TUN, the node's own service in configd's store, or on Windows a
//     name rule in the registry; nothing else is overridden, and no
//     dns_not_protected is raised.
//   - On Windows, wintun.dll beside the binary, which stays.
//   - On a server, the supervisor's nftables tables and the forwarding it
//     turned on, recorded in /run/thinkpol (package supervisor).
//
//archcheck:ports-only until its rules move to internal/agent/domain with TP-384 and TP-385, and its use cases with TP-404
//archcheck:ignore logic-imports-adapter until TP-386 its ports speak the supervisor's and the firewall's types
//archcheck:ignore port-bound-outside-root until TP-386 it makes the transports and what p2p needs itself
//archcheck:ignore logic-reaches-host until the space's folder gets an adapter with TP-385, plugins and the crash trace with TP-406; starting a worker is all system calls
package agent
