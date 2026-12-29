package supervisor

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/gate"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var ErrUnsupported = errors.New("supervisor: needs Linux")

var ErrNoReport = errors.New("supervisor: the worker gave no report")

const (
	// LinkPrefix starts the name of every space's veth end in the root
	// namespace; links with it are a dead supervisor's leftovers.
	LinkPrefix     = "tp-space"
	SpaceInterface = "veth0"
	TableName      = "thinkpol-supervisor"
	// ArpTableName is a table of its own: the inet family doesn't see ARP.
	ArpTableName = "thinkpol-supervisor-arp"
	// DefaultUIDBase is the first worker's host uid and gid; slot n's is
	// DefaultUIDBase+n. The range is above SSSD's default id-mapping ceiling
	// (2 000 200 000) and below 2^31, clear of real users; it needs no passwd
	// entries.
	DefaultUIDBase = 2_000_300_000
	// GateUID is whom the gate runs as: below every worker's and every transport's
	// program's (package plugins).
	GateUID = DefaultUIDBase - 1
	// OutletUID is whom a member's machine's outlet runs as.
	OutletUID = GateUID - 1
)

var (
	// DefaultTransitIPv4 holds a /30 per slot. Link-local, so it never
	// collides with an overlay (100.64.0.0/10) or a provider's network, and
	// clear of the cloud metadata address 169.254.169.254.
	DefaultTransitIPv4 = netip.MustParsePrefix("169.254.100.0/22")
	// DefaultTransitIPv6 holds a /64 per slot.
	DefaultTransitIPv6 = netip.MustParsePrefix("fd74:7073:7061::/48")
)

// Listener is one of the node's public listeners, from the node owner's map: guest
// spaces never open ports.
type Listener struct {
	// Transport is the transport's name in the map; it must be a
	// transport.PacketRoutable or a transport.StreamRoutable in
	// Options.Transports.
	Transport string
	Address   string
	Settings  []byte
	// Interface, if set, is the only one that it takes connections by. A server's take
	// them by all.
	Interface string
}

// ListenerInfo is of a listener that serves, and the node's own business: none of it
// goes into any space's telemetry. The counts are the gate's word, up to CountersInterval
// old, and start again with it.
type ListenerInfo struct {
	Transport string
	Address   string
	gate.Counts
}

type Space struct {
	ID netmap.SpaceID
	// Config is the worker's opaque configuration, sent to every incarnation
	// after Init and to the running worker when it changes.
	Config []byte
	// Seeds, if set, returns the space's blob seeds: the lists its map names
	// that the node was provisioned with. The supervisor keeps no copy: it is
	// called at each worker process's start and config change, and each seed
	// goes to a process once, before the config.
	Seeds func() [][]byte `json:"-"`
	// Egress is the families the space may reach the internet in, counted only
	// where the uplink carries them.
	Egress EgressGrant
	// Dials are the endpoints the space's worker dials. They leave by the
	// uplink, or Options.EgressInterface, whatever Egress says.
	Dials []Dial
	// Networks are the space's own: no p2p link goes there (learned.Check).
	Networks []netip.Prefix
	// Inbound is, per transport name, the links the space's own map says to
	// accept. Each link's Space is stamped with ID, whatever it said.
	Inbound map[string][]transport.PeerLink
}

// EgressGrant is enforced in the root namespace, and again in the space's own. A
// family granted that the uplink doesn't carry is refused with ICMP "no route", so
// clients fall back to the other at once instead of timing out.
type EgressGrant struct {
	IPv4, IPv6 bool
}

// Dial is an endpoint a space's worker dials; Network is "udp" or "tcp". From, if set,
// is the source port: a worker's own socket's, on an address learned from a peer.
type Dial struct {
	Address netip.AddrPort
	Network string
	From    uint16
	// ByEgressInterface: by Options.EgressInterface, which must be set, and nothing
	// else.
	ByEgressInterface bool
}

