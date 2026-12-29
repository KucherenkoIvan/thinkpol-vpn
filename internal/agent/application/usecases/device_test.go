package usecases_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var first, second = netmap.NodeID{1}, netmap.NodeID{2}

// device is everything a DeviceCommands needs, in memory. It fails the test where the kill
// switch comes too late: after the tunnel went, or after what shows the status.
type device struct {
	*usecases.DeviceCommands
	t *testing.T
	// turn is held by who has the node do something.
	turn chan struct{}

	choices  domain.Choices
	storeErr error
	onStore  func()
	recorded *bool

	up       bool
	startErr error
	runs     domain.Settings // what the data plane goes by

	held   domain.ConnectionState // what the kill switch was last told
	heldOn bool

	shown       domain.ConnectionState
	shownChoice domain.Settings

	entered, programs int
	// stopTakes is how long the data plane takes to stop.
	stopTakes time.Duration
	// follows counts what the kill switch was told, each ending in followErr.
	follows   int
	followErr error
	// openedUp: it was last removed with the tunnel up. wentOpen is openedUp as the tunnel
	// last went.
	openedUp, wentOpen bool
	// mapFor is a newer map of the space, to is whom it has a section for.
	mapFor func(version uint64, to netmap.NodePrivateKey, egress bool) []byte
	key    netmap.NodePrivateKey
	// defaults are the space's in the next mapFor.
	defaults netmap.Defaults
	rest     func(resting bool) <-chan struct{}
	refresh  chan struct{}

	cleaned  bool
	leaveErr error
}

func (d *device) loop() *usecases.LoopCommands { return (*usecases.LoopCommands)(d.DeviceCommands) }

func newDevice(t *testing.T, connect bool) *device {
	t.Helper()
	return newDeviceOn(t, connect, false)
}

