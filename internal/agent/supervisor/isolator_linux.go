//go:build linux && !android

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// isolator is how the supervisor keeps a space's worker apart from the
// node (Options.Isolation): namespaces of the worker's own
// (namespacesIsolation), or the container the server runs in
// (containerIsolation). New picks one; nothing else asks the mode.
type isolator interface {
	// start is New's part for the mode, once the supervisor holds the
	// root configurator: what must be in place before any space.
	start() error
	// place gives a new worker what its slot holds in this mode.
	place(w *worker)
	// checkSpaces refuses spaces the mode can't serve, before anything
	// changes; the caller holds s.mu.
	checkSpaces(want map[netmap.SpaceID]Space) error
	// sysProcAttr is how w's process starts.
	sysProcAttr(w *worker) *syscall.SysProcAttr
	// holdsNS: the process's network namespace is its own, held open
	// for the process's life.
	holdsNS() bool
	// wire connects a started process's namespace to the node; nil
	// where there is nothing to wire.
	wire(w *worker, p *process) (*wiring, error)
	// initFor is w's Init message.
	initFor(w *worker) ipc.Init
	// apply rebuilds the tables for what the supervisor serves now;
	// before is what each running space's table forwarded. The caller
	// holds setMu.
	apply(before map[*worker]spaceEgress) error
	// release is what w's slot may not carry over once w is stopped.
	release(w *worker)
	// close puts back what the mode changed in the node, once every
	// worker is stopped.
	close() error
}

// isolatorFor picks opts' isolator. Container mode checks its container
// here, reading only, before New takes the root configurator (which
// removes a predecessor's routes): a host or a privileged container is
// refused untouched.
func isolatorFor(opts Options) (func(*Supervisor) isolator, error) {
	if opts.Isolation != IsolationContainer {
		return func(s *Supervisor) isolator { return &namespacesIsolation{s: s} }, nil
	}
	workerCaps, err := checkContainer(opts.sysctls)
	if err != nil {
		return nil, err
	}
	return func(s *Supervisor) isolator { return &containerIsolation{s: s, workerCaps: workerCaps} }, nil
}

// workerProcAttr is what every worker's start shares: a session of its
// own, and killed with the supervisor's thread that forked it.
func workerProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
}

// namespacesIsolation runs each space's worker in its own user, network,
// mount, PID, IPC, UTS and cgroup namespaces, wired to the root namespace
// by a veth pair, kept apart there by the supervisor's tables.
type namespacesIsolation struct{ s *Supervisor }

func (n *namespacesIsolation) start() error {
	s := n.s
	// A predecessor's forwarding, if it died without restoring it: still
	// the supervisor's to confine and put back, even if this start fails.
	if err := s.forwarding.load(s.opts.RuntimeDir); err != nil {
		s.log.Warn("reading what a predecessor changed in the forwarding sysctls", "err", err)
	}
	fail := func(err error) error {
		if err := s.putBackForwarding(); err != nil {
			s.log.Error("putting back the forwarding sysctls", "err", err)
		}
		return err
	}
	// The predecessor's routes, if any; the supervisor adds none yet.
	if err := s.root.Apply(context.Background(), netcfg.Config{}); err != nil {
		return fail(err)
	}
	if _, err := removeStaleLinks(s.log); err != nil {
		return fail(err)
	}
	s.refreshUplink()
	if err := s.installIsolation(); err != nil {
		return fail(err)
	}
	if err := s.forwarding.ensure([2]bool{}); err != nil {
		s.log.Warn("restoring the forwarding sysctls", "err", err)
	}
	// Resource limits are best-effort: where cgroup v2 can't be delegated
	// the worker falls back to its own rlimits.
	if cg, err := newCgroupParent(); err != nil {
		s.log.Warn("cgroup v2 unavailable, workers limited by rlimits only", "err", err)
	} else {
		s.cgroups = cg
	}
	return nil
}

