---
id: TP-297
title: "Server: a container mode without SYS_ADMIN"
milestone: M3
area: agent/supervisor
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [N7, RR38, docs/design/server-agent.md#server-agent-one-worker-per-space, docs/design/configuration.md#node-level]
owner: agent-tp297
branch: tp-297-container-mode
---

## Goal
A relay runs in a plain Docker container: Docker's default AppArmor and seccomp profiles, a read-only root and /proc/sys, a non-host network, and no SYS_ADMIN. Today the server agent needs NET_ADMIN, SYS_ADMIN, SETUID, SETGID, SYS_CHROOT, /dev/net/tun, AppArmor unconfined, the lab's seccomp profile and a writable /proc/sys/net, because the supervisor runs each space's worker in namespaces of its own (`internal/agent/supervisor`, `isolation_linux.go`, `process_linux.go`) and writes `accept_ra` on each veth's root end unconditionally (`wire_linux.go`), so a read-only /proc/sys stops the relay. On a production box that strips two of a container's three layers (capabilities, AppArmor, seccomp) from a process listening on the internet. An explicit server setting makes the container the space's isolation instead (owner, 2026-12-01).

## Scope
1. **The setting.** A server setting, node.json key, flag and variable like the others (docs/design/configuration.md "Node level"), say `"isolation": "container"`; the default keeps today's behaviour. In container mode the server runs one space, and its worker gets no namespace of its own: no unshare, no mount, no chroot. More than one space is refused (exit 78, or a clear status problem, as the code says such things); so is the setting outside server mode.
2. **What the worker keeps.** Every security property the worker has today that doesn't need those capabilities: its own unprivileged uid and gid if SETUID and SETGID are enough, rlimits, no_new_privs, dropped capabilities, the parent-death signal, and the supervisor's egress rules (the refused destinations, the flow cap, the grant's families) applied in the container's own namespace. Notes list what is kept and what is lost.
3. **Sysctls.** `accept_ra` (`wire_linux.go`) and any other /proc/sys write a server makes: a read-only /proc/sys is tolerated when the value already is what's needed, or when the write is moot inside a container (the Notes say which); otherwise the server fails with a message naming the sysctl and how to set it with `docker run --sysctl`. Forwarding in the container's namespace is Docker's `--sysctl net.ipv4.ip_forward=1` (and IPv6's), documented.
4. **The run line.** `docker run --cap-drop ALL --cap-add NET_ADMIN [each other capability still needed, justified] --device /dev/net/tun --read-only --security-opt no-new-privileges [--sysctl …]`, with Docker's default AppArmor and seccomp profiles, a non-host network and a published TCP port for `reality`, proved in the lab.
5. **Docs.** configuration.md, server-agent.md, the supervisor's package doc, a "Running a relay in a container" section in docs/runbook-pre-controller.md with the run line (no real hosts), and a RESIDUAL-RISKS.md row: the container's namespace replaces the worker's, one space per container.

## Out of scope
- Several spaces in one container: one container per space.
- Rootless Docker, user-namespace remapping, Kubernetes manifests.
- The gatekeeper (TP-063, TP-088) and resource limits (TP-067).

## Acceptance
- [x] the setting (node.json key, flag, variable), its default, and its refusals: outside server mode, more than one space; with tests
- [x] in container mode the worker runs without namespaces of its own, keeping what Notes list; with tests
- [x] the sysctl handling: tolerated when already right or moot, else a failure naming the sysctl and its `--sysctl`; with tests
- [x] a lab test runs a relay node in a container started with exactly the target run line (Docker's default AppArmor and seccomp, read-only root and /proc/sys, only the justified capabilities) and two device nodes linking through it over `reality`, with a ping and a TCP transfer device to device
- [x] the same lab test fails if SYS_ADMIN were needed (shown by mutation, named in the Log)
- [x] docs: configuration.md, server-agent.md, the supervisor's doc, docs/runbook-pre-controller.md "Running a relay in a container", the RESIDUAL-RISKS.md row
- [x] `make lint`, `make test`, the new lab test and the existing server, supervisor and relay lab tests pass

## Notes
- **The setting** (2026-12-01): `isolation`, `"namespaces"` (the default, today's behaviour) or `"container"`; node.json key `isolation`, flag `-isolation`, variable `THINKPOL_ISOLATION`. Refused (exit 78, `ConfigError`): any other value, `""` in node.json, and `"container"` outside server mode. A second space is refused by `SetSpaces` (`supervisor.ErrOneSpace`); a node passes the supervisor one space today, so no node configuration reaches it: the refusal is the supervisor's, tested there.
- **What container mode keeps** of the worker's sandbox: its own unprivileged uid and gid (2000300000; SETUID, SETGID), no supplementary groups, real, effective and saved ids checked by the worker itself; no_new_privs; RLIMIT_NPROC from PidsMax; the parent-death signal; ambient and inheritable capabilities cleared, permitted and effective cut to NET_ADMIN (plus NET_RAW and NET_BIND_SERVICE only where the container adds them); the read-back of all that before Ready. The supervisor's egress rules move into the container's namespace as one table (TableName): what the space forwards (meta iiftype ARPHRD_NONE: the worker's TUN and WireGuard devices) meets the flow cap, the refused destinations less `egress_allowed`, and leaves only by the uplink in the families granted and carried, masqueraded within MasqueradePorts; the worker's own sockets (meta skuid) reach lo, its devices, and the uplink only for its dials and egress. Every forwarded packet meets the rules, so a grant taken back needs no conntrack flush.
- **What it loses**: the worker's own user, network, mount, PID, IPC, UTS and cgroup namespaces; the veth and the root namespace's tables as a boundary the worker can't touch (it holds NET_ADMIN in the container's namespace, so the table binds a worker that follows its map, not one taken over: RR68); the minimal root (it sees the container's read-only filesystem); dropping its bounding set (needs SETPCAP; moot under no_new_privs as a non-root user); the per-worker cgroup (the container's own limits apply). RR68 has the row.
- **Capabilities**, each needed and proved in the lab (the relay worked with exactly these, the worker's effective set NET_ADMIN only): NET_ADMIN (the supervisor's table and routes; the worker's TUN, routes, tables), SETUID and SETGID (the worker's user and group), KILL (the worker is another user; a supervisor without KILL couldn't kill one that doesn't stop). Not needed: NET_BIND_SERVICE (Docker gives a container's own network namespace `ip_unprivileged_port_start=0`), NET_RAW, SYS_CHROOT, SYS_ADMIN.
- **Sysctls.** Namespaces mode: the root veth end's `accept_ra` 0 is written if it can be; a read-only /proc/sys is tolerated when it already holds 0, else the worker's start fails naming `--sysctl net.ipv6.conf.default.accept_ra=0` (the end takes the default's value). Root forwarding the supervisor can't turn on stays a warning, now naming the `--sysctl` per family. Container mode writes nothing it doesn't need and records nothing: reverse-path filtering must not be strict (all and default at 0 or 2), checked at start; forwarding is checked per family the space has egress in, at every table rebuild (a relay needs none); a value already right is left alone, a wrong one written, one that can't be written fails naming `docker run --sysctl <key>=<value>`. Moot in a container: `accept_ra` on the uplink before IPv6 forwarding (Docker configures a container's addresses and routes, no router advertisements) and on a veth end (there is none).
- **The worker's lock**: netcfg.LockDir is root's 0700; in container mode the supervisor makes it 1733 and /run/thinkpol 0711, so the worker (another user) creates its own configurator's lock but can't list, remove or replace root's.
- **The lab's confined node** (`lab.NodeSpec.Confined`) is the runbook's run line in compose: cap_drop ALL, cap_add `lab.ConfinedCaps`, read_only, `no-new-privileges:true`, no security_opt for AppArmor or seccomp (Docker's defaults), /dev/net/tun, tmpfs /run, /tmp and /var/lib/thinkpol (the runbook's volume). `TestTheRunbookRunsWhatTheLabProves` checks the runbook's line against it. One difference from the run line: the lab publishes no port. The lab's seal blackholes Docker's bridge, so a published port's path from the host can't carry traffic there; the devices reach the relay's port 443 at its address on the lab network, where a published port's DNAT would deliver it. The seal skips /etc/hosts, resolv.conf (read-only) and the /proc/sys/net remount for a confined node.
- Out of scope, seen on the way: the lab's container can't readlink the agent's /proc/<pid>/ns from a `docker exec` shell (no SYS_PTRACE), so the e2e test shows the worker's namespaces by its TUN in the container's links and its NSpid.
- Filed from the owner's dry run of a relay in Docker with the server agent as built (2026-12-01): it needed NET_ADMIN, SYS_ADMIN, SETUID, SETGID, SYS_CHROOT, /dev/net/tun, AppArmor unconfined, the lab's seccomp profile and /proc/sys/net remounted writable (the image's entrypoint, as the lab's nodes do in `lab/lab.go` configureNode).

## Log
- 2026-12-01 created in backlog (a relay in a plain container; owner)
- 2026-12-01 backlog → in-progress — owner: agent-tp297, branch: tp-297-container-mode
- 2026-12-01 implemented: `isolation` setting, container mode in supervisor and worker, the container's table, sysctl handling, lab confined nodes, docs (configuration.md, server-agent.md "Container mode", supervisor and worker docs, runbook "Running a relay in a container", RR68)
- 2026-12-01 mutations, each failing its test, restored: (lab) worker started with namespaces in container mode → TestRelayInAPlainContainer fails (fork/exec: operation not permitted, the SYS_ADMIN mutation); worker without its Credential (root) → TestContainerWorkerHasNoNamespaces; no skuid rule, no one-space refusal, no "no route" reject → TestContainerWorkerHasNoNamespaces, TestContainerSpaceGrantsShapeTheTable; (unit) ensureSysctl accepting any value, forwarding not checked for egress, the hint ignored → TestEnsureSysctl, TestContainerSysctls; container isolation allowed on a device → TestPrepareChecksTheConfig; node.json isolation not applied, not checked → TestNodeSettingsPrecedence, TestTheNodeFileIsStrictJSON; a confined node keeping the lab's capabilities, ConfinedCaps plus NET_RAW, a confined node allowed to forward → TestTheRunbookRunsWhatTheLabProves
- 2026-12-01 checks on 8786af8e (origin/master merged; nothing new on it): make test 0, make lab-gotest PKG=./internal/agent/supervisor/... 0, make lab-gotest PKG=./lab RUN=TestRelayInAPlainContainer|TestUpRunsTheM0Space|TestM0|TestIngressOffAdmitsOnlyServers|TestEgressThroughAnExit|TestServiceUninstallAfterAServerCrash 0, make lab-harness 0; on the Mac make lint 0, GOOS=linux go vet ./... 0
- 2026-12-01 in-progress → review
- 2026-12-01 merged origin/master (5e778e76: the integration branch is master; docs and the buf baseline only, no Go code): make lint 0 again; the runs above stand on the code unchanged
- 2026-12-01 review → in-progress (round-1 review fixes)