// newDeviceOn has a map that asks the device to serve, with egress.
func newDeviceOn(t *testing.T, connect, egress bool) *device {
	t.Helper()
	public, signing, _ := ed25519.GenerateKey(nil)
	key, node, id := netmap.GenerateNodeKey(), netmap.NodeID{9}, netmap.NewSpaceID()
	settings := netmap.NodeSettings{ID: node,
		IPv4: netip.MustParseAddr("100.64.0.1"), IPv4Network: netip.MustParsePrefix("100.64.0.0/10"),
		IPv6: netip.MustParseAddr("fd00:1:2::1"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}
	d := &device{t: t, turn: make(chan struct{}, 1), key: key}
	mapFor := func(version uint64, to netmap.NodePrivateKey, egress bool) []byte {
		settings.Defaults = d.defaults
		settings.Switches = netmap.Switches{LAN: !egress, Tunnel: !egress, Egress: egress}
		b, err := netmap.Build(signing, netmap.Contents{SpaceID: id, Version: version, RecoveryKey: make([]byte, ed25519.PublicKeySize),
			Recipients: []netmap.Recipient{{Key: to.Public(), Section: netmap.Section{Node: settings}}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	m, err := netmap.Verify(mapFor(1, key, egress), netmap.Trust{SpaceID: id, SigningKey: public})
	if err != nil {
		t.Fatal(err)
	}
	member, err := domain.NewMembership(m, key, node, false, func(s netmap.Section) (netmap.Section, []domain.Rejected) {
		udp := []netmap.Endpoint{{Transport: "udp"}, {Transport: "reality"}}
		s.Links = []netmap.Link{{Peer: first, Endpoints: udp}, {Peer: second, Endpoints: udp}}
		return s, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d.mapFor = mapFor
	d.DeviceCommands = &usecases.DeviceCommands{
		MapCommands: usecases.MapCommands{Member: member, SettingsQuery: usecases.SettingsQuery{Choices: store{d}}, Report: d, Log: slog.New(slog.DiscardHandler)},
		Turns:       turns{d}, Record: record{d}, Plane: plane{d}, KillSwitch: killSwitch{d}, Host: d, View: d, Space: space{d},
	}
	d.Restore(false)
	if connect {
		if err := d.Connect(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

type turns struct{ *device }

func (d turns) Take(ctx context.Context, do func(context.Context) error) (<-chan error, error) {
	select {
	case d.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		err := do(context.Background())
		<-d.turn
		done <- err
	}()
	return done, nil
}

func (turns) Ended() {}

type store struct{ *device }

func (d store) Get() domain.Choices { return d.choices }

func (d store) Change(c domain.Choices) error {
	if d.storeErr != nil {
		return d.storeErr
	}
	if d.onStore != nil {
		d.onStore()
	}
	for to, chosen := range map[**bool]*bool{&d.choices.KillSwitch: c.KillSwitch, &d.choices.ConnectOnBoot: c.ConnectOnBoot} {
		if chosen != nil {
			*to = chosen
		}
	}
	if c.Mode != nil {
		d.choices.Mode = c.Mode
	}
	if c.SplitTunnel != nil {
		d.choices.SplitTunnel = c.SplitTunnel
	}
	if c.AddressRules != nil {
		d.choices.AddressRules = c.AddressRules
	}
	if c.Apps != nil {
		d.choices.Apps = c.Apps
	}
	if c.Transports != nil {
		next := domain.TransportChoices{}
		for _, some := range []domain.TransportChoices{d.choices.Transports, c.Transports} {
			for entry, choice := range some {
				next[entry] = choice
			}
		}
		d.choices.Transports = next
	}
	return nil
}

type record struct{ *device }

func (d record) Load() (connect, ok bool, err error) {
	return d.recorded != nil && *d.recorded, d.recorded != nil, nil
}
func (d record) Save(connect bool) error { d.recorded = &connect; return nil }

type plane struct{ *device }

func (d plane) Use(s domain.Settings) { d.runs = s }

func (d plane) Start(_ context.Context, up func()) error {
	if d.startErr != nil {
		return d.startErr
	}
	d.up = true
	up()
	return nil
}

func (d plane) Apply(context.Context, netmap.NodeID) {
	if d.Settings().KillSwitch && !d.heldOn {
		d.t.Error("a map that turns the kill switch on reaches the tunnel first")
	}
}

func (plane) LayOut() error      { return nil }
func (plane) Names() ports.Names { return ports.Names{} }

func (d plane) Stop() {
	if d.up && d.Conn.State() == domain.ConnectionStarting && (d.held != domain.ConnectionStarting || !d.heldOn) {
		d.t.Error("the tunnel goes down to come back before the kill switch holds")
	}
	if d.stopTakes > 0 {
		bubble.Sleep(d.stopTakes)
	}
	d.up, d.wentOpen = false, d.openedUp
}

type killSwitch struct{ *device }

func (d killSwitch) follow(ctx context.Context, on bool) error {
	if d.follows++; ctx.Err() != nil || d.followErr != nil {
		return errors.Join(ctx.Err(), d.followErr)
	}
	d.held, d.heldOn, d.openedUp = d.Conn.State(), on, !on && d.up
	return nil
}

func (d killSwitch) Hold(ctx context.Context, _ domain.MayLeave, _ bool) error {
	return d.follow(ctx, true)
}
func (d killSwitch) Remove() error { return d.follow(context.Background(), false) }

func (plane) SendDirect([]netip.Prefix)           {}
func (p plane) Rest(resting bool) <-chan struct{} { return p.rest(resting) }
func (plane) Moved(bool)                          {}
func (p plane) Refresh() <-chan struct{}          { return p.refresh }
func (plane) Entries() ([]netip.AddrPort, bool)   { return nil, true }

func (d *device) RunPrograms(context.Context) { d.programs++ }

func (d *device) Enter(bool) {
	d.entered++
	if d.held != d.Conn.State() {
		d.t.Error("the machine is taken before the kill switch is as it should be")
	}
}

func (d *device) Clean() []string {
	if d.up {
		d.t.Error("the machine is left with the tunnel up")
	}
	d.cleaned = true
	return nil
}

type space struct{ *device }

func (d space) Leave() error {
	if !d.cleaned {
		d.t.Error("the space is left with the node still on the machine")
	}
	return d.leaveErr
}

func (d *device) Show() {
	if d.shown = d.Conn.State(); d.shown != d.held {
		d.t.Errorf("%s is shown while the kill switch is as for %s", d.shown, d.held)
	}
}

func (d *device) Chose(domain.Choices, domain.Settings) {}
func (d *device) Took(s domain.Settings)                { d.shownChoice = s }
func (d *device) MapRefused()                           {}
func (d *device) KillSwitch(domain.KillSwitchStatus)    {}
func (d *device) Subnets() []netip.Prefix               { return nil }

// Whatever is asked of the node, the kill switch and the status have followed once the
// caller hears of it.
func TestAnAnswerComesOnceEverythingFollowed(t *testing.T) {
	off := domain.TransportChoice{Off: true}
	for name, tc := range map[string]struct {
		ask  func(d *device, ctx context.Context) error
		want domain.ConnectionState
	}{
		"a disconnect":    {(*device).disconnects, domain.ConnectionStopped},
		"a quit":          {func(d *device, ctx context.Context) error { return d.Quit(ctx) }, domain.ConnectionStopped},
		"leaving":         {func(d *device, ctx context.Context) error { return d.Leave(ctx) }, domain.ConnectionStopped},
		"another mode":    {func(d *device, ctx context.Context) error { return d.SetMode(ctx, domain.ModeLAN) }, domain.ConnectionRunning},
		"a split tunnel":  {func(d *device, ctx context.Context) error { return d.SetSplitTunnel(ctx, "off") }, domain.ConnectionRunning},
		"an entry node":   {func(d *device, ctx context.Context) error { return d.SetTransports(ctx, first, off) }, domain.ConnectionRunning},
		"the kill switch": {func(d *device, ctx context.Context) error { return d.SetKillSwitch(ctx, true) }, domain.ConnectionRunning},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDevice(t, true)
			if err := tc.ask(d, t.Context()); err != nil {
				t.Fatal(err)
			}
			if d.shown != tc.want || d.held != tc.want || d.up != (tc.want == domain.ConnectionRunning) {
				t.Errorf("shown %s, the kill switch as for %s, the tunnel up %v", d.shown, d.held, d.up)
			}
			if d.heldOn != (d.choices.KillSwitch != nil && *d.choices.KillSwitch) {
				t.Errorf("the kill switch holds: %v", d.heldOn)
			}
		})
	}
}

// Refresh waits outside the node's turn until the links are known, and says no error if that
// takes too long, the turn itself included.
func TestARefreshWaitsForTheLinksAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(t, true)
		d.refresh = make(chan struct{})
		d.rest = func(bool) <-chan struct{} { return nil }
		start := time.Now()
		if err := d.Refresh(t.Context()); err != nil || time.Since(start) != 10*time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
		over := make(chan error, 1)
		go func() { over <- d.Refresh(t.Context()) }()
		synctest.Wait()
		if err := d.Rest(t.Context(), false); err != nil || len(over) != 0 { // its turn comes
			t.Errorf("%v; the refresh is over: %v", err, len(over) != 0)
		}
		close(d.refresh)
		if err := <-over; err != nil {
			t.Error(err)
		}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if err := d.Refresh(gone); !errors.Is(err, context.Canceled) {
			t.Errorf("a caller that has gone hears %v", err)
		}
		if err := new(usecases.DeviceCommands).Refresh(t.Context()); err != nil {
			t.Errorf("in no space: %v", err)
		}
	})
}

// Rest waits outside the node's turn, no longer than its caller does, and only for the rest.
func TestRestWaitsForTheLinksAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(t, true)
		suspended := make(chan struct{})
		rests := false
		d.rest = func(resting bool) <-chan struct{} { rests = resting; return suspended }
		soon, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := d.Rest(soon, true); !errors.Is(err, context.DeadlineExceeded) || !rests {
			t.Errorf("%v although the links are open; at rest: %v", err, rests)
		}
		rested := make(chan error, 1)
		go func() { rested <- d.Rest(t.Context(), true) }()
		synctest.Wait()
		if err := d.Rest(t.Context(), false); err != nil { // its turn comes
			t.Error(err)
		}
		if rests || len(rested) != 0 {
			t.Errorf("at rest: %v; the wait is over: %v", rests, len(rested) != 0)
		}
		close(suspended)
		if err := <-rested; err != nil {
			t.Error(err)
		}
	})
}

func (d *device) disconnects(ctx context.Context) error { return d.Disconnect(ctx) }

// A caller that leaves before the node's turn for it changed nothing. One that leaves after
// hears what became of a choice, which is stored and followed.
func TestAChoiceIsTakenWholeOrNotAtAll(t *testing.T) {
	for name, choose := range map[string]func(d *device, ctx context.Context) error{
		"a split tunnel":  func(d *device, ctx context.Context) error { return d.SetSplitTunnel(ctx, "off") },
		"the kill switch": func(d *device, ctx context.Context) error { return d.SetKillSwitch(ctx, true) },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDevice(t, true)
			chosen := func() bool { return d.choices.SplitTunnel != nil || d.choices.KillSwitch != nil }
			gone, leave := context.WithCancel(t.Context())
			leave()
			d.turn <- struct{}{} // the node is busy
			if err := choose(d, gone); !errors.Is(err, context.Canceled) || chosen() {
				t.Errorf("not taken: %v, chosen %v", err, chosen())
			}
			<-d.turn
			d.storeErr = errors.New("disk full")
			if err := choose(d, t.Context()); !errors.Is(err, d.storeErr) || d.runs.Rules.SplitTunnel != rules.SplitTunnelSpace || d.heldOn {
				t.Errorf("not stored: %v, runs %+v, held %v", err, d.runs, d.heldOn)
			}
			d.storeErr = nil
			leaving, leave := context.WithCancel(t.Context())
			d.onStore = leave
			if err := choose(d, leaving); err != nil || !chosen() || d.shownChoice.Rules.SplitTunnel != d.Settings().Rules.SplitTunnel {
				t.Errorf("taken: %v, chosen %v, shown %+v", err, chosen(), d.shownChoice)
			}
		})
	}
}

