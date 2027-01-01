// Package servers binds a node that runs closed off to its supervisor (package supervisor):
// its space, listeners and their retries ([Spaces]), what its worker is given
// ([WorkerConfig]), and what the status shows of them ([Reporter]).
//
// A server serves its spaces whenever it runs. It serves if at least one of the
// map's listeners does (or it lists none), any other failed being
// retried (health degraded). A listener serves once the worker of
// each space it may be routed to is routed to and knows it, or after the
// supervisor's StopTimeout, when a worker not routed to yet reads not
// ready (health down: worker_down). A later map shows its version once its
// serve has ended, served or retried, and the "map applied" log line
// comes once one has served every listener. A node that isn't running
// (stopped, or its first start failed) reads stopped.
//
// The links that a map ends still pass the public listeners and the worker's way out for
// blobs.HandWithin, in which the worker hands the map over them (package blobs, "Those a map
// leaves out"); then the map is served again without them. Nothing waits for that.
package servers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Supervisor is a [supervisor.Supervisor].
type Supervisor interface {
	SetSpaces([]supervisor.Space) error
	SetListeners([]supervisor.Listener) error
	Egress() supervisor.EgressInfo
	Listeners() []supervisor.ListenerInfo
}

// View is what the status takes from a server.
type View interface {
	ShowConnection()
	// Show comes once a map's serve has ended, served or retried.
	Show(retrying bool)
	UpstreamsRefused(n int)
}

// Spaces serves the node's space through its supervisor.
type Spaces struct {
	Supervisor       Supervisor
	Commands         *usecases.MapCommands
	View             View
	Registry         *transport.Registry
	Keys             keyfile.NodeKeys
	Trust            netmap.Trust
	Allowed          domain.Allowed
	Interface        string
	LossRedial       map[string]path.LossRedial
	TransportOptions map[string]json.RawMessage
	// DNSUpstreams empty is the default public resolvers
	// (DefaultUpstreams). An upstream the egress refuses, outside
	// EgressAllowed, is not configured.
	DNS           bool
	DNSUpstreams  []netip.AddrPort
	EgressAllowed []netip.Prefix
	// EgressInterface: the server has one.
	EgressInterface bool
	// Seeds reads the lists the node holds.
	Seeds      func([]netmap.BlobRef, *slog.Logger) [][]byte
	RetryAfter time.Duration
	// After is time.After; tests move a fake clock with it.
	After func(time.Duration) <-chan time.Time
	Log   *slog.Logger

	// leaving are the links that the latest map ended, which pass until the worker has
	// handed it over them.
	leaving netmap.Section

	// refusedLogged is the last set of upstreams the egress refused, so
	// they are warned about once per change: apply reruns while
	// listeners fail.
	refusedLogged []netip.AddrPort
}

// errListeners is SetListeners failing: the other listeners are served,
// the failed ones retried.
type errListeners struct{ error }

func (e errListeners) Unwrap() error { return e.error }

