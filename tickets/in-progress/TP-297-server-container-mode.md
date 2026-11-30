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
- [ ] the setting (node.json key, flag, variable), its default, and its refusals: outside server mode, more than one space; with tests
- [ ] in container mode the worker runs without namespaces of its own, keeping what Notes list; with tests
- [ ] the sysctl handling: tolerated when already right or moot, else a failure naming the sysctl and its `--sysctl`; with tests
- [ ] a lab test runs a relay node in a container started with exactly the target run line (Docker's default AppArmor and seccomp, read-only root and /proc/sys, only the justified capabilities) and two device nodes linking through it over `reality`, with a ping and a TCP transfer device to device
- [ ] the same lab test fails if SYS_ADMIN were needed (shown by mutation, named in the Log)
- [ ] docs: configuration.md, server-agent.md, the supervisor's doc, docs/runbook-pre-controller.md "Running a relay in a container", the RESIDUAL-RISKS.md row
- [ ] `make lint`, `make test`, the new lab test and the existing server, supervisor and relay lab tests pass

## Notes
- Filed from the owner's dry run of a relay in Docker with the server agent as built (2026-12-01): it needed NET_ADMIN, SYS_ADMIN, SETUID, SETGID, SYS_CHROOT, /dev/net/tun, AppArmor unconfined, the lab's seccomp profile and /proc/sys/net remounted writable (the image's entrypoint, as the lab's nodes do in `lab/lab.go` configureNode).

## Log
- 2026-12-01 created in backlog (a relay in a plain container; owner)
- 2026-12-01 backlog → in-progress — owner: agent-tp297, branch: tp-297-container-mode