// Two choices made at once are each checked against what the other left: of two entry
// nodes turned off together one is the last that is on, and that is a disconnect.
func TestTwoEntryNodesTurnedOffAtOnceDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(t, true)
		d.turn <- struct{}{} // the node is busy, so both wait
		var both sync.WaitGroup
		for _, entry := range []netmap.NodeID{first, second} {
			both.Go(func() {
				if err := d.SetTransports(t.Context(), entry, domain.TransportChoice{Off: true}); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		<-d.turn
		both.Wait()
		if off := d.Settings().Transports; off[first].Off == off[second].Off || d.shown != domain.ConnectionStopped {
			t.Errorf("chosen %+v, connection %s", off, d.shown)
		}
	})
}

// A start that fails on a Connect leaves the node down, and a restart in this boot down
// too. One that fails as the mode changes is tried again.
func TestAStartThatFails(t *testing.T) {
	d := newDevice(t, false)
	d.startErr = errors.New("no TUN")
	if err := d.Connect(t.Context()); !errors.Is(err, d.startErr) || d.shown != domain.ConnectionStopped || *d.recorded {
		t.Errorf("a connect: %v, connection %s, recorded %v", err, d.shown, *d.recorded)
	}
	d = newDevice(t, true)
	d.startErr = errors.New("no TUN")
	if err := d.SetMode(t.Context(), domain.ModeLAN); !errors.Is(err, d.startErr) || d.shown != domain.ConnectionRetrying || !*d.recorded {
		t.Errorf("a mode: %v, connection %s, recorded %v", err, d.shown, *d.recorded)
	}
	d.startErr = nil
	if d.loop().Retry(t.Context()); d.Conn.State() != domain.ConnectionRunning || d.runs.Mode != domain.ModeLAN {
		t.Errorf("retried: connection %s, mode %s", d.Conn.State(), d.runs.Mode)
	}
}

