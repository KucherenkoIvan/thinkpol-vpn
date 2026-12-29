// Package agenttest has a machine that runs the agent's use cases on nothing: for tests of
// what a client sees of them.
package agenttest

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// JoinCode is what the server that a machine joins by has it show.
const JoinCode = "417 702"

type Machine struct {
	// Space and Switches are its FirstMap's, the same for every machine unless set.
	Space    netmap.SpaceID
	Switches netmap.Switches

	Device *usecases.DeviceCommands
	Join   *usecases.JoinCommands
	Spaces *usecases.SpaceCommands
	// Server is what it answers a machine that joins.
	Server chan join.Outcome
	// WhenEnded may be nil. It is called as the node has ended for the member.
	WhenEnded func()

	sync.Mutex // over the rest
	// Shown is the status.
	Shown agent.Status
	Diag  agent.Diagnostics
	// HostParts is whether the last Diagnose asked for them, nil before one.
	HostParts *bool
	// Fail is what becomes of every change.
	Fail error
	// Changes counts what was asked, but for what the use cases refused.
	Changes int
	// Joining is what was last recorded of it, nil for nothing.
	Joining *domain.JoinRecord
	// Next is the space to go on in, zero without a switch.
	Next netmap.SpaceID

	choices ports.Choices
	signing ed25519.PrivateKey
}

