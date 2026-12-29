// Package localapi is the node agent's local service API
// (docs/design/desktop-client.md "The local API"): a gRPC service
// (proto/thinkpol/localapi/v1) on a Unix socket, or a named pipe on Windows,
// that the CLI and the tray app use to see and control the node running on the
// same machine. `thinkpol up` serves it as one of its app
// adapters ([Adapter]), next to the node's.
//
// # What it serves
//
//   - GetStatus, and WatchStatus as a stream: the node's mode and
//     tunnel, which of its entry nodes answer, its space and map
//     version, whether it was removed from the space, its health and
//     problems, its split tunnel and connect-on-boot (the JSON schema's
//     version is the CLI's, in its JSON only: "JSON" below); a running
//     data plane's TUN, MTU and IPv6 state (and why IPv6 is off), the last
//     Apply's failed step, its counters, its peers with the entry each one's
//     packets leave through, its neighbors and their links, its egresses,
//     and what the map held that the node skipped (on a server, as its
//     worker reports them); on a server, its workers, its uplink and its
//     public listeners.
//   - Connect and Disconnect, and Quit, which ends the service
//     ([usecases.DeviceCommands.Quit]).
//   - ActivateSpace: another of the machine's spaces, which the status lists, in
//     place of the active one.
//   - Refresh: how each link is now ([usecases.DeviceCommands.Refresh]).
//   - SetSplitTunnel, SetMode, SetExit, SetAddressRules and SetTransports:
//     what goes into the tunnel, and by what ([usecases.DeviceCommands.SetMode],
//     [usecases.DeviceCommands.SetAddressRules]).
//   - TailLogs: the agent's in-memory log, its last lines and then, if
//     asked, what follows; to the group without its details (below).
//   - Diagnose: a snapshot of what the node changed on the host and what
//     the host shows of it (below).
//   - HandInMap and WatchServers, for the admin app.
//   - Join, WatchJoin, StopJoin, ActivateSpace and Leave: the device's spaces
//     (internal/agent's doc.go, "Joining a space" to "Leaving it").
//
// Connect and Disconnect bring a device's data plane up and down while the
// service keeps running and keeps following its space's maps
// ([usecases.DeviceCommands.Connect]). Connect returns once the data plane is up, or
// the step its start failed at; a device connected while its OS may
// resolve names outside the node's resolver hears `dns_not_protected`.
// `thinkpol up -connect=false` starts a device disconnected; under the
// service the device's connect-on-boot decides a boot's first start and one after a Quit
// (SetConnectOnBoot sets it, from the next of these on; `thinkpol
// connect-on-boot on|off`, GetStatus shows it), and any other start
// in the same boot comes back as the last Connect or Disconnect left it
// ([agent.ConnectRecord]). A server
// serves its spaces whenever it runs: it reports its workers and public
// listeners and refuses Connect, Disconnect, Refresh, Quit, Join, ActivateSpace, Leave, SetSplitTunnel,
// SetMode, SetExit, SetAddressRules, SetApps, SetTransports, SetConnectOnBoot,
// SetKillSwitch and SetAllowLocalNetwork.
//
// SetKillSwitch and SetAllowLocalNetwork set a device's kill switch toggles
// (`thinkpol kill-switch on|off`, `thinkpol local-network on|off`), stored in
// its preferences, and return once the node acted on them: the kill
// switch put in place (applied anew, so a pf skip gone since is seen),
// changed or removed as the toggles and the crash posture say, or the
// attempt failed (Status.kill_switch says which:
// kill_switch_enforced false and the error's code; apply_failed also
// covers a kill switch in place that pf passes around on macOS, an
// interface it skips, which the agent's log names). A toggle kept while
// the kill switch is then not as meant is refused as
// kill_switch_not_enforced, with the reason, so no client takes it for done. A node
// that isn't running takes them at its next start, refused as
// not_running; a device that started on a map making it a server (mode
// mismatch) stores them and leaves the host alone, refused as
// kill_switch_not_enforced (not_applied). While the node routes the overlay
// alone a toggle is only stored, which is as meant. GetStatus shows the
// toggles and whether the kill switch is in place as meant.
//
// HandInMap takes a map the way one from another node comes
// ([agent.Node.HandInMap]): checked against the space's key, saved over the map
// file and picked up from there, on a device and a server alike. Whoever may
// control the node may call it, since only the space's signature makes a map.
// One of a space of the machine's that isn't active is refused as space_not_active; another
// space's, a damaged one or one this release can't read as map_refused; an older one, or another of the same version, as map_not_newer; the
// node's own is no refusal, so a caller may repeat itself.
//
// WatchServers streams what each server named says of itself
// ([agent.Node.WatchServers]): the map it runs, the sealed requests of the
// machines that wait there to join, and its telemetry records, sealed to the key in the
// map (package telemetry); with now set, also one with figures every 10 s. A new call
// gets every record a server still holds. It lasts until the caller goes. A server that
// can't be reached, or a device that is disconnected, is no error: the news comes
// when it can. More than two callers on one device take a server's two questions
// from each other (package blobs, "A server's news").
//
// # Where the socket is
//
// The socket is [agent.Config.APISocket] (-api-socket), by default
// [agent.DefaultAPISocket]: /run/thinkpol-api/api.sock on Linux, and on
// macOS /private/var/db/thinkpol-api/api.sock. Not under macOS's /var/run,
// which fails the parent check below (package trusteddir says why a
// directory others can write to can't be trusted), and beside netcfg's
// /private/var/db/thinkpol rather than in it: that one is 0700, so the
// group couldn't reach the socket. An empty socket path serves no API. On
// Windows it is a named pipe ("On Windows" below).
//
// # Who may do what
//
// The socket's directory is the first gate ([Listen]). The service creates
// it 0750, owned by its user (root) with the API's group, `thinkpol` by
// default (-api-group, a name or a gid), or 0700 if there is no such group,
// in which case the API is root's only and the service warns. The group is
// looked up in /etc/group, and on macOS also in Directory Services
// (dscl). The directory's parent must be root's (or the service user's)
// and writable by no one else. A real directory of the service's user left
// from an earlier run gets the right group and mode through its own
// descriptor; a symlink or another user's directory is refused. Anyone
// outside the group gets "permission denied" when they connect. The socket
// itself is 0660 with the group (0600 without one). A lock file next to it
// ([LockFile]) keeps two services from taking the socket over at once, and
// a socket left by a service that crashed is removed only when nothing
// answers on it.
//
// Every call then checks the caller again, by the credentials the kernel
// recorded at connect time (SO_PEERCRED and SO_PEERGROUPS on Linux,
// LOCAL_PEERCRED on macOS), against the call's level ([Policy]): root and
// the service's own user may do everything; members of the group see the
// status and the spaces, control the node (Connect, Disconnect, Refresh, Quit), join a space (Join,
// WatchJoin, StopJoin), switch to another and leave one, set the member's toggles
// (SetSplitTunnel, SetMode, SetExit, SetAddressRules, SetApps, SetTransports,
// SetConnectOnBoot, SetKillSwitch, SetAllowLocalNetwork), hand in a map,
// watch servers and take the diagnostics without their host parts and the
// log without its details: no debug lines, which may quote the map, no lines
// of a plugin's own, and in the others no address, no link and no host that
// Go's network errors name. A call not listed needs everything. On macOS the recorded groups are only those
// the caller's process got at login, and only the first 16 of those
// (LOCAL_PEERCRED's xucred), while the directory's gate asks Directory
// Services. So when a caller other than root or the service's user lacks
// the group in its recorded groups, [Policy.Membership] asks Directory
// Services too (`dsmemberutil checkmembership -u <uid> -g <gid>`, by
// numbers): a member added since login, or one whose `thinkpol` group is
// past the first 16, gets the group's rights. Each lookup is bounded by 3
// s, whoever waits for it, and runs one at a time; its answer is kept 10 s
// per uid and group (at most 64 answers), even when the caller that
// started it has left. A lookup that fails or times out, or an answer
// dsmemberutil doesn't word as expected, is not a member, and is kept 5 s
// (longer than a lookup may take) so that callers are refused at once
// while Directory Services is down. A root-only call isn't looked up: no
// group grants it.
// Linux needs none of this: SO_PEERGROUPS and the file system both use the
// process's groups.
//
// Removal from the group takes effect at the user's next login when the
// caller's session carries the group: both gates read the recorded groups
// first, on every OS. Only a caller whose session never carried it (macOS,
// found through Directory Services) loses control within the 10 s its
// answer is kept. A stream (WatchStatus) is checked when it opens, so an
// open one keeps flowing until the client reconnects, on every OS.
//
// A refusal says which case it is: permission_denied (neither root nor in
// the group), root_only (not root or the service's user, and the call is
// root's), membership_unknown (the call needs the group and Directory
// Services didn't answer in time; refused all the same, with
// codes.Unavailable, to be tried again) or membership_check_failed
// (asking Directory Services failed otherwise; codes.Internal, which
// retrying doesn't fix). A caller that hangs up during the lookup isn't refused:
// it gets its context's end, logged at debug; when that end is the
// caller's own deadline, grpckit also logs "rpc deadline exceeded" at
// warn. Each is logged with its method and code;
// one with credentials also has the caller's uid, the level the call
// needed, the group it was checked against (if there is one) and how many
// groups the kernel recorded (not which ones), plus, if the group was
// looked up, the level the caller had and why Directory Services couldn't
// answer, if it couldn't. The two membership refusals are logged at
// warn, the others at info.
// There is no read-only tier for other users: they can't reach the
// socket at all.
//
// At most [MaxConns] (32) connections and [MaxStreams] (16) calls per
// connection are served; a client opening more waits (on Windows it gives up on
// a connection after 5 s). All status watchers share one snapshot, taken at
// most every 250 ms.
//
// # On Windows
//
// The API is a named pipe,
// \\.\pipe\ProtectedPrefix\Administrators\thinkpol\api, served by go-winio.
// Windows lets only administrators and SYSTEM create one under that prefix, so
// no one else can take the name while the agent is down; clients from other
// machines are rejected. The policy above decides, with an administrator for
// root:
//
//   - The first gate is the pipe's own rights (pipeSDDL): SYSTEM and
//     Administrators everything, the group (a local one, by name) and each of
//     its members reading and writing, no one else anything. None of them can
//     create instances of the pipe, or a member could pose as the service.
//     go-winio passes the rights with the first instance only, which is enough:
//     Windows keeps them for the pipe, not per instance, and opens every later
//     instance and every client under them.
//   - Each connection's caller is the token the client had when it opened the
//     pipe: the server impersonates it for the one call that opens the token
//     (callerOf). An administrator is a token with Administrators enabled, as
//     SYSTEM's has; in an ordinary terminal an administrator's token has it to
//     deny only, and counts as a member or as no one. A client that hides who
//     it is (an anonymous one) is dropped.
//   - The client checks on every connection that the pipe is owned by
//     Administrators, which only SYSTEM and an elevated administrator can set,
//     and lets the server learn who it is but not act as it.
//
// A token has the groups of its user's last sign-in, so it isn't asked for ours: the
// policy reads the group's members at each call ([Members]), and one it can't read
// has none. Somebody taken out is refused at their next call. Somebody added needs
// the pipe's rights too, which name the members of when the service started: they
// get in once it starts again, as `service install -user` has it do, or once they
// sign in again. A program that holds on to a dead agent's connection keeps the pipe's
// name taken, and the next agent serves no API until it lets go.
//
// # The API never takes the VPN down
//
// If it can't serve (a refused directory, a broken socket), the node logs
// it as an error and runs on without it, trying again every
// [DefaultRetryAfter] (10 s); only the status and control are unavailable
// meanwhile.
//
// # Split tunnels
//
// A split tunnel chosen through SetSplitTunnel is stored by the service in
// preferences.pb, then handed to the engine (see
// [usecases.DeviceCommands.SetSplitTunnel]). One the map can't build is kept
// and enforced failing closed, and the API says so
// (`split_tunnel_unavailable`, and the status). One whose layout fails is
// kept and retried, refused by where the failure left the router
// (`split_tunnel_not_enforced`: the one it had; `split_tunnel_incomplete`:
// the new one, the rest missing). A node that isn't running stores it for
// its next start, refused as not_running. An exit picked through SetExit is the
// same, with the same codes.
//
// # Diagnostics
//
// Diagnose (`thinkpol diag`) is the evidence a device run records and is
// judged by afterwards (TP-091): one snapshot, [localapiv1.Diagnostics],
// in which every part says why if the agent couldn't read it
// (`unreadable`, free text, with nothing else set), so "nothing there"
// and "couldn't look" stay apart. It records; it doesn't judge: the
// guard's own check of pf comes with its evidence.
//
// Its JSON ([WriteDiagnostics]) is in the convention below, and part of
// the v1 contract; only a guard's or a kill switch's `present` is left
// out, when it couldn't be told (protojson omits an unset proto3
// optional field even then).
// Taking it changes nothing on the host. It holds:
//
//   - the schema version, when it was taken, the agent's OS and version,
//     `agent` (who took it: `running`, or without the agent, below) and
//     `host_parts`: whether the caller got the host parts;
//   - the status GetStatus serves (null without the agent,
//     `status_unreadable` saying why);
//   - a device's TUN as the host reports it ([netcfg.InspectInterface]:
//     name, index, MTU, up and running flags, addresses), unreadable while
//     the data plane is down, and on a server, whose data planes run in
//     its workers;
//   - the data plane's last Apply: when it started, how long it took, the
//     step it failed at, and its steps with their timings
//     ([dataplane.Engine.LastApply]);
//   - the routes (every table) and policy rules, with their actions, the
//     agent's owners hold, as the kernel reports them ([netcfg.Inspect]);
//     on macOS also the RTF_PROTO2 routes no owner's record names;
//   - the IPv6 leak guard as the host holds it
//     ([firewall.InspectIPv6Guard]): on Linux the nftables table's flags,
//     chains, rules (rendered nft-like) with their counters and exempt
//     set; on macOS the pf anchor's rules with their counters, its exempt
//     table, pf's enabled state, the guard's check of the main ruleset with
//     its lines up to the hook, every skipped interface and the anchors
//     before the guard's, and the guard's `pfctl -E` reference and whether
//     pf still holds it;
//   - the kill switch as the host holds it, on or off, whatever left it
//     ([firewall.InspectKillSwitch]): on Linux the nftables table's flags,
//     chains, rules (rendered nft-like) with their counters, and each
//     set's size; on macOS the pf anchor's rules with their counters, its
//     tables' sizes, pf's enabled state, and the kill switch's own
//     `pfctl -E` reference and whether pf still holds it; on Windows its
//     filters. Sizes only: the entry nodes are public addresses, the direct
//     ones possibly thousands;
//   - the resolvers the host uses, for the overlay's names and the rest
//     ([dns.Inspect]): resolv.conf and systemd-resolved's links on Linux,
//     `scutil --dns` on macOS;
//   - `service_drop_ins`: drop-ins for the service's systemd unit
//     (thinkpol.service.d/*.conf and service.d/*.conf), by path, unsupported and reported
//     ([agent.DropInReport]); none on macOS. Not a host part: paths only,
//     the group gets them too;
//   - `service`, on Windows: the service as its manager has it, a line for
//     its state, then its definition. The group gets it too, as any user may
//     read it there;
//   - `last_run`: what the previous run under a device's service left on
//     its stderr ([domain.LastRun]: a panic's or a fatal error's trace, or
//     the error it exited with), its head line by line, up to 64 KiB
//     (`truncated` says there was more); empty after a clean stop and on a
//     server. Root's, like the host parts: a panic's message may name a
//     public address, so the group's snapshot has it unreadable, "root
//     only", when there is one. The status's `last_run_crashed` says
//     there is one, to the group too (`status` prints a "last run" line),
//     and `last_run_unreadable` that there was a file it didn't read
//     (`unreadable` says why, to root).
//
// The routes, rules, guard, kill switch and resolvers are read from the
// host whatever the data plane's state, so a snapshot after a crash or a
// stop shows what was left. They name public addresses (the entry nodes', the
// direct destinations', the gateway's, the upstreams'), so they are
// root's: the
// group's snapshot has each of them unreadable, "root only", and the
// agent doesn't read them for it.
//
// Without the agent (TP-133), root's `diag` takes the snapshot itself
// ([DiagnoseOrReadHost], [agent.DiagnoseHost]): when nothing accepts the
// socket's connection (no socket, or a dead agent's), `agent` is
// `not_running`, and it exits 0, the snapshot being all there is to
// take; when something accepts it but no snapshot comes within
// [DiagnoseWait] (or the connection fails with nothing said), `agent` is
// `not_answering`, the snapshot is written all the same, and it exits 69
// (`service_not_answering`): the evidence is kept, the agent that didn't
// answer is still a failure. A stopped agent (SIGSTOP) is one: the
// kernel still completes the connection into its socket's backlog, and
// nothing reads it; a stopped process keeps its socket, so the service
// manager doesn't start another. While it waits on an agent that holds
// the socket, diag says so on stderr, once, after a short grace. Once
// the host is read, diag asks the socket for a status again: an agent
// that answers now (the service manager restarted a killed one during
// the read, or the silent one came back) may have put the host back
// while it was read, so the snapshot says `restarted_during_read` and
// diag exits 69 (`service_restarted_during_read`), never 0. The host
// parts, the drop-ins and `last_run` (the crash trace file, read as it
// is, never fixed, cut or emptied as a start does) are read with the
// agent's own readers, which only read: no lock taken, no directory
// made, nothing written but the snapshot. The status, the TUN and the
// last Apply, which only the agent knows, are unreadable, saying which
// it was; `agent_version` and `os` are the CLI's. A caller who isn't
// root gets [agent.ErrDiagNeedsRoot] (77) and no snapshot, whichever it
// was. A snapshot that can't be written exits 1 whatever the agent did.
// A refusal by a running agent, and the caller giving up, read nothing.
// macOS refuses a connection to a full backlog as it does to a dead
// agent's socket, so a hung agent there with every slot taken reads as
// `not_running`.
//
// The snapshot holds no key, token or session id: what it carries comes
// from the status, which holds none, and from reading the host, which
// holds none of the node's. A pf reference shows by its pid; its token
// stays in its owner's record (the guard's or the kill switch's), whose
// errors never quote it. A test walks
// the schema for fields named for a secret, and another looks for a
// device's keys and its links' credentials in a real node's snapshot.
//
// `diag -o FILE` ([WriteDiagnosticsFile]) writes a new file beside the
// path, mode 0600, synced, and renames it over the path, replacing only a
// regular file: anything else there is refused, a device such as
// /dev/null, a directory, and any symlink whatever it points to
// (/dev/stdout is a link through /proc/self/fd/1 to whatever stdout is,
// a file included), so root writing into a directory others can write to
// never follows or replaces their link. `-o -` prints it.
//
// # JSON
//
// What the CLI prints for a script, `status -json` ([WriteJSON]) and
// `diag` ([WriteDiagnostics]), follows one convention, opt-in with
// `-json` (`diag` has no text form yet); a person's output stays text.
// TP-181 gives the other commands `-json` in it, and every field added
// to the status (TP-048's kill switch and local-network toggles, say)
// follows it:
//
//   - the schema's own field names, snake_case (`space_id`,
//     `schema_version`), so the JSON says what the local API's message
//     says: a tray reading the API and a script reading the CLI see the
//     same names;
//   - every field present: an unset one as its zero value (`false`, `0`,
//     `""`, `[]`, `{}`) or, a message's, `null` (`data_plane` while the
//     data plane is down, `uplink` on a device, a peer's `last_handshake`
//     before the first, a neighbor's `up_since` while it is down; a
//     link's `diag` is `{}` on a transport that shows nothing);
//   - a top-level `schema_version`, [SchemaVersion], the one number for
//     every document, and always the CLI's: the CLI decides the JSON's
//     names and spellings, so the version is the CLI's whatever the
//     service sent (Diagnostics' own field, the service's, is
//     overwritten; Status has none on the wire). The gap: with a service
//     older than the CLI, a field that service never sends reads as its
//     zero value under the CLI's version;
//   - an enum value in lower snake_case without its type's prefix, as the
//     text view spells it: `running`, `tunnel`, `ok`, not protojson's
//     `CONNECTION_STATE_RUNNING`, `MODE_TUNNEL`, `HEALTH_LEVEL_OK`; the zero
//     value is `unspecified`. Every enum field the schema has is spelled
//     so, nested, in a list or as a map's value, so a new enum follows it
//     with no code. A value the CLI's schema doesn't know (a newer
//     service's) is `unknown`, as in the text view, never a number.
//     The prefix is the zero value's name without `UNSPECIFIED`.
//     Health problems and other codes are snake_case strings too;
//   - otherwise protojson's spelling of values: a 64-bit integer as a
//     string (`"map_version": "1793188210"`), a timestamp as
//     RFC 3339 in UTC, a duration as seconds with 0, 3, 6 or 9
//     fractional digits (`"2s"`, `"1.500s"`, `"0.027600s"`);
//   - one object, indented by two spaces, then a newline, the same bytes
//     for the same state (protojson's own whitespace is randomized per
//     build, so it is re-indented); `status -json -watch` writes one
//     compact object per line ([WriteJSONLine], NDJSON), for line
//     readers.
//
// The v1 contract is the field names, their types and their meaning in
// Status and Diagnostics. [SchemaVersion] is bumped when a field is
// removed or renamed or its type or meaning changes, not when one is
// added (a reader ignores fields it doesn't know); `unreadable` texts and
// other free text are not part of it, and enumerated values (an enum, a
// health problem, a route's type, an Apply's step) may grow without a
// bump. Counters' names (`data_plane.counters`) may come and go: a reader
// takes a missing one as 0. A link's `diag` keys are its transport's:
// renaming a built-in transport's key bumps it, adding one doesn't.
// Version 9 replaced a neighbor's `up` and `suspended` with `state`; version 8 renamed `route_scope` to `mode` and put `isolation` where `mode` was,
// renamed `relays` and `relays_up` to `entry_nodes` and `entry_nodes_up`, and the
// problems `mode_mismatch` and `role_not_allowed` to `isolation_mismatch` and
// `switch_not_allowed`; version 7 renamed `tunnel` to `connection`, `programs` to `plugins`,
// `kill_switch.allow_lan` and `lan_subnets` to `allow_local_network` and
// `local_network_subnets`, a public listener's `rejected` and
// `links_rejected` to `refused` and `links_refused`, in health
// `programs_down` to `plugins_down` and `not_allowed` to `rejected`,
// `mode`'s values to `tunnel` and `lan`, and the problems
// `transport_program_down` and `exit_no_handshake` to `transport_plugin_down`
// and `exit_node_no_handshake`; version 6 renamed `rule_preset` and `rule_preset_unavailable` to
// `split_tunnel` and `split_tunnel_unavailable`, with new values (and the
// problems `rule_preset_*` to `split_tunnel_*`); version 5 replaced a
// neighbor's `redials_tried`, `redials_moved` and `redials_kept` with
// `redials`; version 4 renamed `connection` to `tunnel`,
// with new values (and the problem `disconnected` to `stopped`); version 3
// moved a link's `resent_share` and `unsent_bound` into its `diag` (strings,
// its transport's); version 2 spelled the enum values as above; version 1 had
// protojson's full names, in diag's status.
//
// # A report
//
// [Report] is what a member sends to whoever helps them (`thinkpol report`): one text with
// the status, a joining, the log and some of the diagnostics. It names what goes in, never
// what stays out: no join code, no subnets of the local network, no other VPN's domains,
// none of the member's own rules, apps or host parts, and of the log what the group gets,
// whoever asks. The service is asked for everything at once and for a short time, so a
// report also comes from one that hangs, and says so; with no service it says that.
// `thinkpol report -save`, which the apps run, puts it on the desktop as a new file;
// nothing is sent, and nothing else writes it to disk.
//
// # What it reports
//
// Nothing the API reports is a public address, a private key or a secret (PRD
// S1, S4), but Diagnose's host parts, root's only, which name public
// addresses (never a key or a secret). Elsewhere nodes and spaces are
// opaque ids (a device's peers also have the names its own section gives
// them), addresses are the overlay's, links name their endpoint by
// its index, and a server's listeners are shown without their addresses.
// Failures are named from fixed
// vocabularies: refusals are the domain's errors, sent by their code and details
// (grpckit), or [Refusal] values of this package, and a failed
// Connect names only its step, the rest going to
// the node's log. One refusal carries text the OS supplied: Connect's
// `dns_not_protected` (and the status's `health.dns_causes`)
// names the services or links and the match domains the OS's resolver
// configuration holds, as the OS names them, never a server's address;
// the group's members see it, as they see the status. A worker's last exit is shown as the supervisor recorded
// it, sanitized. Strings that come from the map or a transport are
// sanitized before they leave ([agent.Sanitize]), and clients sanitize
// every string they receive before showing it ([Client]): worker output
// and anything else from the service is never trusted with a terminal.
package localapi