// A member's machine that starts on a map asking it to serve is left as it was found,
// until a map asks something else of it, be it to go.
func TestAMachineIsEnteredOnce(t *testing.T) {
	d := newDeviceOn(t, false, true)
	if err := d.loop().Begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.loop().TakeMap(t.Context(), d.mapFor(2, d.key, true))
	if d.entered != 0 {
		t.Error("entered while asked to serve")
	}
	d.loop().TakeMap(t.Context(), d.mapFor(3, netmap.GenerateNodeKey(), false))
	if d.entered != 1 || d.programs != 0 {
		t.Errorf("removed, entered %d times, programs started %d times", d.entered, d.programs)
	}
	d.loop().TakeMap(t.Context(), d.mapFor(4, d.key, false))
	if d.entered != 1 || d.programs != 1 {
		t.Errorf("back, entered %d times, programs started %d times", d.entered, d.programs)
	}
}

// A map's defaults are settled before anything of the map is in force, the kill switch it
// turns on first, and go with the next map that has none. A member's choice stays.
func TestAMapsDefaultsAreTakenAsAChoiceIs(t *testing.T) {
	d := newDevice(t, true)
	d.loop().TakeMap(t.Context(), d.mapFor(2, d.key, false)) // the machine is entered
	d.defaults = netmap.Defaults{KillSwitch: new(true), SplitTunnel: netmap.SplitTunnelOff, ConnectOnBoot: new(true)}
	d.loop().TakeMap(t.Context(), d.mapFor(3, d.key, false))
	if !d.heldOn || d.runs.Rules.SplitTunnel != rules.SplitTunnelOff || d.shownChoice.Rules.SplitTunnel != rules.SplitTunnelOff || !d.Settings().ConnectOnBoot {
		t.Errorf("held %v, runs %+v, shown %+v", d.heldOn, d.runs, d.shownChoice)
	}
	if err := d.SetSplitTunnel(t.Context(), "domestic-direct"); err != nil {
		t.Fatal(err)
	}
	d.defaults = netmap.Defaults{}
	d.loop().TakeMap(t.Context(), d.mapFor(4, d.key, false))
	if s := d.Settings(); s.KillSwitch || s.ConnectOnBoot || d.runs.Rules.SplitTunnel != rules.SplitTunnelDomesticDirect {
		t.Errorf("taken back: %+v, runs %+v", s, d.runs)
	}
}