// New is a machine with the status st, whose map offers it the exits and entry nodes there.
func New(t *testing.T, st agent.Status) *Machine {
	t.Helper()
	_, signing, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := &Machine{Shown: st, Space: netmap.SpaceID{0xab, 1}, Switches: netmap.Switches{LAN: true}, Server: make(chan join.Outcome, 4), signing: signing}
	if m.choices, err = folder.In(trusteddirtest.TempDir(t)).Choices(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	if st.NoSpace {
		m.Spaces = &usecases.SpaceCommands{Files: on{m}, LeaveActive: func(context.Context) error { return domain.ErrNoSpace }}
		m.Device, m.Join = &usecases.DeviceCommands{}, &usecases.JoinCommands{Spaces: m.Spaces, Joins: on{m}, Server: on{m}, Log: log,
			KillSwitch: on{m}, Settings: &usecases.SettingsQuery{Choices: on{m}}, Subnets: on{m}.Subnets, Report: on{m}}
		m.Spaces.Restart = m.Join.Restart
		m.Spaces.Resume(m.others())
		if err := m.Join.Resume(nil); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { defer close(ended); m.Join.Run(ctx) }()
		t.Cleanup(func() { stop(); <-ended })
		return m
	}
	keys := keyfile.NewNodeKeys()
	trust, envelope := m.FirstMap(t, keys)
	first, err := netmap.Verify(envelope, trust)
	if err != nil {
		t.Fatal(err)
	}
	member, err := domain.NewMembership(first, keys.Map, keys.ID, st.ClosedOff(), func(s netmap.Section) (netmap.Section, []domain.Rejected) {
		s.Presets.Chain, s.Presets.Exits = "any", st.Exits
		for _, entry := range st.EntryNodes {
			l := netmap.Link{Peer: entry.ID}
			for _, tr := range entry.Transports {
				l.Endpoints = append(l.Endpoints, netmap.Endpoint{Transport: tr.Name, FallbackOnly: tr.FallbackOnly})
			}
			s.Links = append(s.Links, l)
		}
		return s, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Device = &usecases.DeviceCommands{
		MapCommands: usecases.MapCommands{Member: member, Conn: domain.NewConnection(st.Connection == domain.ConnectionRunning, false),
			SettingsQuery: usecases.SettingsQuery{Choices: on{m}}, Report: on{m}, Log: log},
		Space: on{m}, Turns: on{m}, Plane: on{m}, KillSwitch: on{m}, Host: on{m}, View: on{m},
	}
	if st.Connection == domain.ConnectionRunning {
		_ = m.Device.Conn.Started()
	}
	m.Spaces = &usecases.SpaceCommands{Member: member, Active: domain.Space{ID: trust.SpaceID, Active: true}, ActiveName: func() string { return m.Status().SpaceName }, Files: on{m}, Restart: m.Device.Restart, LeaveActive: m.Device.Leave}
	m.Spaces.Resume(m.others())
	m.Join = &usecases.JoinCommands{Spaces: m.Spaces, Joins: on{m}, Log: log}
	if err := m.Join.Resume(nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *Machine) others() domain.Spaces {
	return slices.DeleteFunc(slices.Clone(m.Shown.Spaces), func(s domain.Space) bool { return s.Active })
}

// FirstMap is one that has a place for keys' node.
func (m *Machine) FirstMap(t *testing.T, keys keyfile.NodeKeys) (netmap.Trust, []byte) {
	t.Helper()
	trust := netmap.Trust{SpaceID: m.Space, SigningKey: m.signing.Public().(ed25519.PublicKey), RecoveryKey: make([]byte, ed25519.PublicKeySize)}
	envelope, err := netmap.Build(m.signing, netmap.Contents{SpaceID: trust.SpaceID, Version: 7, RecoveryKey: trust.RecoveryKey,
		Recipients: []netmap.Recipient{{Key: keys.Map.Public(), Section: netmap.Section{Node: netmap.NodeSettings{ID: keys.ID, Switches: m.Switches,
			IPv4: netip.MustParseAddr("100.64.0.1"), IPv4Network: netip.MustParsePrefix("100.64.0.0/10"),
			IPv6: netip.MustParseAddr("fd00:1:2::1"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return trust, envelope
}

// Link is a join link that lasts an hour.
func Link(t *testing.T) string {
	t.Helper()
	signing, _, _ := ed25519.GenerateKey(nil)
	text, err := join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: netip.MustParseAddrPort("192.0.2.1:443"), Credential: []byte("the secret of the place, in a link")},
		Space:  netmap.NewSpaceID(), SigningKey: signing, Admin: netmap.GenerateNodeKey().Public(), Until: time.Now().Add(time.Hour),
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (m *Machine) Status() agent.Status {
	m.Lock()
	defer m.Unlock()
	return m.Shown
}

func (m *Machine) Diagnose(_ context.Context, withHostParts bool) agent.Diagnostics {
	m.Lock()
	defer m.Unlock()
	m.HostParts = &withHostParts
	d := m.Diag
	d.Status, d.HostParts = m.Shown, withHostParts
	return d
}

func (m *Machine) change() error {
	m.Lock()
	defer m.Unlock()
	m.Changes++
	return m.Fail
}

func (m *Machine) show(f func(st *agent.Status)) {
	m.Lock()
	defer m.Unlock()
	f(&m.Shown)
}

// on is every port of a Machine.
type on struct{ *Machine }

func (m on) Take(ctx context.Context, do func(context.Context) error) (<-chan error, error) {
	err := m.change()
	if err == nil {
		err = do(ctx)
	}
	done := make(chan error, 1)
	done <- err
	return done, nil
}

func (m on) Ended() {
	if m.WhenEnded != nil {
		m.WhenEnded()
	}
}

func (m on) Get() domain.Choices { return m.choices.Get() }

func (m on) Change(c domain.Choices) error {
	if err := m.change(); err != nil {
		return err
	}
	return m.choices.Change(c)
}

func (m on) Chose(own domain.Choices, s domain.Settings) {
	m.show(func(st *agent.Status) {
		st.ConnectOnBoot, st.Mode = s.ConnectOnBoot, s.Mode
		if own.AddressRules != nil {
			st.AddressRules = *own.AddressRules
		}
	})
}

func (m on) Took(s domain.Settings) {
	m.show(func(st *agent.Status) {
		st.SplitTunnel, st.Exit = s.Rules.SplitTunnel.String(), s.Rules.Exit
		if len(st.Exits) > 0 {
			st.Exit = cmp.Or(st.Exit, st.Exits[0])
		}
		for i, entry := range st.EntryNodes {
			st.EntryNodes[i].Choice = s.Transports[entry.ID]
		}
	})
}

func (m on) MapRefused() {}

func (m on) KillSwitch(k domain.KillSwitchStatus) {
	m.show(func(st *agent.Status) { st.KillSwitch = k })
}

func (m on) Show() { m.show(func(st *agent.Status) { st.Connection = m.Device.Conn.State() }) }

func (m on) Start(_ context.Context, up func()) error {
	up()
	m.show(func(st *agent.Status) { st.DataPlane = &dataplane.Status{MTU: 1328, IPv6: true} })
	return nil
}

func (m on) Stop() { m.show(func(st *agent.Status) { st.DataPlane = nil }) }

func (m on) Activate(id netmap.SpaceID) error {
	m.show(func(st *agent.Status) { m.Next, st.Space = id, id })
	return nil
}

func (m on) LeaveOther(id netmap.SpaceID) error {
	m.show(func(st *agent.Status) {
		st.Spaces = slices.DeleteFunc(slices.Clone(st.Spaces), func(s domain.Space) bool { return s.ID == id })
	})
	return nil
}

func (on) Use(domain.Settings)                                        {}
func (on) Apply(context.Context, netmap.NodeID)                       {}
func (on) LayOut() error                                              { return nil }
func (on) SendDirect([]netip.Prefix)                                  {}
func (on) Rest(bool) <-chan struct{}                                  { return nil }
func (on) Moved(bool)                                                 {}
func (on) Refresh() <-chan struct{}                                   { return nil }
func (on) Entries() ([]netip.AddrPort, bool)                          { return nil, true }
func (on) Names() ports.Names                                         { return ports.Names{} }
func (on) Hold(context.Context, domain.MayLeave, bool) error          { return nil }
func (on) Remove() error                                              { return nil }
func (on) Enter(bool)                                                 {}
func (on) RunPrograms(context.Context)                                {}
func (on) Subnets() []netip.Prefix                                    { return nil }
func (on) Clean() []string                                            { return nil }
func (on) Leave() error                                               { return nil }
func (on) OutsideSpace() bool                                         { return true }
func (on) Transports() []string                                       { return nil }
func (on) Stopped() *domain.JoinRecord                                { return nil }
func (on) Code(join.Link, domain.JoinRecord) string                   { return JoinCode }
func (on) MakeNode(*domain.Joining, netmap.NodeID, *netmap.Map) error { return nil }

func (m on) Save(j *domain.Joining) error {
	if err := m.change(); err != nil {
		return err
	}
	m.Lock()
	defer m.Unlock()
	m.Joining = new(j.Record())
	return nil
}

func (m on) StopJoin() error {
	if err := m.change(); err != nil {
		return err
	}
	m.Lock()
	defer m.Unlock()
	m.Joining = nil
	return nil
}

func (m on) Ask(ctx context.Context, _ join.Link, _ domain.JoinRecord, news chan<- ports.JoinNews) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case o := <-m.Server:
			a := &join.Answer{Outcome: o}
			if o == join.Approved {
				a.Approval = &join.Approval{}
			}
			news <- ports.JoinNews{Answer: a}
		}
	}
}

func (m on) FirstMap(context.Context, join.Link, domain.JoinRecord, join.Approval, func(bool)) (*netmap.Map, error) {
	return nil, m.change()
}
