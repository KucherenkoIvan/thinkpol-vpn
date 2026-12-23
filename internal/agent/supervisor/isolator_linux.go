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

// isolator is how a space's worker is kept apart from the node. New picks one; nothing
// else asks the mode.
type isolator interface {
	// start puts in place what must be there before any space.
	start() error
	place(w *worker)
	// checkSpaces refuses spaces the mode can't serve, before anything
	// changes; the caller holds s.mu.
	checkSpaces(want map[netmap.SpaceID]Space) error
	sysProcAttr(w *worker) *syscall.SysProcAttr
	// holdsNS: the process's network namespace is its own, held open for the
	// process's life.
	holdsNS() bool
	// wire is nil where there is nothing to wire.
	wire(w *worker, p *process) (*wiring, error)
	initFor(w *worker) ipc.Init
	// apply rebuilds the tables; before is what each running space's table
	// forwarded. The caller holds setMu.
	apply(before map[*worker]spaceEgress) error
	// membersRouting picks out what the members send, for routeExit.
	membersRouting() membersRouting
	// release undoes what w's slot may not carry over once w is stopped.
	release(w *worker)
	// close puts back what the mode changed in the node, once every worker is
	// stopped.
	close() error
}

// isolatorFor checks the container before New takes the root configurator (which
// removes a predecessor's routes), so a host or a privileged container is refused
// untouched.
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

// workerProcAttr: Pdeathsig fires when the thread that forked the worker exits.
func workerProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
}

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
	// This removes a predecessor's routes.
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
	// Best-effort: without cgroup v2 the worker falls back to its own rlimits.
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
	// The other namespaces are created inside the new user namespace, so the
	// worker's capabilities apply only to them: it has no power over the root
	// namespace's links.
	a.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID |
		syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | unix.CLONE_NEWCGROUP
	a.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(w.uid), Size: 1}}
	a.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(w.uid), Size: 1}}
	a.GidMappingsEnableSetgroups = true
	// The child inherits host uid 0, which the map doesn't cover, so it would be
	// "nobody" inside. Uid 0 there makes it the namespace root that owns its
	// mounts and interfaces; an empty Groups clears the inherited supplementary
	// groups.
	a.Credential = &syscall.Credential{Uid: 0, Gid: 0, Groups: []uint32{}}
	// Without ambient capabilities the exec would drop them all: the kernel's
	// "root keeps caps across exec" shortcut checks the global root uid.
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

// apply also flushes the old flows of each space whose egress families differ from
// before.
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
		old, ok := before[w]
		if !ok || old.same(e) {
			continue
		}
		w.signal(w.egressChanged)
		if !old.sameFamilies(e) {
			if err := flushFlows(w.transit); err != nil {
				s.log.Warn("flushing a space's flows", "space", w.space.String(), "err", err)
			}
		}
	}
	return nil
}

// membersRouting: what the root namespace itself sends a space (ICMP errors) is from
// the transit ranges too, and goes back to the main table.
func (n *namespacesIsolation) membersRouting() membersRouting {
	r := membersRouting{local: []netip.Prefix{n.s.opts.TransitIPv4, n.s.opts.TransitIPv6}}
	for _, p := range r.local {
		r.after = append(r.after, netcfg.Rule{Family: netcfg.FamilyOf(p.Addr()), Src: p, Table: exitTable})
	}
	return r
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