func TestASiteNeedsASystemThatRoutesByName(t *testing.T) {
	d := newDevice(t, true)
	d.loop().TakeMap(t.Context(), d.mapFor(2, d.key, false))
	own := []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDomainSuffix, Value: "a.example"}, Action: netmap.Direct}}
	if err := d.SetAddressRules(t.Context(), own); !errors.Is(err, domain.ErrNamesUnsupported) || d.choices.AddressRules != nil {
		t.Errorf("without: %v, stored %v", err, d.choices.AddressRules)
	}
	d.RoutesSites = true
	if err := d.SetAddressRules(t.Context(), own); err != nil || !slices.Equal(d.Settings().Rules.Rules, own) {
		t.Errorf("with: %v, has %v", err, d.Settings().Rules.Rules)
	}
}

// A phone's own list goes ahead of the space's, an empty one too, and a computer has none
// whatever the map says.
func TestOnlyAPhoneHasAppsOutsideTheTunnel(t *testing.T) {
	d := newDevice(t, true)
	d.defaults = netmap.Defaults{Apps: []string{"org.example.a"}}
	d.loop().TakeMap(t.Context(), d.mapFor(2, d.key, false))
	if err := d.SetApps(t.Context(), nil); !errors.Is(err, domain.ErrAppsUnsupported) || d.choices.Apps != nil {
		t.Errorf("a computer: %v, stored %v", err, d.choices.Apps)
	}
	if s := d.Settings(); s.Rules.Apps != nil || s.Sources["apps"] != "" {
		t.Errorf("a computer has %v from %q", s.Rules.Apps, s.Sources["apps"])
	}
	d.PicksApps = true
	d.loop().TakeMap(t.Context(), d.mapFor(3, d.key, false))
	if !slices.Equal(d.runs.Rules.Apps, d.defaults.Apps) {
		t.Errorf("the space's: runs %v", d.runs.Rules.Apps)
	}
	if err := d.SetApps(t.Context(), []string{"org.example.b", "no app"}); !errors.Is(err, domain.ErrBadApp) {
		t.Errorf("a bad name: %v", err)
	}
	for _, own := range [][]string{{"org.example.b"}, {}} {
		if err := d.SetApps(t.Context(), own); err != nil {
			t.Fatal(err)
		}
		if s := d.Settings(); !slices.Equal(d.runs.Rules.Apps, own) || s.Sources["apps"] != domain.FromMember {
			t.Errorf("runs %v, want %v; from %q", d.runs.Rules.Apps, own, s.Sources["apps"])
		}
	}
}

