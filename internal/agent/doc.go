// Package agent is the node agent, on servers and devices alike: it
// follows its space's maps and applies each, runs the data plane, and
// hands `thinkpol up` what runs the node next to the local API (package
// localapi). Server-only parts live in agent/supervisor and agent/worker;
// installing it as the host's service is agent/service's.
//
// # What binds what
//
// The rules are package domain's, and what a node is asked for package usecases'. Neither
// knows a package that touches the host: agent.go binds their ports, and the data plane's,
// to the adapters. adapters/engine runs the data plane ([dataplane.Engine], one Apply per
// map), adapters/host has the machine's routes, firewall, interfaces and resolvers, and
// adapters/servers a server's supervisor.
//
// What differs per OS is chosen by the composition root (cmd/thinkpol) and handed over as a
// [Platform]: its [WorkerHost] is what any data plane needs of its network namespace, the
// rest a device's, which a server's worker never gets, and what is host-wide.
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
// walks the struct against the flags. A transport, ingress, relay
// and egress are listed by their key in the file or by the list flags -transports and
// -allow, which replace the file's list; only those grant, so a
// sub-key flag of an entry neither lists is refused.
//
// The file is strict (decodeConfigFile): keys
// match exactly (encoding/json alone ignores case), and an unknown key, a
// key twice, a null (leave the key out for the default), a wrong type or a
// bad value, invalid JSON, an empty file, both of mode and isolation, neither of them,
// and a key that says nothing on a node that runs closed off (defaults,
// fail_closed_after_crash) are each refused, naming
// the key's path. So is what can't start: no transport listed. A bad value is refused even when a flag overrides it: the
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
// (builtinConfig): mode tunnel with every transport, or with -isolation a node
// that runs closed off, which must still be given its transports.
// `config init` ([InitConfig]) resolves the same document under its few
// flags (-mode, -isolation, -allow, -transports: up's), and writes the result out whole, every key that has a
// default shown but those the space can have one for, so it never replaces a file or, on Unix, where it is linked
// into place, leaves a part of one. `config check` reads the file and the
// flags with up's own code, so the two refuse the same. What else reads the settings
// reads them the same way, with no flag given (readOwnerSettings): rollback's next start, the crash trace's device
// check, [PrepareService]. The check that a node with container isolation runs in one is the
// host's: up's supervisor makes it, and config check too ([CheckIsolation]).
//
// Each transport's options object is its plugin's: core checks the file
// down to it and passes it unread to the transport's Configure
// (transport.Transport), which validates its own keys; a refusal names
// transports.<name>.options.<key>. -transports.<name>.options takes a JSON
// object whose keys override the file's, key by key. The objects travel
// as [Config.TransportOptions] to every place the node builds its
// transports ([Transports]): a device's, the supervisor's, and a worker's.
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
// an in-memory [logring.Ring] of [LogRingSize] and mostly to stderr too, at the
// node's own level ([Config.LogLevel]: config.json's log_level or
// -log-level), never go-kernel's LOG_LEVEL. grpc's own log joins it
// (grpckit.SetGRPCLogger) instead of going to stderr. The agent writes it
// to no file: under a device's service stderr is the crash trace
// and the log goes only to the ring ([CrashTrace.LogOutput]), as it does
// under `up -service` whenever stderr is any other regular file, and always
// with isolation container: Docker keeps a container's stderr in a file, a
// terminal's too. There stderr has only the error `up` exits with, and a panic. Under
// systemd a server's stderr is the journal, which keeps the log on disk
// unless the journal is volatile, as the admin app makes it on a machine it
// sets up. The local API serves the whole ring to root only, since debug lines may
// quote the map.
//
// A device's crash trace is the one thing of its output on a disk: `up` first thing, before anything of the
// run writes to stderr, reads what the runs before left there ([TakeCrashTrace], package
// crashtrace) and drops it unless config.json says that the node doesn't run closed off, or
// the machine is in no space yet ([KeepsCrashTrace]): even of the start's own error a node
// without a config.json, or with one that `up` refuses, keeps none, and `thinkpol config
// check` says it. The node reports the last run ([Node.KeepLastRun]). Nothing is written on a clean
// stop ([CleanStop]) or by a kill. Status says that the last run crashed, or that its trace
// wasn't read; Diagnostics has the trace, or why, root's only, and with no agent to answer,
// root's diag reads the file itself ([DiagnoseHost]).
//
// A server's workers log at the node's level; only the node owner's space's worker output
// joins the node's log, line by line, prefixed with its space and sanitized ([Sanitize]),
// while a guest space's stays in its own ring in the supervisor.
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
// this host" (EX_TEMPFAIL, 75) and changes nothing, but that one in no
// space removes what is left of the space it was in. Its start-time
// cleanups (putting back a resolver configuration a crash left, clearing
// a crashed run's route table and overlay routes) would otherwise undo
// the running agent's.
//
// # Closed off or as the member's machine
//
// Without an isolation a node runs one space's engine in-process on its own TUN
// and sockets, its connection in the mode config.json starts with
// ("tunnel" or "lan"). With one it runs closed off: the supervisor and a worker per
// space, each running the same data plane with the supervisor's shared listeners
// as its inbound. That needs Linux, and on macOS and Windows the node refuses to
// start so.
//
// How it runs is the node's own, never the map's: config.json's "isolation", or
// -isolation over it. A node that starts removed from its space runs the same way,
// and no newer map changes it.
//
// What a map makes of the node, one it doesn't fit included, is package domain's to say.
// While the node is out of its map, the agent runs no listener, link, relay or egress,
// follows the space's maps, and answers on the local API. A mismatch shows in Status
// (IsolationMismatch, health problem isolation_mismatch), and the log says what to change
// in config.json.
//
// Failing closed costs this: a member's machine that crashed while connected and
// comes back on a map that asks what needs a closed off node keeps what the crashed
// run left (its kill switch, its resolver configuration and the route table's rules) until
// a map says otherwise. `thinkpol rollback` ([Rollback]) or
// `thinkpol service uninstall` clears the host ([Platform.ClearHost]) while no agent
// runs. `thinkpol disconnect` and
// `thinkpol kill-switch off` in that state clear none of it: the
// disconnect reports success (the connection down, as asked, the host
// left alone); a kill switch toggle is stored and refused as not applied
// ([domain.KillSwitchNotEnforcedError], `not_applied`).
//
// The host of a node that runs closed off is its own, so what a run without an
// isolation left there is cleared at start, mismatch or not.
//
// What config.json allows of a map ([domain.Allowed]) cuts every section before anything reads
// it, in the supervisor, in a worker and in a node that isn't closed
// off. What was cut is worked out each time, never stored: Status.Rejected (health
// problems transport_not_allowed and switch_not_allowed) and the log name it.
//
// # Taking a new map
//
// The map watcher checks the map file every 5 s ([Platform.MapPoll] in a lab)
// for a change (replaced, resized or touched), and reads it at once on
// SIGHUP; what it reads goes to the node latest-wins. The node takes it
// only through [netmap.Map.Next]: valid, signed by the space and newer
// than the map it has; otherwise it keeps running on the current one.
// The map is all a node takes: it never asks the admin app.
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
// # A device's connection
//
// Package domain has its states and what leads between them, package usecases what a
// member asks of it, [Status] shows it. A failed start is retried after [RetryAfter], but
// for the one a node begins with, which ends it.
//
// A server's engine runs in its space's worker, so its Status.DataPlane is
// what the worker answers when the status is read, in JSON, within a second. It
// is the worker's word: shown, and beyond a failed Apply nothing follows
// from it. A worker that gives none leaves DataPlane nil and
// Status.DataPlaneError saying so.
//
// [Node.Quit] clears a device's part of the host ([Platform.ClearHost]'s, in a mismatch
// too) and ends the node with [ErrQuit]. What can't be cleared keeps the node
// running: its process is what tries again.
//
// The service runs `up -service` ([Config.Service]), under which a device keeps its
// connect choice for the boot ([ports.ConnectRecord]: [ConnectRecordFile] next to
// the host's agent lock, stamped with the boot session). The first start of a boot, and one after a
// quit, which leaves no record, goes by connect-on-boot (off unless the member, or
// the owner's default, turns it on), a later one by the record: a crash and the service's
// restart neither drop a connected member (whose traffic would go direct)
// nor undo their disconnect or rollback. Each Connect, Disconnect and [Rollback] is
// recorded before it is acted on, and a Connect that fails, leaving the device down,
// records it down again. -service needs the local API, without which nothing
// could change the choice (Validate refuses it). Run by hand, without it,
// -connect decides every start and nothing is recorded.
//
// A split tunnel, an exit and the member's rules for addresses go to the engine at once
// ([dataplane.Engine.SetRules]); an entry node's transports as an Apply
// of the section without what the member ruled out (domain.TransportChoices), whose
// failure is retried as a map's is and not returned. For another mode a data plane that is
// up goes down and comes back, as nothing of it is built to change mode, with the kill
// switch put in place first. Status says the preset is enforced
// (RulesEnforced) only while the engine's router enforces that preset
// ([dataplane.RuleStatus.SplitTunnel]). When laying it out fails, the engine keeps
// it all the same, its next Apply lays it out again, and the failure is told by where it
// left the router. Before the router took it, the router keeps the preset
// it had ([ProblemSplitTunnelNotEnforced], [domain.ErrSplitTunnelNotEnforced]). After (an exit
// node's device, or the OS routing table), it enforces the new one with the rest missing:
// enforced and incomplete ([ProblemSplitTunnelIncomplete], [domain.ErrSplitTunnelIncomplete]; a
// chain's exit without its device drops that chain's traffic).
//
// # Joining a space
//
// A device whose data directory holds no key, no trust and no map is in no space
// ([OutsideSpace]), and `up` runs a [Newcomer] in place of a [Node]: the host's
// agent lock and the local API, and nothing else until there is a link. No timer
// runs, and no route or resolver is touched. The kill switch that the member turned on
// holds ([usecases.JoinCommands.FollowKillSwitch]). It needs no config.json; one that is there says how the machine will run, and a server's
// can't join by a link.
//
// Join writes the join record (link and fresh keys) and returns; from there the
// service does the work, whoever watches. It asks at the link's server, or home
// computer, over the link's transport ([dataplane.AskToJoin]) and stays connected until
// the answer is final, by the physical network, for which macOS holds routes meanwhile
// to every address it learns; how long, and
// after which refusals it gives up, is package domain's ("Joining"). Approved,
// it opens a tunnel to that server and to nothing else, with no
// exit and no names, and fetches the map through it ([blobs.Service.FirstMap]). The
// map is taken only if the link's key signed it and it has this machine's section.
// While it goes on it says what the last try failed with ([domain.JoinFailure]) and when: nobody
// answered, or the map doesn't come though the link is up. A joining that is stopped, or
// replaced by another link, takes its request back; a service that ends doesn't. After a stop its
// keys are kept for the same link.
// Then the files of a node are written: config.json if there was none (mode tunnel,
// or lan if the tunnel wasn't asked for or the section doesn't give it), the member's first choices, the connect record, and
// what makes the machine a node, the map last. The newcomer's adapter returns
// [ErrRestart], and `up` goes on as at any start, from the files.
//
// The map decides which it is. A start without one, but with a join record, goes on
// joining with the same keys, and so shows the same code, whatever was saved
// besides; a start with one is a node's, and removes the record if it is still
// there. So a crash between any two writes ends as waiting or as joined.
//
// The computer that a space begins on has no link: its admin sits at it. The admin app
// has it make its keys ([usecases.JoinCommands.MakeKeys]), which wait in the join record, over
// restarts, for the map that names them ([usecases.JoinCommands.HandInFirstMap]). Then it is saved as a
// machine that a link let in, by the same steps. A link and such keys replace each other.
//
// # Several spaces
//
// A device may be in several spaces, of which it runs one, the active one, or none. The
// others are files ([folder.Folder.Others]): nothing of them runs, asks or watches.
//
// Whatever changes the active space writes what the member asked for, ends what runs with
// [ErrRestart], and leaves the rest to the next start, whose first step [PutInPlace] is:
//
//   - a link accepted in a space: the join record. The start puts the space aside and
//     joins as above, in no space. It has the others in its status, and each may be
//     activated, which gives the joining up.
//   - a switch ([usecases.SpaceCommands.Activate]): the space's id in the file active, once
//     its files were read as a start reads them, for one that can't start leaves a phone with
//     a VPN and nobody behind it. The start puts that space in the place of the one there.
//   - a space that begins here: that space, complete, beside the others, then active.
//
// So a crash at any moment is one before the request, or a start that another start goes
// on from. A start that can't put a space in place goes on in the one it has.
//
// The end is a stop, not a [Node.Quit]: the kill switch stays in place until the next node
// or [Newcomer] takes it over, and the next node connects if this one was connected. What
// the old space's defaults turned on is made the member's choice first, for no other space
// knows of it. The member's choices for the device go along; those for a space stay in it
// ([folder.Choices]).
//
// # Leaving it
//
// [Node.Leave] quits, as above, and just before the node ends it renames the space
// directory to left/ ([folder.Folder.Leave]). The node ends with [ErrRestart], and its process
// goes on as at any start, which now finds no space. Every start in no space first removes what
// left/ still has, the space's lists, and what the member chose for the device unless other
// spaces are left, left/ itself last. So a crash
// before the rename leaves the machine in the space, disconnected and with the kill
// switch off, and one after it leaves it in none. config.json stays: nothing in it is the
// space's, and the next space is joined with it. So do the plugins, and the other spaces.
// Of those only the files go when one is left ([usecases.SpaceCommands.Leave]): nothing stops.
//
// Nobody is told, and no server is needed. A node that can't start again from no space
// (its map is elsewhere, or it runs without a config.json) refuses before it changes anything.
//
// # A node's files
//
// Package folder keeps them and says what each is and why nobody else may write one.
// [LoadState] checks them for a start. A space's private keys found there stop the node;
// anything else unexpected is reported and not used. On Windows the places are in one
// directory, %ProgramData%\thinkpol, with run\ for the locks and the connect
// record, and `thinkpol prepare` puts the key, space.pub and the map there
// ([InstallSpace]): a file copied by hand would be its user's own, which the
// node refuses.
//
// `thinkpol up` reads and watches the map, and a node won't start without a valid
// one: whoever provisions the node puts the first there, or the machine gets it as it
// joins (above), and the node replaces it with the newer ones its peers hand over.
//
// A server's workers get their keys, map and seeds from the supervisor over their
// sockets, since they can't read the files; what they fetch stays in their memory.
package agent