type EgressInfo struct {
	// Interface is Options.EgressInterface.
	Interface string
	// Uplink is the interface the spaces' members leave by: Interface, or the
	// root namespace's default route's without one. It is empty when there is
	// none (Err says why), and then no space has egress.
	Uplink                   string
	IPv4, IPv6               bool
	Forwarding4, Forwarding6 bool
	Err                      EgressError
}

// EgressError is a code; the supervisor's log has the detail.
type EgressError string

const (
	EgressNoDefaultRoute EgressError = "no_default_route" // egress.ErrNoUplink
	// EgressInterfaceDown: Options.EgressInterface is missing, down or without
	// an address.
	EgressInterfaceDown EgressError = "interface_down"
	// EgressUplinkUnusable: the interface has a name the tables can't match
	// exactly, or the one named needs a gateway.
	EgressUplinkUnusable EgressError = "uplink_unusable"
	EgressUplinkUnknown  EgressError = "uplink_unknown" // finding it, or routing to it, failed
	EgressUnsupported    EgressError = "unsupported"    // no supervisor here
)

func EgressErrorOf(err error) EgressError {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, egress.ErrNoUplink):
		return EgressNoDefaultRoute
	case errors.Is(err, egress.ErrInterfaceDown):
		return EgressInterfaceDown
	case errors.Is(err, errUplinkUnusable), errors.Is(err, egress.ErrNeedsGateway):
		return EgressUplinkUnusable
	case errors.Is(err, egress.ErrUnsupported), errors.Is(err, ErrUnsupported):
		return EgressUnsupported
	}
	return EgressUplinkUnknown
}

var errUplinkUnusable = errors.New("not an interface name the tables can match")

// MasqueradePorts is the source port range masqueraded flows get. Listeners can't
// bind inside it, so no reply to a space's flow is taken for a connection to a
// listener, or the other way round.
var MasqueradePorts = [2]uint16{32768, 60999}

// DefaultRuntimeDir holds what the supervisor changed in the root namespace's
// sysctls, for a successor to restore: a tmpfs, like the sysctls' own lifetime.
const DefaultRuntimeDir = "/run/thinkpol"

type Isolation string

const (
	// IsolationSupervisor, the default, runs each worker in namespaces of its
	// own. It needs SYS_ADMIN.
	IsolationSupervisor Isolation = "supervisor"
	// IsolationContainer takes the container the server runs in as its one
	// space's isolation, so it needs no SYS_ADMIN
	// (docs/design/server-agent.md "Container mode").
	IsolationContainer Isolation = "container"
)

var ErrOneSpace = errors.New("supervisor: container isolation serves one space: run a container per space")