func (s *Spaces) apply() error {
	if s.Commands.Member.Out() {
		// Rejoining with the same refused set warns about it again.
		s.refusedLogged = nil
		s.View.UpstreamsRefused(0)
		if err := s.Supervisor.SetListeners(nil); err != nil {
			return errListeners{err}
		}
		return s.Supervisor.SetSpaces(nil)
	}
	id := s.Commands.Member.Map().Header().SpaceID
	// The worker config's upstream order comes from this snapshot, taken
	// before SetSpaces finds the uplink again.
	e := s.Supervisor.Egress()
	config, err := WorkerConfig{
		Keys: s.Keys, Trust: s.Trust, Map: s.Commands.Member.Map().Bytes(), Allowed: s.Allowed, Interface: s.Interface,
		LossRedial: s.LossRedial, Defaults: s.Commands.Defaults, TransportOptions: s.TransportOptions,
		DNS: s.DNS, DNSUpstreams: s.workerUpstreams(e), EgressInterface: s.EgressInterface,
	}.Encode()
	if err != nil {
		return err
	}
	passes := s.Commands.Member.Section()
	passes.Links, passes.Inbound = slices.Concat(passes.Links, s.leaving.Links), slices.Concat(passes.Inbound, s.leaving.Inbound)
	inbound, _ := dataplane.AcceptedInbound(passes, s.Registry, transport.SpaceID(id))
	// The seeds are read when the supervisor sends them (a worker's start,
	// a new map), never held here.
	var seeds func() [][]byte
	if read, header, log := s.Seeds, s.Commands.Member.Map().Header().Blobs, s.Log; read != nil && len(header) > 0 {
		seeds = func() [][]byte { return read(header, log) }
	}
	allow := s.Commands.Member.Section().Node.Egress
	space := supervisor.Space{
		ID: id, Config: config, Inbound: inbound.Links, Seeds: seeds,
		Networks: []netip.Prefix{s.Commands.Member.Section().Node.IPv4Network, s.Commands.Member.Section().Node.IPv6Network},
		Egress:   supervisor.EgressGrant{IPv4: allow, IPv6: allow}, Dials: workerDials(passes, s.Registry, s.EgressInterface),
	}
	if err := s.Supervisor.SetSpaces([]supervisor.Space{space}); err != nil {
		return fmt.Errorf("serving space %v: %w", id, err)
	}
	ls := make([]supervisor.Listener, 0, len(s.Commands.Member.Section().Node.Listeners))
	for _, l := range s.publicListeners() {
		ls = append(ls, supervisor.Listener{Transport: l.Transport, Address: netmap.AddrPortString(l.Address), Settings: l.Settings})
	}
	if err := s.Supervisor.SetListeners(ls); err != nil {
		return errListeners{err}
	}
	on := s.Commands.Member.Section().Node
	attrs := []any{"version", s.Commands.Member.Map().Header().Version, "listeners", len(ls), "inbound_skipped", len(inbound.Skipped),
		"ingress", onOff(on.Ingress), "relay", onOff(on.Relay), "egress", onOff(on.Egress)}
	// Egress is read again for this line: SetSpaces found the uplink again
	// before building the tables.
	attrs = append(attrs, s.egressAttrs(s.Supervisor.Egress())...)
	s.Log.Info("map applied", append(attrs, "blobs", len(s.Commands.Member.Map().Header().Blobs))...)
	return nil
}

// endedLinks are before's with nodes that now has no link with.
func endedLinks(before, now netmap.Section) netmap.Section {
	return netmap.Section{
		Links:   slices.DeleteFunc(slices.Clone(before.Links), func(l netmap.Link) bool { return domain.HasNeighbor(now, l.Peer) }),
		Inbound: slices.DeleteFunc(slices.Clone(before.Inbound), func(l netmap.InboundLink) bool { return domain.HasNeighbor(now, l.Peer) }),
	}
}

// egressAttrs never name a destination.
func (s *Spaces) egressAttrs(e supervisor.EgressInfo) []any {
	if !s.Commands.Member.Section().Node.Egress {
		return nil
	}
	if e.Uplink == "" {
		s.Log.Warn("egress is on but the node has no uplink: the space's internet traffic is dropped", "err", e.Err)
		return []any{"uplink", "none"}
	}
	return []any{"uplink", e.Uplink, "egress_ipv4", onOff(e.IPv4), "egress_ipv6", onOff(e.IPv6)}
}