func (n *namespacesIsolation) place(w *worker) {
	s := n.s
	w.link, w.transit = linkName(w.slot), s.opts.transit(w.slot)
	if s.cgroups != nil {
		cg, err := s.cgroups.child(w.link, s.opts.MemoryMax, s.opts.PidsMax)
		if err != nil {
			s.log.Warn("creating a worker's cgroup", "space", w.space.String(), "err", err)
		} else {
			w.cg = cg
		}
	}
}

func (n *namespacesIsolation) checkSpaces(want map[netmap.SpaceID]Space) error {
	if room := n.s.opts.slots(); len(want) > room {
		return fmt.Errorf("supervisor: %d spaces, room for %d", len(want), room)
	}
	return nil
}

func (n *namespacesIsolation) sysProcAttr(w *worker) *syscall.SysProcAttr {
	a := workerProcAttr()
	// A new user namespace first, with every other namespace created
	// inside it, so the worker's capabilities (NET_ADMIN and the rest)
	// apply only to its own namespaces: it maps to an unprivileged host
	// uid and has no power over the root namespace's links.
	a.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID |
		syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | unix.CLONE_NEWCGROUP
	a.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(w.uid), Size: 1}}
	a.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(w.uid), Size: 1}}
	a.GidMappingsEnableSetgroups = true
	// The child inherits host uid 0, which the map above doesn't cover, so
	// without this it would be the overflow "nobody" uid inside its
	// namespace. Becoming uid 0 there (host w.uid) makes it the namespace
	// root that owns its mounts and interfaces; an empty Groups clears the
	// supplementary groups it would otherwise inherit.
	a.Credential = &syscall.Credential{Uid: 0, Gid: 0, Groups: []uint32{}}
	// Ambient capabilities survive the exec; a process that is uid 0 in a
	// new user namespace (mapped to an unprivileged host uid) would
	// otherwise lose all capabilities, because the kernel's "root keeps
	// caps across exec" shortcut checks the global root uid. These apply
	// only inside the worker's own namespaces.
	a.AmbientCaps = workerAmbientCaps
	if w.cg != nil {
		a.UseCgroupFD = true
		a.CgroupFD = w.cg.fd()
	}
	return a
}

func (n *namespacesIsolation) holdsNS() bool { return true }

func (n *namespacesIsolation) wire(w *worker, p *process) (*wiring, error) {
	return n.s.wire(w, p.netns)
}

func (n *namespacesIsolation) initFor(w *worker) ipc.Init {
	return ipc.Init{
		Space:     w.space.String(),
		Interface: SpaceInterface,
		Addrs:     w.transit.space[:],
		Gateways:  []netip.Addr{w.transit.root[0].Addr(), w.transit.root[1].Addr()},
		UID:       w.uid,
		GID:       w.uid,
		PidsMax:   n.s.opts.PidsMax,
	}
}

// apply rebuilds the root namespace's tables and forwarding for what the
// supervisor serves now; then each space whose egress differs from before
// has its namespace's table rewritten (by its run loop) and its old flows
// flushed.
func (n *namespacesIsolation) apply(before map[*worker]spaceEgress) error {
	s := n.s
	s.mu.Lock()
	st := s.tableState()
	want := forwardingWanted(st)
	st.owned = s.forwarding.willOwn(want)
	after := s.spaceEgresses()
	s.mu.Unlock()
	if err := s.applyIsolation(st); err != nil {
		return err
	}
	if err := s.forwarding.ensure(want); err != nil {
		s.log.Warn("forwarding sysctls: egress may be off", "err", err)
	}
	for w, e := range after {
		if old, ok := before[w]; ok && old != e {
			w.signal(w.egressChanged)
			if err := flushFlows(w.transit); err != nil {
				s.log.Warn("flushing a space's flows", "space", w.space.String(), "err", err)
			}
		}
	}
	return nil
}

// release flushes the slot's flows: the slot is reused later.
func (n *namespacesIsolation) release(w *worker) {
	if err := flushFlows(w.transit); err != nil {
		n.s.log.Warn("flushing a space's flows", "space", w.space.String(), "err", err)
	}
}

func (n *namespacesIsolation) close() error {
	s := n.s
	err := s.putBackForwarding()
	if s.cgroups != nil {
		err = errors.Join(err, s.cgroups.remove())
	}
	return err
}