// Options configures a supervisor. Zero values take the defaults; NewRoot has none.
type Options struct {
	Isolation Isolation
	// Command starts a worker; the supervisor appends "-space <id>".
	// Default: the running binary's `worker` command.
	Command []string
	// NewRoot builds the root namespace's configurator. Required.
	NewRoot func() (netcfg.Configurator, error)
	// Env is the workers' whole environment (default: empty).
	Env                      []string
	TransitIPv4, TransitIPv6 netip.Prefix
	// UIDBase is the first worker's host uid/gid (DefaultUIDBase if 0).
	UIDBase uint32
	Backoff Backoff
	// ReadyTimeout bounds a worker's start, from exec to Ready (10 s).
	ReadyTimeout time.Duration
	// StopTimeout is how long a worker gets to exit after Stop before it is
	// killed (5 s).
	StopTimeout time.Duration
	// OutputBytes bounds each space's ring of its worker's output (64 KiB);
	// worker output never reaches a disk.
	OutputBytes int
	// Output, if set, gives a writer that gets a space's worker output besides
	// the ring, or nil. Never a file. The output is the space's: the writer
	// must neutralize control bytes. A slow writer slows that worker's logging.
	Output func(space netmap.SpaceID) io.Writer
	// TakeMap gets what a space's worker says is a newer map of its space. A
	// worker is the least trusted part of a server: check it as a stranger's.
	// An error ends the worker (nil TakeMap: always).
	TakeMap func(space netmap.SpaceID, envelope []byte) error
	// Kept is what a space's worker last had Keep hold for its next process: opaque
	// here, and no more than fits a message. Nil: nothing is kept.
	Kept func(space netmap.SpaceID) []byte
	Keep func(space netmap.SpaceID, b []byte)
	// MemoryMax and PidsMax cap a worker's cgroup; zero is no limit. Without
	// cgroup v2 only PidsMax holds, as the worker's own rlimit.
	MemoryMax  int64
	PidsMax    int64
	Log        *slog.Logger
	Transports *transport.Registry
	// TransportOptions are the gate's transports' (agent.TransportOptions).
	TransportOptions map[string]json.RawMessage
	// CountersInterval is how often the gate is asked how it does, and sends each worker
	// its space's ipc.SharedCounters, for its telemetry (5 s).
	CountersInterval time.Duration
	// Uplink finds the node's uplink (egress.FindUplink).
	Uplink func() (egress.Uplink, error)
	// EgressInterface, if set, is what the spaces' members leave by, and the dials
	// with Dial.ByEgressInterface; the others still take the uplink. While it is
	// missing or down the members have no internet.
	EgressInterface string
	// EgressAllowed are destinations spaces may reach although egressBlocked
	// holds them (a provider network that is the internet to this node).
	EgressAllowed []netip.Prefix
	// ProgramUsers are whom the transports' programs run as (SetProgram). They
	// reach the internet by the uplink, and what egressBlocked holds only to
	// answer it. Container mode only.
	ProgramUsers []uint32
	// MaxFlowsPerSpace caps a space's connections through the root namespace, so
	// one space can't fill the node's conntrack table. 0: a quarter of
	// nf_conntrack_max; negative: no cap.
	MaxFlowsPerSpace int
	// RuntimeDir is where the forwarding sysctls it changed are recorded
	// (DefaultRuntimeDir).
	RuntimeDir string
	sysctls    netSysctls
	// Test-only hooks, set at New and never written afterwards.
	// unboundAccepts is the forged-ICMP tests' negative control: the accepts
	// take any established or related flow, whoever owns it. arpOnOutput is the
	// forged-ARP test's: the arp chain goes on the output hook, where a space's
	// ARP never matches.
	unboundAccepts bool           //nolint:unused // test-only, read in the linux build
	arpOnOutput    bool           //nolint:unused // test-only, read in the linux build
	failIsolation  *rebuildFailer //nolint:unused // test-only, read in the linux build
	now            func() time.Time
}

// rebuildFailer injects a failure into an isolation-table rebuild (tests).
//
//nolint:unused // test-only, read in the linux build
type rebuildFailer struct {
	armed atomic.Bool
	err   error
	// before, if set, runs just before the failure, to open a window.
	before atomic.Pointer[func()]
	// failEmpty fails the no-slot install too (New's). A test failing a
	// SetSpaces leaves it off, so a concurrent no-slot rebuild passes.
	failEmpty bool
}

//nolint:unused // test-only, read in the linux build
func (f *rebuildFailer) arm(before func()) {
	if before != nil {
		f.before.Store(&before)
	}
	f.armed.Store(true)
}

//nolint:unused // test-only, read in the linux build
func (f *rebuildFailer) disarm() {
	f.armed.Store(false)
	f.before.Store(nil)
}

//nolint:unused // test-only, read in the linux build
func (f *rebuildFailer) fail(slots int) error {
	if !f.armed.Load() || (slots == 0 && !f.failEmpty) {
		return nil
	}
	if b := f.before.Load(); b != nil {
		(*b)()
	}
	return f.err
}

// Backoff paces restarts, each delay twice the last, up to Max; a worker that ran
// for ResetAfter starts over at Initial.
type Backoff struct {
	Initial, Max, ResetAfter time.Duration
}

var DefaultBackoff = Backoff{Initial: 500 * time.Millisecond, Max: 30 * time.Second, ResetAfter: time.Minute}