// A data plane that is slow to stop takes nothing of the kill switch's time.
func TestAStopLeavesTheKillSwitchItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(t, true)
		d.stopTakes = 11 * time.Second
		if d.loop().End(10 * time.Second); d.held != domain.ConnectionStopped {
			t.Errorf("the kill switch is left as for %s", d.held)
		}
	})
}

func TestAToggleSaysHowTheKillSwitchIs(t *testing.T) {
	for _, tc := range []struct {
		on   bool
		err  error
		want domain.KillSwitchError
	}{
		{true, errors.New("nftables says no"), domain.KillSwitchApplyFailed},
		{false, errors.New("nftables says no"), domain.KillSwitchRemoveFailed},
		{true, ports.ErrKillSwitchUnsupported, domain.KillSwitchUnsupported},
	} {
		d := newDevice(t, false)
		d.follows, d.followErr = 0, tc.err
		var not *domain.KillSwitchNotEnforcedError
		if err := d.SetKillSwitch(t.Context(), tc.on); !errors.As(err, &not) || not.Reason != tc.want || d.follows != 1 {
			t.Errorf("on %v: told %v after %d tries, want %s", tc.on, err, d.follows, tc.want)
		}
	}
}

// A kill switch that can't be removed must fail the quit with the tunnel still up.
func TestAQuitOpensTheKillSwitchFirst(t *testing.T) {
	d := newDevice(t, true)
	if err := d.SetKillSwitch(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	d.followErr = errors.New("nftables says no")
	if err := d.Quit(t.Context()); !errors.As(err, new(*domain.KillSwitchNotEnforcedError)) || !d.up {
		t.Fatalf("it stays, and the quit says %v with the tunnel up %v", err, d.up)
	}
	d.followErr = nil
	if err := d.Quit(t.Context()); err != nil || d.up || !d.wentOpen {
		t.Errorf("%v, the tunnel up %v, gone after the kill switch %v", err, d.up, d.wentOpen)
	}
}

// A machine that can't leave its space stays its node: disconnected, for its member to connect
// or to leave again.
func TestAMachineThatCantLeaveStays(t *testing.T) {
	d := newDevice(t, true)
	d.leaveErr = errors.New("a disk that is read-only")
	if err := d.Leave(t.Context()); !errors.Is(err, d.leaveErr) || d.Conn.HasQuit() || d.up {
		t.Fatalf("%v, ended %v, the tunnel up %v", err, d.Conn.HasQuit(), d.up)
	}
	if err := d.Connect(t.Context()); err != nil || !d.up {
		t.Fatalf("connecting again: %v", err)
	}
	d.leaveErr = nil
	if err := d.Leave(t.Context()); err != nil || !d.Conn.Restarts() {
		t.Errorf("%v, left %v", err, d.Conn.Restarts())
	}
}

// Nothing is touched for a service that would end without its space.
func TestAServiceWithFilesElsewhereCantLeave(t *testing.T) {
	d := newDevice(t, true)
	if err := d.SetKillSwitch(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	d.Space = nil
	if err := d.Leave(t.Context()); !errors.Is(err, domain.ErrFilesElsewhere) || !d.up || !d.heldOn {
		t.Errorf("%v, the tunnel up %v, the kill switch on %v", err, d.up, d.heldOn)
	}
}
