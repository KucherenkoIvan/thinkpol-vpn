// Package worker runs one space's data plane on a server node, inside that
// space's own namespaces, as `thinkpol worker -space <id>` started by the
// supervisor (see package supervisor and docs/design/server-agent.md "Server agent: one worker
// per space").
//
// A worker starts as the root of a fresh user namespace, with fresh
// network, mount, PID, IPC, UTS and cgroup namespaces inside it, and its
// socket to the supervisor at ipc.ControlFD. It waits for
// the supervisor's Init (its namespace is wired by then), sandboxes itself,
// reports Ready and serves until the supervisor says Stop or goes away.
//
// # Sandbox
//
// Before serving, the worker:
//
//   - checks that it is PID 1 of its own namespace and that its user
//     namespace maps its uid 0 to the host uid the supervisor chose (the
//     slot's unprivileged uid): the escape defence rests on it, since its
//     capabilities then reach only its own namespaces and not the root
//     namespace through the veth's link-netnsid. This is the only thing
//     it reads from /proc, before pivot_root;
//   - pivot_roots into a fresh tmpfs holding only /dev/null, /dev/zero,
//     /dev/urandom and /dev/net/tun (bind-mounted from the host, since
//     mknod isn't allowed in a user namespace) and empty /run and /tmp
//     (tmpfs, nosuid, nodev, noexec), and detaches the old root. Its /run
//     is its own: netcfg keeps its lock files in RunDir (/run/thinkpol),
//     and nothing of the node's /run is visible. No /proc or /sys is
//     mounted: a masked, locked one on a sandboxed host can't be replaced
//     from a child user namespace, and the worker needs neither, since the
//     data plane uses netlink and /dev/net/tun and the supervisor sets the
//     space's network sysctls by entering its namespace;
//   - sets RLIMIT_NPROC to the Init's PidsMax, if any (a fallback where
//     the supervisor's cgroup can't cap its processes);
//   - sets no_new_privs, on every thread of the runtime (it is per
//     thread);
//   - drops SYS_ADMIN (needed only for the mounts) and every capability
//     but NET_ADMIN (its TUN, routes and nftables), NET_RAW (the data
//     plane) and NET_BIND_SERVICE (its DNS resolver on port 53) from the
//     bounding, ambient, inheritable, permitted and effective sets, on
//     every thread;
//   - sets the parent-death signal (SIGKILL) again on every thread, so it
//     never outlives the supervisor;
//   - reads back no_new_privs and its capabilities (through prctl and
//     capget, having no /proc) and that /dev/net/tun is there, and fails
//     rather than serve with a weaker sandbox.
//
// The supervisor's exec has already cleared its supplementary groups.
//
// # Container mode
//
// With Init.Container the worker was started in the container's own
// namespaces, as the slot's unprivileged user and group, and sandboxes
// itself with what needs no SYS_ADMIN (sandboxInContainer): it checks its
// real, effective and saved uid and gid are Init's and it has no
// supplementary groups, sets RLIMIT_NPROC (PidsMax), no_new_privs and the
// parent-death signal on every thread, clears its ambient and inheritable
// capabilities and keeps, permitted and effective, only those of
// NET_ADMIN, NET_RAW and NET_BIND_SERVICE it was started with (NET_ADMIN
// required), then reads that back. No pivot_root and no hostname: its
// root, /proc and /run are the container's (netcfg's lock directory is
// shared with the supervisor, which lets it in). Its bounding set stays
// the container's: dropping from it takes SETPCAP, and under no_new_privs,
// as a user that isn't root, no exec raises a capability anyway.
//
// # Shared listeners
//
// The node's public listeners are the gate's (package gate). The supervisor
// tells the worker which ones serve it (Session.Listeners) and gives it its
// sockets to the gate, new ones whenever a gate starts again: a datagram
// listener is a transport.BatchConn over what the gate authenticated and
// forwarded, whose writes go back out through the public socket, to the
// addresses the gate allows; a stream listener delivers the connections whose
// descriptors the gate passed (with reality, each with the target connection
// the gate dialled for it), served with the settings from the Listeners
// message. The transport's listener on top of them ([SharedListener.Listen])
// decrypts and filters again, as on any other listener. While no gate runs,
// replies are lost, as on a network.
//
// The gate may be taken over, so nothing it sends ends the worker: what is
// malformed, names a listener the worker doesn't have or attaches anything but
// a TCP connection is dropped, and nothing waits for the closing of what it sent.
//
// [OwnGate] is the same without a worker, for a member's machine. There nothing waits for
// the gate to read either: a reply that its socket has no room for is lost.
//
//archcheck:ignore package-outside-layers it is a process that the supervisor starts (DESIGN.md "Repository layout")
package worker