func (b Backoff) next(prev, ran time.Duration) time.Duration {
	if prev == 0 || ran >= b.ResetAfter {
		return b.Initial
	}
	return min(2*prev, b.Max)
}

func (o Options) withDefaults() (Options, error) {
	o.Isolation = cmp.Or(o.Isolation, IsolationSupervisor)
	if o.Isolation != IsolationSupervisor && o.Isolation != IsolationContainer {
		return o, fmt.Errorf("supervisor: isolation %q: want %s or %s", o.Isolation, IsolationSupervisor, IsolationContainer)
	}
	o.TransitIPv4 = cmp.Or(o.TransitIPv4, DefaultTransitIPv4)
	o.TransitIPv6 = cmp.Or(o.TransitIPv6, DefaultTransitIPv6)
	o.UIDBase = cmp.Or(o.UIDBase, DefaultUIDBase)
	o.Backoff = cmp.Or(o.Backoff, DefaultBackoff)
	o.ReadyTimeout = cmp.Or(o.ReadyTimeout, 10*time.Second)
	o.StopTimeout = cmp.Or(o.StopTimeout, 5*time.Second)
	if o.Uplink == nil {
		o.Uplink = egress.FindUplink
	}
	o.RuntimeDir = cmp.Or(o.RuntimeDir, DefaultRuntimeDir)
	o.CountersInterval = cmp.Or(o.CountersInterval, 5*time.Second)
	if o.Transports == nil {
		o.Transports, _ = transport.NewRegistry()
	}
	if o.sysctls == nil {
		o.sysctls = procSysFS{root: "/proc/sys"}
	}
	o.OutputBytes = cmp.Or(o.OutputBytes, 64<<10)
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.TakeMap == nil {
		o.TakeMap = func(netmap.SpaceID, []byte) error { return errors.New("this supervisor takes no maps") }
	}
	if o.Env == nil {
		o.Env = []string{}
	}
	if o.now == nil {
		o.now = time.Now
	}
	for _, p := range o.EgressAllowed {
		if !p.IsValid() || p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return o, fmt.Errorf("supervisor: egress allowed %v: want an IPv4 or IPv6 prefix", p)
		}
	}
	switch {
	case !o.TransitIPv4.Addr().Is4() || o.TransitIPv4.Bits() > 30 || o.TransitIPv4 != o.TransitIPv4.Masked():
		return o, fmt.Errorf("supervisor: IPv4 transit %v: want a masked IPv4 prefix of /30 or more", o.TransitIPv4)
	case !o.TransitIPv6.Addr().Is6() || o.TransitIPv6.Addr().Is4In6() || o.TransitIPv6.Bits() > 64 || o.TransitIPv6 != o.TransitIPv6.Masked():
		return o, fmt.Errorf("supervisor: IPv6 transit %v: want a masked IPv6 prefix of /64 or more", o.TransitIPv6)
	case o.Backoff.Initial <= 0 || o.Backoff.Max < o.Backoff.Initial || o.Backoff.ResetAfter <= 0:
		return o, fmt.Errorf("supervisor: bad backoff %+v", o.Backoff)
	case o.MemoryMax < 0 || o.PidsMax < 0:
		return o, fmt.Errorf("supervisor: negative resource limit")
	case uint64(o.UIDBase)+uint64(o.slots()) > 1<<32-2:
		return o, fmt.Errorf("supervisor: worker user ids from %d overflow", o.UIDBase)
	}
	return o, nil
}

// maxSlots keeps link names within the kernel's 15 bytes and zone ids within
// a conntrack zone's 16 bits.
const maxSlots = 60000

func (o Options) slots() int {
	return min(1<<min(30-o.TransitIPv4.Bits(), 30), 1<<min(64-o.TransitIPv6.Bits(), 30), maxSlots)
}

type transit struct {
	root, space [2]netip.Prefix
}

func (o Options) transit(slot int) transit {
	return transitOf(o.TransitIPv4, o.TransitIPv6, slot)
}