// workerDials are the endpoints of the section's links, and who outside the space helps
// p2p links to open: the worker reaches them out of its namespace whatever the egress.
func workerDials(section netmap.Section, reg *transport.Registry, egressInterface bool) []supervisor.Dial {
	var out []supervisor.Dial
	for _, e := range dataplane.DialedEndpoints(section, reg, egressInterface) {
		out = append(out, supervisor.Dial{Address: e.Address, Network: e.Network, ByEgressInterface: e.ByEgressInterface})
	}
	outside := domain.OutsideOf(section)
	for _, a := range outside.STUN {
		out = append(out, supervisor.Dial{Address: a, Network: "udp"})
	}
	for _, r := range outside.NostrRelays {
		if d := (supervisor.Dial{Address: r.Address, Network: "tcp"}); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// Run fails only if the first SetSpaces does; anything else is retried.
func (s *Spaces) Run(ctx context.Context, maps <-chan []byte) error {
	s.View.ShowConnection()
	defer func() { s.Commands.Conn.End(); s.View.ShowConnection() }()
	var retry, left <-chan time.Time
	if err := s.apply(); err != nil {
		if !errors.As(err, new(errListeners)) {
			return err
		}
		var in time.Duration
		retry, in = s.retryIn()
		s.Log.Warn("opening listeners failed, retrying", "in", in, "err", err)
	}
	for {
		s.Commands.Served(s.servesMap())
		s.View.Show(retry != nil)
		select {
		case <-ctx.Done():
			return nil
		case <-retry:
		case <-left:
			s.leaving, left = netmap.Section{}, nil
		case env, ok := <-maps:
			if !ok {
				maps = nil
				continue
			}
			before := s.Commands.Member.InUse()
			if _, taken := s.Commands.Take(env); !taken { // every step is an apply here
				continue
			}
			s.leaving, left = endedLinks(before, s.Commands.Member.Section()), nil
		}
		if err := s.apply(); err != nil {
			var in time.Duration
			retry, in = s.retryIn()
			s.Log.Warn("serving the map failed, retrying", "version", s.Commands.Member.Map().Header().Version, "in", in, "err", err)
		} else {
			retry = nil
		}
		if left == nil && len(s.leaving.Links)+len(s.leaving.Inbound) > 0 {
			left = s.After(blobs.HandWithin) // the worker has the map by now
		}
	}
}

// servesMap counts one serving listener as enough: any other failed and is
// retried.
func (s *Spaces) servesMap() bool {
	return len(s.publicListeners()) == 0 || len(s.Supervisor.Listeners()) > 0
}

// publicListeners leaves out those of programs, which the worker opens.
func (s *Spaces) publicListeners() []netmap.Listener {
	return slices.DeleteFunc(slices.Clone(s.Commands.Member.Section().Node.Listeners), func(l netmap.Listener) bool { return s.Registry.SelfRouted(l.Transport) })
}

// retryIn draws the wait uniformly from 60% to 140% of retryAfter.
func (s *Spaces) retryIn() (<-chan time.Time, time.Duration) {
	d := s.RetryAfter*3/5 + rand.N(s.RetryAfter*4/5+1)
	return s.After(d), d.Round(time.Millisecond)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// Reporter is ports.Workers.
type Reporter struct {
	Of interface {
		Supervisor
		Workers() []supervisor.WorkerInfo
		Report(netmap.SpaceID) ([]byte, error)
	}
}

func (r Reporter) Report(space netmap.SpaceID) ([]byte, error) { return r.Of.Report(space) }

func (r Reporter) Workers() (out []ports.WorkerStatus) {
	for _, w := range r.Of.Workers() {
		out = append(out, ports.WorkerStatus{
			Space: w.Space, Ready: w.Ready, Starts: w.Starts, ReadySince: w.ReadyAt, RestartAt: w.NextStart,
			LastExit: string(w.LastExitReason),
		})
	}
	return out
}

func (r Reporter) Egress() ports.Egress {
	return EgressOf(r.Of.Egress())
}

func EgressOf(e supervisor.EgressInfo) ports.Egress {
	return ports.Egress{Interface: e.Interface, Uplink: e.Uplink, IPv4: e.IPv4, IPv6: e.IPv6, Forwarding4: e.Forwarding4, Forwarding6: e.Forwarding6, Err: string(e.Err)}
}

func (r Reporter) Listeners() (out []ports.PublicListenerStatus) {
	for _, l := range r.Of.Listeners() {
		out = append(out, ports.PublicListenerStatus{
			Transport: l.Transport, Routed: l.Routed, Unauthenticated: l.Unauthenticated, NoSpace: l.NoSpace,
			StreamsOverloaded: l.StreamsOverloaded, StreamsBoundClosed: l.StreamsBoundClosed,
			SocketDrops: l.SocketDrops, Refused: l.Refused,
		})
	}
	return out
}