func transitOf(transit4, transit6 netip.Prefix, slot int) transit {
	v4 := nthAddr(transit4.Addr(), uint64(slot)*4)
	v6 := nthAddr(transit6.Addr(), uint64(slot))
	return transit{
		root:  [2]netip.Prefix{netip.PrefixFrom(v4.Next(), 30), netip.PrefixFrom(offset6(v6, 1), 64)},
		space: [2]netip.Prefix{netip.PrefixFrom(v4.Next().Next(), 30), netip.PrefixFrom(offset6(v6, 2), 64)},
	}
}

// nthAddr adds n to an IPv4 address, or n /64s to an IPv6 one.
func nthAddr(base netip.Addr, n uint64) netip.Addr {
	if base.Is4() {
		b := base.As4()
		v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		v += uint32(n)
		return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
	}
	b := base.As16()
	hi := uint64(b[0])<<56 | uint64(b[1])<<48 | uint64(b[2])<<40 | uint64(b[3])<<32 |
		uint64(b[4])<<24 | uint64(b[5])<<16 | uint64(b[6])<<8 | uint64(b[7])
	hi += n
	for i := 0; i < 8; i++ {
		b[i] = byte(hi >> (56 - 8*i))
	}
	return netip.AddrFrom16(b)
}

func offset6(a netip.Addr, n uint64) netip.Addr {
	b := a.As16()
	lo := uint64(b[8])<<56 | uint64(b[9])<<48 | uint64(b[10])<<40 | uint64(b[11])<<32 |
		uint64(b[12])<<24 | uint64(b[13])<<16 | uint64(b[14])<<8 | uint64(b[15])
	lo += n
	for i := 0; i < 8; i++ {
		b[8+i] = byte(lo >> (56 - 8*i))
	}
	return netip.AddrFrom16(b)
}

func linkName(slot int) string { return fmt.Sprintf("%s%d", LinkPrefix, slot) }

type WorkerInfo struct {
	Space                 netmap.SpaceID
	Link                  string
	RootAddrs, SpaceAddrs []netip.Prefix
	UID                   uint32
	// PID is 0 between restarts.
	PID int
	// Ready is set once the running worker has sandboxed itself and has all it needs
	// to serve.
	Ready  bool
	Starts int
	// NextStart is when a restart is due after a crash.
	StartedAt, ReadyAt, NextStart time.Time
	// LastExit is why the previous process ended, for the log.
	LastExit       string
	LastExitReason ExitReason
	OutputDropped  uint64
}

// ExitReason is a code; the error itself (WorkerInfo.LastExit) is for the log.
type ExitReason string

const (
	// ExitSpawnFailed: it didn't start, or its namespace couldn't be wired.
	ExitSpawnFailed ExitReason = "spawn_failed"
	// ExitNotReady: it ended or broke its protocol before it was ready, or
	// wasn't ready in time.
	ExitNotReady ExitReason = "not_ready"
	// ExitUnresponsive: it stopped reading its control socket and was killed.
	ExitUnresponsive  ExitReason = "unresponsive"
	ExitProtocolError ExitReason = "protocol_error"
	// ExitKilled: a signal ended it, a stop it didn't finish in time included.
	ExitKilled ExitReason = "killed"
	ExitExited ExitReason = "exited"
)

type exitError struct {
	reason ExitReason
	err    error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func exitWith(reason ExitReason, err error) error {
	if err == nil {
		return nil
	}
	return &exitError{reason: reason, err: err}
}

func exitReason(err error) ExitReason {
	if e := (*exitError)(nil); errors.As(err, &e) {
		return e.reason
	}
	if e := (*exec.ExitError)(nil); errors.As(err, &e) && e.ExitCode() == -1 {
		return ExitKilled
	}
	return ExitExited
}

// OutletConfig is what the process of package outlet is told.
type OutletConfig struct {
	dataplane.OutletConfig
	Version int
	OutletSettings
}

// OutletSettings are config.json's for egress. Without Upstreams the exit resolves no names.
type OutletSettings struct {
	Interface string
	Allowed   []netip.Prefix
	Upstreams []netip.AddrPort
}
